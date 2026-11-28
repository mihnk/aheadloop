package engine

// Read models for observability: projects, scheduler state with
// recorded decisions, and analytics computed only from retained records.
// They are snapshots taken on the loop and copied out; nothing here changes
// engine state.

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/policy"
)

// ---------- scheduling decisions ----------

// Decision is one recorded scheduling decision: why an execution started
// when it did. One is recorded per started execution, never per loop
// iteration.
type Decision struct {
	At         time.Time `json:"at"`
	Attempt    string    `json:"attempt"`
	Check      string    `json:"check"`
	Project    string    `json:"project"`
	Session    string    `json:"session"`
	Team       string    `json:"team,omitempty"`
	Developer  string    `json:"developer,omitempty"`
	Basis      string    `json:"basis"`      // scheduler.Basis*
	Candidates int       `json:"candidates"` // runnable items considered
	Held       int       `json:"held"`       // queued items held back by a project concurrency limit
	QueueMs    int64     `json:"queue_ms"`
	Blocked    bool      `json:"agent_waiting"`
	Consumers  int       `json:"consumers"`
	Worker     string    `json:"worker,omitempty"`    // the worker the runner reserved
	Placement  string    `json:"placement,omitempty"` // why that worker
}

// maxDecisions bounds the in-memory decision history (it is also recorded
// in the verification.started event, which survives restarts).
const maxDecisions = 200

func (e *Engine) recordDecision(d Decision) {
	e.recent = append(e.recent, d)
	if len(e.recent) > maxDecisions {
		e.recent = slices.Clone(e.recent[len(e.recent)-maxDecisions:])
	}
}

// ---------- scheduler view ----------

// QueueEntry is a queued execution.
type QueueEntry struct {
	Attempt      string    `json:"attempt"`
	Check        string    `json:"check"`
	Project      string    `json:"project"`
	Session      string    `json:"session"`
	Agent        string    `json:"agent,omitempty"`
	Team         string    `json:"team,omitempty"`
	Developer    string    `json:"developer,omitempty"`
	EnqueuedAt   time.Time `json:"enqueued_at"`
	AgeMs        int64     `json:"age_ms"`
	AgentWaiting bool      `json:"agent_waiting"`
	WaitKind     string    `json:"wait_kind,omitempty"` // declared | integration
	Cacheable    bool      `json:"cacheable"`
	Requests     []string  `json:"requests"`
	// HeldBy names a constraint that keeps the entry from running now.
	HeldBy string `json:"held_by,omitempty"` // project_limit | capacity | worker
	Aged   bool   `json:"aged"`              // past the starvation guard
	// Placement explains why no worker took it yet.
	Placement string `json:"placement,omitempty"`
}

// RunningEntry is an execution in progress.
type RunningEntry struct {
	Attempt      string    `json:"attempt"`
	Check        string    `json:"check"`
	Project      string    `json:"project"`
	Session      string    `json:"session"`
	StartedAt    time.Time `json:"started_at"`
	ElapsedMs    int64     `json:"elapsed_ms"`
	QueueMs      int64     `json:"queue_ms"`
	ExpectedMs   int64     `json:"expected_ms,omitempty"` // 0: no completed run to estimate from
	AgentWaiting bool      `json:"agent_waiting"`
	Cacheable    bool      `json:"cacheable"`
	Requests     []string  `json:"requests"`
	Worker       string    `json:"worker,omitempty"` // where it runs
}

// DependencyWait is a check waiting for its dependencies.
type DependencyWait struct {
	Request   string   `json:"request"`
	Session   string   `json:"session"`
	Check     string   `json:"check"`
	DependsOn []string `json:"depends_on"`
}

// Waiter is a client blocked (declared or integration-observed) on a request.
type Waiter struct {
	Session string    `json:"session"`
	Request string    `json:"request"`
	Kind    string    `json:"kind"`
	Since   time.Time `json:"since"`
}

// ProjectCapacity is the per-project concurrency state.
type ProjectCapacity struct {
	Project string `json:"project"`
	Running int    `json:"running"`
	Queued  int    `json:"queued"`
	Limit   int    `json:"limit"` // 0: no project limit
}

