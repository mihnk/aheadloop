package server

// The worker pool: registered workers, placement, assignments with leases
// and generation fencing. It implements engine.Runner, so the engine keeps
// deciding what runs (agent-aware scheduling, deduplication, reuse) while
// the pool decides where and transports it. One mutex guards all pool
// state; nothing blocks while holding it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/ids"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/storage"
)

// Administrative worker states.
const (
	stateDraining = "draining"
	stateDisabled = "disabled"
)

// poolConfig bounds the pool's timing.
type poolConfig struct {
	DefaultPlatform string        // platform of checks that request none
	Lease           time.Duration // assignment lease (renewed by heartbeats and calls)
	Heartbeat       time.Duration // expected heartbeat interval
	AckTimeout      time.Duration // an assigned job must be accepted within this
	CancelWait      time.Duration // how long a cancellation waits for the worker
	MaxRetries      int           // reassignments of a retry-safe job after lost workers
	ResolveTTL      time.Duration
	MaxHistory      int // terminal assignments kept in memory
}

type worker struct {
	ID           string
	Instance     string
	Version      string
	Protocol     string
	Caps         protocol.Capabilities
	RegisteredAt time.Time
	LastSeen     time.Time
	Completed    int
	Lost         int
	Stale        int
	// Administrative lifecycle: "" (enabled), draining, disabled.
	Admin       string    `json:",omitempty"`
	AdminReason string    `json:",omitempty"`
	AdminAt     time.Time `json:",omitzero"`

	online    bool
	leaseLost time.Time // a lease or acknowledgement expired here; unusable until a later heartbeat
	usedSlots int
	usedCPUs  float64
	usedMem   int
	active    map[string]*assignment
	wake      chan struct{}
	resolves  []*resolveJob
	// locality hints: bounded sets the worker advertised
	locVersion int64
	trees      map[string]bool
	arts       map[string]bool
	images     map[string]bool
	indexed    string // index keys the worker is filed under
}

func (w *worker) healthy(now time.Time, hb time.Duration) bool {
	return w.online && w.Caps.Healthy && now.Sub(w.LastSeen) <= 3*hb+time.Second && !w.silentSinceLoss()
}

// silentSinceLoss: a generation expired on this worker and it has not
// been heard from since. Placing a reassignment there would only
// lose it again (found in multi-host Demo E: a partitioned worker got its
// own lost generation back before its heartbeats turned stale).
func (w *worker) silentSinceLoss() bool {
	return !w.leaseLost.IsZero() && !w.LastSeen.After(w.leaseLost)
}

func (w *worker) state(now time.Time, hb time.Duration) (string, string) {
	switch {
	case w.Admin == stateDisabled:
		return "disabled", w.AdminReason
	case w.Admin == stateDraining && len(w.active) == 0:
		return "drained", w.AdminReason
	case w.Admin == stateDraining:
		return "draining", fmt.Sprintf("%s (%d assignment(s) finishing)", w.AdminReason, len(w.active))
	case w.Protocol != "" && w.Protocol != protocol.WorkerV1:
		return "incompatible", "protocol " + w.Protocol
	case !w.online:
		return "unavailable", "not connected (offline, shut down, or re-registration pending)"
	case now.Sub(w.LastSeen) > 3*hb+time.Second:
		return "unavailable", fmt.Sprintf("no heartbeat for %s", now.Sub(w.LastSeen).Round(time.Second))
	case w.silentSinceLoss():
		return "unavailable", "a lease expired on this worker; no heartbeat since"
	case !w.Caps.Healthy:
		return "unavailable", w.Caps.HealthReason
	}
	return "healthy", ""
}

type assignment struct {
	info      protocol.AssignmentInfo
	job       *engine.Job
	msg       protocol.AssignmentMsg
	worker    *worker
	done      chan struct{} // closed when the current generation is terminal
	result    *engine.RemoteResult
	cancelReq string
	retries   int
	allowed   map[string]bool // objects downloadable under this assignment
	// uploaded: objects the current generation uploaded (reset with each
	// generation); outputs may reference only these, inputs, or content
	// the project already owns.
	uploaded  map[string]bool
	inputs    *protocol.InputsResponse
	cpus      float64
	mem       int
	ackBy     time.Time
	logSize   int64
	logTrunc  bool
	startedAt time.Time
	reserved  bool // holds slot, CPU and memory on worker
	// recorded is closed once the engine's record of the accepted
	// result is durable (recErr: the commit failed); the worker's result is
	// acknowledged only then.
	recorded chan struct{}
	recErr   error
}

type resolveJob struct {
	id      string
	ref     string
	worker  *worker
	reply   chan protocol.ResolveResult
	sent    bool
	created time.Time
}

type cachedEnv struct {
	env evidence.Environment
	at  time.Time
}

// Pool implements engine.Runner over remote workers.
type Pool struct {
	cfg     poolConfig
	epoch   string
	version string
	store   *storage.Store
	ev      *events.Log
	srv     *Server

	mu      sync.Mutex
	workers map[string]*worker
	index   map[string][]*worker // environment key -> workers
	// eligible decides from the organization's worker pools whether
	// a worker may run a project's jobs; nil allows every worker.
	eligible func(worker, project string) (bool, string)
	// revocation cache: refreshed at most once a second (pool lock)
	revokedSet map[string]bool
	revokedAt  time.Time
	asg        map[string]*assignment
	byAttempt  map[string]*assignment
	resolves   map[string]*resolveJob
	envs       map[string]cachedEnv
	notify     func()
	history    []string // terminal assignment ids, oldest first
	stopped    bool
}

func newPool(cfg poolConfig, store *storage.Store, ev *events.Log, version string) *Pool {
	return &Pool{cfg: cfg, epoch: ids.New("ep"), version: version, store: store, ev: ev, workers: map[string]*worker{}, index: map[string][]*worker{},
		asg: map[string]*assignment{}, byAttempt: map[string]*assignment{}, resolves: map[string]*resolveJob{}, envs: map[string]cachedEnv{}}
}

func workerRecordID(name string) string {
	s := sha256.Sum256([]byte(name))
	return "wkr_" + hex.EncodeToString(s[:12])
}

