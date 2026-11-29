// Package engine is Aheadloop's verification coordinator: sessions,
// policies, snapshots, verification requests, scheduling, execution
// coordination, evidence, gates and agent integration.
//
// Concurrency model : a single
// goroutine owns all mutable state. Public methods run closures on it through
// a bounded channel; replies use buffered channels, so the loop never blocks
// on a caller. Slow work (workspace hashing, snapshot capture, image
// resolution, container execution) happens outside the loop. Workers own
// only their attempt and report back with a closure.
package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/mihnk/aheadloop/internal/gitsource"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mihnk/aheadloop/internal/artifact"
	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/ids"
	"github.com/mihnk/aheadloop/internal/policy"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/scheduler"
	"github.com/mihnk/aheadloop/internal/snapshot"
	"github.com/mihnk/aheadloop/internal/storage"
)

// Errors with stable meaning for clients.
var (
	ErrNotFound     = errors.New("not found")
	ErrQueueFull    = errors.New("verification queue is full")
	ErrStopped      = errors.New("daemon is shutting down")
	ErrSessionEnded = errors.New("session has ended")
	ErrInvalid      = errors.New("invalid request")
	ErrPolicy       = errors.New("no approved policy")
	// ErrProvenance: a CI request whose snapshot is not exactly the claimed
	// commit (or cannot be verified).
	ErrProvenance = errors.New("source provenance rejected")
	ErrLimit      = errors.New("limit reached")
	// ErrStorage: the change could not be made durable; nothing was
	// acknowledged.
	ErrStorage = errors.New("state could not be persisted")
	// ErrOverloaded: the durable commit backlog is full; retry later.
	ErrOverloaded = fmt.Errorf("%w: the server is committing a backlog of changes; retry later", ErrQueueFull)
)

// Options configure an engine.
type Options struct {
	Home        string
	Version     string
	MaxParallel int
	MaxQueue    int
	Retention   time.Duration
	LogLimit    int64
	Sched       scheduler.Config
	Executor    executor.Executor
	Store       *storage.Store
	Snapshots   *snapshot.Store
	Events      *events.Log

	// Change coordination: a burst of change signals is coalesced
	// into one verification after Debounce of quiet, or DebounceMax after
	// the first signal, whichever comes first.
	Debounce    time.Duration
	DebounceMax time.Duration

	Limits Limits

	// Caching. ResultTTL bounds how long a completed result may be
	// reused after it was produced (default: Retention). CacheMaxBytes bounds
	// all project-scoped dependency caches together; CacheTTL removes cache
	// instances unused for that long; ObjectsMaxBytes bounds the snapshot
	// object store (the oldest unreferenced snapshots are removed first).
	ResultTTL       time.Duration
	CacheMaxBytes   int64
	CacheTTL        time.Duration
	ObjectsMaxBytes int64
	// DurableObjects fsyncs every stored object (default off: objects
	// are verified on every read instead, see CACHE_ARCHITECTURE.md).
	DurableObjects bool

	// Runner (central server): attempts are placed on and executed
	// by remote workers; Executor may then be nil. Sessions are remote:
	// their workspace identity is the snapshot their client reported.
	Runner Runner
	// Governance (central server only): organization limits and
	// server-owned team labels; nil in standalone mode.
	Governance Governance
	// OnFatal is called once if the store fails: the engine has
	// stopped accepting changes and the process should exit so that a
	// restart recovers from the durable state.
	OnFatal func(error)
}

// Engine is safe for concurrent use.
type Engine struct {
	o       Options
	gitv    *gitsource.Verifier
	in      chan func()
	stopped chan struct{}
	wg      sync.WaitGroup
	started time.Time

	// durable publication (durable.go)
	pub      *publisher
	evMu     sync.Mutex
	inStep   bool
	evBuf    []events.Event
	afterFns []func(error) // loop-owned
	failed   atomic.Pointer[error]
	m        *engineMetrics

	// loop-owned
	pending     []storage.Op          // changes of the current loop step
	idem        map[string]string     // session/idempotency key -> request ID
	scopeUse    map[string]ScopeUsage // reservations of running executions per scope
	rejections  map[string]int64      // governance refusals per kind and scope
	roundScopes map[string][]string   // per scheduling round (owner session -> scopes)
	roundLimits map[string]Quota      // per scheduling round (scope -> limits)
	ticket      *storage.Ticket       // newest committed-or-committing transaction
	stopping    bool
	draining    bool
	sessions    map[string]*Session
	requests    map[string]*Request
	attempts    map[string]*Attempt
	evidence    map[string]*evidence.Evidence // by evidence ID
	byIdent     map[string]*evidence.Evidence // identity -> best cacheable evidence
	live        map[string]*Attempt           // identity -> queued/running cacheable attempt
	policies    map[string]*policy.Revision   // by revision ID
	projects    map[string]*policy.Project    // by project ID
	bindings    map[string]*Binding           // by binding key (bindings.go)
	providers   map[string]string             // provider key -> session ID
	queue       []*Attempt
	running     int
	runningBy   map[string]int // project -> running
	waits       []*waiter
	gates       []*gateWaiter
	watches     []*watcher
	usage       *scheduler.Usage
	expected    map[string]float64
	seq         int64
	schedNs     int64
	decisions   int64
	recent      []Decision // recorded scheduling decisions (bounded)

	// caching
	results      map[string]*ResultEntry // identity -> completed-result entry
	dirtyResults map[string]bool         // entries whose hit statistics are not persisted yet
	lastResult   map[string]string       // project/check -> identity of its newest entry
	cacheBusy    map[string]*cacheLock   // cache instance -> current users
	pruning      map[string]bool         // cache instances being removed
	observer     *snapshot.Observer
	cacheStat    *CacheStorage // last measured dependency-cache storage

	// artifacts and storage limits
	artifacts      map[string]*ArtifactRecord
	runtimeEnv     evidence.Environment // executor/runtime/profile for image_from checks
	objectsGC      bool                 // a background object collection is running
	cacheEnforcing bool                 // a background dependency-cache enforcement is running
	cacheEnforced  time.Time
	cacheOverLimit bool // project caches are above the hard limit with nothing evictable

	// distributed operation
	snapOwners map[string]map[string]bool // snapshot -> projects whose clients registered it
}

type cacheLock struct{ readers, writers int }

type waiter struct {
	id          int64
	req         *Request
	sess        *Session
	checks      map[string]bool // explicit checks; empty: default set
	all         bool            // default set = every check (else required checks)
	kind        string
	correlation string
	started     time.Time
	reply       chan WaitResult
}

type gateWaiter struct {
	eval  func() GateResult
	reply chan GateResult
}

// New creates an engine and recovers persisted state. Call Start afterwards.
func New(o Options) (*Engine, error) {
	if o.MaxParallel <= 0 {
		o.MaxParallel = 4
	}
	if o.MaxQueue <= 0 {
		o.MaxQueue = 512
	}
	if o.Retention <= 0 {
		o.Retention = 7 * 24 * time.Hour
	}
	if o.Sched.Kind == "" {
		o.Sched = scheduler.Config{Kind: scheduler.AgentAware, Slack: 0.25, MaxQueueAge: 60 * time.Second}
	}
	if o.Debounce <= 0 {
		o.Debounce = 1500 * time.Millisecond
	}
	if o.DebounceMax <= 0 {
		o.DebounceMax = 10 * time.Second
	}
	if o.DebounceMax < o.Debounce {
		o.DebounceMax = o.Debounce
	}
	l := &o.Limits
	if l.MaxActiveSessions <= 0 {
		l.MaxActiveSessions = 64
	}
	if l.MaxActiveRequests <= 0 {
		l.MaxActiveRequests = 256
	}
	if l.MaxSessionRequests <= 0 {
		l.MaxSessionRequests = 8
	}
	if l.MaxSnapshots <= 0 {
		l.MaxSnapshots = 500
	}
	if l.MaxRequests <= 0 {
		l.MaxRequests = 5000
	}
	if l.MaxResults <= 0 {
		l.MaxResults = 5000
	}
	if o.ResultTTL <= 0 || o.ResultTTL > o.Retention {
		o.ResultTTL = o.Retention
	}
	if o.CacheMaxBytes <= 0 {
		o.CacheMaxBytes = 20 << 30
	}
	if o.CacheTTL <= 0 {
		o.CacheTTL = 14 * 24 * time.Hour
	}
	if o.ObjectsMaxBytes <= 0 {
		o.ObjectsMaxBytes = 20 << 30
	}
	for _, d := range []string{"logs", "work", "caches"} {
		if err := os.MkdirAll(filepath.Join(o.Home, d), 0o700); err != nil {
			return nil, err
		}
	}
	e := &Engine{o: o, gitv: gitsource.NewVerifier(), in: make(chan func(), 1024), stopped: make(chan struct{}), started: time.Now().UTC(),
		sessions: map[string]*Session{}, requests: map[string]*Request{}, idem: map[string]string{}, attempts: map[string]*Attempt{},
		evidence: map[string]*evidence.Evidence{}, byIdent: map[string]*evidence.Evidence{},
		live: map[string]*Attempt{}, policies: map[string]*policy.Revision{}, projects: map[string]*policy.Project{}, bindings: map[string]*Binding{},
		providers: map[string]string{}, runningBy: map[string]int{}, usage: scheduler.NewUsage(), expected: map[string]float64{},
		results: map[string]*ResultEntry{}, dirtyResults: map[string]bool{}, lastResult: map[string]string{}, cacheBusy: map[string]*cacheLock{}, pruning: map[string]bool{},
		observer: snapshot.NewObserver(64), artifacts: map[string]*ArtifactRecord{}}
	objs := o.Snapshots.Objects()
	objs.Durable = o.DurableObjects
	objs.SetLimits(o.ObjectsMaxBytes, o.ObjectsMaxBytes/10*8)
	e.m = newEngineMetrics()
	e.pub = newPublisher()
	go e.pub.run(func(ev events.Event) {
		if e.o.Events != nil {
			e.o.Events.Emit(ev)
		}
	})
	e.beginStep()
	if err := e.recover(); err != nil {
		e.endStep(nil)
		e.pub.close()
		return nil, err
	}
	t := e.commitPending()
	e.endStep(t)
	if err := t.Wait(); err != nil { // recovery's changes are durable before serving
		e.pub.close()
		return nil, fmt.Errorf("%w: %v", ErrStorage, err)
	}
	return e, nil
}

// Start runs the loop and the retention ticker.
func (e *Engine) Start() {
	go e.loop()
	go e.watchStorage()
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				e.Prune()
			case <-e.stopped:
				return
			}
		}
	}()
}

