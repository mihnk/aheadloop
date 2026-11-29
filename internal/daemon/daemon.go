package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/executor/docker"
	"github.com/mihnk/aheadloop/internal/scheduler"
	"github.com/mihnk/aheadloop/internal/snapshot"
	"github.com/mihnk/aheadloop/internal/storage"
)

// Options configure the daemon.
type Options struct {
	Paths       Paths
	Version     string
	MaxParallel int
	MaxQueue    int
	Retention   time.Duration
	Executor    executor.Executor // nil: Docker
	Logger      *log.Logger
	Debounce    time.Duration
	DebounceMax time.Duration
	Limits      engine.Limits
	// Cache bounds; zero values use the engine defaults.
	CacheMaxBytes   int64
	ObjectsMaxBytes int64
	DurableObjects  bool
	// Builder selects a resource-limited image builder.
	Builder executor.BuilderLimits
}

// Daemon is a running daemon.
type Daemon struct {
	o    Options
	eng  *engine.Engine
	ev   *events.Log
	srv  *http.Server
	ln   net.Listener
	lock *os.File
	st   *storage.Store
	stop chan struct{}
	done chan struct{}
}

// ErrAlreadyRunning is returned when another daemon holds the lock.
var ErrAlreadyRunning = errors.New("another aheadloop daemon is already running for this home")

func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrAlreadyRunning
	}
	return f, nil
}

// Start acquires the instance lock, recovers state and listens.
func Start(o Options) (*Daemon, error) {
	p := o.Paths
	if o.Logger == nil {
		o.Logger = log.New(io.Discard, "", 0)
	}
	for _, d := range []string{p.Home, p.Run()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return nil, err
		}
	}
	lock, err := lockFile(p.Lock())
	if err != nil {
		return nil, err
	}
	var st *storage.Store
	fail := func(err error) (*Daemon, error) {
		if st != nil {
			st.Close()
		}
		lock.Close()
		return nil, err
	}
	st, err = storage.Open(p.State())
	if err != nil {
		return fail(err)
	}
	snaps, err := snapshot.NewStore(p.Snapshots())
	if err != nil {
		return fail(err)
	}
	ev, err := events.Open(p.Events())
	if err != nil {
		return fail(err)
	}
	ex := o.Executor
	if ex == nil {
		d := &docker.Executor{Instance: p.Instance(), AllowPull: true, Limits: o.Builder, CacheVolumes: cacheVolumes()}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		if err := d.Available(ctx); err != nil {
			o.Logger.Printf("warning: %v (verification will fail until Docker is available)", err)
		}
		cancel()
		ex = d
	}
	eng, err := engine.New(engine.Options{Home: p.Home, Version: o.Version, MaxParallel: o.MaxParallel, MaxQueue: o.MaxQueue, Retention: o.Retention,
		Sched: scheduler.Config{Kind: scheduler.AgentAware, Slack: 0.25, MaxQueueAge: 60 * time.Second}, Executor: ex, Store: st, Snapshots: snaps, Events: ev,
		Debounce: o.Debounce, DebounceMax: o.DebounceMax, Limits: o.Limits, CacheMaxBytes: o.CacheMaxBytes, ObjectsMaxBytes: o.ObjectsMaxBytes, DurableObjects: o.DurableObjects})
	if err != nil {
		ev.Close()
		return fail(err)
	}
	os.Remove(p.Socket()) // stale socket: we hold the lock, so no daemon owns it
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", p.Socket())
	syscall.Umask(old)
	if err != nil {
		ev.Close()
		return fail(err)
	}
	if err := os.Chmod(p.Socket(), 0o600); err != nil {
		ln.Close()
		ev.Close()
		return fail(err)
	}
	os.WriteFile(p.PID(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	d := &Daemon{o: o, eng: eng, ev: ev, ln: ln, lock: lock, st: st, stop: make(chan struct{}), done: make(chan struct{})}
	d.srv = &http.Server{Handler: d.routes(), ReadHeaderTimeout: 10 * time.Second}
	eng.Start()
	ev.Emit(events.Event{Type: events.DaemonStarted, Data: map[string]any{"pid": os.Getpid(), "version": o.Version, "max_parallel": o.MaxParallel}})
	go d.srv.Serve(ln)
	return d, nil
}

// Engine exposes the engine (tests).
func (d *Daemon) Engine() *engine.Engine { return d.eng }

// Stop shuts down gracefully: stop accepting connections, interrupt running
// executions, persist state, release the lock.
func (d *Daemon) Stop() { d.StopWith(0) }

// StopWith optionally drains first: new requests are rejected and active
// requests may finish for up to drain. Whatever is still running afterwards
// is interrupted (never reported as passed).
func (d *Daemon) StopWith(drain time.Duration) {
	select {
	case <-d.stop:
		<-d.done
		return
	default:
	}
	close(d.stop)
	if drain > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), drain)
		left := d.eng.Drain(ctx)
		cancel()
		d.o.Logger.Printf("drain finished (%d requests still active)", left)
	}
	// Stopping the engine first releases long-polling waits, so the HTTP
	// server can then drain its connections quickly.
	d.eng.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	d.srv.Shutdown(ctx)
	cancel()
	if err := d.st.Close(); err != nil { // checkpoints the journal (clean shutdown)
		d.o.Logger.Printf("state: %v", err)
	}
	d.ev.Emit(events.Event{Type: events.DaemonStopped, Data: map[string]any{"drain_seconds": int(drain.Seconds())}})
	d.ev.Close()
	os.Remove(d.o.Paths.Socket())
	os.Remove(d.o.Paths.PID())
	d.lock.Close()
	close(d.done)
}

