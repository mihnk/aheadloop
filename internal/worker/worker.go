// Package worker is a remote Aheadloop worker: trusted execution
// infrastructure that registers with the central server, advertises its
// capabilities, takes assignments (it only ever connects to the server;
// it exposes no endpoint), materializes verified inputs from the server's
// object store, runs checks and image builds with the native Docker
// executor (internal/executor/docker), uploads declared outputs and reports
// structured results. It never decides a verdict: the server validates
// every result against its own state before it becomes evidence.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/executor/docker"
	kubeexec "github.com/mihnk/aheadloop/internal/executor/kube"
	"github.com/mihnk/aheadloop/internal/ids"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/remote"
)

// Config is worker.json. Relative paths are resolved against its directory.
type Config struct {
	Server     string  `json:"server"`
	CA         string  `json:"ca"`
	Cert       string  `json:"cert"`
	Key        string  `json:"key"`
	ServerName string  `json:"server_name,omitempty"`
	Home       string  `json:"home"`
	Slots      int     `json:"slots"`
	CPUs       float64 `json:"cpus"`
	MemoryMB   int     `json:"memory_mb"`
	// Builder: a resource-limited BuildKit builder (both limits), or none.
	Builder *struct {
		Name     string  `json:"name"`
		CPUs     float64 `json:"cpus"`
		MemoryMB int     `json:"memory_mb"`
	} `json:"builder,omitempty"`
	// NoBuilder: do not offer image builds at all.
	NoBuilder  bool  `json:"no_builder,omitempty"`
	CacheMaxMB int64 `json:"cache_max_mb,omitempty"`
	StoreMaxMB int64 `json:"store_max_mb,omitempty"`
	TreesMaxMB int64 `json:"trees_max_mb,omitempty"` // verified input trees (default 4096; 0 disables? no: -1 disables)
	PidsLimit  int   `json:"pids_limit,omitempty"`
	NoPull     bool  `json:"no_pull,omitempty"`
	// Protocols overrides the advertised protocol versions (compatibility
	// tests only).
	Protocols []string `json:"protocols,omitempty"`
	// Kubernetes selects the Kubernetes execution backend: each
	// assignment runs as a Job in the configured namespace. Slots is then
	// the maximum of concurrent Jobs; cpus and memory_mb the pool capacity
	// this worker may reserve.
	Kubernetes *kubeexec.Config `json:"kubernetes,omitempty"`
	// OpsListen serves /healthz and /readyz (probes) over HTTP.
	OpsListen string `json:"ops_listen,omitempty"`
}

// LoadConfig reads worker.json.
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
	for _, p := range []*string{&c.CA, &c.Cert, &c.Key, &c.Home} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	if c.Server == "" || c.CA == "" || c.Cert == "" || c.Key == "" || c.Home == "" {
		return c, fmt.Errorf("%s: server, ca, cert, key and home are required", name)
	}
	if c.Slots <= 0 {
		c.Slots = 2
	}
	if c.CPUs <= 0 {
		c.CPUs = float64(runtime.NumCPU())
	}
	if c.MemoryMB <= 0 {
		c.MemoryMB = 4096
	}
	return c, nil
}

// Backend is the execution backend a worker drives: the native Docker
// executor (internal/executor/docker) in production, a fake in tests.
type Backend interface {
	executor.Executor
	RuntimeID(ctx context.Context) (string, error)
	RunProfile() string
	Available(ctx context.Context) error
	EnsureBuilder(ctx context.Context) (executor.BuilderLimits, error)
	ImageIdentity(ctx context.Context, ref, platform string) (executor.ImageIdentity, error)
	LoadImage(ctx context.Context, archive string) error
	SaveImage(ctx context.Context, id, dst string) error
	RemoveImage(ctx context.Context, ref string) error
}