func (e *Engine) loop() {
	for f := range e.in {
		e.beginStep()
		f()
		e.endStep(e.commitPending())
		if e.stopping && e.running == 0 {
			close(e.stopped)
			return
		}
	}
}

// do runs f on the loop and returns once every change made so far
// (including f's) is durable: no caller is acknowledged on state that
// a crash could still lose. The loop itself never waits for the disk.
func (e *Engine) do(f func()) error {
	if err := e.failure(); err != nil {
		return fmt.Errorf("%w: %v", ErrStorage, err)
	}
	return e.doLoop(f)
}

// doLoop is do without the fail-stop check (Shutdown must work after a
// storage failure).
func (e *Engine) doLoop(f func()) error {
	// published completes after the step's transaction is durable and its
	// events were emitted: the caller never observes a step before
	// the rest of the world can.
	published := make(chan error, 1)
	ran := make(chan struct{})
	select {
	case e.in <- func() { close(ran); f(); e.afterCommit(func(err error) { published <- err }) }:
	case <-e.stopped:
		return ErrStopped
	}
	var err error
	select {
	case err = <-published:
	case <-e.stopped:
		// The loop ended. If it ran f, f's publication is still delivered
		// (the publisher drains before it stops); otherwise f never runs.
		select {
		case <-ran:
			err = <-published
		default:
			return ErrStopped
		}
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStorage, err)
	}
	return nil
}

// commitPending hands the changes made since the last flush to the store as one
// transaction (loop) and returns the ticket of the newest transaction.
func (e *Engine) commitPending() *storage.Ticket {
	if len(e.pending) > 0 {
		e.ticket = e.o.Store.Commit(e.pending...)
		e.pending = nil
	}
	return e.ticket
}

// post schedules f on the loop without waiting (timer callbacks).
func (e *Engine) post(f func()) {
	go func() {
		select {
		case e.in <- f:
		case <-e.stopped:
		}
	}()
}

func (e *Engine) sessEvent(t string, s *Session) events.Event {
	return events.Event{Type: t, Project: s.ProjectID, Session: s.ID, Agent: s.Agent, Developer: s.Developer, Team: s.Team}
}

// persist records a change (loop): serialized now, committed with the
// other changes of this loop step (commitPending).
func (e *Engine) persist(kind, id string, v any) {
	o, err := storage.PutOp(kind, id, v)
	if err != nil {
		e.emit(events.Event{Type: "storage.error", Data: map[string]any{"kind": kind, "id": id, "error": err.Error()}})
		return
	}
	e.pending = append(e.pending, o)
}

// persistDelete records a deletion (loop).
func (e *Engine) persistDelete(kind, id string) {
	e.pending = append(e.pending, storage.DeleteOp(kind, id))
}

func copySession(s *Session) *Session {
	cp := *s
	cp.ConfigRaw, cp.ch = nil, nil
	cp.Children = append([]ChildAgent(nil), s.Children...)
	return &cp
}

// ---------- sessions ----------

// StartSessionInput declares a session.
type StartSessionInput struct {
	Workspace string `json:"workspace"`
	Agent     string `json:"agent"`
	Developer string `json:"developer"`
	Team      string `json:"team"`
	// Remote sessions: the project the client's configuration names
	// (authorized by the server) and the authenticated client identity
	// (set by the server, never by the client). Workspace is then the
	// client's path, a label.
	Project string `json:"project,omitempty"`
	Client  string `json:"-"`
	// Kind "ci" starts a CI session (on a server: CI credentials only).
	// CIKey makes the start idempotent for one CI job attempt; CI is the
	// run's description (claimed, recorded as such).
	Kind  string             `json:"kind,omitempty"`
	CIKey string             `json:"ci_key,omitempty"`
	CI    *gitsource.Context `json:"ci,omitempty"`
}

// KindCI marks CI sessions.
const KindCI = "ci"

// SessionKind classifies a session for display: ci, agent or developer.
func SessionKind(s *Session) string {
	switch {
	case s.Kind == KindCI:
		return KindCI
	case s.Provider != "":
		return "agent"
	}
	switch strings.ToLower(s.Agent) {
	case "", "manual", "developer", "human", "cli", "unknown", "none":
		return "developer"
	}
	return "agent"
}

// remoteWorkspace cleans a client-reported workspace label.
func remoteWorkspace(ws string) (string, error) {
	if ws == "" || len(ws) > 512 || strings.ContainsAny(ws, "\x00\n") {
		return "", fmt.Errorf("%w: a workspace label (the client's path) is required", ErrInvalid)
	}
	return ws, nil
}

// sessionProject returns the project and workspace of a new session.
func (e *Engine) sessionProject(in StartSessionInput) (project, ws string, err error) {
	if !e.remote() {
		c, _, ws, err := loadWorkspaceConfig(in.Workspace)
		if err != nil {
			return "", "", err
		}
		// A caller that pins the project (aheadloop ci verify --project) gets
		// exactly that project, never the one the workspace file names.
		if in.Project != "" && in.Project != c.Project.ID {
			return "", "", fmt.Errorf("%w: the workspace's aheadloop.json names project %q, but the session is pinned to project %q", ErrPolicy, c.Project.ID, in.Project)
		}
		return c.Project.ID, ws, nil
	}
	if !config.ValidProjectID(in.Project) {
		return "", "", fmt.Errorf("%w: invalid project %q", ErrInvalid, in.Project)
	}
	ws, err = remoteWorkspace(in.Workspace)
	return in.Project, ws, err
}

func resolveWorkspace(ws string) (string, error) {
	abs, err := filepath.Abs(ws)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("%w: workspace %s does not exist", ErrInvalid, ws)
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%w: workspace %s is not a directory", ErrInvalid, ws)
	}
	return real, nil
}

