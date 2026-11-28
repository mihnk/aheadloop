package engine

import (
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/gitsource"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/scheduler"
)

// Session states.
const (
	SessionActive = "active"
	SessionEnded  = "ended"
)

// Blocking instrumentation levels of a session.
const (
	// InstrDeclared: only waits the agent (or its user) explicitly declared
	// through the CLI or API are measured. Other blocked time is unknown.
	InstrDeclared = "declared_only"
	// InstrIntegration: an agent integration also reports the waits it
	// observes (for example a completion-boundary wait in a Stop hook).
	InstrIntegration = "integration"
)

// ChildAgent is a subagent reported by an integration.
type ChildAgent struct {
	ID        string    `json:"id"`
	Type      string    `json:"type,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
}

// Completion records one completion-boundary evaluation.
type Completion struct {
	At       time.Time `json:"at"`
	Mode     string    `json:"mode"`     // block | report
	Gate     string    `json:"gate"`     // passed failed pending unknown | not_evaluated
	Decision string    `json:"decision"` // allow | block
	Snapshot string    `json:"snapshot,omitempty"`
	Request  string    `json:"request,omitempty"`
	WaitedMs int64     `json:"waited_ms"`
	Why      string    `json:"why"`
}

// MaxChildren bounds the recorded subagents per session.
const MaxChildren = 64

// Session is a development session: one agent working in one workspace.
// Identity fields are declared by the local user; there is no authentication.
type Session struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	Workspace string    `json:"workspace"`
	Agent     string    `json:"agent"`
	Developer string    `json:"developer"`
	Team      string    `json:"team"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`

	// PolicyAtStart is the approved policy revision when the session started
	// (informational; requests and gates always use the current approved
	// revision of the project).
	PolicyAtStart string `json:"policy_at_start,omitempty"`

	// Agent integration.
	Provider        string `json:"provider,omitempty"`         // claude-code | codex
	ProviderSession string `json:"provider_session,omitempty"` // the provider's own session id
	// Kind is "ci" for CI sessions (aheadloop ci verify); see SessionKind.
	Kind string `json:"kind,omitempty"`
	// CI is the CI run as the submitting identity described it (claimed).
	CI *gitsource.Context `json:"ci,omitempty"`
	// CIKey identifies the CI job attempt: a retried step finds its session.
	CIKey           string       `json:"ci_key,omitempty"`
	Instrumentation string       `json:"blocking_instrumentation"`
	Children        []ChildAgent `json:"children,omitempty"`

	// Blocked time. BlockedMs is the total of declared and
	// integration-observed waits; blocked time outside them is unknown.
	BlockedMs            int64 `json:"blocked_ms"`
	BlockedDeclaredMs    int64 `json:"blocked_declared_ms"`
	BlockedIntegrationMs int64 `json:"blocked_integration_ms"`

	LastRequest string `json:"last_request,omitempty"`

	// Remote sessions: the workspace lives on the client, which
	// reports its snapshots; Client is the authenticated identity that owns
	// the session.
	Remote     bool      `json:"remote,omitempty"`
	Client     string    `json:"client,omitempty"`
	Reported   string    `json:"reported_snapshot,omitempty"`
	ReportedAt time.Time `json:"reported_at,omitzero"`

	// Completion is the latest completion boundary (agent Stop). A session
	// that ends without one, or whose last one did not pass, is unverified.
	Completion *Completion `json:"completion,omitempty"`

	// Completion-boundary loop protection.
	BoundaryBlocks      int    `json:"boundary_blocks,omitempty"`
	LastBlockedSnapshot string `json:"last_blocked_snapshot,omitempty"`

	// Legacy session-pinned configuration. Read only to migrate it to an
	// approved policy revision; never written.
	ConfigRaw    []byte `json:"config_raw,omitempty"`
	ConfigDigest string `json:"config_digest,omitempty"`

	ch *changeState // loop-owned change coordination
}

// Request states.
const (
	RequestActive      = "active"
	RequestCompleted   = "completed"
	RequestCancelled   = "cancelled"
	RequestSuperseded  = "superseded"
	RequestInterrupted = "interrupted"
)

// Request results. They describe the *required* checks only: an optional
// check never makes a request fail.
const (
	ResultPassed     = "passed"
	ResultFailed     = "failed"
	ResultIncomplete = "incomplete"
)

// Check states within a request.
const (
	CheckWaiting = "waiting" // dependencies not yet passed
	CheckQueued  = "queued"
	CheckRunning = "running"
)

// Dispositions: how a check of a request got its result.
const (
	// DispExecuted: an execution was started for this request.
	DispExecuted = "executed"
	// DispShared: the request joined an identical execution that was
	// already queued or running for another request.
	DispShared = "shared"
	// DispReused: a completed passed result with an identical verification
	// identity was reused (a result-cache hit); no execution ran. Origin
	// names the execution that produced it.
	DispReused = "reused"
)

// Cache lookup statuses.
const (
	CacheHit           = "hit"            // an eligible completed result was reused
	CacheMiss          = "miss"           // eligible, but no applicable result (see Reason)
	CacheRejected      = "rejected"       // a stored result failed validation and was discarded
	CacheBypassed      = "bypassed"       // the request asked for fresh execution (--no-reuse)
	CacheIneligible    = "ineligible"     // the check does not opt into result reuse
	CacheNotApplicable = "not_applicable" // reuse "none": every request executes (request-scoped)
)

// CacheLookup records the result-cache decision for one check of a request.
type CacheLookup struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	// Changed lists identity components that differ from the most recent
	// stored result of the same check (an invalidation).
	Changed  []string `json:"changed,omitempty"`
	LookupNs int64    `json:"lookup_ns"`
	// Origin of a reused result (hits only).
	Origin *Origin `json:"origin,omitempty"`
}

// Origin is the provenance of a reused result: the execution that
// produced it. A reused result is never presented as a new execution.
type Origin struct {
	Evidence   string    `json:"evidence"`
	Attempt    string    `json:"attempt"`
	Request    string    `json:"request,omitempty"` // first request that consumed the execution
	Session    string    `json:"session,omitempty"`
	FinishedAt time.Time `json:"finished_at"`
	DurationMs int64     `json:"duration_ms"`
}

// InputChange compares a check's identity with the same check in the
// session's previous request (incremental verification visibility).
type InputChange struct {
	Since      string   `json:"since"` // previous request
	Unchanged  bool     `json:"unchanged"`
	Components []string `json:"components,omitempty"`
	Paths      []string `json:"paths,omitempty"` // changed source paths within the check's inputs (bounded)
	More       int      `json:"more,omitempty"`
}

// CacheUse is one cache a check mounts, resolved for one request.
type CacheUse struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Scope    string `json:"scope"`
	Writers  string `json:"writers"`
	ReadOnly bool   `json:"read_only,omitempty"`
	MaxMB    int    `json:"max_mb,omitempty"`
	// Instance identifies a project-scoped cache directory: project, cache
	// declaration, image, platform and key files. Empty for execution scope.
	Instance string `json:"instance,omitempty"`
	// Degraded explains why an execution used an empty cache instead
	// (dependency caches above their hard limit).
	Degraded string `json:"degraded,omitempty"`
}

// CheckState is one check of one request.
type CheckState struct {
	Check      string    `json:"check"`
	Required   bool      `json:"required"`
	Cacheable  bool      `json:"cacheable"`
	Reuse      string    `json:"reuse,omitempty"`
	DependsOn  []string  `json:"depends_on,omitempty"`
	Status     string    `json:"status"` // waiting queued running | evidence outcomes
	Identity   string    `json:"identity"`
	Image      string    `json:"image"`
	ImageID    string    `json:"image_id"`
	AttemptID  string    `json:"attempt_id,omitempty"`
	Shared     bool      `json:"shared,omitempty"`
	ExitCode   int       `json:"exit_code"`
	Reason     string    `json:"reason,omitempty"`
	Tail       string    `json:"tail,omitempty"`
	EvidenceID string    `json:"evidence_id,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	DurationMs int64     `json:"duration_ms,omitempty"`

	CheckDigest string `json:"check_digest,omitempty"`
	// Fresh: the CI policy requires this request's own execution (no
	// reused result, no execution shared with another request).
	Fresh       bool             `json:"fresh,omitempty"`
	Inputs      *evidence.Inputs `json:"inputs,omitempty"`
	Disposition string           `json:"disposition,omitempty"`
	Cache       *CacheLookup     `json:"cache,omitempty"`
	Change      *InputChange     `json:"change,omitempty"`
	Mounts      []CacheUse       `json:"mounts,omitempty"`

	// the check kind, the artifacts it published (passed executions
	// or the reused result's) and the artifacts it consumed.
	Kind     string               `json:"kind,omitempty"`
	Outputs  []evidence.OutputRef `json:"outputs,omitempty"`
	Consumes []Consumed           `json:"consumes,omitempty"`
	// Distributed operation: the worker and assignment that ran it,
	// and why a queued check is not placed yet.
	Worker     string `json:"worker,omitempty"`
	Assignment string `json:"assignment,omitempty"`
	Generation int    `json:"generation,omitempty"`
	Scheduling string `json:"scheduling,omitempty"`
	// content bytes in the check's source scope; why the worker was
	// chosen; the assignment's measured transfer.
	InputBytes int64                   `json:"input_bytes,omitempty"`
	Placement  string                  `json:"placement,omitempty"`
	Transfer   *protocol.TransferStats `json:"transfer,omitempty"`
}