// SchedulerView is the scheduler's state at one instant.
type SchedulerView struct {
	At            time.Time         `json:"at"`
	Policy        string            `json:"policy"`
	MaxParallel   int               `json:"max_parallel"`
	Running       int               `json:"running"`
	MaxQueue      int               `json:"max_queue"`
	Queued        int               `json:"queued"`
	MaxQueueAgeMs int64             `json:"max_queue_age_ms"`
	Draining      bool              `json:"draining,omitempty"`
	Projects      []ProjectCapacity `json:"projects"`
	Queue         []QueueEntry      `json:"queue"`
	Active        []RunningEntry    `json:"running_executions"`
	Dependencies  []DependencyWait  `json:"dependency_waits"`
	Waiters       []Waiter          `json:"waiters"`
	// Decisions are the most recent first; recorded since the daemon started.
	Decisions      []Decision `json:"decisions"`
	DecisionsSince time.Time  `json:"decisions_since"`
}

const maxViewItems = 200

// Scheduler returns the scheduler state (bounded lists).
func (e *Engine) Scheduler() (*SchedulerView, error) {
	v := &SchedulerView{}
	err := e.do(func() {
		now := time.Now().UTC()
		v.At, v.Policy, v.MaxParallel, v.Running, v.MaxQueue, v.Queued = now, string(e.o.Sched.Kind), e.o.MaxParallel, e.running, e.o.MaxQueue, len(e.queue)
		v.MaxQueueAgeMs, v.Draining, v.DecisionsSince = e.o.Sched.MaxQueueAge.Milliseconds(), e.draining, e.started
		waitOf := map[string]*waiter{} // request -> a blocking waiter
		for _, w := range e.waits {
			if w.kind == WaitBackground {
				continue
			}
			if len(v.Waiters) < maxViewItems {
				v.Waiters = append(v.Waiters, Waiter{Session: w.req.SessionID, Request: w.req.ID, Kind: w.kind, Since: w.started})
			}
			if _, ok := waitOf[w.req.ID]; !ok {
				waitOf[w.req.ID] = w
			}
		}
		blocked := func(a *Attempt) (bool, string) {
			for _, rid := range a.Consumers {
				if w, ok := waitOf[rid]; ok {
					return true, w.kind
				}
			}
			return false, ""
		}
		queued := map[string]int{}
		for _, a := range e.queue {
			queued[a.ProjectID]++
			if len(v.Queue) >= maxViewItems {
				continue
			}
			q := QueueEntry{Attempt: a.ID, Check: a.Check.Name, Project: a.ProjectID, Session: a.Owner, EnqueuedAt: a.EnqueuedAt,
				AgeMs: now.Sub(a.EnqueuedAt).Milliseconds(), Cacheable: a.Check.Cacheable(), Requests: slices.Clone(a.Consumers)}
			q.AgentWaiting, q.WaitKind = blocked(a)
			if s := e.sessions[a.Owner]; s != nil {
				q.Agent, q.Team, q.Developer = s.Agent, s.Team, s.Developer
			}
			if lim := e.projectLimit(a.ProjectID); lim > 0 && e.runningBy[a.ProjectID] >= lim {
				q.HeldBy = "project_limit"
			} else if e.running >= e.o.MaxParallel {
				q.HeldBy = "capacity"
			} else if a.Waiting != "" {
				q.HeldBy, q.Placement = "worker", a.Waiting // no compatible worker with capacity
			}
			q.Aged = e.o.Sched.MaxQueueAge > 0 && now.Sub(a.EnqueuedAt) >= e.o.Sched.MaxQueueAge
			v.Queue = append(v.Queue, q)
		}
		projects := map[string]bool{}
		for _, a := range e.attempts {
			if a.State != AttemptRunning {
				continue
			}
			projects[a.ProjectID] = true
			if len(v.Active) >= maxViewItems {
				continue
			}
			r := RunningEntry{Attempt: a.ID, Check: a.Check.Name, Project: a.ProjectID, Session: a.Owner, StartedAt: a.StartedAt,
				ElapsedMs: now.Sub(a.StartedAt).Milliseconds(), QueueMs: a.StartedAt.Sub(a.EnqueuedAt).Milliseconds(),
				Cacheable: a.Check.Cacheable(), Requests: slices.Clone(a.Consumers), Worker: a.Worker}
			if _, ok := e.expected[a.ProjectID+"/"+a.Check.Name]; ok {
				r.ExpectedMs = int64(e.expectedMs(a.ProjectID, a.Check.Name))
			}
			r.AgentWaiting, _ = blocked(a)
			v.Active = append(v.Active, r)
		}
		for p := range queued {
			projects[p] = true
		}
		for p := range projects {
			v.Projects = append(v.Projects, ProjectCapacity{Project: p, Running: e.runningBy[p], Queued: queued[p], Limit: e.projectLimit(p)})
		}
		for _, r := range e.requests {
			if r.State != RequestActive {
				continue
			}
			for _, c := range r.Checks {
				if c.Status == CheckWaiting && len(v.Dependencies) < maxViewItems {
					v.Dependencies = append(v.Dependencies, DependencyWait{Request: r.ID, Session: r.SessionID, Check: c.Check, DependsOn: slices.Clone(c.DependsOn)})
				}
			}
		}
		for i := len(e.recent) - 1; i >= 0 && len(v.Decisions) < 50; i-- {
			v.Decisions = append(v.Decisions, e.recent[i])
		}
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(v.Projects, func(i, j int) bool { return v.Projects[i].Project < v.Projects[j].Project })
	sort.Slice(v.Queue, func(i, j int) bool { return v.Queue[i].EnqueuedAt.Before(v.Queue[j].EnqueuedAt) })
	sort.Slice(v.Active, func(i, j int) bool { return v.Active[i].StartedAt.Before(v.Active[j].StartedAt) })
	return v, nil
}

// ---------- projects ----------

// ProjectView summarises one project.
type ProjectView struct {
	ID             string    `json:"id"`
	Approved       string    `json:"approved,omitempty"`
	ApprovedAt     time.Time `json:"approved_at,omitzero"`
	Approvals      int       `json:"approvals"`
	Sessions       int       `json:"sessions"`
	ActiveSessions int       `json:"active_sessions"`
	LastActivity   time.Time `json:"last_activity,omitzero"`
	// Workspaces seen in sessions of this project, most recent first.
	Workspaces []string `json:"workspaces"`
}

// PolicyCheck is one check of an approved revision.
type PolicyCheck struct {
	Name      string   `json:"name"`
	Run       []string `json:"run"`
	Image     string   `json:"image"`
	DependsOn []string `json:"depends_on,omitempty"`
	Required  bool     `json:"required"`
	Cacheable bool     `json:"cacheable"`
	Network   string   `json:"network"`
	Timeout   int      `json:"timeout_seconds"`
	CPUs      float64  `json:"cpus"`
	MemoryMB  int      `json:"memory_mb"`
	// reuse mode, declared inputs, caches and, for checks that opt
	// into result reuse, nothing in ReuseProblems (validated on approval).
	Reuse    string     `json:"reuse"`
	Inputs   []string   `json:"inputs,omitempty"`
	Caches   []CacheUse `json:"caches,omitempty"`
	Reusable bool       `json:"reusable"`
}

// ProjectDetail is a project with its approved policy and history.
type ProjectDetail struct {
	ProjectView
	Revision  *policy.Revision  `json:"revision,omitempty"`
	Checks    []PolicyCheck     `json:"checks"`
	History   []policy.Approval `json:"history"`
	Revisions []string          `json:"revisions"` // stored revisions of the project
}

// Projects lists projects known from policies and sessions.
func (e *Engine) Projects() ([]ProjectView, error) {
	var out []ProjectView
	err := e.do(func() {
		for _, id := range e.projectIDs() {
			out = append(out, e.projectView(id))
		}
	})
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastActivity.Equal(out[j].LastActivity) {
			return out[i].LastActivity.After(out[j].LastActivity)
		}
		return out[i].ID < out[j].ID
	})
	return out, err
}