// loadWorkspaceConfig reads the workspace's aheadloop.json: the *observed*
// configuration, which is never used to run checks unless approved.
func loadWorkspaceConfig(ws string) (*config.Config, []byte, string, error) {
	real, err := resolveWorkspace(ws)
	if err != nil {
		return nil, nil, "", err
	}
	c, raw, err := config.Load(filepath.Join(real, config.FileName))
	if err != nil {
		return nil, raw, real, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return c, raw, real, nil
}

func cleanLabel(s, def string) string {
	if s == "" {
		return def
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// StartSession registers a session for a workspace. The project identity
// comes from the workspace configuration; checks always come from the
// project's approved policy.
func (e *Engine) StartSession(in StartSessionInput) (*Session, error) {
	return e.startSession(in, "", "")
}

func (e *Engine) startSession(in StartSessionInput, provider, providerSession string) (*Session, error) {
	project, ws, err := e.sessionProject(in)
	if err != nil {
		return nil, err
	}
	if in.Kind != "" && in.Kind != KindCI {
		return nil, fmt.Errorf("%w: session kind %q (only \"ci\")", ErrInvalid, in.Kind)
	}
	if in.Kind == KindCI && provider != "" {
		return nil, fmt.Errorf("%w: a CI session has no agent integration", ErrInvalid)
	}
	if len(in.CIKey) > 128 || strings.ContainsAny(in.CIKey, "\n") {
		return nil, fmt.Errorf("%w: ci_key is too long", ErrInvalid)
	}
	s := &Session{ID: ids.New("sess"), ProjectID: project, Workspace: ws, Agent: cleanLabel(in.Agent, "unknown"),
		Developer: cleanLabel(in.Developer, "local"), Team: cleanLabel(in.Team, "default"), State: SessionActive,
		CreatedAt: time.Now().UTC(), Instrumentation: InstrDeclared, Provider: provider, ProviderSession: providerSession,
		Remote: e.remote(), Client: in.Client}
	if in.Kind == KindCI {
		s.Kind, s.CI, s.CIKey = KindCI, gitsource.SanitizeContext(in.CI), in.CIKey
		if s.Agent == "unknown" {
			s.Agent = "ci"
		}
	}
	if provider != "" {
		s.Instrumentation = InstrIntegration
	}
	if e.governed() {
		// The team is the server's, never the client's label.
		s.Team, _ = e.o.Governance.TeamOf(s.ProjectID)
	}
	var out *Session
	derr := e.do(func() {
		if e.stopping || e.draining {
			err = ErrStopped
			return
		}
		if s.CIKey != "" {
			// A retried CI step resumes its job attempt's session (same
			// project and identity), instead of starting a second one.
			for _, x := range e.sessions {
				if x.State == SessionActive && x.Kind == KindCI && x.CIKey == s.CIKey && x.ProjectID == s.ProjectID && x.Client == s.Client {
					out = copySession(x)
					return
				}
			}
		}
		active := 0
		for _, x := range e.sessions {
			if x.State == SessionActive {
				active++
			}
		}
		if active >= e.o.Limits.MaxActiveSessions {
			err = fmt.Errorf("%w: %d active sessions (end unused sessions with: aheadloop session end)", ErrLimit, active)
			return
		}
		key := bindingKey(s.Client, s.Workspace)
		if b := e.bindings[key]; b != nil && b.Project != s.ProjectID {
			err = errBinding(s.Workspace, b, s.ProjectID)
			return
		}
		if err = e.admitSession(s); err != nil {
			return
		}
		e.bind(key, s.ProjectID, "first-session", s.Developer)
		if p := e.projects[s.ProjectID]; p != nil {
			s.PolicyAtStart = p.Approved
		}
		e.sessions[s.ID] = s
		if provider != "" {
			e.providers[providerKey(provider, providerSession, s.providerScope())] = s.ID
		}
		e.persist(storage.Sessions, s.ID, s)
		ev := e.sessEvent(events.SessionStarted, s)
		ev.Data = map[string]any{"workspace": s.Workspace, "policy_revision": s.PolicyAtStart, "provider": provider}
		e.emit(ev)
		out = copySession(s)
	})
	if derr != nil {
		return nil, derr
	}
	return out, err
}

// EndSession marks a session ended. Session state never affects gates.
func (e *Engine) EndSession(id string, cancelPending bool) (*Session, error) {
	var out *Session
	var err error
	derr := e.do(func() {
		s, ok := e.sessions[id]
		if !ok {
			err = ErrNotFound
			return
		}
		if s.State == SessionEnded {
			out = copySession(s)
			return
		}
		if cancelPending {
			for _, r := range e.requests {
				if r.SessionID == id && r.State == RequestActive {
					e.endRequest(r, RequestCancelled, "session ended")
				}
			}
		}
		e.stopChanges(s)
		s.State, s.EndedAt = SessionEnded, time.Now().UTC()
		e.persist(storage.Sessions, s.ID, s)
		ev := e.sessEvent(events.SessionCompleted, s)
		ev.Data = map[string]any{"blocked_ms": s.BlockedMs, "blocked_declared_ms": s.BlockedDeclaredMs, "blocked_integration_ms": s.BlockedIntegrationMs, "blocking_instrumentation": s.Instrumentation}
		e.emit(ev)
		e.releaseWatches()
		e.dispatch()
		out = copySession(s)
	})
	if derr != nil {
		return nil, derr
	}
	return out, err
}

// SessionFilter selects sessions.
type SessionFilter struct {
	ID       string // SessionItems only: one session
	State    string
	Provider string
	Offset   int
	Limit    int
}

// Sessions lists sessions (most recent first).
func (e *Engine) Sessions(f SessionFilter) []*Session {
	var out []*Session
	e.do(func() {
		for _, s := range e.sessions {
			if (f.State == "" || s.State == f.State) && (f.Provider == "" || s.Provider == f.Provider) {
				out = append(out, copySession(s))
			}
		}
	})
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return page(out, f.Offset, f.Limit)
}

func page[T any](xs []T, offset, limit int) []T {
	if offset > 0 {
		if offset >= len(xs) {
			return []T{}
		}
		xs = xs[offset:]
	}
	if limit > 0 && len(xs) > limit {
		xs = xs[:limit]
	}
	if xs == nil {
		return []T{}
	}
	return xs
}

// Session returns one session.
func (e *Engine) Session(id string) (*Session, error) {
	var out *Session
	if err := e.do(func() {
		if s, ok := e.sessions[id]; ok {
			out = copySession(s)
		}
	}); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrNotFound
	}
	return out, nil
}

// ---------- requests ----------

// SubmitInput asks for verification of a session's current workspace.
type SubmitInput struct {
	Session string   `json:"session"`
	Checks  []string `json:"checks,omitempty"` // empty: all checks of the approved policy
	Trigger string   `json:"trigger,omitempty"`
	// Snapshot (remote sessions): a snapshot the session's client
	// registered; empty: the session's latest reported snapshot.
	Snapshot string `json:"snapshot,omitempty"`
	// NoReuse executes every check instead of reusing completed results
	// (in-flight sharing of identical executions still applies).
	NoReuse bool `json:"no_reuse,omitempty"`
	// FreshCaches mounts empty, execution-scoped directories instead of the
	// project's dependency caches (cold caches; such executions are never
	// shared with executions that use warm caches).
	FreshCaches bool `json:"fresh_caches,omitempty"`
	// IdempotencyKey (optional): a client-chosen key, unique per
	// session, that makes a retried submission return the request the first
	// attempt created instead of creating another (8-64 of [A-Za-z0-9_-]).
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	// Source claims the Git commit the snapshot is (CI sessions: required;
	// verified against the snapshot before anything is admitted).
	Source *gitsource.Claim `json:"source,omitempty"`

	ci     *config.Config    // CI session: the approved policy's CI gate
	source *gitsource.Source // verified provenance
}

var idemRE = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

func snapOpts(c *config.Config) snapshot.Options {
	mf, mt, mn := c.SnapshotLimits()
	return snapshot.Options{Exclude: c.Snapshot.Exclude, MaxFile: mf, MaxTotal: mt, MaxFiles: mn}
}

// selectChecks returns the requested checks plus their transitive
// dependencies, in configuration order.
func selectChecks(c *config.Config, names []string) ([]config.Resolved, error) {
	all := c.Resolve()
	if len(names) == 0 {
		return all, nil
	}
	byName := map[string]config.Resolved{}
	for _, r := range all {
		byName[r.Name] = r
	}
	want := map[string]bool{}
	var add func(n string) error
	add = func(n string) error {
		r, ok := byName[n]
		if !ok {
			return fmt.Errorf("%w: unknown check %q (not in the approved policy)", ErrInvalid, n)
		}
		if want[n] {
			return nil
		}
		want[n] = true
		for _, d := range r.DependsOn {
			if err := add(d); err != nil {
				return err
			}
		}
		return nil
	}
	for _, n := range names {
		if err := add(n); err != nil {
			return nil, err
		}
	}
	var out []config.Resolved
	for _, r := range all {
		if want[r.Name] {
			out = append(out, r)
		}
	}
	return out, nil
}

// observed compares the workspace configuration with the approved one.
func observed(ws string, approved *config.Config, approvedDigest string) (digest string, mismatch bool, changes []string) {
	c, raw, _, err := loadWorkspaceConfig(ws)
	switch {
	case raw == nil && err != nil:
		return "", true, []string{"workspace aheadloop.json is missing or unreadable"}
	case err != nil:
		return config.Digest(raw), true, []string{"workspace aheadloop.json is invalid: " + err.Error()}
	}
	return compareObserved(c, raw, approved, approvedDigest)
}

func compareObserved(c *config.Config, raw []byte, approved *config.Config, approvedDigest string) (digest string, mismatch bool, changes []string) {
	d := config.Digest(raw)
	if d == approvedDigest {
		return d, false, nil
	}
	diff := policy.Compare(approved, c)
	changes = diff.Summary(20)
	if len(changes) == 0 {
		changes = []string{"formatting only (no change to checks or settings)"}
	}
	return d, true, changes
}

// Submit captures the session's workspace and requests verification with
// the project's approved policy.
func (e *Engine) Submit(ctx context.Context, in SubmitInput) (*Request, error) {
	if in.IdempotencyKey != "" && !idemRE.MatchString(in.IdempotencyKey) {
		return nil, fmt.Errorf("%w: idempotency_key must be 8-64 of [A-Za-z0-9_-]", ErrInvalid)
	}
	// A retry of an admitted submission returns the original before any
	// planning: it must not depend on current capacity, workers or images
	// (found by Demo D: retries right after a restart failed while
	// workers re-registered).
	if in.IdempotencyKey != "" {
		var prior *Request
		if err := e.do(func() {
			if id, ok := e.idem[in.Session+"/"+in.IdempotencyKey]; ok {
				if r, ok := e.requests[id]; ok {
					prior = copyRequest(r)
				}
			}
		}); err != nil {
			return nil, err
		}
		if prior != nil {
			return prior, nil
		}
	}
	// Explicit overload: refuse instead of queueing behind a commit
	// backlog; nothing is acknowledged that is not durable.
	if e.o.Store.Overloaded() {
		return nil, ErrOverloaded
	}
	s, err := e.Session(in.Session)
	if err != nil {
		return nil, err
	}
	if s.State != SessionActive {
		return nil, ErrSessionEnded
	}
	rev, cfg, err := e.approved(s.ProjectID)
	if err != nil {
		return nil, err
	}
	if in.Snapshot == "" || !s.Remote {
		if err := e.wsCheck(s); err != nil {
			return nil, err
		}
	}
	checks, err := selectChecks(cfg, in.Checks)
	if err != nil {
		return nil, err
	}
	// Slow work outside the loop: snapshot capture and image resolution.
	// The snapshot stays held until the request references it.
	// Remote sessions use the snapshot their client registered.
	info, release, err := e.wsCapture(ctx, s, snapOpts(cfg), in.Snapshot)
	if err != nil {
		return nil, err
	}
	defer release()
	if s.Kind == KindCI {
		// The CI gate: the snapshot must be exactly the claimed
		// commit, recomputed here from the stored content.
		if in.Source == nil {
			return nil, fmt.Errorf("%w: a CI request needs the checkout's Git source (aheadloop ci verify sends it)", ErrProvenance)
		}
		src := e.verifySource(in.Source, info, cfg)
		src.ReportedBy = s.Client
		if src.ReportedBy == "" {
			src.ReportedBy = "local"
		}
		if !src.Clean() {
			ev := e.sessEvent(events.SourceRejected, s)
			ev.Snapshot = info.Hash
			ev.Data = map[string]any{"status": src.Status, "commit": src.Commit, "differences": src.Differences}
			e.emit(ev)
			return nil, fmt.Errorf("%w: %s", ErrProvenance, src.Summary())
		}
		in.ci, in.source = cfg, src
	}
	ev := e.sessEvent(events.SnapshotCreated, s)
	ev.Snapshot = info.Hash
	ev.Data = map[string]any{"files": info.Files, "bytes": info.Bytes, "skipped": len(info.Skipped), "reused": info.Reused}
	e.emit(ev)
	if e.remote() {
		return e.submitRemote(ctx, s, in, info, checks, rev, cfg)
	}
	envs := map[string]evidence.Environment{}
	var buildEnv *evidence.Environment
	for _, c := range checks {
		if c.IsImage() || c.ImageFrom != "" {
			if buildEnv == nil {
				be, err := e.buildEnv(ctx)
				if err != nil {
					return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
				}
				buildEnv = &be
			}
			continue
		}
		if _, ok := envs[c.Image]; ok {
			continue
		}
		env, err := e.resolveEnv(ctx, c.Image)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		envs[c.Image] = env
	}
	// The runtime and profile of checks that run in a built image are the
	// executor's (the image itself is known when the build finished).
	rt := evidence.Environment{}
	for _, env := range envs {
		rt = evidence.Environment{Executor: env.Executor, Runtime: env.Runtime, Profile: env.Profile}
		break
	}
	if rt.Executor == "" && buildEnv != nil {
		rt = evidence.Environment{Executor: buildEnv.Executor, Runtime: buildEnv.Runtime, Profile: e.runProfile()}
	}
	od, mismatch, changes := e.observedFor(s, cfg, rev.Digest)
	trigger := in.Trigger
	if trigger == "" {
		trigger = "manual"
	}
	plans := plan(s.ProjectID, rev.ID, checks, info.Manifest, info.Hash, envs, buildEnv)
	inc := e.inputChanges(s.LastRequest, plans, info.Manifest)
	var out *Request
	derr := e.do(func() {
		if rt.Executor != "" {
			e.runtimeEnv = rt
		}
		out, err = e.submit(s.ID, info, plans, checks, rev, od, mismatch, changes, trigger, in, inc)
	})
	if derr != nil {
		return nil, derr
	}
	return out, err
}

func (e *Engine) submit(sessID string, info snapshot.Info, plans map[string]*planned, checks []config.Resolved,
	rev *policy.Revision, observedDigest string, mismatch bool, changes []string, trigger string, in SubmitInput, inc map[string]*InputChange) (*Request, error) {
	if e.stopping {
		return nil, ErrStopped
	}
	if e.draining {
		return nil, fmt.Errorf("%w: daemon is draining (no new requests)", ErrStopped)
	}
	s, ok := e.sessions[sessID]
	if !ok {
		return nil, ErrNotFound
	}
	if s.State != SessionActive {
		return nil, ErrSessionEnded
	}
	if in.IdempotencyKey != "" {
		if id, ok := e.idem[s.ID+"/"+in.IdempotencyKey]; ok {
			if r, ok := e.requests[id]; ok {
				return copyRequest(r), nil // a retry: the durable original
			}
		}
	}
	if p := e.projects[s.ProjectID]; p == nil || p.Approved != rev.ID {
		return nil, fmt.Errorf("%w: the approved policy changed during submission; retry", ErrInvalid)
	}
	if len(e.queue)+len(checks) > e.o.MaxQueue {
		return nil, fmt.Errorf("%w (%d queued executions, limit %d); retry later or raise --max-queue", ErrQueueFull, len(e.queue), e.o.MaxQueue)
	}
	if s.Kind == KindCI && in.ci == nil {
		return nil, fmt.Errorf("%w: CI request without verified source", ErrProvenance)
	}
	r := &Request{ID: ids.New("req"), SessionID: s.ID, ProjectID: s.ProjectID, Snapshot: info.Hash, SnapshotFiles: info.Files,
		SnapshotBytes: info.Bytes, PolicyRevision: rev.ID, ConfigDigest: rev.Digest, ObservedConfigDigest: observedDigest,
		PolicyMismatch: mismatch, PolicyChanges: changes, Trigger: trigger, State: RequestActive, CreatedAt: time.Now().UTC(),
		NoReuse: in.NoReuse, FreshCaches: in.FreshCaches, CaptureMs: info.CaptureMs, NewObjects: info.NewObjects, NewBytes: info.NewBytes, Mode: "snapshot"}
	ci := in.ci
	if ci != nil {
		r.Gate, r.Source = KindCI, in.source
	}
	for _, c := range checks {
		p := plans[c.Name]
		if p == nil {
			return nil, fmt.Errorf("%w: check %q could not be identified (image or dependency unresolved)", ErrInvalid, c.Name)
		}
		if len(c.Inputs) > 0 {
			r.Mode = "incremental"
		}
		in := p.inputs
		cs := &CheckState{Check: c.Name, Required: c.Required, Cacheable: c.Cacheable(), Reuse: c.Reuse, DependsOn: c.DependsOn,
			Status: CheckWaiting, Identity: p.identity, Image: c.Image, ImageID: p.env.ImageID, ExitCode: -1,
			CheckDigest: in.CheckDigest, Inputs: &in, Mounts: p.mounts, Change: inc[c.Name], Kind: c.Kind, InputBytes: p.bytes}
		if r.Gate == KindCI {
			cs.Required, cs.Fresh = ci.CIRequirement(c)
		}
		if c.ImageFrom != "" {
			cs.Image = "image_from:" + c.ImageFrom
		}
		if r.FreshCaches {
			for i := range cs.Mounts {
				cs.Mounts[i].Scope, cs.Mounts[i].Instance = config.ScopeExecution, ""
			}
		}
		r.Checks = append(r.Checks, cs)
	}
	// The session's earlier active requests are superseded, unless someone
	// is explicitly blocked on them. Limits are checked first, counting
	// what would remain active, so a rejected submission has no effect.
	var supersede []*Request
	activeAll, activeSess := 0, 0
	for _, x := range e.requests {
		if x.State != RequestActive {
			continue
		}
		if x.SessionID == s.ID && !e.waitedOn(x) {
			supersede = append(supersede, x)
			continue
		}
		activeAll++
		if x.SessionID == s.ID {
			activeSess++
		}
	}
	if activeSess >= e.o.Limits.MaxSessionRequests {
		return nil, fmt.Errorf("%w: session has %d active requests that clients are waiting on", ErrLimit, activeSess)
	}
	if activeAll >= e.o.Limits.MaxActiveRequests {
		return nil, fmt.Errorf("%w: %d active requests", ErrLimit, activeAll)
	}
	if e.governed() {
		gone := map[string]bool{}
		for _, x := range supersede {
			gone[x.ID] = true
		}
		if err := e.admitRequest(s, gone); err != nil {
			return nil, err
		}
	}
	// Executions the superseded requests leave without consumers are
	// cancelled only after this request is planned: one with the same
	// identity (the same content, for example an explicit verify of what a
	// change already submitted) is adopted and keeps running instead of
	// being restarted.
	var orphans []*Attempt
	for _, old := range supersede {
		old.SupersededBy = r.ID
		e.finishRequest(old, RequestSuperseded, "superseded by "+r.ID, &orphans)
	}
	e.requests[r.ID] = r
	if in.IdempotencyKey != "" {
		r.IdempotencyKey = in.IdempotencyKey
		e.idem[s.ID+"/"+in.IdempotencyKey] = r.ID
	}
	s.LastRequest = r.ID
	e.persist(storage.Sessions, s.ID, s)
	ev := e.sessEvent(events.VerificationRequested, s)
	ev.Request, ev.Snapshot = r.ID, r.Snapshot
	ev.Data = map[string]any{"checks": len(r.Checks), "policy_revision": rev.ID, "policy_mismatch": mismatch, "trigger": trigger}
	e.emit(ev)
	if mismatch {
		ev := e.sessEvent(events.PolicyMismatch, s)
		ev.Request = r.ID
		ev.Data = map[string]any{"approved": rev.ID, "observed_digest": observedDigest, "changes": len(changes)}
		e.emit(ev)
	}
	for _, cs := range r.Checks {
		e.advance(r, cs, plans[cs.Check].def)
	}
	cancelled := map[*Attempt]bool{}
	for _, a := range orphans {
		if len(a.Consumers) == 0 && !cancelled[a] {
			cancelled[a] = true
			e.cancelAttempt(a, "superseded by "+r.ID)
		}
	}
	e.progress(r) // completes the request if nothing remains to run
	e.persist(storage.Requests, r.ID, r)
	e.dispatch()
	e.releaseWatches()
	return copyRequest(r), nil
}

// advance schedules a waiting check whose dependencies passed, or skips it
// if one of them ended without passing.
func (e *Engine) advance(r *Request, cs *CheckState, def config.Resolved) {
	if cs.Status != CheckWaiting || r.State != RequestActive {
		return
	}
	env := cs.Inputs.Environment
	for _, d := range cs.DependsOn {
		dep := r.check(d)
		if dep == nil {
			continue
		}
		if !dep.Terminal() {
			return
		}
		if dep.Status != string(evidence.Passed) {
			cs.Status, cs.Reason, cs.FinishedAt = string(evidence.Skipped), fmt.Sprintf("dependency %q did not pass (%s)", d, dep.Status), time.Now().UTC()
			e.emit(events.Event{Type: events.VerificationCompleted, Project: r.ProjectID, Session: r.SessionID, Request: r.ID, Check: cs.Check, Snapshot: r.Snapshot, Data: map[string]any{"outcome": cs.Status, "reason": cs.Reason}})
			return
		}
	}
	s := e.sessions[r.SessionID]
	if cs.Identity == "" {
		// A consumer of artifacts (or of a built image): its identity is
		// final now that its producers passed, from what they published.
		in, consumed, problem := e.finalize(r, def, *cs.Inputs, requestIdentity(r))
		if problem != "" {
			cs.Status, cs.Reason, cs.FinishedAt = string(evidence.Errored), "inputs unavailable: "+problem, time.Now().UTC()
			e.emit(events.Event{Type: events.VerificationFailed, Project: r.ProjectID, Session: r.SessionID, Request: r.ID, Check: cs.Check, Snapshot: r.Snapshot,
				Data: map[string]any{"outcome": cs.Status, "reason": cs.Reason, "required": cs.Required}})
			return
		}
		cs.Inputs, cs.Identity, cs.Consumes = &in, in.Identity(), consumed
		cs.ImageID = in.Environment.ImageID
		// The comparison with the previous request is final only now.
		if cs.Change != nil {
			if prev := e.requests[cs.Change.Since]; prev != nil {
				if pcs := prev.check(cs.Check); pcs != nil && pcs.Inputs != nil {
					cs.Change.Unchanged = pcs.Identity == cs.Identity
					cs.Change.Components = nil
					if !cs.Change.Unchanged {
						cs.Change.Components = evidence.Changes(pcs.Inputs, &in)
					} else {
						cs.Change.Paths, cs.Change.More = nil, 0
					}
				}
			}
		}
		var m snapshot.Manifest
		if len(def.Caches) > 0 {
			m, _ = e.o.Snapshots.Manifest(r.Snapshot)
		}
		cs.Mounts = cacheUses(r.ProjectID, def, in.Environment, m)
		if r.FreshCaches {
			for i := range cs.Mounts {
				cs.Mounts[i].Scope, cs.Mounts[i].Instance = config.ScopeExecution, ""
			}
		}
		env = in.Environment
	}
	// Result reuse: an eligible check with a valid stored passed
	// result for exactly this identity is satisfied without executing. The
	// check records where the result came from; no attempt is created.
	ev, cl := e.lookupResult(r, cs, def)
	if cs.Fresh {
		// The CI policy requires this request's own execution.
		ev, cl = nil, &CacheLookup{Status: CacheBypassed, Reason: "the CI policy requires a fresh execution (ci.fresh)"}
	}
	cs.Cache = cl
	if ev != nil {
		now := time.Now().UTC()
		cs.Status, cs.Disposition, cs.EvidenceID, cs.AttemptID, cs.ExitCode = string(evidence.Passed), DispReused, ev.ID, ev.AttemptID, ev.ExitCode
		e.m.reused.Add("", 1)
		cs.StartedAt, cs.FinishedAt, cs.Reason = now, now, "reused the passed result of execution "+ev.AttemptID
		cs.Outputs = append([]evidence.OutputRef(nil), ev.Outputs...)
		evt := e.sessEvent(events.VerificationReused, s)
		evt.Request, evt.Attempt, evt.Check, evt.Snapshot = r.ID, ev.AttemptID, cs.Check, r.Snapshot
		evt.Data = map[string]any{"evidence": ev.ID, "identity": cs.Identity, "origin_finished_at": ev.FinishedAt, "lookup_ns": cl.LookupNs, "required": cs.Required}
		e.emit(evt)
		return
	}
	// Only cacheable checks are shared in flight. A non-cacheable check
	// always gets its own attempt, owned by exactly this request. A request
	// with fresh (cold) caches never joins an execution that uses warm ones.
	fresh := r.FreshCaches && hasProjectCache(def)
	if cs.Cacheable && !fresh && !cs.Fresh {
		if a, ok := e.live[cs.Identity]; ok {
			a.Consumers = append(a.Consumers, r.ID)
			cs.AttemptID, cs.Shared, cs.Disposition = a.ID, true, DispShared
			cs.Status = CheckQueued
			if a.State == AttemptRunning {
				cs.Status, cs.StartedAt = CheckRunning, a.StartedAt
			}
			e.persist(storage.Attempts, a.ID, a)
			se := e.sessEvent(events.VerificationShared, s)
			se.Request, se.Attempt, se.Check, se.Snapshot = r.ID, a.ID, cs.Check, r.Snapshot
			e.emit(se)
			return
		}
	}
	a := &Attempt{ID: ids.New("att"), Identity: cs.Identity, ProjectID: r.ProjectID, Check: def, ConfigDigest: r.ConfigDigest, Snapshot: r.Snapshot,
		Environment: env, State: AttemptQueued, Consumers: []string{r.ID}, Owner: r.SessionID, EnqueuedAt: time.Now().UTC(),
		Inputs: cs.Inputs, Mounts: cs.Mounts, Reusable: len(def.ReuseProblems()) == 0 && executor.ProfileReusable(env.Profile), Consumes: cs.Consumes, InputBytes: cs.InputBytes}
	if !cs.Cacheable || cs.Fresh {
		a.OwnerRequest = r.ID
	}
	cs.Disposition = DispExecuted
	a.LogPath = filepath.Join(e.o.Home, "logs", a.ID+".log")
	e.seq++
	a.seq = e.seq
	e.attempts[a.ID] = a
	if cs.Cacheable && !fresh && !cs.Fresh {
		e.live[cs.Identity] = a
	}
	e.queue = append(e.queue, a)
	cs.AttemptID, cs.Status = a.ID, CheckQueued
	e.persist(storage.Attempts, a.ID, a)
	qe := e.sessEvent(events.VerificationQueued, s)
	qe.Request, qe.Attempt, qe.Check, qe.Snapshot = r.ID, a.ID, cs.Check, r.Snapshot
	e.emit(qe)
}

// waitedOn reports whether a client is blocked on the request (background
// watchers do not count).
func (e *Engine) waitedOn(r *Request) bool {
	for _, w := range e.waits {
		if w.req == r && w.kind != WaitBackground {
			return true
		}
	}
	return false
}

// endRequest finishes a request early (cancel, supersede, interrupt): its
// unfinished checks detach from their attempts, and attempts left without
// consumers are cancelled.
func (e *Engine) endRequest(r *Request, state, reason string) { e.finishRequest(r, state, reason, nil) }

// finishRequest is endRequest; with orphans set, attempts left without
// consumers are collected for the caller to cancel instead (Submit, after the
// superseding request had the chance to adopt them).
func (e *Engine) finishRequest(r *Request, state, reason string, orphans *[]*Attempt) {
	if r.State != RequestActive {
		return
	}
	now := time.Now().UTC()
	outcome := evidence.Cancelled
	evType := events.VerificationCancelled
	switch state {
	case RequestSuperseded:
		outcome, evType = evidence.Superseded, events.VerificationSuperseded
	case RequestInterrupted:
		outcome = evidence.Interrupted
	}
	for _, cs := range r.Checks {
		if cs.Terminal() {
			continue
		}
		if a, ok := e.attempts[cs.AttemptID]; ok && cs.Status != CheckWaiting {
			a.removeConsumer(r.ID)
			if len(a.Consumers) == 0 && orphans == nil {
				e.cancelAttempt(a, reason)
			} else {
				if len(a.Consumers) == 0 {
					*orphans = append(*orphans, a)
				}
				e.persist(storage.Attempts, a.ID, a)
			}
		}
		cs.Status, cs.Reason, cs.FinishedAt = string(outcome), reason, now
		e.emit(events.Event{Type: evType, Project: r.ProjectID, Session: r.SessionID, Request: r.ID, Attempt: cs.AttemptID, Check: cs.Check, Snapshot: r.Snapshot, Data: map[string]any{"reason": reason}})
	}
	r.State, r.CompletedAt, r.Result = state, now, ResultIncomplete
	e.persist(storage.Requests, r.ID, r)
	e.releaseWaits()
	e.checkGates()
	e.releaseWatches()
}

// failFast (policy concurrency.fail_fast): once a required check of the
// request has failed, the request cannot pass, so its unfinished checks are
// cancelled, except checks with complete_on_failure (diagnostics the policy
// wants to finish). A cancelled check is never a pass; an execution another
// request also consumes keeps running for it (only this request detaches).
func (e *Engine) failFast(r *Request, cfg *config.Config) {
	failed := ""
	for _, cs := range r.Checks {
		if cs.Required && cs.Terminal() && evidence.Outcome(cs.Status).IsFailure() {
			failed = cs.Check
			break
		}
	}
	if failed == "" {
		return
	}
	now := time.Now().UTC()
	reason := "fail-fast: required check " + failed + " failed, so the request cannot pass"
	for _, cs := range r.Checks {
		if cs.Terminal() {
			continue
		}
		if def, ok := cfg.Check(cs.Check); ok && def.CompleteOnFailure {
			continue
		}
		if a, ok := e.attempts[cs.AttemptID]; ok && cs.Status != CheckWaiting {
			a.removeConsumer(r.ID)
			if len(a.Consumers) == 0 {
				e.cancelAttempt(a, reason)
			} else {
				e.persist(storage.Attempts, a.ID, a)
			}
		}
		cs.Status, cs.Reason, cs.FinishedAt = string(evidence.Cancelled), reason, now
		e.emit(events.Event{Type: events.VerificationCancelled, Project: r.ProjectID, Session: r.SessionID, Request: r.ID, Attempt: cs.AttemptID,
			Check: cs.Check, Snapshot: r.Snapshot, Data: map[string]any{"reason": reason, "fail_fast": true}})
	}
}

func (e *Engine) cancelAttempt(a *Attempt, reason string) {
	if e.live[a.Identity] == a {
		delete(e.live, a.Identity)
	}
	switch a.State {
	case AttemptQueued:
		for i, q := range e.queue {
			if q == a {
				e.queue = append(e.queue[:i], e.queue[i+1:]...)
				break
			}
		}
		a.State, a.FinishedAt, a.reason = AttemptCancelled, time.Now().UTC(), reason
		e.persist(storage.Attempts, a.ID, a)
	case AttemptRunning:
		a.reason = reason
		if a.cancel != nil {
			a.cancel()
		}
	}
}

// Cancel cancels a request. Shared executions continue for other consumers.
func (e *Engine) Cancel(id string) (*Request, error) {
	var out *Request
	var err error
	derr := e.do(func() {
		r, ok := e.requests[id]
		if !ok {
			err = ErrNotFound
			return
		}
		e.endRequest(r, RequestCancelled, "cancelled by user")
		e.dispatch()
		out = copyRequest(r)
	})
	if derr != nil {
		return nil, derr
	}
	return out, err
}

// Request returns a copy of a request.
func (e *Engine) Request(id string) (*Request, error) {
	var out *Request
	if err := e.do(func() {
		if r, ok := e.requests[id]; ok {
			out = copyRequest(r)
		}
	}); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrNotFound
	}
	return out, nil
}

// RequestFilter selects requests.
type RequestFilter struct {
	Session string
	State   string
	Offset  int
	Limit   int
}

// Requests lists requests, newest first.
func (e *Engine) Requests(f RequestFilter) []*Request {
	var out []*Request
	e.do(func() {
		for _, r := range e.requests {
			if (f.Session == "" || r.SessionID == f.Session) && (f.State == "" || r.State == f.State) {
				out = append(out, copyRequest(r))
			}
		}
	})
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return page(out, f.Offset, f.Limit)
}

// LogPath returns the execution log of a request's check.
func (e *Engine) LogPath(reqID, check string) (string, *CheckState, error) {
	var path string
	var cs *CheckState
	var err error
	if derr := e.do(func() {
		r, ok := e.requests[reqID]
		if !ok {
			err = ErrNotFound
			return
		}
		c := r.check(check)
		if c == nil {
			err = fmt.Errorf("%w: request has no check %q", ErrNotFound, check)
			return
		}
		cp := *c
		cs = &cp
		if a, ok := e.attempts[c.AttemptID]; ok {
			path = a.LogPath
		}
	}); derr != nil {
		return "", nil, derr
	}
	return path, cs, err
}

func copyRequest(r *Request) *Request {
	cp := *r
	cp.Checks = make([]*CheckState, len(r.Checks))
	for i, c := range r.Checks {
		cc := *c
		cp.Checks[i] = &cc
	}
	cp.PolicyChanges = append([]string(nil), r.PolicyChanges...)
	cp.OptionalFailed = append([]string(nil), r.OptionalFailed...)
	return &cp
}

// ---------- waiting ----------

// WaitInput declares that a client is blocked on results.
type WaitInput struct {
	Request string   `json:"request"`
	Checks  []string `json:"checks,omitempty"` // explicit checks; empty: required checks (or All)
	All     bool     `json:"all,omitempty"`    // wait for every check, including optional ones
	// Kind is declared (default), integration or background.
	Kind string `json:"kind,omitempty"`
	// Correlation is an optional client-supplied id (for example the
	// provider's turn or tool-use id) recorded with the wait events.
	Correlation string `json:"correlation,omitempty"`
}

// Wait blocks until the waited checks are resolved (or a required one
// fails), the request ends, or ctx ends. Ending ctx (timeout or client
// disconnect) never cancels the request.
func (e *Engine) Wait(ctx context.Context, in WaitInput) (WaitResult, error) {
	kind := in.Kind
	switch kind {
	case "":
		kind = WaitDeclared
	case WaitDeclared, WaitIntegration, WaitBackground:
	default:
		return WaitResult{}, fmt.Errorf("%w: unknown wait kind %q", ErrInvalid, in.Kind)
	}
	reply := make(chan WaitResult, 1)
	var w *waiter
	var err error
	derr := e.do(func() {
		r, ok := e.requests[in.Request]
		if !ok {
			err = ErrNotFound
			return
		}
		set := map[string]bool{}
		for _, c := range in.Checks {
			if r.check(c) == nil {
				err = fmt.Errorf("%w: request has no check %q", ErrInvalid, c)
				return
			}
			set[c] = true
		}
		e.seq++
		w = &waiter{id: e.seq, req: r, sess: e.sessions[r.SessionID], checks: set, all: in.All, kind: kind,
			correlation: cleanLabel(in.Correlation, ""), started: time.Now(), reply: reply}
		e.waits = append(e.waits, w)
		if w.sess != nil && kind != WaitBackground {
			ev := e.sessEvent(events.AgentWaitStarted, w.sess)
			ev.Request, ev.Snapshot = r.ID, r.Snapshot
			ev.Data = map[string]any{"checks": in.Checks, "kind": kind, "correlation": w.correlation}
			e.emit(ev)
		}
		e.releaseWaits()
		e.dispatch() // blocked work may now be preferred
	})
	if derr != nil {
		return WaitResult{}, derr
	}
	if err != nil {
		return WaitResult{}, err
	}
	select {
	case res := <-reply:
		// The reply may come from a later loop step: return it only once
		// that step is durable.
		if err := e.do(func() {}); err != nil {
			return WaitResult{}, err
		}
		return res, nil
	case <-ctx.Done():
		released := "timeout"
		if errors.Is(ctx.Err(), context.Canceled) {
			released = "disconnected"
		}
		var res WaitResult
		e.do(func() {
			if d, ok := e.removeWait(w, released); ok {
				res = WaitResult{Request: copyRequest(w.req), Released: released, Kind: w.kind, WaitedMs: d.Milliseconds()}
			}
		})
		if res.Request == nil { // released concurrently
			return <-reply, nil
		}
		return res, nil
	}
}

// waitChecks is the set a waiter waits for: explicit checks, else every
// check (All), else the required checks (every check if none is required).
func (e *Engine) waitChecks(w *waiter) []*CheckState {
	var out []*CheckState
	for _, c := range w.req.Checks {
		if len(w.checks) > 0 {
			if w.checks[c.Check] {
				out = append(out, c)
			}
		} else if w.all || c.Required {
			out = append(out, c)
		}
	}
	if len(out) == 0 && len(w.checks) == 0 {
		return w.req.Checks
	}
	return out
}

func (e *Engine) removeWait(w *waiter, released string) (time.Duration, bool) {
	for i, x := range e.waits {
		if x == w {
			e.waits = append(e.waits[:i], e.waits[i+1:]...)
			d := time.Since(w.started)
			if w.sess != nil && w.kind != WaitBackground {
				e.m.blocked.Add(w.kind, d.Seconds())
				ms := d.Milliseconds()
				w.sess.BlockedMs += ms
				if w.kind == WaitIntegration {
					w.sess.BlockedIntegrationMs += ms
				} else {
					w.sess.BlockedDeclaredMs += ms
				}
				e.persist(storage.Sessions, w.sess.ID, w.sess)
				ev := e.sessEvent(events.AgentWaitEnded, w.sess)
				ev.Request, ev.Snapshot = w.req.ID, w.req.Snapshot
				ev.Data = map[string]any{"released": released, "blocked_ms": ms, "kind": w.kind, "correlation": w.correlation}
				e.emit(ev)
			}
			return d, true
		}
	}
	return 0, false
}

func (e *Engine) releaseWaits() {
	for _, w := range append([]*waiter(nil), e.waits...) {
		released := ""
		switch {
		case w.req.State != RequestActive && w.req.State != RequestCompleted:
			released = "request_ended"
		default:
			all := true
			for _, c := range e.waitChecks(w) {
				if !c.Terminal() {
					all = false
				} else if evidence.Outcome(c.Status).IsFailure() && (c.Required || len(w.checks) > 0) {
					// Early release only for required (or explicitly
					// waited) failures: an optional failure never
					// interrupts a wait.
					released = "failure"
				}
			}
			if released == "" && all {
				released = "complete"
			}
		}
		if released != "" {
			if d, ok := e.removeWait(w, released); ok {
				w.reply <- WaitResult{Request: copyRequest(w.req), Released: released, Kind: w.kind, WaitedMs: d.Milliseconds()}
			}
		}
	}
}

// ---------- scheduling and execution ----------

func (e *Engine) projectLimit(projectID string) int {
	if _, c, err := e.approvedLocked(projectID); err == nil && c.MaxParallel() > 0 {
		return c.MaxParallel()
	}
	return 0
}

func (e *Engine) items() ([]scheduler.Item, []*Attempt) {
	type wv struct {
		started   time.Time
		remaining int64
	}
	wvals := map[*waiter]wv{}
	for _, w := range e.waits {
		if w.kind == WaitBackground {
			continue
		}
		var rem int64
		for _, c := range e.waitChecks(w) {
			if c.Status == CheckQueued || c.Status == CheckWaiting {
				rem += int64(e.expectedMs(w.req.ProjectID, c.Check))
			}
		}
		wvals[w] = wv{w.started, rem}
	}
	var items []scheduler.Item
	var atts []*Attempt
	e.newRound()
	for _, a := range e.queue {
		if lim := e.projectLimit(a.ProjectID); lim > 0 && e.runningBy[a.ProjectID] >= lim {
			continue
		}
		if !e.cacheFree(a) {
			continue // an exclusive cache instance is in use, or being pruned
		}
		if why := e.quotaHeld(a); why != "" {
			e.setWaiting(a, why) // a quota of its owner's scopes is full
			continue
		}
		owner := e.sessions[a.Owner]
		it := scheduler.Item{Seq: a.seq, Enqueued: a.EnqueuedAt, ExpectedMs: int64(e.expectedMs(a.ProjectID, a.Check.Name))}
		if owner != nil {
			it.Team, it.Developer, it.Session = owner.Team, owner.Developer, owner.ID
		}
		if it.Team == "" {
			it.Team = "default" // records from older versions may lack labels
		}
		if e.governed() {
			_, it.TeamWeight = e.o.Governance.TeamOf(a.ProjectID)
		}
		for _, w := range e.waits {
			if w.kind == WaitBackground || !a.hasConsumer(w.req.ID) || (len(w.checks) > 0 && !w.checks[a.Check.Name]) {
				continue
			}
			v := wvals[w]
			if !it.Blocked || v.remaining < it.WaitRemainingMs {
				it.Blocked, it.WaitRemainingMs, it.BlockedSince = true, v.remaining, v.started
				if w.sess != nil && w.sess.Team != "" {
					it.Team, it.Developer, it.Session = w.sess.Team, w.sess.Developer, w.sess.ID
				}
			}
		}
		items = append(items, it)
		atts = append(atts, a)
	}
	return items, atts
}

func (e *Engine) expectedMs(project, check string) float64 {
	if v, ok := e.expected[project+"/"+check]; ok {
		return v
	}
	return 10000
}

func (e *Engine) dispatch() {
	if e.failure() != nil {
		return // fail-stop: nothing more starts on speculative state
	}
	for e.running < e.o.MaxParallel && !e.stopping {
		t0 := time.Now()
		items, atts := e.items()
		if e.o.Runner != nil {
			items, atts = e.placeable(items, atts)
		}
		if len(items) == 0 {
			return
		}
		i, basis := scheduler.PickReason(e.o.Sched, items, e.usage, time.Now())
		e.schedNs += time.Since(t0).Nanoseconds()
		e.decisions++
		if i < 0 || i >= len(atts) {
			i, basis = 0, "fallback" // defensive: never stall the queue on a scheduler corner case
		}
		a := atts[i]
		if e.o.Runner != nil {
			// Global scheduling: the engine chose what runs next; the
			// runner reserves a compatible worker with capacity.
			j := e.jobOf(a)
			pl := e.o.Runner.Reserve(j)
			if !pl.OK && !pl.Never {
				e.setWaiting(a, pl.Reason)
				return // capacity changed since Fits; retried on the next capacity notification
			}
			j.Worker = pl.Worker
			a.job, a.placement, a.Worker, a.Waiting, a.Placement = j, pl, pl.Worker, "", pl.Reason
		}
		e.recordDecision(Decision{At: time.Now().UTC(), Attempt: a.ID, Check: a.Check.Name, Project: a.ProjectID, Session: items[i].Session,
			Team: items[i].Team, Developer: items[i].Developer, Basis: basis, Candidates: len(items), Held: len(e.queue) - len(items),
			QueueMs: time.Since(a.EnqueuedAt).Milliseconds(), Blocked: items[i].Blocked, Consumers: len(a.Consumers), Worker: a.Worker, Placement: a.Placement})
		a.basis = basis
		for k, q := range e.queue {
			if q == a {
				e.queue = append(e.queue[:k], e.queue[k+1:]...)
				break
			}
		}
		e.usage.Charge(items[i], float64(items[i].ExpectedMs))
		if basis == scheduler.BasisAged {
			e.usage.NoteAged(items[i].Team, time.Now())
		}
		a.charged, a.chargedItem = float64(items[i].ExpectedMs), items[i]
		e.start(a, items[i].Blocked)
	}
}

func (e *Engine) start(a *Attempt, blocked bool) {
	ctx, cancelCause := context.WithCancelCause(context.Background())
	// The cause tells a remote runner why (shutdown, supersession, cancel).
	// a.cancel is called on the loop only, so reading a.reason is safe there.
	cancel := func() { cancelCause(errors.New(cmp.Or(a.reason, "cancelled"))) }
	a.cancel, a.State, a.StartedAt = cancel, AttemptRunning, time.Now().UTC()
	e.m.queueSeconds.Observe(a.StartedAt.Sub(a.EnqueuedAt).Seconds())
	e.running++
	e.charge(a, +1)
	e.runningBy[a.ProjectID]++
	for _, rid := range a.Consumers {
		if r, ok := e.requests[rid]; ok {
			if cs := r.check(a.Check.Name); cs != nil && cs.AttemptID == a.ID {
				cs.Status, cs.StartedAt, cs.Worker, cs.Scheduling, cs.Placement = CheckRunning, a.StartedAt, a.Worker, "", a.Placement
				e.persist(storage.Requests, r.ID, r)
			}
		}
	}
	e.persist(storage.Attempts, a.ID, a)
	e.emit(events.Event{Type: events.VerificationStarted, Project: a.ProjectID, Session: a.Owner, Attempt: a.ID, Check: a.Check.Name, Snapshot: a.Snapshot,
		Data: map[string]any{"queue_ms": a.StartedAt.Sub(a.EnqueuedAt).Milliseconds(), "blocked": blocked, "consumers": len(a.Consumers), "basis": a.basis, "worker": a.Worker}})
	if e.o.Runner != nil {
		e.lockCaches(a, +1)
		j, pl := a.job, a.placement
		e.wg.Add(1)
		ready := e.durably()
		go func() {
			defer e.wg.Done()
			var xr execResult
			if err := <-ready; err != nil {
				// The attempt is not durable: it never starts.
				now := time.Now().UTC()
				xr.res = executor.Result{Outcome: evidence.Errored, ExitCode: -1, Reason: "not started: " + err.Error(), StartedAt: now, FinishedAt: now}
			} else if !pl.OK {
				now := time.Now().UTC()
				xr.res = executor.Result{Outcome: evidence.Errored, ExitCode: -1, Reason: pl.Reason, StartedAt: now, FinishedAt: now}
			} else {
				xr = remoteExec(e.o.Runner.Execute(ctx, j))
			}
			cancelCause(context.Canceled) // the execution ended (never reads a.reason off the loop)
			e.in <- func() { e.onDone(a, xr) }
		}()
		return
	}
	work := filepath.Join(e.o.Home, "work", a.ID)
	spec := executor.Spec{AttemptID: a.ID, Check: a.Check, Env: a.Environment, Workspace: filepath.Join(work, "workspace"), LogPath: a.LogPath, LogLimit: e.o.LogLimit, CacheDirs: map[string]string{},
		ScratchCaches: map[string]bool{}, ReadOnlyWorkspace: a.Check.Workspace == config.WorkspaceReadOnly}
	var project []CacheUse
	for i, u := range a.Mounts {
		switch {
		case u.Scope == config.ScopeProject && u.Instance != "" && e.cacheOverLimit:
			// Hard limit: project caches are full and nothing idle can
			// be evicted, so this execution gets an empty cache (recorded).
			a.Mounts[i].Degraded = "dependency caches are above --cache-max-mb and nothing idle can be removed: this execution used an empty cache"
			spec.CacheDirs[u.Name] = filepath.Join(work, "caches", u.Name)
			spec.ScratchCaches[u.Name] = true
		case u.Scope == config.ScopeProject && u.Instance != "":
			spec.CacheDirs[u.Name] = e.cacheDir(a.ProjectID, u)
			project = append(project, u)
		default:
			spec.CacheDirs[u.Name] = filepath.Join(work, "caches", u.Name)
			spec.ScratchCaches[u.Name] = true
		}
	}
	e.lockCaches(a, +1)
	var include func(string) bool
	if set := sourceSet(a.Check); len(set) > 0 {
		is := snapshot.NewInputSet(set)
		include = is.Match
	}
	e.wg.Add(1)
	ready := e.durably()
	go func() {
		defer e.wg.Done()
		if err := <-ready; err != nil {
			now := time.Now().UTC()
			cancelCause(context.Canceled)
			e.in <- func() {
				e.onDone(a, execResult{res: executor.Result{Outcome: evidence.Errored, ExitCode: -1, Reason: "not started: " + err.Error(), StartedAt: now, FinishedAt: now}})
			}
			return
		}
		e.touchCaches(a, project)
		xr := e.execute(ctx, a, work, spec, include)
		cancelCause(context.Canceled) // the execution ended (never reads a.reason off the loop)
		e.in <- func() { e.onDone(a, xr) }
	}()
}

// execResult is what a worker reports: the executor result and the
// outputs it published (recorded only if the attempt passed).
type execResult struct {
	res  executor.Result
	outs []publishedOutput
	// damaged: digests of consumed artifacts whose stored content failed
	// verification; results that published them are no longer reused.
	damaged []string
	// remote execution
	worker, assignment string
	generation         int
	transfer           *protocol.TransferStats
	placement          string
	ack                chan<- error // see RemoteResult.Ack
}

// execute materialises a private copy of the snapshot (only the declared
// inputs, if the check declares any) and the artifacts the check consumes
// (verified, mounted read-only), runs the check or the image build, and
// publishes the declared outputs of a passed execution.
func (e *Engine) execute(ctx context.Context, a *Attempt, work string, spec executor.Spec, include func(string) bool) execResult {
	defer os.RemoveAll(work)
	snap := a.Snapshot
	fail := func(err error) execResult {
		now := time.Now().UTC()
		return execResult{res: executor.Result{Outcome: evidence.Errored, ExitCode: -1, Reason: err.Error(), StartedAt: now, FinishedAt: now}}
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return fail(err)
	}
	for _, dir := range spec.CacheDirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fail(err)
		}
		// Mount only real directories Aheadloop created (never a symlink).
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			return fail(fmt.Errorf("cache directory %s is not a directory", dir))
		}
	}
	if err := e.o.Snapshots.Materialize(snap, spec.Workspace, include); err != nil {
		return fail(fmt.Errorf("materialize snapshot: %w", err))
	}
	if a.Check.IsImage() {
		return e.build(ctx, a, work, spec)
	}
	objs := e.o.Snapshots.Objects()
	for i, c := range a.Consumes {
		if c.Mount == "(image)" {
			spec.RunImage = c.LocalRef
			continue
		}
		if rel, ok := strings.CutPrefix(c.Mount, "/workspace/"); ok {
			if _, err := os.Lstat(filepath.Join(spec.Workspace, filepath.FromSlash(rel))); err == nil {
				return fail(fmt.Errorf("artifact %s.%s: the workspace already contains %s (exclude it from the snapshot or the check's inputs)", c.Producer, c.Output, rel))
			}
		}
		dst := filepath.Join(work, "artifacts", strconv.Itoa(i))
		if kindOf(c.Kind) == evidence.ArtifactFile {
			dst = filepath.Join(dst, path.Base(c.Mount))
		}
		if err := artifact.Materialize(objs, kindOf(c.Kind), c.ManifestObject, c.Digest, dst); err != nil {
			xr := fail(fmt.Errorf("artifact %s.%s: %w", c.Producer, c.Output, err))
			if errors.Is(err, artifact.ErrInvalid) {
				xr.damaged = []string{c.Digest}
			}
			return xr
		}
		spec.Mounts = append(spec.Mounts, executor.Mount{Source: dst, Target: c.Mount})
	}
	res := e.o.Executor.Run(ctx, spec)
	if res.Outcome != evidence.Passed || len(a.Check.Outputs) == 0 {
		return execResult{res: res}
	}
	var outs []publishedOutput
	for _, o := range a.Check.Outputs {
		p, err := e.publish(spec.Workspace, o, artifact.PublishOptions{VerifiedModules: a.Check.Verify == config.VerifyGoModules})
		if err != nil {
			res.Outcome, res.Reason = evidence.Errored, fmt.Sprintf("output %q: %v", o.Name, err)
			return execResult{res: res}
		}
		outs = append(outs, publishedOutput{name: o.Name, kind: p.Kind, digest: p.Digest, manifest: p.ManifestObject, path: o.Path,
			size: p.Size, newBytes: p.NewBytes, files: p.Files, platform: a.Environment.Platform})
	}
	return execResult{res: res, outs: outs}
}