// Terminal reports whether the check reached an outcome.
func (c *CheckState) Terminal() bool {
	return c.Status != CheckWaiting && c.Status != CheckQueued && c.Status != CheckRunning
}

// Request is one verification request: a set of checks for one snapshot.
type Request struct {
	ID             string `json:"id"`
	IdempotencyKey string `json:"idempotency_key,omitempty"` // the submission's retry key
	SessionID      string `json:"session_id"`
	ProjectID      string `json:"project_id"`
	Snapshot       string `json:"snapshot"`
	SnapshotFiles  int    `json:"snapshot_files"`
	SnapshotBytes  int64  `json:"snapshot_bytes"`
	// PolicyRevision is the approved revision whose checks this request runs;
	// ConfigDigest is that revision's configuration digest.
	PolicyRevision string `json:"policy_revision"`
	ConfigDigest   string `json:"config_digest"`
	// Gate is "ci" when the request is evaluated with the CI policy.
	Gate string `json:"gate,omitempty"`
	// Source is the snapshot's verified Git provenance (CI requests).
	Source *gitsource.Source `json:"source,omitempty"`
	// ObservedConfigDigest is the workspace aheadloop.json at submission.
	// PolicyMismatch means it differs from the approved revision; it was
	// not used. PolicyChanges summarises the difference.
	ObservedConfigDigest string   `json:"observed_config_digest,omitempty"`
	PolicyMismatch       bool     `json:"policy_mismatch,omitempty"`
	PolicyChanges        []string `json:"policy_changes,omitempty"`
	Trigger              string   `json:"trigger,omitempty"` // manual | change | boundary
	State                string   `json:"state"`
	// Result covers required checks only: passed | failed | incomplete.
	Result         string        `json:"result,omitempty"`
	OptionalFailed []string      `json:"optional_failed,omitempty"`
	SupersededBy   string        `json:"superseded_by,omitempty"`
	Notified       bool          `json:"feedback_notified,omitempty"`
	PassNotified   bool          `json:"pass_notified,omitempty"`
	CreatedAt      time.Time     `json:"created_at"`
	CompletedAt    time.Time     `json:"completed_at,omitzero"`
	Checks         []*CheckState `json:"checks"`

	// fresh-execution controls and capture accounting.
	NoReuse     bool    `json:"no_reuse,omitempty"`     // completed results were not reused
	FreshCaches bool    `json:"fresh_caches,omitempty"` // dependency caches started empty
	CaptureMs   float64 `json:"capture_ms,omitempty"`
	NewObjects  int     `json:"new_objects,omitempty"`
	NewBytes    int64   `json:"new_bytes,omitempty"`
	// Mode is "snapshot" (whole-snapshot identity only) or "incremental"
	// (at least one check has declared inputs).
	Mode string `json:"mode,omitempty"`
	// Classes (remote): the environment class chosen per platform.
	Classes []EnvClass `json:"environment_classes,omitempty"`
}