func (p *Pool) emit(t string, a *assignment, data map[string]any) {
	if p.ev == nil {
		return
	}
	e := events.Event{Type: t, Data: data}
	if a != nil {
		e.Project, e.Session, e.Attempt, e.Check, e.Snapshot = a.info.Project, a.info.Session, a.info.Attempt, a.info.Check, a.info.Snapshot
		if e.Data == nil {
			e.Data = map[string]any{}
		}
		e.Data["assignment"], e.Data["generation"], e.Data["worker"] = a.info.ID, a.info.Generation, a.info.Worker
	}
	p.ev.Emit(e)
}

// recover loads workers and assignments of earlier server runs. Every
// assignment that was not terminal becomes interrupted: its generation is
// fenced off, so a worker that still finishes it cannot record a result.
func (p *Pool) recover() {
	p.store.List(storage.Workers, func(id string, raw []byte) error {
		var w worker
		if json.Unmarshal(raw, &w) == nil && w.ID != "" && workerRecordID(w.ID) == id {
			w.active, w.wake, w.online = map[string]*assignment{}, make(chan struct{}, 1), false
			p.workers[w.ID] = &w
			p.reindex(&w)
		}
		return nil
	}, nil)
	var terminal []*assignment
	p.store.List(storage.Assignments, func(id string, raw []byte) error {
		var info protocol.AssignmentInfo
		if json.Unmarshal(raw, &info) != nil || info.ID != id {
			return nil
		}
		a := &assignment{info: info, done: make(chan struct{})}
		close(a.done)
		if !protocol.Terminal(info.State) {
			p.transition(a, protocol.StateInterrupted, "server restarted before a result was accepted")
		}
		terminal = append(terminal, a)
		return nil
	}, nil)
	sort.Slice(terminal, func(i, j int) bool { return terminal[i].info.UpdatedAt.Before(terminal[j].info.UpdatedAt) })
	for _, a := range terminal {
		p.asg[a.info.ID] = a
		p.history = append(p.history, a.info.ID)
	}
	p.trimHistory()
}

// persistWorker and persist queue the record in the journal (lock held):
// never an fsync under the pool lock. The journal keeps their order.
// Assignment records are observability and fencing history; a crash
// interrupts every open generation anyway (new epoch).
func (p *Pool) persistWorker(w *worker) {
	if o, err := storage.PutOp(storage.Workers, workerRecordID(w.ID), w); err == nil {
		p.store.Commit(o)
	} else {
		p.emit("storage.error", nil, map[string]any{"kind": storage.Workers, "error": err.Error()})
	}
}

func (p *Pool) persist(a *assignment) {
	if o, err := storage.PutOp(storage.Assignments, a.info.ID, a.info); err == nil {
		p.store.Commit(o)
	} else {
		p.emit("storage.error", nil, map[string]any{"kind": storage.Assignments, "error": err.Error()})
	}
}

// legal is the assignment state machine. Queued is the state between a
// lost generation and its reassignment.
var legal = map[string][]string{
	"": {protocol.StateQueued, protocol.StateAssigned},
	protocol.StateQueued: {protocol.StateAssigned, protocol.StateCancelled, protocol.StateSuperseded, protocol.StateInterrupted,
		protocol.StateLost, protocol.StateFailed},
	protocol.StateAssigned: {protocol.StateAccepted, protocol.StateLost, protocol.StateCancelled, protocol.StateSuperseded,
		protocol.StateInterrupted, protocol.StateFailed, protocol.StateQueued},
	protocol.StateAccepted: {protocol.StateRunning, protocol.StateCompleted, protocol.StateFailed, protocol.StateCancelled,
		protocol.StateSuperseded, protocol.StateInterrupted, protocol.StateLost},
	protocol.StateRunning: {protocol.StateCompleted, protocol.StateFailed, protocol.StateCancelled, protocol.StateSuperseded,
		protocol.StateInterrupted, protocol.StateLost},
	protocol.StateLost: {protocol.StateQueued}, // reassignment (new generation)
}