// publish stores one output; when the object store is full it collects
// unreferenced content once and retries (outside the loop).
func (e *Engine) publish(dir string, o config.Output, opt artifact.PublishOptions) (artifact.Published, error) {
	p, err := artifact.PublishWith(e.o.Snapshots.Objects(), dir, o, opt)
	if errors.Is(err, cas.ErrCapacity) {
		e.collectObjects()
		p, err = artifact.PublishWith(e.o.Snapshots.Objects(), dir, o, opt)
	}
	return p, err
}

// build runs an image build on a private copy of the build context.
func (e *Engine) build(ctx context.Context, a *Attempt, work string, spec executor.Spec) execResult {
	b := a.Check.Build
	bs := executor.BuildSpec{AttemptID: a.ID, Check: a.Check, Context: filepath.Join(spec.Workspace, filepath.FromSlash(b.Context)),
		Tag: imageTag(a), LogPath: spec.LogPath, LogLimit: spec.LogLimit}
	if b.Output == config.ImageOutputOCI {
		bs.OCIDest = filepath.Join(work, "image.oci.tar")
	}
	br := e.o.Executor.Build(ctx, bs)
	if br.Outcome != evidence.Passed {
		return execResult{res: br.Result}
	}
	out := publishedOutput{name: "image", kind: evidence.ArtifactImage, digest: br.ImageID, platform: br.Platform, image: bs.Tag,
		builder: br.Builder, bases: br.BaseImages, identity: br.Identity, provenance: e.storeProvenance(br.Provenance)}
	if b.Output == config.ImageOutputOCI {
		p, err := e.publish(work, config.Output{Name: "image", Path: "image.oci.tar", MaxMB: config.MaxOutputMB}, artifact.PublishOptions{})
		if err != nil {
			br.Outcome, br.Reason = evidence.Errored, "OCI output: "+err.Error()
			return execResult{res: br.Result}
		}
		out.kind, out.digest, out.manifest, out.size, out.files, out.newBytes, out.image, out.path = evidence.ArtifactOCI, p.Digest, p.ManifestObject, p.Size, p.Files, p.NewBytes, "", "image.oci.tar"
	}
	return execResult{res: br.Result, outs: []publishedOutput{out}}
}