func (r *Request) check(name string) *CheckState {
	for _, c := range r.Checks {
		if c.Check == name {
			return c
		}
	}
	return nil
}

// Attempt states.
const (
	AttemptQueued      = "queued"
	AttemptRunning     = "running"
	AttemptFinished    = "finished"
	AttemptCancelled   = "cancelled"
	AttemptInterrupted = "interrupted"
)

// Attempt is one execution of one check; several requests may consume it
// (cacheable checks only).
type Attempt struct {
	ID           string               `json:"id"`
	Identity     string               `json:"identity"`
	ProjectID    string               `json:"project_id"`
	Check        config.Resolved      `json:"check"`
	ConfigDigest string               `json:"config_digest"`
	Snapshot     string               `json:"snapshot"`
	Environment  evidence.Environment `json:"environment"`
	State        string               `json:"state"`
	Consumers    []string             `json:"consumers"`
	Owner        string               `json:"owner_session"`
	// OwnerRequest is the only request a non-cacheable attempt serves.
	OwnerRequest string           `json:"owner_request,omitempty"`
	Inputs       *evidence.Inputs `json:"inputs,omitempty"`
	Mounts       []CacheUse       `json:"mounts,omitempty"`
	Reusable     bool             `json:"reusable,omitempty"`
	Consumes     []Consumed       `json:"consumes,omitempty"`
	EnqueuedAt   time.Time        `json:"enqueued_at"`
	StartedAt    time.Time        `json:"started_at,omitzero"`
	FinishedAt   time.Time        `json:"finished_at,omitzero"`
	Result       *executor.Result `json:"result,omitempty"`
	EvidenceID   string           `json:"evidence_id,omitempty"`
	LogPath      string           `json:"log_path"`

	// Distributed operation.
	Worker     string                  `json:"worker,omitempty"`
	Assignment string                  `json:"assignment,omitempty"`
	Generation int                     `json:"generation,omitempty"`
	Waiting    string                  `json:"waiting,omitempty"` // why it is not placed yet
	InputBytes int64                   `json:"input_bytes,omitempty"`
	Placement  string                  `json:"placement,omitempty"`
	Transfer   *protocol.TransferStats `json:"transfer,omitempty"`

	seq       int64
	cancel    func()
	reason    string
	basis     string // scheduling decision basis (observability)
	job       *Job
	chargedTo []string // governance scopes its resources are reserved in
	pkey      string   // cached placement key (fixed for an attempt)
	// Fair-share charge at dispatch (expected ms) and the item it was
	// charged to, corrected with the measured duration on completion.
	charged     float64
	chargedItem scheduler.Item
	placement   Placement
	// Latest re-placement notice applied (display only).
	noticeGen    int
	noticePlaced bool
}