// Wait blocks until Stop completes.
func (d *Daemon) Wait() { <-d.done }

// RunForeground runs until SIGINT/SIGTERM or an API shutdown request.
func RunForeground(o Options) error {
	d, err := Start(o)
	if err != nil {
		return err
	}
	o.Logger.Printf("aheadloop daemon %s listening on %s (pid %d)", o.Version, o.Paths.Socket(), os.Getpid())
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case s := <-sig:
		o.Logger.Printf("received %s, shutting down", s)
		d.Stop()
	case <-d.done:
	}
	d.Wait()
	o.Logger.Printf("daemon stopped")
	return nil
}

// ---------- HTTP ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	code, status := api.CodeInternal, http.StatusInternalServerError
	switch {
	case errors.Is(err, engine.ErrNotFound):
		code, status = api.CodeNotFound, http.StatusNotFound
	case errors.Is(err, engine.ErrPolicy):
		code, status = api.CodePolicy, http.StatusConflict
	case errors.Is(err, engine.ErrProvenance):
		code, status = api.CodeProvenance, http.StatusUnprocessableEntity
	case errors.Is(err, engine.ErrInvalid):
		code, status = api.CodeInvalid, http.StatusBadRequest
	case errors.Is(err, engine.ErrQueueFull):
		code, status = api.CodeQueueFull, http.StatusTooManyRequests
	case errors.Is(err, engine.ErrLimit):
		code, status = api.CodeLimit, http.StatusTooManyRequests
	case errors.Is(err, engine.ErrSessionEnded):
		code, status = api.CodeSessionEnded, http.StatusConflict
	case errors.Is(err, engine.ErrStopped):
		code, status = api.CodeStopping, http.StatusServiceUnavailable
	}
	writeJSON(w, status, api.Error{Code: code, Message: err.Error()})
}

func decode(r *http.Request, v any) error {
	if r.ContentLength == 0 {
		return nil
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %v", engine.ErrInvalid, err)
	}
	return nil
}

func timeoutCtx(r *http.Request, seconds int) (context.Context, context.CancelFunc) {
	if seconds <= 0 {
		return context.WithCancel(r.Context())
	}
	return context.WithTimeout(r.Context(), time.Duration(seconds)*time.Second)
}

func intQ(r *http.Request, k string) int {
	v, _ := strconv.Atoi(r.URL.Query().Get(k))
	return v
}

// handle wraps a JSON endpoint: decode the body into In, call f, reply.
func handle[In any](m *http.ServeMux, pattern string, okCode int, f func(r *http.Request, in In) (any, error)) {
	m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		var in In
		if err := decode(r, &in); err != nil {
			writeErr(w, err)
			return
		}
		out, err := f(r, in)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, okCode, out)
	})
}

type none struct{}