// Worker is a running worker.
type Worker struct {
	cfg      Config
	version  string
	log      *log.Logger
	conn     *remote.Conn
	ex       Backend
	limited  bool // a resource-limited builder is configured
	objs     *cas.Store
	instance string
	name     string

	// heartbeat interval and lease from the last registration (written by
	// register, read by the heartbeat loop and running jobs)
	hb, lease atomic.Int64

	mu      sync.Mutex
	held    map[string]*running // assignment id -> running generation
	caps    protocol.Capabilities
	lastOK  time.Time // last successful heartbeat
	inUse   map[string]int
	cacheMu sync.Mutex
	gcBusy  atomic.Bool

	// verified input trees and locality hints
	trees     *trees
	locMu     sync.Mutex
	locArts   []string
	locImages []string
	locVer    int64
	locSent   int64
}

// note records a locality hint (most recent first, bounded).
func (w *Worker) note(list *[]string, d string, max int) {
	w.locMu.Lock()
	defer w.locMu.Unlock()
	out := []string{d}
	for _, x := range *list {
		if x != d && len(out) < max {
			out = append(out, x)
		}
	}
	*list = out
	w.locVer++
}

func (w *Worker) noteTree() {
	w.locMu.Lock()
	w.locVer++
	w.locMu.Unlock()
}

// locality returns the summary to advertise if it changed since the last
// acknowledged heartbeat (always, with all set: registration).
func (w *Worker) locality(all ...bool) (*protocol.Locality, int64) {
	w.locMu.Lock()
	defer w.locMu.Unlock()
	if w.locVer == w.locSent && len(all) == 0 {
		return nil, w.locVer
	}
	l := &protocol.Locality{Version: w.locVer, Artifacts: append([]string(nil), w.locArts...), Images: append([]string(nil), w.locImages...)}
	if w.trees != nil {
		l.Trees = w.trees.keys(protocol.MaxLocalityTrees)
	}
	return l, w.locVer
}

type running struct {
	gen     int
	cancel  context.CancelCauseFunc
	discard bool // the server released the generation: never report it
}

// New prepares a worker with the Docker backend (no network traffic yet).
func New(cfg Config, version string, logger *log.Logger) (*Worker, error) {
	name, _, _, err := pki.Describe(cfg.Cert)
	if err != nil {
		return nil, err
	}
	if cfg.Kubernetes != nil {
		instance := ids.New("wi")
		kb, err := kubeexec.New(*cfg.Kubernetes, name, instance, cfg.Slots, logger.Printf)
		if err != nil {
			return nil, fmt.Errorf("kubernetes: %w", err)
		}
		w, err := NewWithBackend(cfg, version, logger, kb)
		if err != nil {
			return nil, err
		}
		w.instance = instance // Jobs are labelled with this process instance
		return w, nil
	}
	ex := &docker.Executor{Instance: "worker-" + name, AllowPull: !cfg.NoPull, PidsLimit: cfg.PidsLimit}
	if b := cfg.Builder; b != nil {
		ex.Limits = executor.BuilderLimits{Name: b.Name, CPUs: b.CPUs, MemoryMB: b.MemoryMB}
		if ex.Limits.Name == "" {
			ex.Limits.Name = "aheadloop-limited-" + strings.ToLower(name)
		}
	}
	return NewWithBackend(cfg, version, logger, ex)
}