// transition applies a legal state change (pool lock held). Illegal
// changes (duplicate or out-of-order reports) are ignored and reported.
func (p *Pool) transition(a *assignment, to, reason string) bool {
	if !contains(legal[a.info.State], to) {
		return false
	}
	now := time.Now().UTC()
	a.info.State, a.info.Reason, a.info.UpdatedAt = to, reason, now
	a.info.History = append(a.info.History, protocol.Transition{State: to, Generation: a.info.Generation, Worker: a.info.Worker, At: now, Reason: reason})
	if len(a.info.History) > 64 {
		a.info.History = a.info.History[len(a.info.History)-64:]
	}
	p.persist(a)
	return true
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// ---------- placement ----------

func requires(j *engine.Job) string {
	if j.Check.IsImage() {
		s := fmt.Sprintf("builder %s (%s, %s)", j.Env.Executor, j.Env.Runtime, j.Env.Profile)
		if j.Check.Build != nil && j.Check.Build.Limits != "" {
			s += fmt.Sprintf(", enforced build limits ≤ cpus %g / memory %d MB", j.Check.CPUs, j.Check.MemoryMB)
		}
		return s
	}
	return fmt.Sprintf("%s %s (%s, %s), cpus %g, memory %d MB", j.Env.Executor, j.Env.Platform, j.Env.Runtime, j.Env.Profile, j.Check.CPUs, j.Check.MemoryMB)
}

func samePlatform(want string, have []string) bool {
	w := strings.Split(want, "/")
	for _, h := range have {
		hh := strings.Split(h, "/")
		if len(w) >= 2 && len(hh) >= 2 && w[0] == hh[0] && w[1] == hh[1] {
			return true
		}
	}
	return false
}

// compatible reports whether a worker can run a job at all (ignoring
// health and current load): same environment class, platform, builder and
// enforceable resource limits. Unsupported requirements are never
// weakened.
func compatible(w *worker, j *engine.Job) (bool, string) {
	c := w.Caps
	if w.Protocol != protocol.WorkerV1 {
		return false, "unsupported protocol " + w.Protocol
	}
	if j.Check.IsImage() {
		b := c.Build
		switch {
		case b.Executor == "":
			return false, "no image builder"
		case b.Executor != j.Env.Executor || b.Runtime != j.Env.Runtime || b.Profile != j.Env.Profile:
			return false, "different builder environment (" + b.Runtime + ", " + b.Profile + ")"
		case j.Check.Build != nil && j.Check.Build.Limits != "" && !c.BuilderLimits.Satisfies(j.Check.CPUs, j.Check.MemoryMB):
			return false, "its builder cannot enforce the required build limits"
		}
		return true, ""
	}
	e := c.Environment
	switch {
	case !contains(c.Backends, j.Env.Executor):
		return false, "no " + j.Env.Executor + " backend"
	case e.Runtime != j.Env.Runtime || e.Profile != j.Env.Profile:
		return false, "different execution environment (" + e.Runtime + ", " + e.Profile + ")"
	case j.Env.Platform != "" && !samePlatform(j.Env.Platform, c.Platforms):
		return false, "platform " + j.Env.Platform + " not supported"
	case !c.RunLimits:
		return false, "cannot enforce CPU and memory limits"
	case j.Check.CPUs > c.CPUs || j.Check.MemoryMB > c.MemoryMB:
		return false, fmt.Sprintf("too small (cpus %g, memory %d MB)", c.CPUs, c.MemoryMB)
	}
	return true, ""
}

func jobCPUs(j *engine.Job) (float64, int) {
	if j.Check.IsImage() {
		return 0, 0 // the builder's own limits apply; a build takes a slot
	}
	return j.Check.CPUs, j.Check.MemoryMB
}

func (p *Pool) hasCapacity(w *worker, j *engine.Job) bool {
	cpus, mem := jobCPUs(j)
	return w.usedSlots < w.Caps.Slots && w.usedCPUs+cpus <= w.Caps.CPUs+1e-9 && w.usedMem+mem <= w.Caps.MemoryMB
}

// envKey files workers and jobs by environment (executor, runtime,
// profile, platform os/arch): run jobs by the run environment, builds by
// the build environment.
func envKey(executor, runtime, profile, platform string) string {
	f := strings.SplitN(platform, "/", 3)
	if len(f) >= 2 {
		platform = f[0] + "/" + f[1]
	}
	return executor + "|" + runtime + "|" + profile + "|" + platform
}

func workerKeys(w *worker) []string {
	k := classOfWorker(w)
	keys := []string{envKey(k.Executor, k.Runtime, k.Profile, k.Platform)}
	if w.Caps.Build.Executor != "" {
		keys = append(keys, envKey(w.Caps.Build.Executor, w.Caps.Build.Runtime, w.Caps.Build.Profile, k.Platform))
	}
	return keys
}

// reindex files a worker under its environment keys (lock held). Placement
// looks only at the workers of a job's key: no scan of every worker per
// queued job.
func (p *Pool) reindex(w *worker) {
	keys := workerKeys(w)
	joined := strings.Join(keys, "\x00")
	if w.indexed == joined {
		return
	}
	for _, old := range strings.Split(w.indexed, "\x00") {
		ws := p.index[old]
		for i, x := range ws {
			if x == w {
				p.index[old] = append(ws[:i:i], ws[i+1:]...)
				break
			}
		}
	}
	for _, k := range keys {
		p.index[k] = append(p.index[k], w)
		sort.Slice(p.index[k], func(a, b int) bool { return p.index[k][a].ID < p.index[k][b].ID })
	}
	w.indexed = joined
}

// locality reports whether a worker advertised the job's immutable inputs:
// its input tree, every consumed artifact and image. A hint only.
func (w *worker) locality(j *engine.Job) bool {
	if j.TreeKey == "" || !w.trees[j.TreeKey] {
		return false
	}
	for _, c := range j.Consumes {
		if c.Mount == "(image)" {
			if !w.images[c.Digest] {
				return false
			}
		} else if !w.arts[c.Digest] {
			return false
		}
	}
	return true
}

// localitySlack: a worker holding the inputs is preferred unless it is
// busier than the least-loaded candidate by more than this share of its
// slots (locality never waits for a busy worker).
const localitySlack = 0.5

// place chooses a worker (lock held): compatible, enabled, healthy, with
// free slot, CPU, memory and store space; among them the least loaded,
// unless one that already holds the job's inputs is not much busier.
func (p *Pool) place(j *engine.Job, exclude string) engine.Placement {
	now := time.Now()
	cands := p.index[envKey(j.Env.Executor, j.Env.Runtime, j.Env.Profile, j.Env.Platform)]
	var best, bestLoc *worker
	anyCompatible, anyUsable := false, false
	var whyNot []string
	held := map[string]int{}
	for _, w := range cands {
		if p.revoked(w.ID) {
			continue
		}
		ok, why := compatible(w, j)
		if ok && p.eligible != nil {
			ok, why = p.eligible(w.ID, j.Project)
		}
		if !ok {
			whyNot = append(whyNot, w.ID+": "+why)
			continue
		}
		anyCompatible = true
		switch {
		case w.Admin != "":
			held[w.Admin]++
			continue
		case !w.healthy(now, p.cfg.Heartbeat):
			held["unavailable"]++
			continue
		case w.ID == exclude:
			continue
		}
		anyUsable = true
		if !p.hasCapacity(w, j) {
			held["busy"]++
			continue
		}
		if f := w.Caps.StoreFreeBytes; f > 0 && j.InputBytes > f {
			held["store full"]++
			continue
		}
		if best == nil || load(w) < load(best) || (load(w) == load(best) && w.LastSeen.Before(best.LastSeen)) {
			best = w
		}
		if w.locality(j) && (bestLoc == nil || load(w) < load(bestLoc)) {
			bestLoc = w
		}
	}
	switch {
	case best != nil && bestLoc != nil && load(bestLoc) <= load(best)+localitySlack:
		return engine.Placement{OK: true, Worker: bestLoc.ID, Reason: fmt.Sprintf("locality: input tree %s already on %s (%d/%d slots busy)",
			short(j.TreeKey), bestLoc.ID, bestLoc.usedSlots, bestLoc.Caps.Slots)}
	case best != nil:
		r := fmt.Sprintf("least loaded compatible worker %s (%d/%d slots busy)", best.ID, best.usedSlots, best.Caps.Slots)
		if bestLoc != nil {
			r += fmt.Sprintf("; %s holds the inputs but is busier (%d/%d)", bestLoc.ID, bestLoc.usedSlots, bestLoc.Caps.Slots)
		} else if j.TreeKey != "" {
			r += "; no worker advertised the inputs (they are transferred)"
		}
		return engine.Placement{OK: true, Worker: best.ID, Reason: r}
	case !anyCompatible:
		r := "no registered worker can run this check: it requires " + requires(j)
		if len(whyNot) > 0 {
			r += " (" + strings.Join(whyNot[:min(len(whyNot), 4)], "; ") + ")"
		}
		return engine.Placement{Never: true, Reason: r}
	case !anyUsable:
		return engine.Placement{Reason: "waiting: compatible workers are " + heldText(held)}
	}
	return engine.Placement{Reason: "waiting for capacity: compatible workers are " + heldText(held)}
}

func heldText(m map[string]int) string {
	var parts []string
	for k, n := range m {
		parts = append(parts, fmt.Sprintf("%d %s", n, k))
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return "unavailable"
	}
	return strings.Join(parts, ", ")
}

func short(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

func load(w *worker) float64 {
	if w.Caps.Slots == 0 {
		return 1
	}
	return float64(w.usedSlots) / float64(w.Caps.Slots)
}

func (p *Pool) sortedWorkers() []*worker {
	out := make([]*worker, 0, len(p.workers))
	for _, w := range p.workers {
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (p *Pool) reserve(w *worker, a *assignment) {
	if a.reserved {
		p.release(a) // never two reservations for one assignment
	}
	a.cpus, a.mem = jobCPUs(a.job)
	w.usedSlots++
	w.usedCPUs += a.cpus
	w.usedMem += a.mem
	w.active[a.info.ID] = a
	a.worker, a.reserved = w, true
	a.info.Worker, a.info.CPUs, a.info.MemoryMB = w.ID, a.cpus, a.mem
	a.info.Class = classOfWorker(w).RunKey()
}

func (p *Pool) release(a *assignment) {
	w := a.worker
	if w == nil || !a.reserved {
		return // released already: a double release changes nothing
	}
	a.reserved = false
	if _, ok := w.active[a.info.ID]; ok {
		delete(w.active, a.info.ID)
		w.usedSlots--
		w.usedCPUs -= a.cpus
		w.usedMem -= a.mem
		if w.usedCPUs < 1e-9 {
			w.usedCPUs = 0
		}
	}
	p.notifyLocked()
}

func (p *Pool) notifyLocked() {
	if p.notify != nil {
		go p.notify()
	}
}

// SetNotify implements engine.Runner.
func (p *Pool) SetNotify(f func()) {
	p.mu.Lock()
	p.notify = f
	p.mu.Unlock()
}

// Fits implements engine.Runner.
func (p *Pool) Fits(j *engine.Job) engine.Placement {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.place(j, "")
}

// Reserve implements engine.Runner: the placement is recorded as a new
// assignment (generation 1) that becomes visible to its worker when
// Execute has prepared its inputs.
func (p *Pool) Reserve(j *engine.Job) engine.Placement {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return engine.Placement{Reason: "server is stopping"}
	}
	pl := p.place(j, "")
	if !pl.OK {
		return pl
	}
	now := time.Now().UTC()
	kind := protocol.KindRun
	if j.Check.IsImage() {
		kind = protocol.KindBuild
	}
	a := &assignment{job: j, done: make(chan struct{}), info: protocol.AssignmentInfo{ID: ids.New("asg"), Kind: kind, Attempt: j.Attempt,
		Project: j.Project, Session: j.Session, Check: j.Check.Name, Snapshot: j.Snapshot, Generation: 1, RetrySafe: j.RetrySafe,
		Requires: requires(j), CreatedAt: now, UpdatedAt: now, Epoch: p.epoch}}
	p.reserve(p.workers[pl.Worker], a)
	a.info.Placement = pl.Reason
	p.transition(a, protocol.StateQueued, "reserved on "+pl.Worker+": "+pl.Reason)
	p.asg[a.info.ID] = a
	p.byAttempt[j.Attempt] = a
	return pl
}

// offer makes the current generation visible to its worker (lock held).
func (p *Pool) offer(a *assignment) {
	now := time.Now().UTC()
	a.ackBy = now.Add(p.cfg.AckTimeout)
	a.info.LeaseUntil = now.Add(p.cfg.Lease)
	deadline := now.Add(time.Duration(a.job.Check.TimeoutSeconds)*time.Second + p.cfg.Lease)
	a.msg = protocol.AssignmentMsg{ID: a.info.ID, Generation: a.info.Generation, LeaseSeconds: int(p.cfg.Lease / time.Second), Deadline: deadline,
		Job: wireJob(a)}
	p.transition(a, protocol.StateAssigned, "offered to "+a.worker.ID)
	a.startedAt = now
	p.emit(events.AssignmentAssigned, a, map[string]any{"requires": a.info.Requires})
	select {
	case a.worker.wake <- struct{}{}:
	default:
	}
}

func wireJob(a *assignment) protocol.Job {
	j := a.job
	w := protocol.Job{Kind: a.info.Kind, Project: j.Project, Attempt: j.Attempt, Check: j.Check, Environment: j.Env, Snapshot: j.Snapshot,
		ImageTag: j.ImageTag, LogLimit: j.LogLimit, TreeKey: j.TreeKey, InputBytes: j.InputBytes}
	for _, m := range j.Mounts {
		w.Mounts = append(w.Mounts, protocol.Mount{Name: m.Name, Target: m.Path, Scope: m.Scope, Instance: m.Instance, ReadOnly: m.ReadOnly})
	}
	for _, c := range j.Consumes {
		w.Inputs = append(w.Inputs, protocol.Input{Mount: c.Mount, Producer: c.Producer, Output: c.Output, Kind: c.Kind, Digest: c.Digest,
			ManifestObject: c.ManifestObject, TransferObject: c.TransferObject, TransferDigest: c.TransferDigest})
	}
	return w
}

// ---------- execution ----------

func (p *Pool) finish(a *assignment, to, reason string, rr *engine.RemoteResult) {
	if !p.transition(a, to, reason) {
		return
	}
	a.result = rr
	p.release(a)
	select {
	case <-a.done:
	default:
		close(a.done)
	}
	if to == protocol.StateLost {
		a.worker.Lost++
		p.persistWorker(a.worker)
		p.emit(events.AssignmentLost, a, map[string]any{"reason": reason, "retry_safe": a.info.RetrySafe})
	} else {
		if to == protocol.StateCompleted || to == protocol.StateFailed {
			a.worker.Completed++
		}
		p.emit(events.AssignmentCompleted, a, map[string]any{"state": to, "reason": reason, "outcome": a.info.Outcome})
	}
}

// Execute implements engine.Runner. It returns the validated result of the
// first generation that completes; lost generations of retry-safe jobs
// are reassigned (new generation, preferably another worker) a bounded
// number of times. Results of earlier generations are fenced off.
func (p *Pool) Execute(ctx context.Context, j *engine.Job) engine.RemoteResult {
	p.mu.Lock()
	a := p.byAttempt[j.Attempt]
	p.mu.Unlock()
	now := time.Now().UTC()
	fail := func(o evidence.Outcome, reason string) engine.RemoteResult {
		return engine.RemoteResult{Result: executor.Result{Outcome: o, ExitCode: -1, Reason: reason, StartedAt: now, FinishedAt: time.Now().UTC()}}
	}
	if a == nil {
		return fail(evidence.Errored, "internal: no reservation for this attempt")
	}
	defer func() {
		p.mu.Lock()
		delete(p.byAttempt, j.Attempt)
		p.retire(a)
		p.mu.Unlock()
	}()
	// Inputs are computed outside the pool lock (manifest reads).
	in, allowed, err := p.srv.inputsFor(j)
	p.mu.Lock()
	if err != nil {
		p.finish(a, protocol.StateFailed, "inputs unavailable: "+err.Error(), nil)
		p.mu.Unlock()
		return fail(evidence.Errored, "inputs unavailable: "+err.Error())
	}
	a.inputs, a.allowed = &in, allowed
	p.offer(a)
	p.mu.Unlock()
	for {
		select {
		case <-a.done:
		case <-ctx.Done():
			return p.cancel(a, context.Cause(ctx))
		}
		p.mu.Lock()
		switch {
		case a.result != nil:
			rr := *a.result
			p.mu.Unlock()
			return rr
		case a.info.State == protocol.StateLost && a.info.RetrySafe && a.retries < p.cfg.MaxRetries && !p.stopped:
			lostOn := a.info.Worker
			reason := a.info.Reason
			a.retries++
			a.info.Generation++
			a.done = make(chan struct{})
			a.cancelReq, a.result, a.logSize, a.logTrunc, a.uploaded = "", nil, 0, false, nil
			a.info.Worker = "" // not placed yet
			p.transition(a, protocol.StateQueued, fmt.Sprintf("reassigning after %s (%s)", lostOn, reason))
			p.emit(events.AssignmentReassigned, a, map[string]any{"lost_on": lostOn, "retry": a.retries})
			gen := a.info.Generation
			p.mu.Unlock()
			if j.Notify != nil {
				j.Notify(engine.Notice{Generation: gen, Scheduling: fmt.Sprintf("worker %s was lost (%s); waiting for an eligible worker to take generation %d", lostOn, reason, gen)})
			}
			if r, ok := p.waitPlacement(ctx, a, lostOn); !ok {
				return r
			}
			continue
		default:
			st, reason := a.info.State, a.info.Reason
			p.mu.Unlock()
			switch st {
			case protocol.StateLost:
				why := "it is not eligible for retry: " + strings.Join(j.Check.RetryProblems(), "; ")
				if a.info.RetrySafe {
					why = "reassignment limit reached"
				}
				if p.stopped {
					why = "the server is stopping"
				}
				return fail(evidence.Interrupted, fmt.Sprintf("worker %s was lost (%s); not reassigned: %s", a.info.Worker, reason, why))
			case protocol.StateInterrupted:
				return fail(evidence.Interrupted, reason)
			case protocol.StateCancelled, protocol.StateSuperseded:
				return fail(evidence.Cancelled, reason)
			}
			return fail(evidence.Errored, reason)
		}
	}
}

// waitPlacement re-places a reassigned generation, preferring a worker
// other than the lost one, waiting for capacity until ctx ends.
func (p *Pool) waitPlacement(ctx context.Context, a *assignment, lostOn string) (engine.RemoteResult, bool) {
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	deadline := time.Now().Add(time.Duration(a.job.Check.TimeoutSeconds)*time.Second + 2*p.cfg.Lease)
	for {
		p.mu.Lock()
		pl := p.place(a.job, lostOn)
		if !pl.OK && !pl.Never {
			pl = p.place(a.job, "") // the lost worker may have come back
		}
		if pl.OK {
			p.reserve(p.workers[pl.Worker], a)
			a.info.Placement = "reassignment: " + pl.Reason
			p.offer(a)
			n := engine.Notice{Generation: a.info.Generation, Worker: pl.Worker, Placement: a.info.Placement}
			p.mu.Unlock()
			if a.job.Notify != nil {
				a.job.Notify(n)
			}
			return engine.RemoteResult{}, true
		}
		if pl.Never || time.Now().After(deadline) {
			p.transition(a, protocol.StateInterrupted, "no compatible worker for reassignment: "+pl.Reason)
			select {
			case <-a.done:
			default:
				close(a.done)
			}
			p.mu.Unlock()
			now := time.Now().UTC()
			return engine.RemoteResult{Result: executor.Result{Outcome: evidence.Interrupted, ExitCode: -1, Reason: "worker lost and no compatible worker took over: " + pl.Reason, StartedAt: now, FinishedAt: now}}, false
		}
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return p.cancel(a, context.Cause(ctx)), false
		case <-t.C:
		}
	}
}

// cancel stops an assignment because the engine cancelled the attempt.
// The worker is told through heartbeats and call responses; the pool waits
// briefly for its acknowledgement and then ends the generation anyway (a
// later result is stale).
func (p *Pool) cancel(a *assignment, cause error) engine.RemoteResult {
	reason := "cancelled"
	if cause != nil {
		reason = cause.Error()
	}
	to, outcome := protocol.StateCancelled, evidence.Cancelled
	switch {
	case strings.Contains(reason, "shutdown"):
		to, outcome = protocol.StateInterrupted, evidence.Interrupted
	case strings.Contains(reason, "superseded"):
		to = protocol.StateSuperseded
	}
	p.mu.Lock()
	switch a.info.State {
	case protocol.StateQueued, protocol.StateAssigned:
		p.finish(a, to, reason, nil)
	default:
		if !protocol.Terminal(a.info.State) {
			a.cancelReq = reason
			p.emit(events.AssignmentCancelled, a, map[string]any{"reason": reason})
		}
	}
	done := a.done
	p.mu.Unlock()
	wait := p.cfg.CancelWait
	if to == protocol.StateInterrupted {
		wait = time.Second
	}
	select {
	case <-done:
	case <-time.After(wait):
	}
	p.mu.Lock()
	if !protocol.Terminal(a.info.State) {
		p.finish(a, to, reason+" (the worker did not acknowledge in time)", nil)
	}
	p.mu.Unlock()
	now := time.Now().UTC()
	return engine.RemoteResult{Result: executor.Result{Outcome: outcome, ExitCode: -1, Reason: reason, StartedAt: now, FinishedAt: now},
		Worker: a.info.Worker, Assignment: a.info.ID, Generation: a.info.Generation}
}

// retire moves a finished assignment into the bounded history (lock held).
func (p *Pool) retire(a *assignment) {
	a.inputs, a.allowed, a.uploaded, a.job = nil, nil, nil, nil
	p.history = append(p.history, a.info.ID)
	p.trimHistory()
}

func (p *Pool) trimHistory() {
	max := p.cfg.MaxHistory
	if max <= 0 {
		max = 2000
	}
	for len(p.history) > max {
		id := p.history[0]
		p.history = p.history[1:]
		if a := p.asg[id]; a != nil && protocol.Terminal(a.info.State) {
			delete(p.asg, id)
			p.store.Commit(storage.DeleteOp(storage.Assignments, id))
		}
	}
}

// ---------- leases ----------

// sweep expires leases and acknowledgements (called every second).
func (p *Pool) sweep() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sweepRevoked()
	now := time.Now().UTC()
	for _, a := range p.asg {
		switch a.info.State {
		case protocol.StateAssigned:
			if now.After(a.ackBy) {
				if a.worker != nil {
					a.worker.leaseLost = now
				}
				p.finish(a, protocol.StateLost, fmt.Sprintf("worker %s did not accept within %s", a.info.Worker, p.cfg.AckTimeout), nil)
			}
		case protocol.StateAccepted, protocol.StateRunning:
			if now.After(a.info.LeaseUntil) {
				if a.worker != nil {
					a.worker.leaseLost = now
				}
				p.finish(a, protocol.StateLost, fmt.Sprintf("lease expired (no renewal from %s for %s)", a.info.Worker, p.cfg.Lease), nil)
			}
		}
	}
	for id, r := range p.resolves {
		if now.Sub(r.created) > 2*time.Minute {
			delete(p.resolves, id)
		}
	}
	for _, w := range p.workers {
		st, _ := w.state(now, p.cfg.Heartbeat)
		if w.online && st != "healthy" && now.Sub(w.LastSeen) > 10*p.cfg.Lease {
			w.online = false // long gone: offline until it registers again
			p.emit(events.WorkerHealth, nil, map[string]any{"worker": w.ID, "state": "offline"})
		}
	}
}

// renew extends the lease of a held generation (lock held).
func (p *Pool) renew(a *assignment) {
	a.info.LeaseUntil = time.Now().UTC().Add(p.cfg.Lease)
}

// ---------- environment identification ----------

// classOfWorker is a worker's environment class (with its own builder).
func classOfWorker(w *worker) engine.EnvClass {
	c := w.Caps
	k := engine.EnvClass{Executor: c.Environment.Executor, Runtime: c.Environment.Runtime, Profile: c.Environment.Profile}
	if len(c.Platforms) > 0 {
		f := strings.SplitN(c.Platforms[0], "/", 3)
		if len(f) >= 2 {
			k.Platform = f[0] + "/" + f[1]
		}
	}
	if c.Build.Executor != "" {
		k.BuildProfiles = []string{c.Build.Profile}
	}
	return k
}

// usable: a worker that may receive work at all (registered, current
// protocol, not disabled or revoked). Health is not considered here.
func (p *Pool) usable(w *worker) bool {
	return w.Protocol == protocol.WorkerV1 && w.Caps.Environment.Executor != "" && w.Admin != stateDisabled && !p.revoked(w.ID)
}

// DefaultPlatform implements engine.Runner.
func (p *Pool) DefaultPlatform() string { return p.cfg.DefaultPlatform }

// Classes implements engine.Runner: the classes of usable registered
// workers that run platform, sorted by key (independent of the order in
// which workers registered and of their current health). A class lists
// every build profile its workers offer.
func (p *Pool) Classes(platform, project string) []engine.EnvClass {
	p.mu.Lock()
	defer p.mu.Unlock()
	byKey := map[string]*engine.EnvClass{}
	for _, w := range p.workers {
		if !p.usable(w) {
			continue
		}
		if p.eligible != nil {
			if ok, _ := p.eligible(w.ID, project); !ok {
				continue // a pool the project may not use
			}
		}
		k := classOfWorker(w)
		if !samePlatform(platform, []string{k.Platform}) {
			continue
		}
		cur := byKey[k.RunKey()]
		if cur == nil {
			cp := k
			cp.BuildProfiles = nil
			cur = &cp
			byKey[k.RunKey()] = cur
		}
		for _, b := range k.BuildProfiles {
			if !contains(cur.BuildProfiles, b) {
				cur.BuildProfiles = append(cur.BuildProfiles, b)
			}
		}
	}
	var out []engine.EnvClass
	for _, k := range byKey {
		sort.Strings(k.BuildProfiles)
		out = append(out, *k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// workersOf returns the usable workers of a class.
func (p *Pool) workersOf(k engine.EnvClass) []*worker {
	var out []*worker
	for _, w := range p.sortedWorkers() {
		if p.usable(w) && classOfWorker(w).RunKey() == k.RunKey() {
			out = append(out, w)
		}
	}
	return out
}

// BuildIn implements engine.Runner: the class's builder environment (the
// first build profile in order; with limits, the first whose worker
// enforces build limits).
func (p *Pool) BuildIn(k engine.EnvClass, limits bool) (evidence.Environment, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var envs []evidence.Environment
	for _, w := range p.workersOf(k) {
		if w.Caps.Build.Executor != "" && (!limits || w.Caps.BuilderLimits.Enforced()) {
			envs = append(envs, w.Caps.Build)
		}
	}
	if len(envs) == 0 {
		return evidence.Environment{}, false
	}
	sort.Slice(envs, func(i, j int) bool { return envs[i].Profile < envs[j].Profile })
	return envs[0], true
}

// Available implements engine.Runner.
func (p *Pool) Available(k engine.EnvClass) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for _, w := range p.workersOf(k) {
		if w.healthy(now, p.cfg.Heartbeat) && w.Admin == "" {
			return true
		}
	}
	return false
}

// FreeSlots implements engine.Runner.
func (p *Pool) FreeSlots(k engine.EnvClass) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, now := 0, time.Now()
	for _, w := range p.workersOf(k) {
		if w.healthy(now, p.cfg.Heartbeat) && w.Admin == "" {
			n += max(0, w.Caps.Slots-w.usedSlots)
		}
	}
	return n
}

// ResolveFor identifies an image for a project: a healthy worker of the
// class that the organization's worker pools allow to run the project's
// jobs (the image identity becomes part of the project's verification
// identities, so a worker the project may not use never decides it or
// learns the reference). Results are cached briefly per project, class
// and reference; a project never uses another project's cached answer.
// Without an eligible healthy worker it fails (no fallback).
func (p *Pool) ResolveFor(ctx context.Context, k engine.EnvClass, project, ref string) (evidence.Environment, error) {
	return p.resolve(ctx, k, project, true, ref)
}

func (p *Pool) resolve(ctx context.Context, k engine.EnvClass, project string, pools bool, ref string) (evidence.Environment, error) {
	p.mu.Lock()
	key := k.RunKey() + "|" + ref
	if pools {
		key = "project=" + project + "|" + key
	}
	if c, ok := p.envs[key]; ok && time.Since(c.at) < p.cfg.ResolveTTL {
		p.mu.Unlock()
		return c.env, nil
	}
	var w *worker
	now := time.Now()
	for _, x := range p.workersOf(k) {
		if pools && p.eligible != nil {
			if ok, _ := p.eligible(x.ID, project); !ok {
				continue // a pool the project may not use
			}
		}
		if x.healthy(now, p.cfg.Heartbeat) && (w == nil || load(x) < load(w)) {
			w = x
		}
	}
	if w == nil {
		p.mu.Unlock()
		if pools {
			return evidence.Environment{}, fmt.Errorf("no healthy worker of environment class %s (%s) that may run project %s to identify image %s", k.Runtime, k.Platform, project, ref)
		}
		return evidence.Environment{}, fmt.Errorf("no healthy worker of environment class %s (%s) to identify image %s", k.Runtime, k.Platform, ref)
	}
	r := &resolveJob{id: ids.New("res"), ref: ref, worker: w, reply: make(chan protocol.ResolveResult, 1), created: time.Now()}
	p.resolves[r.id] = r
	w.resolves = append(w.resolves, r)
	select {
	case w.wake <- struct{}{}:
	default:
	}
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	select {
	case res := <-r.reply:
		if res.Error != "" {
			return evidence.Environment{}, fmt.Errorf("worker %s: %s", w.ID, res.Error)
		}
		env := res.Environment
		if env.ImageRef != ref || env.Executor != k.Executor || env.Runtime != k.Runtime || env.Profile != k.Profile || !strings.HasPrefix(env.ImageID, "sha256:") {
			return evidence.Environment{}, fmt.Errorf("worker %s reported an inconsistent environment for %s", w.ID, ref)
		}
		p.mu.Lock()
		p.envs[key] = cachedEnv{env: env, at: time.Now()}
		p.mu.Unlock()
		return env, nil
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.resolves, r.id)
		p.mu.Unlock()
		return evidence.Environment{}, fmt.Errorf("worker %s did not identify image %s in time", w.ID, ref)
	}
}

// ---------- observability ----------

// WorkersFor lists workers as an identity may see them: assignments of
// projects it may not read are counted, never named.
func (p *Pool) WorkersFor(allow func(string) bool) []protocol.WorkerInfo {
	ws := p.Workers()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range ws {
		var keep []string
		for _, id := range ws[i].Active {
			if a := p.asg[id]; a != nil && allow(a.info.Project) {
				keep = append(keep, id)
			}
		}
		ws[i].Active = keep
	}
	return ws
}

// Workers lists registered workers.
func (p *Pool) Workers() []protocol.WorkerInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := []protocol.WorkerInfo{}
	for _, w := range p.sortedWorkers() {
		st, why := w.state(now, p.cfg.Heartbeat)
		if p.revoked(w.ID) {
			st, why = "revoked", "the worker's credential is revoked or expired"
		}
		wi := protocol.WorkerInfo{ID: w.ID, Instance: w.Instance, Version: w.Version, Protocol: w.Protocol, State: st, Reason: why, Capabilities: w.Caps,
			RegisteredAt: w.RegisteredAt, LastHeartbeat: w.LastSeen, UsedSlots: w.usedSlots, UsedCPUs: w.usedCPUs, UsedMemoryMB: w.usedMem,
			Completed: w.Completed, Lost: w.Lost, StaleRejected: w.Stale, Class: classOfWorker(w).RunKey(), Admin: w.Admin, AdminReason: w.AdminReason,
			ReservedSlots: w.usedSlots, LocalityTrees: len(w.trees)}
		for id := range w.active {
			wi.Active = append(wi.Active, id)
		}
		sort.Strings(wi.Active)
		out = append(out, wi)
	}
	return out
}

