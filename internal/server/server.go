// Package server is the central Aheadloop server: the authoritative
// owner of sessions, approved policies, requests, scheduling, evidence,
// gates, artifacts and the shared object store, serving authenticated
// clients and workers over HTTPS with mutual TLS.
//
// It runs the same engine as the standalone daemon (internal/engine) with a
// remote Runner (the worker pool) instead of the local Docker executor, so
// verification semantics are identical. The server never executes checks
// itself and needs no container runtime.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/daemon"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/imagearchive"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/scheduler"
	"github.com/mihnk/aheadloop/internal/snapshot"
	"github.com/mihnk/aheadloop/internal/storage"
)

// Config is the server configuration (server.json). Relative paths are
// resolved against the configuration file's directory.
type Config struct {
	Listen           string `json:"listen"` // host:port (default 127.0.0.1:8443)
	Home             string `json:"home"`   // state directory
	PKI              string `json:"pki"`    // directory created by `aheadloop server init`
	MaxParallel      int    `json:"max_parallel,omitempty"`
	MaxQueue         int    `json:"max_queue,omitempty"`
	ObjectsMaxMB     int64  `json:"objects_max_mb,omitempty"`
	MaxUploadMB      int64  `json:"max_upload_mb,omitempty"` // one workspace object
	MaxOutputMB      int64  `json:"max_output_mb,omitempty"` // one output object (image archives)
	LeaseSeconds     int    `json:"lease_seconds,omitempty"`
	HeartbeatSeconds int    `json:"heartbeat_seconds,omitempty"`
	AckSeconds       int    `json:"ack_seconds,omitempty"`
	MaxRetries       *int   `json:"max_retries,omitempty"`
	Retention        string `json:"retention,omitempty"`
	MaxSessions      int    `json:"max_sessions,omitempty"`
	MaxRequests      int    `json:"max_requests,omitempty"` // active verification requests (default 256)
	MaxSnapshots     int    `json:"max_snapshots,omitempty"`
	DurableObjects   bool   `json:"durable_objects,omitempty"`
	// DefaultPlatform is the platform of checks that request none
	// (default linux/<server architecture>).
	DefaultPlatform string `json:"default_platform,omitempty"`
	// OpsListen serves /healthz and /readyz (no data, no
	// authentication: probes) and /metrics (bearer token from
	// MetricsTokenFile; disabled without one) over plain HTTP. Empty: off.
	OpsListen        string `json:"ops_listen,omitempty"`
	MetricsTokenFile string `json:"metrics_token_file,omitempty"`
}

// LoadConfig reads and validates server.json.
func LoadConfig(name string) (Config, error) {
	if abs, aerr := filepath.Abs(name); aerr == nil {
		name = abs // relative paths inside resolve against an absolute directory
	}
	var c Config
	b, err := os.ReadFile(name)
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", name, err)
	}
	dir := filepath.Dir(name)
	abs := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	c.Home, c.PKI, c.MetricsTokenFile = abs(c.Home), abs(c.PKI), abs(c.MetricsTokenFile)
	if c.Home == "" || c.PKI == "" {
		return c, fmt.Errorf("%s: home and pki are required", name)
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8443"
	}
	return c, nil
}

// Server is a running central server.
type Server struct {
	cfg      Config
	version  string
	logger   *log.Logger
	paths    daemon.Paths
	eng      *engine.Engine
	ev       *events.Log
	store    *storage.Store
	snaps    *snapshot.Store
	pool     *Pool
	auth     *pki.Authority
	acl      *acl
	org      *orgState
	srv      *http.Server
	ln       net.Listener
	lock     *os.File
	stopping chan struct{}
	stopOnce sync.Once
	done     chan struct{}
	fatal    chan error   // the engine fail-stopped
	ops      *http.Server // probes and metrics
	ready    atomic.Bool

	maxObject, maxOutput int64

	storageGov storageGov
	transfers  *transferGate

	gcMu sync.Mutex
	// uploadBaseNs overrides uploadBase (tests).
	uploadBaseNs atomic.Int64
}