// NewWithBackend prepares a worker with an explicit backend.
func NewWithBackend(cfg Config, version string, logger *log.Logger, ex Backend) (*Worker, error) {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	cc := remote.ClientConfig{Mode: remote.ModeRemote, Server: cfg.Server, CA: cfg.CA, Cert: cfg.Cert, Key: cfg.Key, ServerName: cfg.ServerName}
	conn, err := remote.Dial(cc)
	if err != nil {
		return nil, err
	}
	name, role, _, err := pki.Describe(cfg.Cert)
	if err != nil {
		return nil, err
	}
	if role != pki.RoleWorker {
		return nil, fmt.Errorf("%s is a %s credential; a worker needs a worker credential", cfg.Cert, role)
	}
	for _, d := range []string{cfg.Home, filepath.Join(cfg.Home, "work"), filepath.Join(cfg.Home, "caches"), filepath.Join(cfg.Home, "logs")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	objs, err := cas.Open(filepath.Join(cfg.Home, "objects"))
	if err != nil {
		return nil, err
	}
	store := cfg.StoreMaxMB
	if store <= 0 {
		store = 10240
	}
	objs.SetLimits(store<<20, store<<20/10*8)
	tmax := cfg.TreesMaxMB
	if tmax == 0 {
		tmax = 4096
	}
	w := &Worker{cfg: cfg, version: version, log: logger, conn: conn, ex: ex, objs: objs, instance: ids.New("wi"), name: name,
		held: map[string]*running{}, inUse: map[string]int{}, limited: cfg.Builder != nil, locVer: 1}
	if tmax > 0 {
		t, err := openTrees(filepath.Join(cfg.Home, "trees"), tmax<<20)
		if err != nil {
			return nil, err
		}
		w.trees = t
	}
	return w, nil
}

// Run serves assignments until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	if st, ok := w.ex.(interface{ Start(context.Context) }); ok {
		st.Start(ctx) // Kubernetes: staging server and Pod watches
	}
	if w.cfg.OpsListen != "" {
		if err := w.serveOps(ctx); err != nil {
			return err
		}
	}
	// Leftovers of an earlier worker process (containers, work copies).
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	w.ex.Cleanup(cctx)
	cancel()
	if ents, err := os.ReadDir(filepath.Join(w.cfg.Home, "work")); err == nil {
		for _, e := range ents {
			os.RemoveAll(filepath.Join(w.cfg.Home, "work", e.Name()))
		}
	}
	w.caps = w.detect(ctx)
	if err := w.register(ctx); err != nil {
		return err
	}
	go w.heartbeats(ctx)
	backoff := time.Second
	for ctx.Err() == nil {
		var out protocol.AcquireResponse
		actx, cancel := context.WithTimeout(ctx, 40*time.Second)
		err := w.conn.Do(actx, "POST", "/v2/worker/acquire", protocol.Fence{Instance: w.instance}, &out)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			var ae *api.Error
			if errors.As(err, &ae) && ae.Code == protocol.CodeStale {
				w.log.Printf("server asked to register again")
				if err := w.register(ctx); err != nil {
					return err
				}
				continue
			}
			w.log.Printf("acquire: %v (retrying in about %s)", err, backoff)
			sleep(ctx, jitter(backoff))
			backoff = min(backoff*2, 15*time.Second)
			continue
		}
		backoff = time.Second
		for _, a := range out.Assignments {
			if a.Job.Kind == protocol.KindResolve {
				go w.resolve(ctx, a)
				continue
			}
			w.start(ctx, a)
		}
	}
	w.mu.Lock()
	for _, r := range w.held {
		r.cancel(errors.New("worker shutdown"))
	}
	w.mu.Unlock()
	// Tell the server (best effort): it stops placing work here and treats
	// what this instance held as lost now.
	lctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	w.conn.Do(lctx, "POST", "/v2/worker/leave", protocol.Fence{Instance: w.instance}, nil)
	cancel()
	return nil
}