var tagUnsafe = regexp.MustCompile(`[^a-z0-9._-]+`)

// imageTag is the local tag of a built image (never pushed).
func imageTag(a *Attempt) string {
	clean := func(s string) string { return strings.Trim(tagUnsafe.ReplaceAllString(strings.ToLower(s), "-"), "-._") }
	return "aheadloop.local/" + clean(a.ProjectID) + "/" + clean(a.Check.Name) + ":" + a.ID
}

func (e *Engine) onDone(a *Attempt, xr execResult) {
	if xr.ack != nil {
		ack := xr.ack
		e.afterCommit(func(err error) { ack <- err })
	}
	res := xr.res
	for _, d := range xr.damaged {
		e.dropDamaged(a, d)
	}
	if !res.StartedAt.IsZero() && !res.FinishedAt.IsZero() {
		e.m.execSeconds.With(string(res.Outcome)).Observe(res.FinishedAt.Sub(res.StartedAt).Seconds())
	}
	e.running--
	e.charge(a, -1)
	// Fair-share accounting: the dispatch charged the expected
	// duration; correct it with the measured one, so estimates (10 s for an
	// unknown check) never skew the shares between teams.
	if a.chargedItem.Team != "" && !res.StartedAt.IsZero() && !res.FinishedAt.IsZero() {
		e.usage.Charge(a.chargedItem, float64(res.FinishedAt.Sub(res.StartedAt).Milliseconds())-a.charged)
		a.chargedItem = scheduler.Item{}
	}
	e.runningBy[a.ProjectID]--
	e.lockCaches(a, -1)
	if e.live[a.Identity] == a {
		delete(e.live, a.Identity)
	}
	a.FinishedAt = time.Now().UTC()
	switch {
	case a.reason == "daemon shutdown":
		a.State = AttemptInterrupted
		res.Outcome, res.Reason = evidence.Interrupted, "daemon shutdown"
	case res.Outcome == evidence.Cancelled:
		a.State = AttemptCancelled
	default:
		a.State = AttemptFinished
	}
	stored := res
	a.Result = &stored
	if xr.worker != "" {
		a.Worker, a.Assignment, a.Generation, a.Transfer = xr.worker, xr.assignment, xr.generation, xr.transfer
		if xr.placement != "" {
			a.Placement = xr.placement
		}
	}
	// Evidence is recorded for every attempt that ran; non-verdicts never
	// pass a gate. It names the originating session and, for non-cacheable
	// checks, the one request it may satisfy.
	ev := &evidence.Evidence{ID: ids.New("ev"), Identity: a.Identity, ProjectID: a.ProjectID, Check: a.Check.Name, CheckDigest: a.Check.Digest(),
		ConfigDigest: a.ConfigDigest, Snapshot: a.Snapshot, Environment: a.Environment, AttemptID: a.ID, RequestIDs: append([]string(nil), a.Consumers...),
		Session: a.Owner, NonCacheable: !a.Check.Cacheable(), Request: a.OwnerRequest, Inputs: a.Inputs, Reusable: a.Reusable,
		Outcome: res.Outcome, ExitCode: res.ExitCode, Reason: res.Reason, StartedAt: res.StartedAt, FinishedAt: res.FinishedAt, LogDigest: res.LogDigest, LogBytes: res.LogBytes,
		Worker: a.Worker, Assignment: a.Assignment, Generation: a.Generation}
	if res.Outcome == evidence.Passed {
		// Only a passed execution publishes artifacts; outputs stored by a
		// worker whose attempt then ended otherwise stay unreferenced.
		e.publishRecords(a, ev, xr.outs)
	}
	ev.Seal()
	e.addEvidence(ev)
	e.persist(storage.Evidence, ev.ID, ev)
	e.recordResult(a, ev)
	a.EvidenceID = ev.ID
	e.persist(storage.Attempts, a.ID, a)
	if res.Outcome.IsVerdict() {
		k := a.ProjectID + "/" + a.Check.Name
		ms := float64(res.FinishedAt.Sub(res.StartedAt).Milliseconds())
		if _, known := e.expected[k]; known {
			e.expected[k] = 0.7*e.expected[k] + 0.3*ms
		} else {
			// The first measurement replaces the 10 s prior: blending
			// with it kept estimates far too high for many runs and skewed
			// fair shares toward checks that happened to run first.
			e.expected[k] = ms
		}
	}
	evType := events.VerificationCompleted
	if res.Outcome.IsFailure() || res.Outcome == evidence.Errored {
		evType = events.VerificationFailed
	} else if res.Outcome == evidence.Cancelled {
		evType = events.VerificationCancelled
	}
	e.emit(events.Event{Type: evType, Project: a.ProjectID, Session: a.Owner, Attempt: a.ID, Check: a.Check.Name, Snapshot: a.Snapshot,
		Data: map[string]any{"outcome": res.Outcome, "exit_code": res.ExitCode, "reason": res.Reason, "duration_ms": res.FinishedAt.Sub(res.StartedAt).Milliseconds(), "consumers": len(a.Consumers), "evidence": ev.ID, "required": a.Check.Required}})
	tail := res.Tail
	if len(tail) > 4096 {
		tail = tail[len(tail)-4096:]
	}
	for _, rid := range a.Consumers {
		req, ok := e.requests[rid]
		if !ok {
			continue
		}
		cs := req.check(a.Check.Name)
		if cs == nil || cs.AttemptID != a.ID || cs.Terminal() {
			continue
		}
		cs.Status, cs.ExitCode, cs.Reason, cs.Tail, cs.EvidenceID = string(res.Outcome), res.ExitCode, res.Reason, tail, ev.ID
		cs.Outputs = append([]evidence.OutputRef(nil), ev.Outputs...)
		cs.Mounts = append([]CacheUse(nil), a.Mounts...)
		cs.Worker, cs.Assignment, cs.Generation, cs.Transfer, cs.Placement = a.Worker, a.Assignment, a.Generation, a.Transfer, a.Placement
		cs.Scheduling = "" // a finished check no longer waits (reassignment notices)
		cs.StartedAt, cs.FinishedAt, cs.DurationMs = res.StartedAt, res.FinishedAt, res.FinishedAt.Sub(res.StartedAt).Milliseconds()
		e.progress(req)
	}
	e.releaseWaits()
	e.checkGates()
	e.releaseWatches()
	e.dispatch()
	e.storagePressure(a)
}