// Assignments lists assignments, newest first, filtered by allow.
func (p *Pool) Assignments(limit int, state string, allow func(project string) bool) []protocol.AssignmentInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []protocol.AssignmentInfo{}
	for _, a := range p.asg {
		if (state == "" || (state == "active" && !protocol.Terminal(a.info.State)) || a.info.State == state) && allow(a.info.Project) {
			out = append(out, a.info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// stop ends every open generation as interrupted (server shutdown).
func (p *Pool) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = true
	for _, a := range p.asg {
		if !protocol.Terminal(a.info.State) {
			p.finish(a, protocol.StateInterrupted, "server shutdown", nil)
		}
	}
}

// logPath is where an assignment's log is stored on the server.
func (a *assignment) logPath() string { return a.job.LogPath }

func ensureDir(p string) error { return os.MkdirAll(filepath.Dir(p), 0o700) }

// revoked reports whether a worker's credential is no longer valid.
// revoked reports whether a worker's credential is revoked or expired (pool
// lock held). The answer is cached for at most a second: placement checks
// it for every candidate worker, and a registry read per check dominated
// scheduling with large queues. Authentication
// still checks every request at once, so a revoked worker can never take
// work during that second.
func (p *Pool) revoked(name string) bool {
	if p.srv == nil || p.srv.auth == nil {
		return false
	}
	now := time.Now()
	if now.Sub(p.revokedAt) > time.Second {
		p.revokedSet, p.revokedAt = map[string]bool{}, now
	}
	r, ok := p.revokedSet[name]
	if !ok {
		r = !p.srv.auth.Active(name, "worker")
		p.revokedSet[name] = r
	}
	return r
}

// SetAdmin changes a worker's administrative state: draining (no new
// assignments; running ones finish within their check timeout and lease),
// disabled (no new assignments; its environment class is not offered), or
// enabled again.
func (p *Pool) SetAdmin(id, state, reason string) (protocol.WorkerInfo, error) {
	p.mu.Lock()
	w := p.workers[id]
	if w == nil {
		p.mu.Unlock()
		return protocol.WorkerInfo{}, fmt.Errorf("%w: no worker %q", engine.ErrNotFound, id)
	}
	w.Admin, w.AdminReason, w.AdminAt = state, reason, time.Now().UTC()
	p.persistWorker(w)
	p.notifyLocked()
	p.mu.Unlock()
	p.emit(events.WorkerHealth, nil, map[string]any{"worker": id, "admin": firstNonEmpty(state, "enabled"), "reason": reason})
	for _, wi := range p.Workers() {
		if wi.ID == id {
			return wi, nil
		}
	}
	return protocol.WorkerInfo{}, nil
}

// setLocality replaces a worker's locality hints (bounded; lock held).
func (w *worker) setLocality(l *protocol.Locality) {
	if l == nil || l.Version <= w.locVersion {
		return
	}
	set := func(xs []string, max int) map[string]bool {
		m := map[string]bool{}
		for i, x := range xs {
			if i >= max {
				break
			}
			m[x] = true
		}
		return m
	}
	w.locVersion = l.Version
	w.trees = set(l.Trees, protocol.MaxLocalityTrees)
	w.arts = set(l.Artifacts, protocol.MaxLocalityArtifacts)
	w.images = set(l.Images, protocol.MaxLocalityImages)
}

// sweepRevoked ends what revoked workers hold (lock held): their results
// would be refused anyway; retry-safe work is reassigned now.
func (p *Pool) sweepRevoked() {
	for _, w := range p.workers {
		if len(w.active) == 0 || !p.revoked(w.ID) {
			continue
		}
		for _, a := range w.active {
			if !protocol.Terminal(a.info.State) {
				p.finish(a, protocol.StateLost, "worker "+w.ID+" credential revoked", nil)
			}
		}
	}
}

// RemoteAnalytics are assignment metrics over authorized projects.
type RemoteAnalytics struct {
	Assignments      int            `json:"assignments"`
	ByState          map[string]int `json:"by_state"`
	Reassigned       int            `json:"reassigned"` // assignments that needed a later generation
	Lost             int            `json:"lost_generations"`
	Failures         int            `json:"failures"` // failed (no verdict) assignments
	ReservedCPUs     float64        `json:"reserved_cpus"`
	ReservedMemoryMB int            `json:"reserved_memory_mb"`
	DispatchMs       []float64      `json:"-"`
	DispatchP50Ms    float64        `json:"dispatch_p50_ms,omitempty"`
	// Workers (global infrastructure) only for all-project identities.
	Workers         int `json:"workers,omitempty"`
	OccupiedSlots   int `json:"occupied_slots,omitempty"`
	AllocatableSlot int `json:"allocatable_slots,omitempty"`
}

// AnalyticsFor summarizes retained assignments of authorized projects.
func (p *Pool) AnalyticsFor(allow func(string) bool, global bool) RemoteAnalytics {
	p.mu.Lock()
	defer p.mu.Unlock()
	ra := RemoteAnalytics{ByState: map[string]int{}}
	for _, a := range p.asg {
		if !allow(a.info.Project) {
			continue
		}
		ra.Assignments++
		ra.ByState[a.info.State]++
		if a.info.Generation > 1 {
			ra.Reassigned++
		}
		for _, h := range a.info.History {
			if h.State == protocol.StateLost {
				ra.Lost++
			}
		}
		if a.info.State == protocol.StateFailed {
			ra.Failures++
		}
		if a.reserved {
			ra.ReservedCPUs += a.cpus
			ra.ReservedMemoryMB += a.mem
		}
		if a.info.DispatchMs > 0 {
			ra.DispatchMs = append(ra.DispatchMs, a.info.DispatchMs)
		}
	}
	if len(ra.DispatchMs) > 0 {
		sort.Float64s(ra.DispatchMs)
		ra.DispatchP50Ms = ra.DispatchMs[len(ra.DispatchMs)/2]
	}
	if global {
		for _, w := range p.workers {
			ra.Workers++
			ra.OccupiedSlots += w.usedSlots
			ra.AllocatableSlot += w.Caps.Slots
		}
	}
	return ra
}

// notifyPlacement re-evaluates queued work after an organization change
// that affects which workers may run what.
func (p *Pool) notifyPlacement() {
	p.mu.Lock()
	p.notifyLocked()
	p.mu.Unlock()
}

type workerCapacity struct {
	healthy          bool
	slots, usedSlots int
	cpus, usedCPUs   float64
	mem, usedMem     int
	builder          bool
	platforms        []string
}

// capacityByWorker reports configured and reserved capacity of every
// registered worker.
func (p *Pool) capacityByWorker() map[string]workerCapacity {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := map[string]workerCapacity{}
	for id, w := range p.workers {
		if !w.online && w.Caps.Slots == 0 {
			continue
		}
		out[id] = workerCapacity{healthy: w.healthy(now, p.cfg.Heartbeat) && w.Admin == "" && !p.revoked(id), slots: w.Caps.Slots, usedSlots: w.usedSlots,
			cpus: w.Caps.CPUs, usedCPUs: w.usedCPUs, mem: w.Caps.MemoryMB, usedMem: w.usedMem, builder: w.Caps.Build.Profile != "", platforms: w.Caps.Platforms}
	}
	return out
}