func (d *Daemon) routes() http.Handler {
	m := http.NewServeMux()
	e := d.eng
	m.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, e.Status()) })
	handle(m, "POST /v1/shutdown", 202, func(r *http.Request, in api.ShutdownBody) (any, error) {
		drain := time.Duration(in.DrainSeconds) * time.Second
		go d.StopWith(drain)
		return map[string]any{"status": "stopping", "drain_seconds": in.DrainSeconds}, nil
	})
	// Sessions
	handle(m, "POST /v1/sessions", 201, func(r *http.Request, in engine.StartSessionInput) (any, error) { return e.StartSession(in) })
	m.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		writeJSON(w, 200, e.Sessions(engine.SessionFilter{State: q.Get("state"), Provider: q.Get("provider"), Offset: intQ(r, "offset"), Limit: intQ(r, "limit")}))
	})
	// sessions with activity and latest request in one call.
	m.HandleFunc("GET /v1/session-items", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		writeJSON(w, 200, e.SessionItems(engine.SessionFilter{ID: q.Get("id"), State: q.Get("state"), Provider: q.Get("provider"), Offset: intQ(r, "offset"), Limit: intQ(r, "limit")}, q.Get("project")))
	})
	// Caches
	m.HandleFunc("GET /v1/cache", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		st, err := e.CacheStatus(ctx)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, st)
	})
	// Artifacts
	m.HandleFunc("GET /v1/artifacts", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		writeJSON(w, 200, e.Artifacts(engine.ArtifactFilter{Project: q.Get("project"), Check: q.Get("check"), Limit: intQ(r, "limit")}))
	})
	m.HandleFunc("GET /v1/artifacts/{id}", func(w http.ResponseWriter, r *http.Request) {
		d, err := e.Artifact(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, d)
	})
	handle(m, "POST /v1/artifacts/{id}/export", 200, func(r *http.Request, in api.ExportBody) (any, error) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		if err := e.Export(ctx, r.PathValue("id"), in.Output); err != nil {
			return nil, err
		}
		return map[string]string{"exported": in.Output}, nil
	})
	handle(m, "POST /v1/artifacts/prune", 200, func(r *http.Request, in api.PruneBody) (any, error) { return e.PruneArtifacts(in.DryRun) })
	m.HandleFunc("GET /v1/cache/results", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, e.CacheResults(r.URL.Query().Get("project"), intQ(r, "limit")))
	})
	handle(m, "POST /v1/cache/prune", 200, func(r *http.Request, in engine.PruneInput) (any, error) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		return e.PruneCaches(ctx, in)
	})
	m.HandleFunc("GET /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		s, err := e.Session(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, s)
	})
	handle(m, "POST /v1/sessions/{id}/end", 200, func(r *http.Request, in api.SessionEnd) (any, error) {
		return e.EndSession(r.PathValue("id"), in.CancelPending)
	})
	m.HandleFunc("POST /v1/sessions/{id}/config", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, fmt.Errorf("%w: session update-config was replaced by policy approval (aheadloop policy diff; aheadloop policy approve)", engine.ErrInvalid))
	})
	// Requests
	handle(m, "POST /v1/requests", 201, func(r *http.Request, in engine.SubmitInput) (any, error) {
		// Capture and submission complete even if the client goes away:
		// an accepted asynchronous request is owned by the daemon.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute)
		defer cancel()
		return e.Submit(ctx, in)
	})
	m.HandleFunc("GET /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		writeJSON(w, 200, e.Requests(engine.RequestFilter{Session: q.Get("session"), State: q.Get("state"), Offset: intQ(r, "offset"), Limit: intQ(r, "limit")}))
	})
	m.HandleFunc("GET /v1/requests/{id}", func(w http.ResponseWriter, r *http.Request) {
		req, err := e.Request(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, req)
	})
	handle(m, "POST /v1/requests/{id}/wait", 200, func(r *http.Request, in api.WaitBody) (any, error) {
		ctx, cancel := timeoutCtx(r, in.TimeoutSeconds)
		defer cancel()
		return e.Wait(ctx, engine.WaitInput{Request: r.PathValue("id"), Checks: in.Checks, All: in.All, Kind: in.Kind, Correlation: in.Correlation})
	})
	handle(m, "POST /v1/requests/{id}/cancel", 200, func(r *http.Request, _ none) (any, error) { return e.Cancel(r.PathValue("id")) })
	m.HandleFunc("GET /v1/requests/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		p, _, err := e.LogPath(r.PathValue("id"), r.URL.Query().Get("check"))
		if err != nil {
			writeErr(w, err)
			return
		}
		f, err := os.Open(p)
		if err != nil {
			writeErr(w, fmt.Errorf("%w: no log available yet", engine.ErrNotFound))
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if n, _ := strconv.ParseInt(r.URL.Query().Get("tail_bytes"), 10, 64); n > 0 {
			if fi, err := f.Stat(); err == nil && fi.Size() > n {
				f.Seek(fi.Size()-n, io.SeekStart)
			}
		}
		io.Copy(w, f)
	})
	// Gates and feedback
	handle(m, "POST /v1/gate", 200, func(r *http.Request, in api.GateBody) (any, error) {
		ctx, cancel := timeoutCtx(r, in.TimeoutSeconds)
		defer cancel()
		return e.Gate(ctx, engine.GateInput{Session: in.Session, Snapshot: in.Snapshot, Request: in.Request, Wait: in.Wait, Quiet: in.Quiet, Observe: in.Observe})
	})
	handle(m, "POST /v1/feedback", 200, func(r *http.Request, in engine.FeedbackInput) (any, error) { return e.Feedback(r.Context(), in) })
	// Policies
	handle(m, "POST /v1/policy", 200, func(r *http.Request, in engine.PolicyInput) (any, error) { return e.Policy(in) })
	handle(m, "POST /v1/policy/approve", 200, func(r *http.Request, in engine.ApproveInput) (any, error) { return e.ApprovePolicy(in) })
	// Agent integrations
	handle(m, "POST /v1/integrations/attach", 200, func(r *http.Request, in engine.AttachInput) (any, error) { return e.Attach(in) })
	handle(m, "POST /v1/integrations/find", 200, func(r *http.Request, in api.FindBody) (any, error) {
		return e.FindProviderSession(in.Provider, in.ProviderSession, in.Workspace)
	})
	handle(m, "POST /v1/integrations/child", 200, func(r *http.Request, in engine.ChildInput) (any, error) { return none{}, e.Child(in) })
	handle(m, "POST /v1/integrations/change", 202, func(r *http.Request, in engine.ChangeInput) (any, error) { return e.Signal(in) })
	handle(m, "POST /v1/integrations/watch", 200, func(r *http.Request, in api.WatchBody) (any, error) {
		ctx, cancel := timeoutCtx(r, in.TimeoutSeconds)
		defer cancel()
		return e.Watch(ctx, engine.WatchInput{Session: in.Session, Token: in.Token})
	})
	handle(m, "POST /v1/integrations/boundary", 200, func(r *http.Request, in engine.BoundaryInput) (any, error) {
		return e.Boundary(context.WithoutCancel(r.Context()), in)
	})
	// Observability read models
	m.HandleFunc("GET /v1/projects", func(w http.ResponseWriter, r *http.Request) {
		v, err := e.Projects()
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, v)
	})
	m.HandleFunc("GET /v1/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := e.Project(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, v)
	})
	m.HandleFunc("GET /v1/scheduler", func(w http.ResponseWriter, r *http.Request) {
		v, err := e.Scheduler()
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, v)
	})
	m.HandleFunc("GET /v1/analytics", func(w http.ResponseWriter, r *http.Request) {
		v, err := e.Analytics()
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, v)
	})
	// Events (cursor pagination)
	m.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit := intQ(r, "limit")
		if limit <= 0 || limit > 5000 {
			limit = 200
		}
		sess, req, typ := q.Get("session"), q.Get("request"), q.Get("type")
		match := func(ev events.Event) bool {
			return (sess == "" || ev.Session == sess) && (req == "" || ev.Request == req) && (typ == "" || ev.Type == typ || strings.HasPrefix(ev.Type, typ+"."))
		}
		if q.Has("after") {
			after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
			writeJSON(w, 200, d.ev.After(after, limit, match))
			return
		}
		writeJSON(w, 200, d.ev.Recent(limit, match))
	})
	return apiVersion(m)
}

// apiVersion stamps every response with the local API contract version.
func apiVersion(h http.Handler) http.Handler {
	v := strconv.Itoa(engine.APIVersion)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Aheadloop-API", v)
		h.ServeHTTP(w, r)
	})
}

// cacheVolumes: dependency caches live in Docker volumes on Docker Desktop
// (macOS, Windows), where host directories reach containers through the
// VM's file sharing; on Linux host directories are native. Override with
// AHEADLOOP_CACHE_VOLUMES=1 or 0.
func cacheVolumes() bool {
	switch os.Getenv("AHEADLOOP_CACHE_VOLUMES") {
	case "1", "true":
		return true
	case "0", "false":
		return false
	}
	return runtime.GOOS != "linux"
}