// progress advances dependants and completes the request when all checks
// are terminal. The result covers required checks only.
func (e *Engine) progress(r *Request) {
	if r.State != RequestActive {
		return
	}
	var cfg *config.Config
	if rev := e.policies[r.PolicyRevision]; rev != nil {
		cfg, _ = rev.Config()
	}
	for changed := true; changed; {
		changed = false
		for _, cs := range r.Checks {
			if cs.Status != CheckWaiting {
				continue
			}
			var def config.Resolved
			if cfg != nil {
				def, _ = cfg.Check(cs.Check)
			}
			if cfg == nil || cs.Inputs == nil || def.Name == "" || def.Digest() != cs.CheckDigest || (cs.Identity != "" && cs.Inputs.Identity() != cs.Identity) {
				// Revisions are immutable, so this means the revision record
				// is missing or damaged: fail closed.
				cs.Status, cs.Reason = string(evidence.Skipped), "policy revision "+r.PolicyRevision+" is unavailable"
				changed = true
				continue
			}
			before := cs.Status
			e.advance(r, cs, def)
			if cs.Status != before {
				changed = true
			}
		}
	}
	if cfg != nil && cfg.Concurrency.FailFast {
		e.failFast(r, cfg)
	}
	done := true
	result := ResultPassed
	var optionalFailed []string
	for _, cs := range r.Checks {
		if !cs.Terminal() {
			done = false
			continue
		}
		o := evidence.Outcome(cs.Status)
		switch {
		case !cs.Required:
			if o != evidence.Passed {
				optionalFailed = append(optionalFailed, cs.Check)
			}
		case o.IsFailure():
			result = ResultFailed
		case o != evidence.Passed && result != ResultFailed:
			result = ResultIncomplete
		}
	}
	r.OptionalFailed = optionalFailed
	if done {
		r.State, r.CompletedAt, r.Result = RequestCompleted, time.Now().UTC(), result
	}
	e.persist(storage.Requests, r.ID, r)
	e.dispatch()
}