func (a *Attempt) hasConsumer(id string) bool {
	for _, c := range a.Consumers {
		if c == id {
			return true
		}
	}
	return false
}

func (a *Attempt) removeConsumer(id string) {
	out := a.Consumers[:0]
	for _, c := range a.Consumers {
		if c != id {
			out = append(out, c)
		}
	}
	a.Consumers = out
}

// Wait kinds.
const (
	// WaitDeclared: the client explicitly declared it is blocked
	// (aheadloop wait / synchronous verify).
	WaitDeclared = "declared"
	// WaitIntegration: an agent integration observed that the agent is
	// blocked on the result (for example a completion-boundary wait).
	WaitIntegration = "integration"
	// WaitBackground: a watcher that does not block the agent (it does not
	// count as blocked time, does not protect the request from supersession
	// and does not raise scheduling priority).
	WaitBackground = "background"
)

// WaitResult is returned to a waiting client.
type WaitResult struct {
	Request  *Request `json:"request"`
	Released string   `json:"released"` // complete | failure | request_ended | timeout | disconnected
	Kind     string   `json:"kind,omitempty"`
	WaitedMs int64    `json:"waited_ms"`
}

// GateResult is a gate evaluation with context.
type GateResult struct {
	gate.Result
	Session        string `json:"session"`
	Mode           string `json:"mode"`
	PolicyRevision string `json:"policy_revision,omitempty"`
	ConfigDigest   string `json:"config_digest,omitempty"`
	// PolicyMismatch: the workspace aheadloop.json differs from the approved
	// policy (the approved policy was evaluated).
	PolicyMismatch bool `json:"policy_mismatch,omitempty"`
	// Request is the request the gate was asked about (mode "request").
	// Each non-cacheable verdict names its own bound request.
	Request  string   `json:"request,omitempty"`
	Problems []string `json:"problems,omitempty"`
	Advisory string   `json:"advisory"`
	// Observation is set when the workspace was identified from a
	// stat-validated observation (mode "observed"): not authoritative.
	Observation *GateObservation `json:"observation,omitempty"`
}

// Status summarises the daemon.
type Status struct {
	Version        string    `json:"version"`
	API            int       `json:"api"`
	PID            int       `json:"pid"`
	StartedAt      time.Time `json:"started_at"`
	Home           string    `json:"home"`
	MaxParallel    int       `json:"max_parallel"`
	MaxQueue       int       `json:"max_queue"`
	Running        int       `json:"running"`
	Queued         int       `json:"queued"`
	ActiveSessions int       `json:"active_sessions"`
	ActiveRequests int       `json:"active_requests"`
	Draining       bool      `json:"draining,omitempty"`
	Limits         Limits    `json:"limits"`
	SchedulerNsAvg float64   `json:"scheduler_ns_per_decision"`
	ExecutorError  string    `json:"executor_error,omitempty"`
}

// Limits are the daemon's resource bounds.
type Limits struct {
	MaxActiveSessions  int `json:"max_active_sessions"`
	MaxActiveRequests  int `json:"max_active_requests"`
	MaxSessionRequests int `json:"max_session_active_requests"`
	MaxSnapshots       int `json:"max_snapshots"`
	MaxRequests        int `json:"max_retained_requests"`
	MaxResults         int `json:"max_result_entries"`
}

// APIVersion is the local API contract version (see docs/architecture/LOCAL_API.md).
const APIVersion = 1