// Project returns one project.
func (e *Engine) Project(id string) (*ProjectDetail, error) {
	var d *ProjectDetail
	err := e.do(func() {
		if !slices.Contains(e.projectIDs(), id) {
			return
		}
		d = &ProjectDetail{ProjectView: e.projectView(id), Checks: []PolicyCheck{}}
		if p := e.projects[id]; p != nil {
			d.History = slices.Clone(p.History)
			slices.Reverse(d.History) // newest first
		}
		if rev, cfg, err := e.approvedLocked(id); err == nil {
			cp := *rev
			d.Revision = &cp
			d.Checks = policyChecks(cfg)
		}
		for rid, r := range e.policies {
			if r.ProjectID == id {
				d.Revisions = append(d.Revisions, rid)
			}
		}
		sort.Strings(d.Revisions)
	})
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, ErrNotFound
	}
	return d, nil
}

func policyChecks(cfg *config.Config) []PolicyCheck {
	var out []PolicyCheck
	for _, c := range cfg.Resolve() {
		out = append(out, PolicyCheck{Name: c.Name, Run: slices.Clone(c.Run), Image: c.Image, DependsOn: slices.Clone(c.DependsOn),
			Required: c.Required, Cacheable: c.Cacheable(), Network: c.Network, Timeout: c.TimeoutSeconds, CPUs: c.CPUs, MemoryMB: c.MemoryMB,
			Reuse: c.Reuse, Inputs: slices.Clone(c.Inputs), Caches: policyCaches(c), Reusable: len(c.ReuseProblems()) == 0})
	}
	return out
}