func betterEvidence(cur, ev *evidence.Evidence) bool {
	// A verdict is never displaced by a later non-verdict for the same identity.
	if cur == nil {
		return true
	}
	if ev.Outcome.IsVerdict() && !cur.Outcome.IsVerdict() {
		return true
	}
	if !ev.Outcome.IsVerdict() && cur.Outcome.IsVerdict() {
		return false
	}
	return !ev.FinishedAt.Before(cur.FinishedAt)
}

func (e *Engine) addEvidence(ev *evidence.Evidence) {
	e.evidence[ev.ID] = ev
	// Non-cacheable evidence is reachable only through the request that
	// produced it (CheckState.EvidenceID), never by identity.
	if !ev.NonCacheable && betterEvidence(e.byIdent[ev.Identity], ev) {
		e.byIdent[ev.Identity] = ev
	}
}

// ---------- status, shutdown ----------

// Status returns daemon counters.
func (e *Engine) Status() Status {
	st := Status{Version: e.o.Version, API: APIVersion, PID: os.Getpid(), StartedAt: e.started, Home: e.o.Home, MaxParallel: e.o.MaxParallel, MaxQueue: e.o.MaxQueue, Limits: e.o.Limits}
	e.do(func() {
		st.Running, st.Queued, st.Draining = e.running, len(e.queue), e.draining
		for _, s := range e.sessions {
			if s.State == SessionActive {
				st.ActiveSessions++
			}
		}
		for _, r := range e.requests {
			if r.State == RequestActive {
				st.ActiveRequests++
			}
		}
		if e.decisions > 0 {
			st.SchedulerNsAvg = float64(e.schedNs) / float64(e.decisions)
		}
	})
	return st
}