// jitter spreads retries over [d/2, d): workers that lost the server at the
// same moment (a server restart) do not reconnect in lockstep.
func jitter(d time.Duration) time.Duration {
	if d <= 1 {
		return d
	}
	return d/2 + rand.N(d/2)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// detect measures the worker's capabilities.
func (w *Worker) detect(ctx context.Context) protocol.Capabilities {
	c := protocol.Capabilities{OS: runtime.GOOS, Arch: runtime.GOARCH, Slots: w.cfg.Slots, CPUs: w.cfg.CPUs, MemoryMB: w.cfg.MemoryMB,
		RunLimits: true, CacheMaxBytes: w.cfg.CacheMaxMB << 20}
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rt, err := w.ex.RuntimeID(dctx)
	if err != nil {
		c.Healthy, c.HealthReason = false, w.ex.Name()+" is not available: "+err.Error()
		return c
	}
	c.Backends = []string{w.ex.Name()}
	if f := strings.Fields(rt); len(f) == 3 {
		c.Platforms = []string{f[2]}
	}
	c.Environment.Executor, c.Environment.Runtime, c.Environment.Profile = w.ex.Name(), rt, w.ex.RunProfile()
	builds := !w.cfg.NoBuilder
	if bo, ok := w.ex.(interface{ Builds() bool }); ok && !bo.Builds() {
		builds = false
	}
	if pj, ok := w.ex.(interface{ PerJobLimits() bool }); ok && pj.PerJobLimits() && builds {
		// Kubernetes: every build Pod has exactly the check's limits.
		if l, err := w.ex.EnsureBuilder(dctx); err == nil {
			c.BuilderLimits = l
		}
	} else if builds && w.limited {
		l, err := w.ex.EnsureBuilder(dctx)
		if err != nil {
			// Limits that cannot be verified are never advertised, and the
			// configured builder is unusable: no builds are offered.
			w.log.Printf("resource-limited builder unavailable: %v (image builds are not offered)", err)
			builds = false
		}
		c.BuilderLimits = l
	}
	if builds {
		if be, err := w.ex.BuildEnvironment(dctx); err == nil {
			c.Build = be
		}
	} else {
		c.BuilderLimits = executor.BuilderLimits{}
	}
	c.Healthy = true
	return c
}

func (w *Worker) register(ctx context.Context) error {
	protos := w.cfg.Protocols
	if len(protos) == 0 {
		protos = []string{protocol.WorkerV1}
	}
	backoff := time.Second
	for {
		var out protocol.RegisterResponse
		loc, _ := w.locality(true)
		err := w.conn.Do(ctx, "POST", "/v2/worker/register", protocol.RegisterRequest{Protocols: protos, Version: w.version, Instance: w.instance, Capabilities: w.capsNow(), Locality: loc}, &out)
		if err == nil {
			w.hb.Store(int64(time.Duration(out.HeartbeatSeconds) * time.Second))
			w.lease.Store(int64(time.Duration(out.LeaseSeconds) * time.Second))
			w.mu.Lock()
			w.lastOK = time.Now()
			w.mu.Unlock()
			// Registration carried the full locality summary. Bumping the
			// version re-sends it on the next heartbeat too, for servers that
			// ignore the optional field (and survives a heartbeat in flight).
			w.noteTree()
			w.log.Printf("registered with %s as %s (protocol %s, epoch %s, server %s)", w.conn.Server(), out.Worker, out.Protocol, out.Epoch, out.ServerVersion)
			return nil
		}
		var ae *api.Error
		if errors.As(err, &ae) && (ae.Code == protocol.CodeUnsupported || remote.IsAuth(err)) {
			return fmt.Errorf("registration refused: %w", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w.log.Printf("register: %v (retrying in about %s)", err, backoff)
		sleep(ctx, jitter(backoff))
		backoff = min(backoff*2, 15*time.Second)
	}
}

func (w *Worker) capsNow() protocol.Capabilities {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.caps
	if dc, ok := w.ex.(interface{ Capacity() int }); ok {
		c.Slots = dc.Capacity() // slots withheld while Kubernetes does not start Jobs
	}
	if ks, ok := w.ex.(interface{ Status() *protocol.KubeStatus }); ok {
		c.Kubernetes = ks.Status()
	}
	c.CacheBytes = dirSize(filepath.Join(w.cfg.Home, "caches"))
	st := w.objs.Stats()
	c.StoreFreeBytes = st.HardLimit - st.Bytes
	if w.cfg.Kubernetes == nil { // a Pod reads its node's /proc: not this worker's capacity
		c.Observed = observe()
	}
	return c
}

// heartbeats renew leases and learn cancellations. Without a successful
// heartbeat for a whole lease, the worker assumes it lost its assignments
// (partition) and stops them: the server has reassigned or ended them.
func (w *Worker) heartbeats(ctx context.Context) {
	t := time.NewTicker(max(time.Duration(w.hb.Load()), time.Second))
	defer t.Stop()
	probe := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if time.Since(probe) > 30*time.Second {
			probe = time.Now()
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := w.ex.Available(pctx)
			cancel()
			w.mu.Lock()
			if err != nil {
				w.caps.Healthy, w.caps.HealthReason = false, err.Error()
			} else if w.caps.Environment.Executor != "" {
				w.caps.Healthy, w.caps.HealthReason = true, ""
			}
			w.mu.Unlock()
		}
		w.mu.Lock()
		var held []protocol.Held
		for id, r := range w.held {
			held = append(held, protocol.Held{Assignment: id, Generation: r.gen})
		}
		w.mu.Unlock()
		var out protocol.HeartbeatResponse
		loc, ver := w.locality()
		hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := w.conn.Do(hctx, "POST", "/v2/worker/heartbeat", protocol.Heartbeat{Instance: w.instance, Capabilities: w.capsNow(), Held: held, Locality: loc}, &out)
		cancel()
		if err == nil {
			w.locMu.Lock()
			w.locSent = ver
			w.locMu.Unlock()
		}
		w.mu.Lock()
		if err != nil {
			if time.Since(w.lastOK) > time.Duration(w.lease.Load()) && len(w.held) > 0 {
				for id, r := range w.held {
					r.discard = true
					r.cancel(errors.New("lost contact with the server for a whole lease"))
					w.log.Printf("%s: stopped (no contact with the server for %s)", id, time.Duration(w.lease.Load()))
				}
			}
			w.mu.Unlock()
			continue
		}
		w.lastOK = time.Now()
		for _, h := range out.Cancel {
			if r := w.held[h.Assignment]; r != nil && r.gen == h.Generation {
				r.cancel(errors.New("cancelled by the server"))
			}
		}
		for _, h := range out.Release {
			if r := w.held[h.Assignment]; r != nil && r.gen == h.Generation {
				r.discard = true
				r.cancel(errors.New("released by the server (stale generation)"))
			}
		}
		w.mu.Unlock()
		if out.Reregister {
			w.register(ctx)
		}
	}
}

func (w *Worker) resolve(ctx context.Context, a protocol.AssignmentMsg) {
	rctx, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	env, err := w.ex.Resolve(rctx, a.Job.Ref)
	res := protocol.ResolveResult{Fence: protocol.Fence{Generation: a.Generation, Instance: w.instance}, Environment: env}
	if err != nil {
		res.Error = err.Error()
	}
	if err := w.conn.Do(ctx, "POST", "/v2/resolve/"+a.ID, res, nil); err != nil {
		w.log.Printf("resolve %s: %v", a.Job.Ref, err)
	}
}

// start runs an assignment generation once (duplicate deliveries are
// ignored).
func (w *Worker) start(ctx context.Context, a protocol.AssignmentMsg) {
	w.mu.Lock()
	if r, ok := w.held[a.ID]; ok && r.gen >= a.Generation {
		w.mu.Unlock()
		return
	}
	slots := w.cfg.Slots
	if dc, ok := w.ex.(interface{ Capacity() int }); ok {
		slots = dc.Capacity()
	}
	if len(w.held) >= slots {
		w.mu.Unlock()
		w.log.Printf("%s: no free slot (not accepted; the server reassigns it)", a.ID)
		return
	}
	jctx, cancel := context.WithCancelCause(ctx)
	r := &running{gen: a.Generation, cancel: cancel}
	w.held[a.ID] = r
	w.mu.Unlock()
	go func() {
		defer func() {
			cancel(nil)
			w.mu.Lock()
			if w.held[a.ID] == r {
				delete(w.held, a.ID)
			}
			w.mu.Unlock()
		}()
		w.execute(jctx, a, r)
	}()
}

func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// observe measures host utilization where it is measurable (Linux /proc);
// nil elsewhere: Aheadloop does not invent utilization numbers.
func observe() *protocol.Observed {
	la, err1 := os.ReadFile("/proc/loadavg")
	mi, err2 := os.ReadFile("/proc/meminfo")
	if err1 != nil || err2 != nil {
		return nil
	}
	o := &protocol.Observed{MeasuredAt: time.Now().UTC()}
	if f := strings.Fields(string(la)); len(f) > 0 {
		fmt.Sscanf(f[0], "%g", &o.Load1)
	}
	for _, line := range strings.Split(string(mi), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			var kb int
			fmt.Sscanf(strings.TrimPrefix(line, "MemAvailable:"), "%d", &kb)
			o.MemAvailableMB = kb / 1024
		}
	}
	return o
}