// Start opens the state, recovers, and listens.
func Start(cfg Config, version string, logger *log.Logger) (*Server, error) {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	p := daemon.Paths{Home: cfg.Home}
	for _, d := range []string{p.Home, p.Run()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
		os.Chmod(d, 0o700)
	}
	lock, err := lockFile(filepath.Join(p.Run(), "server.lock"))
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Server, error) { lock.Close(); return nil, err }
	tlsCfg, err := pki.ServerTLS(cfg.PKI)
	if err != nil {
		return fail(fmt.Errorf("TLS: %w", err))
	}
	auth, err := pki.NewAuthority(cfg.PKI)
	if err != nil {
		return fail(fmt.Errorf("credential registry: %w", err))
	}
	st, err := storage.Open(p.State())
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
	ac, err := openACL(filepath.Join(p.Home, "acl"), snaps.Objects().Size)
	if err != nil {
		ev.Close()
		return fail(err)
	}
	dp := cfg.DefaultPlatform
	if dp == "" {
		dp = "linux/" + runtime.GOARCH
	}
	pc := poolConfig{DefaultPlatform: dp, Lease: secs(cfg.LeaseSeconds, 15), Heartbeat: secs(cfg.HeartbeatSeconds, 3), AckTimeout: secs(cfg.AckSeconds, 10),
		CancelWait: 15 * time.Second, MaxRetries: 2, ResolveTTL: 30 * time.Second, MaxHistory: 2000}
	if cfg.MaxRetries != nil {
		pc.MaxRetries = *cfg.MaxRetries
	}
	org, err := openOrg(st)
	if err != nil {
		ev.Close()
		return fail(err)
	}
	pool := newPool(pc, st, ev, version)
	pool.eligible = org.eligible
	pool.recover()
	retention := 7 * 24 * time.Hour
	if cfg.Retention != "" {
		if d, err := time.ParseDuration(cfg.Retention); err == nil && d > 0 {
			retention = d
		}
	}
	maxPar := cfg.MaxParallel
	if maxPar <= 0 {
		maxPar = 64
	}
	objMB := cfg.ObjectsMaxMB
	if objMB <= 0 {
		objMB = 20480
	}
	fatal := make(chan error, 1)
	eng, err := engine.New(engine.Options{Home: p.Home, Version: version, MaxParallel: maxPar, MaxQueue: cfg.MaxQueue, Retention: retention,
		OnFatal: func(err error) {
			select {
			case fatal <- err:
			default:
			}
		},
		Sched: scheduler.Config{Kind: scheduler.AgentAware, Slack: 0.25, MaxQueueAge: 60 * time.Second}, Store: st, Snapshots: snaps, Events: ev,
		Limits: engine.Limits{MaxActiveSessions: cfg.MaxSessions, MaxActiveRequests: cfg.MaxRequests, MaxSnapshots: cfg.MaxSnapshots}, ObjectsMaxBytes: objMB << 20,
		DurableObjects: cfg.DurableObjects, Runner: pool, Governance: org})
	if err != nil {
		ev.Close()
		return fail(err)
	}
	s := &Server{cfg: cfg, version: version, logger: logger, paths: p, eng: eng, ev: ev, store: st, snaps: snaps, pool: pool, auth: auth, acl: ac, org: org,
		lock: lock, stopping: make(chan struct{}), done: make(chan struct{}), fatal: fatal,
		maxObject: mb(cfg.MaxUploadMB, 64), maxOutput: mb(cfg.MaxOutputMB, 4096), transfers: newTransferGate(256, 32)}
	pool.srv = s
	pool.SetNotify(func() { eng.Kick() })
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		ev.Close()
		return fail(err)
	}
	s.ln = ln
	s.srv = &http.Server{Handler: s.routes(), TLSConfig: tlsCfg, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0)}
	eng.Start()
	go s.watchRegistry()
	go s.sweeper()
	ev.Emit(events.Event{Type: events.ServerStarted, Data: map[string]any{"pid": os.Getpid(), "version": version, "listen": ln.Addr().String(), "epoch": pool.epoch}})
	go func() {
		s.srv.ServeTLS(ln, "", "")
	}()
	if cfg.OpsListen != "" {
		if err := s.startOps(); err != nil {
			s.Stop()
			return nil, err
		}
	}
	s.ready.Store(true)
	os.WriteFile(filepath.Join(p.Run(), "server.pid"), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)
	return s, nil
}

func secs(v, def int) time.Duration {
	if v <= 0 {
		v = def
	}
	return time.Duration(v) * time.Second
}

func mb(v, def int64) int64 {
	if v <= 0 {
		v = def
	}
	return v << 20
}

func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another aheadloop server is already running for this home")
	}
	return f, nil
}

// Addr is the listening address.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Engine exposes the engine (tests).
func (s *Server) Engine() *engine.Engine { return s.eng }

// Pool exposes the worker pool (tests).
func (s *Server) Pool() *Pool { return s.pool }

func (s *Server) sweeper() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	compactAt := time.Now()
	for {
		select {
		case <-t.C:
			s.pool.sweep()
			if time.Since(compactAt) > 2*time.Minute {
				compactAt = time.Now()
				s.compactOwnership()
			}
		case <-s.stopping:
			return
		}
	}
}

// collectNow runs one object collection (an upload hit the hard limit).
func (s *Server) collectNow() {
	s.gcMu.Lock()
	defer s.gcMu.Unlock()
	s.eng.CollectObjects()
	s.compactOwnership()
}