// Drain stops accepting new requests and sessions and waits (up to ctx) for
// active requests to finish. It returns the number still active when it
// gave up. Call Shutdown afterwards; whatever is still running then is
// interrupted, never reported as passed.
func (e *Engine) Drain(ctx context.Context) int {
	e.do(func() {
		e.draining = true
		for _, s := range e.sessions {
			e.stopChanges(s)
		}
	})
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		active := -1
		e.do(func() {
			active = 0
			for _, r := range e.requests {
				if r.State == RequestActive {
					active++
				}
			}
		})
		if active <= 0 {
			return max(active, 0)
		}
		select {
		case <-ctx.Done():
			return active
		case <-t.C:
		}
	}
}

// Shutdown stops accepting work, interrupts running executions (their
// results become "interrupted", never "passed"), releases waiters and waits
// for workers to exit.
func (e *Engine) Shutdown() {
	e.doLoop(func() {
		e.stopping = true
		e.flushResults()
		for _, s := range e.sessions {
			e.stopChanges(s)
		}
		for _, r := range e.requests {
			if r.State == RequestActive {
				for _, cs := range r.Checks {
					if a, ok := e.attempts[cs.AttemptID]; ok && a.State == AttemptRunning {
						a.reason = "daemon shutdown"
					}
				}
				e.endRequest(r, RequestInterrupted, "daemon shutdown")
			}
		}
		for _, a := range e.attempts {
			if a.State == AttemptRunning {
				a.reason = "daemon shutdown"
				a.cancel()
			}
		}
		for _, w := range e.waits {
			w.reply <- WaitResult{Request: copyRequest(w.req), Released: "request_ended", Kind: w.kind, WaitedMs: time.Since(w.started).Milliseconds()}
		}
		e.waits = nil
		for _, g := range e.gates {
			g.reply <- g.eval()
		}
		e.gates = nil
		for _, w := range e.watches {
			w.reply <- WatchResult{Status: WatchStopped}
		}
		e.watches = nil
	})
	select {
	case e.in <- func() {}:
	case <-e.stopped:
	}
	<-e.stopped
	e.wg.Wait()
	t := e.commitPending()
	e.endStep(t)
	t.Wait() // the loop has ended: its last changes are durable before returning
	e.pub.close()
}