func (e *Engine) projectIDs() []string {
	seen := map[string]bool{}
	for id := range e.projects {
		seen[id] = true
	}
	for _, s := range e.sessions {
		seen[s.ProjectID] = true
	}
	var ids []string
	for id := range seen {
		if id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func (e *Engine) projectView(id string) ProjectView {
	v := ProjectView{ID: id, Workspaces: []string{}}
	if p := e.projects[id]; p != nil {
		v.Approved, v.Approvals = p.Approved, len(p.History)
		if n := len(p.History); n > 0 {
			v.ApprovedAt = p.History[n-1].At
		}
	}
	type ws struct {
		path string
		at   time.Time
	}
	var seen []ws
	for _, s := range e.sessions {
		if s.ProjectID != id {
			continue
		}
		v.Sessions++
		if s.State == SessionActive {
			v.ActiveSessions++
		}
		at := s.CreatedAt
		if s.EndedAt.After(at) {
			at = s.EndedAt
		}
		if at.After(v.LastActivity) {
			v.LastActivity = at
		}
		i := slices.IndexFunc(seen, func(w ws) bool { return w.path == s.Workspace })
		if i < 0 {
			seen = append(seen, ws{s.Workspace, at})
		} else if at.After(seen[i].at) {
			seen[i].at = at
		}
	}
	sort.Slice(seen, func(i, j int) bool { return seen[i].at.After(seen[j].at) })
	for i, w := range seen {
		if i == 20 {
			break
		}
		v.Workspaces = append(v.Workspaces, w.path)
	}
	return v
}

func policyCaches(c config.Resolved) []CacheUse {
	var out []CacheUse
	for _, k := range c.Caches {
		out = append(out, CacheUse{Name: k.Name, Path: k.Path, Scope: k.Scope, Writers: k.Writers, ReadOnly: k.ReadOnly, MaxMB: k.MaxMB})
	}
	return out
}

// ---------- analytics ----------

// Dist summarises measured durations. All fields are null when Count is 0:
// no measurement is not a zero measurement.
type Dist struct {
	Count int    `json:"count"`
	P50   *int64 `json:"p50_ms"`
	P90   *int64 `json:"p90_ms"`
	Max   *int64 `json:"max_ms"`
	Sum   *int64 `json:"sum_ms"`
}

func dist(ms []int64) Dist {
	d := Dist{Count: len(ms)}
	if len(ms) == 0 {
		return d
	}
	slices.Sort(ms)
	p := func(q float64) *int64 { v := ms[int(q*float64(len(ms)-1)+0.5)]; return &v }
	var sum int64
	for _, m := range ms {
		sum += m
	}
	d.P50, d.P90, d.Max, d.Sum = p(0.5), p(0.9), &ms[len(ms)-1], &sum
	return d
}

// Measure summarises measured values in a stated unit (null when Count is 0).
type Measure struct {
	Unit  string   `json:"unit"`
	Count int      `json:"count"`
	P50   *float64 `json:"p50"`
	P90   *float64 `json:"p90"`
	Max   *float64 `json:"max"`
}

func measure(unit string, xs []float64) Measure {
	m := Measure{Unit: unit, Count: len(xs)}
	if len(xs) == 0 {
		return m
	}
	slices.Sort(xs)
	p := func(q float64) *float64 { v := xs[int(q*float64(len(xs)-1)+0.5)]; return &v }
	m.P50, m.P90, m.Max = p(0.5), p(0.9), &xs[len(xs)-1]
	return m
}

// CacheAnalytics are measured cache and incremental-verification counts
// over the retained requests.
type CacheAnalytics struct {
	// Result-cache lookups of reuse-eligible checks: hits + misses + rejected
	// (bypassed lookups are counted separately).
	Lookups       int `json:"lookups"`
	Hits          int `json:"hits"` // check results reused without an execution
	Misses        int `json:"misses"`
	Rejected      int `json:"rejected"` // stored results that failed validation
	Bypassed      int `json:"bypassed"` // --no-reuse
	Ineligible    int `json:"ineligible"`
	NotApplicable int `json:"not_applicable"` // reuse "none"
	// Invalidations: misses where an earlier stored result of the same check
	// had a different identity (its inputs changed).
	Invalidations int `json:"invalidations"`
	// ReuseRate = hits / lookups; null without eligible lookups.
	ReuseRate   *float64       `json:"reuse_rate"`
	MissReasons map[string]int `json:"miss_reasons"`
	// Dispositions of terminal check results: executed, shared, reused.
	Dispositions map[string]int `json:"dispositions"`
	// Incremental: checks whose inputs were unchanged since the session's
	// previous request, and checks whose inputs changed.
	InputsUnchanged     int     `json:"inputs_unchanged"`
	InputsChanged       int     `json:"inputs_changed"`
	IncrementalRequests int     `json:"incremental_requests"` // requests with declared-input checks
	LookupOverhead      Measure `json:"lookup_overhead"`      // microseconds per lookup (measured on the loop)
	CaptureOverhead     Measure `json:"capture_overhead"`     // milliseconds per snapshot capture
	CapturedBytes       int64   `json:"captured_new_bytes"`   // content newly written to the object store
	Entries             int     `json:"result_entries"`
	// Storage is the last measured storage of all cache layers (null until
	// `aheadloop cache status` or a prune measured it).
	Storage *CacheStorage `json:"storage"`
}

// Unavailable names a metric Aheadloop does not compute, and why.
type Unavailable struct {
	Metric string `json:"metric"`
	Reason string `json:"reason"`
}

// Analytics are computed only from records the daemon retains. See
// docs/architecture/METRIC_DEFINITIONS.md for the semantics of every field.
type Analytics struct {
	GeneratedAt time.Time `json:"generated_at"`
	// Window: the retained records (Retention and MaxRequests bound them).
	Since         time.Time `json:"since,omitzero"`
	RetentionDays int       `json:"retention_days"`

	Requests struct {
		Total      int            `json:"total"`
		ByState    map[string]int `json:"by_state"`
		ByResult   map[string]int `json:"by_result"`
		ByTrigger  map[string]int `json:"by_trigger"`
		Superseded int            `json:"superseded"`
	} `json:"requests"`
	Executions struct {
		Total       int `json:"total"` // attempts: physical executions
		Finished    int `json:"finished"`
		Cancelled   int `json:"cancelled"`
		Interrupted int `json:"interrupted"`
		Running     int `json:"running"`
		Queued      int `json:"queued"`
		// Deduplicated: check results delivered by joining an execution
		// already in flight for another request (not a separate execution).
		Deduplicated int `json:"deduplicated"`
	} `json:"executions"`
	Checks struct {
		Completed  int            `json:"completed"` // terminal check results in requests
		ByOutcome  map[string]int `json:"by_outcome"`
		Failed     int            `json:"failed"` // failed + timed_out
		NoVerdict  int            `json:"no_verdict"`
		Superseded int            `json:"superseded"`
	} `json:"checks"`
	QueueLatency    Dist `json:"queue_latency"`
	ExecutionTime   Dist `json:"execution_duration"`
	FirstFeedback   Dist `json:"time_to_first_feedback"`
	DeclaredBlocked struct {
		TotalMs  int64 `json:"total_ms"`
		Sessions int   `json:"sessions"` // sessions with at least one declared wait
	} `json:"declared_blocked"`
	IntegrationBlocked struct {
		TotalMs  int64 `json:"total_ms"`
		Sessions int   `json:"sessions"` // sessions instrumented by an integration
	} `json:"integration_blocked"`
	Sessions struct {
		Total          int            `json:"total"`
		Active         int            `json:"active"`
		ByProvider     map[string]int `json:"by_provider"`
		Instrumentaton map[string]int `json:"by_instrumentation"`
	} `json:"sessions"`
	Completions struct {
		ByGate      map[string]int `json:"by_gate"` // latest completion boundary per session
		Blocked     int            `json:"blocked"`
		NotObserved int            `json:"sessions_without_completion"`
	} `json:"completions"`
	GateEvaluations struct {
		ByState map[string]int `json:"by_state"`
		// Within the retained event window only.
		WindowEvents int       `json:"window_events"`
		WindowSince  time.Time `json:"window_since,omitzero"`
	} `json:"gate_evaluations"`
	Occupancy struct {
		Running     int `json:"running"`
		MaxParallel int `json:"max_parallel"`
		// BusyMsLastHour: execution time overlapping the last hour (measured).
		BusyMsLastHour int64 `json:"busy_ms_last_hour"`
	} `json:"occupancy"`
	Cache       CacheAnalytics `json:"cache"`
	Unavailable []Unavailable  `json:"unavailable"`
	Scope       string         `json:"scope"` // all | projects
	Transfer    struct {
		Assignments      int            `json:"assignments"` // remote executions with measured transfer
		BytesDownloaded  int64          `json:"bytes_downloaded"`
		BytesUploaded    int64          `json:"bytes_uploaded"`
		ObjectsFetched   int            `json:"objects_fetched"`
		ObjectsReused    int            `json:"objects_reused"`
		TreesReused      int            `json:"trees_reused"`
		MaterializeModes map[string]int `json:"materialize_modes"`
	} `json:"transfer"`
	// Remote assignment metrics (server, filtered like the rest).
	Remote any `json:"remote,omitempty"`
	// Organization (central server): quotas, consumption, refusals,
	// pools and active developers of the scopes the caller may see.
	Organization any `json:"organization,omitempty"`
}

// Analytics computes the measured analytics.
func (e *Engine) Analytics() (*Analytics, error) { return e.AnalyticsFor(nil) }

// AnalyticsFor computes analytics over the projects allow accepts (nil:
// every project). Project-scoped analytics never include other projects'
// records, events, cache entries or global capacity.
func (e *Engine) AnalyticsFor(allow func(project string) bool) (*Analytics, error) {
	ok := func(p string) bool { return allow == nil || allow(p) }
	a := &Analytics{}
	if allow != nil {
		a.Scope = "projects"
	} else {
		a.Scope = "all"
	}
	a.Requests.ByState, a.Requests.ByResult, a.Requests.ByTrigger = map[string]int{}, map[string]int{}, map[string]int{}
	a.Checks.ByOutcome = map[string]int{}
	a.Sessions.ByProvider, a.Sessions.Instrumentaton = map[string]int{}, map[string]int{}
	a.Completions.ByGate, a.GateEvaluations.ByState = map[string]int{}, map[string]int{}
	var queue, exec, first []int64
	var lookupUs, captureMs []float64
	ca := &a.Cache
	ca.MissReasons, ca.Dispositions = map[string]int{}, map[string]int{}
	a.Transfer.MaterializeModes = map[string]int{}
	err := e.do(func() {
		now := time.Now().UTC()
		a.GeneratedAt, a.RetentionDays = now, int(e.o.Retention.Hours()/24)
		since := func(t time.Time) {
			if !t.IsZero() && (a.Since.IsZero() || t.Before(a.Since)) {
				a.Since = t
			}
		}
		for _, r := range e.requests {
			if !ok(r.ProjectID) {
				continue
			}
			since(r.CreatedAt)
			a.Requests.Total++
			a.Requests.ByState[r.State]++
			if r.Result != "" {
				a.Requests.ByResult[r.Result]++
			}
			a.Requests.ByTrigger[r.Trigger]++
			if r.State == RequestSuperseded {
				a.Requests.Superseded++
			}
			if r.Mode == "incremental" {
				ca.IncrementalRequests++
			}
			if r.CaptureMs > 0 {
				captureMs = append(captureMs, r.CaptureMs)
			}
			ca.CapturedBytes += r.NewBytes
			var firstAt time.Time
			for _, c := range r.Checks {
				if c.Shared {
					a.Executions.Deduplicated++
				}
				if c.Change != nil {
					if c.Change.Unchanged {
						ca.InputsUnchanged++
					} else {
						ca.InputsChanged++
					}
				}
				if cl := c.Cache; cl != nil {
					switch cl.Status {
					case CacheHit:
						ca.Lookups++
						ca.Hits++
					case CacheMiss:
						ca.Lookups++
						ca.Misses++
						switch {
						case len(cl.Changed) > 0:
							ca.Invalidations++
							ca.MissReasons["invalidated (inputs changed)"]++
						case strings.HasPrefix(cl.Reason, "no reusable result"):
							ca.MissReasons["last execution did not pass"]++
						default:
							ca.MissReasons["no stored result"]++
						}
					case CacheRejected:
						ca.Lookups++
						ca.Rejected++
						ca.MissReasons["stored result rejected"]++
					case CacheBypassed:
						ca.Bypassed++
					case CacheIneligible:
						ca.Ineligible++
					case CacheNotApplicable:
						ca.NotApplicable++
					}
					if cl.Status == CacheHit || cl.Status == CacheMiss || cl.Status == CacheRejected {
						lookupUs = append(lookupUs, float64(cl.LookupNs)/1000)
					}
				}
				if c.Terminal() && c.Disposition != "" {
					ca.Dispositions[c.Disposition]++
				}
				if !c.Terminal() {
					continue
				}
				a.Checks.Completed++
				o := evidence.Outcome(c.Status)
				a.Checks.ByOutcome[c.Status]++
				switch {
				case o.IsFailure():
					a.Checks.Failed++
				case o == evidence.Superseded:
					a.Checks.Superseded++
				case !o.IsVerdict():
					a.Checks.NoVerdict++
				}
				if c.Required && o.IsFailure() && !c.FinishedAt.IsZero() && (firstAt.IsZero() || c.FinishedAt.Before(firstAt)) {
					firstAt = c.FinishedAt
				}
			}
			// First meaningful feedback: the first required failure, or the
			// moment all required checks passed. Incomplete requests have none.
			if firstAt.IsZero() && r.State == RequestCompleted && r.Result == ResultPassed {
				firstAt = r.CompletedAt
			}
			if !firstAt.IsZero() && (r.Result == ResultFailed || r.Result == ResultPassed || r.State == RequestActive) {
				first = append(first, firstAt.Sub(r.CreatedAt).Milliseconds())
			}
		}
		hour := now.Add(-time.Hour)
		for _, at := range e.attempts {
			if !ok(at.ProjectID) {
				continue
			}
			since(at.EnqueuedAt)
			a.Executions.Total++
			if at.State == AttemptRunning {
				a.Occupancy.Running++
			}
			if t := at.Transfer; t != nil {
				a.Transfer.Assignments++
				a.Transfer.BytesDownloaded += t.BytesDownloaded
				a.Transfer.BytesUploaded += t.BytesUploaded
				a.Transfer.ObjectsFetched += t.ObjectsFetched
				a.Transfer.ObjectsReused += t.ObjectsReused
				if t.TreeReused {
					a.Transfer.TreesReused++
				}
				a.Transfer.MaterializeModes[t.MaterializeMode]++
			}
			switch at.State {
			case AttemptFinished:
				a.Executions.Finished++
			case AttemptCancelled:
				a.Executions.Cancelled++
			case AttemptInterrupted:
				a.Executions.Interrupted++
			case AttemptRunning:
				a.Executions.Running++
			case AttemptQueued:
				a.Executions.Queued++
			}
			if !at.StartedAt.IsZero() {
				queue = append(queue, at.StartedAt.Sub(at.EnqueuedAt).Milliseconds())
				end := at.FinishedAt
				if end.IsZero() {
					end = now
				}
				if s := maxTime(at.StartedAt, hour); end.After(s) {
					a.Occupancy.BusyMsLastHour += end.Sub(s).Milliseconds()
				}
			}
			if at.Result != nil && at.Result.Outcome.IsVerdict() && !at.Result.StartedAt.IsZero() {
				exec = append(exec, at.Result.FinishedAt.Sub(at.Result.StartedAt).Milliseconds())
			}
		}
		for _, s := range e.sessions {
			if !ok(s.ProjectID) {
				continue
			}
			since(s.CreatedAt)
			a.Sessions.Total++
			if s.State == SessionActive {
				a.Sessions.Active++
			}
			p := s.Provider
			if p == "" {
				p = "manual"
			}
			a.Sessions.ByProvider[p]++
			a.Sessions.Instrumentaton[s.Instrumentation]++
			a.DeclaredBlocked.TotalMs += s.BlockedDeclaredMs
			if s.BlockedDeclaredMs > 0 {
				a.DeclaredBlocked.Sessions++
			}
			if s.Instrumentation == InstrIntegration {
				a.IntegrationBlocked.TotalMs += s.BlockedIntegrationMs
				a.IntegrationBlocked.Sessions++
			}
			if s.Completion == nil {
				a.Completions.NotObserved++
			} else {
				a.Completions.ByGate[s.Completion.Gate]++
				if s.Completion.Decision == DecisionBlock {
					a.Completions.Blocked++
				}
			}
		}
		if allow == nil {
			// Global infrastructure numbers: only for all-project identities.
			a.Occupancy.Running, a.Occupancy.MaxParallel = e.running, e.o.MaxParallel
			ca.Entries = len(e.results)
			if e.cacheStat != nil {
				cp := *e.cacheStat
				ca.Storage = &cp
			}
		} else {
			for _, r := range e.results {
				if ok(r.ProjectID) {
					ca.Entries++
				}
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if e.o.Events != nil {
		page := e.o.Events.Recent(5000, func(ev events.Event) bool { return ev.Type == events.GateEvaluated && ok(ev.Project) })
		for _, ev := range page {
			a.GateEvaluations.WindowEvents++
			if s := fmt.Sprint(ev.Data["state"]); s != "" && s != "<nil>" {
				a.GateEvaluations.ByState[s]++
			}
			if a.GateEvaluations.WindowSince.IsZero() || ev.Time.Before(a.GateEvaluations.WindowSince) {
				a.GateEvaluations.WindowSince = ev.Time
			}
		}
	}
	a.QueueLatency, a.ExecutionTime, a.FirstFeedback = dist(queue), dist(exec), dist(first)
	ca.LookupOverhead, ca.CaptureOverhead = measure("us", lookupUs), measure("ms", captureMs)
	if ca.Lookups > 0 {
		r := float64(ca.Hits) / float64(ca.Lookups)
		ca.ReuseRate = &r
	}
	a.Unavailable = []Unavailable{
		{"avoided_compute_cost", "Aheadloop does not know what an execution would have cost elsewhere; a deduplicated execution is not a proven saving."},
		{"avoided_execution_time", "a reused result did not run, so how long it would have taken now is unknown; the origin execution's duration is shown as provenance, not as time saved."},
		{"verified_task_throughput", "agent task boundaries are not recorded; requests and sessions are not tasks."},
		{"human_productivity", "agent durations say nothing about developer time saved."},
		{"total_blocked_time", "only declared and integration-observed waits are measured; other blocked time is unknown, not zero."},
		{"baseline_comparison", "there is no pre-adoption baseline."},
	}
	if allow != nil {
		a.Unavailable = append(a.Unavailable, Unavailable{"global_capacity", "server-wide capacity, storage and other projects are not shown to project-scoped identities."})
	}
	return a, nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// ---------- session list (one pass) ----------

// SessionItem is a session with its current activity. BlockedNow is set
// while a declared or integration-observed wait is open; without one the
// agent's activity is unknown (not "idle").
type SessionItem struct {
	Session        *Session `json:"session"`
	Kind           string   `json:"session_kind"` // developer | agent | ci (SessionKind)
	BlockedNow     *Waiter  `json:"blocked_now,omitempty"`
	ActiveRequests int      `json:"active_requests"`
	LastRequest    *Request `json:"last_request,omitempty"` // check output omitted
}

// SessionPage is one page of session items.
type SessionPage struct {
	Items []SessionItem `json:"items"`
	Total int           `json:"total"`
}

// SessionItems lists sessions with their activity and latest request in
// one pass over the loop's state (replaces one request per session).
func (e *Engine) SessionItems(f SessionFilter, project string) SessionPage {
	var all []*Session
	waits := map[string]*Waiter{}
	active := map[string]int{}
	last := map[string]*Request{}
	e.do(func() {
		for _, s := range e.sessions {
			if (f.ID == "" || s.ID == f.ID) && (f.State == "" || s.State == f.State) && (f.Provider == "" || s.Provider == f.Provider) && (project == "" || s.ProjectID == project) {
				all = append(all, copySession(s))
			}
		}
		for _, w := range e.waits {
			if w.kind == WaitBackground {
				continue
			}
			id := w.req.SessionID
			if cur := waits[id]; cur == nil || w.started.Before(cur.Since) {
				waits[id] = &Waiter{Session: id, Request: w.req.ID, Kind: w.kind, Since: w.started}
			}
		}
		for _, r := range e.requests {
			if r.State == RequestActive {
				active[r.SessionID]++
			}
		}
		for _, s := range all {
			if r := e.requests[s.LastRequest]; r != nil {
				cp := copyRequest(r)
				for _, c := range cp.Checks {
					c.Tail = ""
				}
				last[s.ID] = cp
			}
		}
	})
	sort.Slice(all, func(i, j int) bool {
		if !all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].CreatedAt.After(all[j].CreatedAt)
		}
		return all[i].ID < all[j].ID
	})
	pg := SessionPage{Total: len(all), Items: []SessionItem{}}
	for _, s := range page(all, f.Offset, f.Limit) {
		pg.Items = append(pg.Items, SessionItem{Session: s, Kind: SessionKind(s), BlockedNow: waits[s.ID], ActiveRequests: active[s.ID], LastRequest: last[s.ID]})
	}
	return pg
}