// Stop shuts down: active verification is interrupted (never passed).
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		s.ready.Store(false)
		close(s.stopping) // long polls return
		// The engine interrupts active requests first: their remote
		// generations end as interrupted (never passed) and are fenced off.
		s.eng.Shutdown()
		s.pool.stop()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		s.srv.Shutdown(ctx)
		cancel()
		if err := s.store.Close(); err != nil { // checkpoints the journal (clean shutdown)
			s.logger.Printf("state: %v", err)
		}
		s.ev.Emit(events.Event{Type: events.DaemonStopped, Data: map[string]any{"pid": os.Getpid(), "role": "server"}})
		s.ev.Close()
		if s.ops != nil {
			s.ops.Close()
		}
		s.lock.Close()
		close(s.done)
	})
}

// Wait blocks until the server stopped.
func (s *Server) Wait() { <-s.done }

// Run runs the server in the foreground until SIGINT or SIGTERM.
func Run(cfg Config, version string, logger *log.Logger) error {
	s, err := Start(cfg, version, logger)
	if err != nil {
		return err
	}
	logger.Printf("aheadloop server %s listening on https://%s (state %s)", version, s.Addr(), cfg.Home)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-sig:
		logger.Printf("shutting down")
		s.Stop()
		return nil
	case err := <-s.fatal:
		// Fail-stop: exit non-zero; a restart recovers from the
		// durable state (the supervisor or Kubernetes restarts the server).
		logger.Printf("fatal: %v", err)
		s.Stop()
		return err
	}
}

// Fatal is signalled when the engine fail-stopped (tests, embedding).
func (s *Server) Fatal() <-chan error { return s.fatal }

// ---------- authentication ----------

type handler func(http.ResponseWriter, *http.Request, pki.Identity)

// authed authenticates every request against the credential registry
// (unauthenticated endpoints do not exist).
func (s *Server) authed(f handler) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			writeError(rw, 401, protocol.CodeUnauthenticated, "a client certificate is required")
			return
		}
		id, err := s.auth.Authenticate(r.TLS.PeerCertificates[0])
		if err != nil {
			s.ev.Emit(events.Event{Type: events.AccessDenied, Data: map[string]any{"path": r.URL.Path, "subject": r.TLS.PeerCertificates[0].Subject.CommonName, "reason": err.Error()}})
			writeError(rw, 401, protocol.CodeUnauthenticated, "authentication failed: "+err.Error())
			return
		}
		// Project access includes what team memberships grant, evaluated
		// now from the server's organization state.
		id = s.org.effective(id)
		rw.Header().Set(protocol.ServerHeader, "aheadloop/"+s.version+" "+protocol.WorkerV1+" "+protocol.ClientV1)
		rw.Header().Set("Aheadloop-API", fmt.Sprint(engine.APIVersion))
		if c := r.Header.Get(protocol.ClientHeader); c != "" && c != protocol.ClientV1 && strings.HasPrefix(r.URL.Path, "/v1/") {
			writeError(rw, http.StatusUpgradeRequired, protocol.CodeUnsupported, "client protocol "+c+" is not supported (server: "+protocol.ClientV1+")")
			return
		}
		f(rw, r, id)
	}
}

func (s *Server) deny(rw http.ResponseWriter, r *http.Request, id pki.Identity, why string) {
	s.ev.Emit(events.Event{Type: events.AccessDenied, Data: map[string]any{"path": r.URL.Path, "identity": id.Name, "role": id.Role, "reason": why}})
	writeError(rw, 403, protocol.CodeForbidden, why)
}

// ---------- HTTP helpers ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, api.Error{Code: code, Message: msg})
}

func writeEngineErr(w http.ResponseWriter, err error) {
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

func decodeJSON(rw http.ResponseWriter, r *http.Request, v any) bool {
	if r.ContentLength == 0 {
		return true
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, protocol.MaxJSONBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeError(rw, 400, api.CodeInvalid, "invalid request body: "+err.Error())
		return false
	}
	return true
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func newHash() hash.Hash { return sha256.New() }

func hexSum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// verifyImageArchive checks that an uploaded image archive contains the
// image a worker claims it built (and that every blob matches its digest).
func verifyImageArchive(objs *cas.Store, archive string, o protocol.Output) error {
	rc, _, err := objs.Open(archive)
	if err != nil {
		return err
	}
	info, err := imagearchive.Inspect(rc)
	cerr := rc.Close()
	if err != nil {
		return fmt.Errorf("image archive: %w", err)
	}
	if cerr != nil {
		return fmt.Errorf("image archive object failed verification: %w", cerr)
	}
	img, ok := info.Find(o.Digest)
	if !ok {
		return fmt.Errorf("the archive does not contain image %s", o.Digest)
	}
	if id := o.Identity; id != nil {
		if (id.ManifestDigest != "" && id.ManifestDigest != img.ManifestDigest) || (id.ConfigDigest != "" && id.ConfigDigest != img.ConfigDigest) {
			return errors.New("the claimed manifest or configuration digest does not match the archive")
		}
	}
	if o.Platform != "" && img.Platform != "" && !strings.HasPrefix(o.Platform, img.Platform) && !strings.HasPrefix(img.Platform, o.Platform) {
		return fmt.Errorf("the archive's image is for %s, not %s", img.Platform, o.Platform)
	}
	return nil
}
