// Package protocol defines the wire types of distributed Aheadloop:
// the worker protocol (aheadloop.worker/v1), the content transfer
// interface of the shared object store, and the remote client additions to
// the local API. Everything is JSON over HTTPS with mutually authenticated
// TLS; workers initiate every connection (no inbound endpoint on workers).
// See docs/architecture/WORKER_PROTOCOL.md.
package protocol

import (
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// Protocol versions.
const (
	// WorkerV1 is the only worker protocol version.
	WorkerV1 = "aheadloop.worker/v1"
	// ClientV1 is the remote client API version (header ClientHeader).
	ClientV1 = "aheadloop.client/v1"
)

// Headers.
const (
	ClientHeader   = "Aheadloop-Client" // the client's protocol version
	ServerHeader   = "Aheadloop-Server" // the server's version and protocols
	VersionHeader  = "Aheadloop-Version"
	EpochHeader    = "Aheadloop-Epoch"
	DigestHeader   = "Aheadloop-Digest"
	GenerationHdr  = "Aheadloop-Generation"
	AssignmentHdr  = "Aheadloop-Assignment"
	MaxLogChunk    = 256 << 10
	MaxJSONBody    = 8 << 20
	MaxMissingList = 50000
)

// Error codes specific to distributed operation (in addition to api codes).
const (
	CodeUnauthenticated = "unauthenticated" // 401: no or unknown credential
	CodeForbidden       = "forbidden"       // 403: role or project not authorized
	CodeStale           = "stale"           // 409: assignment generation is not current
	CodeConflict        = "conflict"        // 409: a different result was already accepted
	CodeUnsupported     = "unsupported"     // 426: protocol version not supported
	CodeMismatch        = "digest_mismatch" // 422: uploaded content does not hash to its digest
	CodeCapacity        = "capacity"        // 507: object store admission refused
	// CodeNotRecorded: 503, the result is not durable yet; the
	// worker keeps it and retries.
	CodeNotRecorded = "not_recorded"
)

// ---------- worker registration and health ----------

// Capabilities is what a worker advertises (every heartbeat).
type Capabilities struct {
	OS        string   `json:"os"`
	Arch      string   `json:"arch"`
	Backends  []string `json:"backends"`  // "docker"
	Platforms []string `json:"platforms"` // container platforms it runs, e.g. linux/arm64
	// Environment is the execution environment class: executor, runtime
	// (container engine version and platform) and run profile. Results are
	// identified with it; jobs go only to workers of the same class.
	Environment evidence.Environment `json:"environment"`
	// Build is the builder environment (empty Executor: no builder).
	Build evidence.Environment `json:"build,omitzero"`
	// BuilderLimits: enforced build CPU/memory limits (zero: none).
	BuilderLimits executor.BuilderLimits `json:"builder_limits,omitzero"`
	Slots         int                    `json:"slots"`
	CPUs          float64                `json:"cpus"`
	MemoryMB      int                    `json:"memory_mb"`
	// RunLimits: CPU and memory limits are enforced for check containers.
	RunLimits      bool   `json:"run_limits"`
	CacheMaxBytes  int64  `json:"cache_max_bytes"`
	CacheBytes     int64  `json:"cache_bytes"`
	StoreFreeBytes int64  `json:"store_free_bytes,omitempty"`
	Healthy        bool   `json:"healthy"`
	HealthReason   string `json:"health_reason,omitempty"`
	// Observed host utilization, only where the worker can measure
	// it (Linux /proc); nil otherwise. Never used as capacity: capacity is
	// the configured allocatable CPU, memory and slots.
	Observed *Observed `json:"observed,omitempty"`
	// Kubernetes: the state of a Kubernetes execution backend, as
	// the worker reads it from the Kubernetes API. Observability only.
	Kubernetes *KubeStatus `json:"kubernetes,omitempty"`
}

// KubeStatus describes a Kubernetes execution backend. Every value
// is read from the Kubernetes API or counted by the worker; nothing is
// estimated.
type KubeStatus struct {
	Cluster        string `json:"cluster"`     // configured cluster name
	APIVersion     string `json:"api_version"` // the API server's gitVersion
	Namespace      string `json:"namespace"`   // check executions
	BuildNamespace string `json:"build_namespace,omitempty"`
	// Workloads by state: pending (not scheduled), unschedulable, starting
	// (scheduled, containers not running), running, collecting, finished.
	States      map[string]int `json:"states"`
	MaxJobs     int            `json:"max_jobs"`           // concurrent Jobs (= slots)
	MaxPending  int            `json:"max_pending"`        // Jobs not yet running before slots are withheld
	Withheld    int            `json:"withheld,omitempty"` // slots withheld because Kubernetes is not starting Jobs
	CreateRate  float64        `json:"create_per_second"`
	Created     int64          `json:"created"`
	Deleted     int64          `json:"deleted"`
	APIErrors   int64          `json:"api_errors"`
	APIRequests int64          `json:"api_requests"`
	// Latency: measured percentiles (ms) of the most recent ≤ 512 Jobs:
	// admission-wait (the executor's Job creation rate limit), create (the
	// API call), schedule (Job created to Pod scheduled), start (Job created
	// to the check container observed running or ended), cleanup (delete
	// call). Schedule and start are measured when the watch delivers the
	// change (API timestamps have one-second resolution).
	Latency    map[string]KubeLatency `json:"latency,omitempty"`
	Workloads  []KubeWorkload         `json:"workloads,omitempty"` // current Jobs (bounded by MaxJobs)
	MeasuredAt time.Time              `json:"measured_at"`
}

// KubeLatency is a measured latency distribution.
type KubeLatency struct {
	P50ms float64 `json:"p50_ms"`
	P95ms float64 `json:"p95_ms"`
	N     int     `json:"n"`
}

// KubeWorkload is one Aheadloop Job as Kubernetes reports it.
type KubeWorkload struct {
	Job        string    `json:"job"`
	Assignment string    `json:"assignment"`
	Generation int       `json:"generation"`
	Kind       string    `json:"kind"` // run | build
	State      string    `json:"state"`
	Reason     string    `json:"reason,omitempty"` // scheduling or failure reason from Kubernetes
	Node       string    `json:"node,omitempty"`
	CPUs       float64   `json:"cpus"`
	MemoryMB   int       `json:"memory_mb"`
	Created    time.Time `json:"created"`
	Scheduled  time.Time `json:"scheduled,omitzero"`
	Started    time.Time `json:"started,omitzero"`
}

// Observed is measured host utilization.
type Observed struct {
	Load1          float64   `json:"load1"`
	MemAvailableMB int       `json:"mem_available_mb"`
	MeasuredAt     time.Time `json:"measured_at"`
}

// Locality is a worker's bounded summary of immutable content it holds:
// input trees (source digests), artifacts and images. A scheduling
// hint only: inputs are always verified. Sent only when it changed.
type Locality struct {
	Version   int64    `json:"version"`
	Trees     []string `json:"trees,omitempty"`     // ≤ 256 most recent
	Artifacts []string `json:"artifacts,omitempty"` // ≤ 256 most recent
	Images    []string `json:"images,omitempty"`    // ≤ 64 most recent
}

// Locality bounds.
const (
	MaxLocalityTrees     = 256
	MaxLocalityArtifacts = 256
	MaxLocalityImages    = 64
)

// RegisterRequest starts a worker session. The worker's identity is its
// TLS credential; Instance changes on every process start.
type RegisterRequest struct {
	Protocols    []string     `json:"protocols"`
	Version      string       `json:"version"`
	Instance     string       `json:"instance"`
	Capabilities Capabilities `json:"capabilities"`
	// Locality (optional): the worker's full locality summary, so a
	// re-registration (for example after a server restart) restores the
	// hints at once instead of after the next heartbeat.
	Locality *Locality `json:"locality,omitempty"`
}

// RegisterResponse confirms the negotiated protocol.
type RegisterResponse struct {
	Worker           string `json:"worker"`
	Protocol         string `json:"protocol"`
	ServerVersion    string `json:"server_version"`
	Epoch            string `json:"epoch"`
	HeartbeatSeconds int    `json:"heartbeat_seconds"`
	LeaseSeconds     int    `json:"lease_seconds"`
	PollSeconds      int    `json:"poll_seconds"`
}

// Held is an assignment generation a worker holds.
type Held struct {
	Assignment string `json:"assignment"`
	Generation int    `json:"generation"`
}

// Heartbeat reports health and renews the leases of held assignments.
type Heartbeat struct {
	Instance     string       `json:"instance"`
	Capabilities Capabilities `json:"capabilities"`
	Held         []Held       `json:"held,omitempty"`
	Locality     *Locality    `json:"locality,omitempty"` // only when changed
}

// HeartbeatResponse tells the worker what to stop.
type HeartbeatResponse struct {
	Epoch string `json:"epoch"`
	// Cancel: assignments to cancel now; Release: held generations the
	// server no longer recognizes (stale, lost or unknown): stop them and
	// discard their results.
	Cancel  []Held `json:"cancel,omitempty"`
	Release []Held `json:"release,omitempty"`
	// Reregister: the server restarted or forgot this worker instance.
	Reregister bool `json:"reregister,omitempty"`
}

// ---------- assignments ----------

// Assignment kinds.
const (
	KindRun     = "run"
	KindBuild   = "build"
	KindResolve = "resolve"
)

// Assignment states (server authoritative). Legal transitions are defined
// in docs/architecture/WORKER_PROTOCOL.md and enforced by the server.
const (
	StateQueued      = "queued"
	StateAssigned    = "assigned"
	StateAccepted    = "accepted"
	StateRunning     = "running"
	StateCompleted   = "completed"
	StateFailed      = "failed"
	StateCancelled   = "cancelled"
	StateSuperseded  = "superseded"
	StateInterrupted = "interrupted"
	StateLost        = "lost"
)

// Terminal reports whether an assignment state is final.
func Terminal(s string) bool {
	switch s {
	case StateCompleted, StateFailed, StateCancelled, StateSuperseded, StateInterrupted, StateLost:
		return true
	}
	return false
}

// Mount is a cache the job mounts (worker-local, project-scoped storage).
type Mount struct {
	Name     string `json:"name"`
	Target   string `json:"target"`
	Scope    string `json:"scope"`
	Instance string `json:"instance,omitempty"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// Input is a consumed artifact: its identity and where its content is.
type Input struct {
	Mount          string `json:"mount"` // container path, or "(image)" for image_from
	Producer       string `json:"producer"`
	Output         string `json:"output"`
	Kind           string `json:"kind"`
	Digest         string `json:"digest"`
	ManifestObject string `json:"manifest_object,omitempty"`
	// Images: the portable archive (a file artifact) to load.
	TransferObject string `json:"transfer_object,omitempty"`
	TransferDigest string `json:"transfer_digest,omitempty"`
}

// Job is the work of an assignment.
type Job struct {
	Kind        string               `json:"kind"`
	Project     string               `json:"project"`
	Attempt     string               `json:"attempt"`
	Check       config.Resolved      `json:"check"`
	Environment evidence.Environment `json:"environment"` // expected environment (identity)
	Snapshot    string               `json:"snapshot"`
	Inputs      []Input              `json:"inputs,omitempty"`
	Mounts      []Mount              `json:"mounts,omitempty"`
	ImageTag    string               `json:"image_tag,omitempty"`
	LogLimit    int64                `json:"log_limit"`
	// Resolve jobs: the image reference to identify.
	Ref string `json:"ref,omitempty"`
	// TreeKey names the input tree (the identity's source digest) for
	// worker-side reuse of verified materializations; InputBytes estimates
	// the content to fetch.
	TreeKey    string `json:"tree_key,omitempty"`
	InputBytes int64  `json:"input_bytes,omitempty"`
}

// AssignmentMsg is an assignment as a worker receives it.
type AssignmentMsg struct {
	ID           string    `json:"id"`
	Generation   int       `json:"generation"`
	LeaseSeconds int       `json:"lease_seconds"`
	Deadline     time.Time `json:"deadline"`
	Job          Job       `json:"job"`
}

// AcquireResponse carries zero or more assignments for the worker.
type AcquireResponse struct {
	Assignments []AssignmentMsg `json:"assignments,omitempty"`
	Epoch       string          `json:"epoch"`
}

// Fence identifies the assignment generation a call acts for.
type Fence struct {
	Generation int    `json:"generation"`
	Instance   string `json:"instance"`
}

// StatusUpdate reports progress.
type StatusUpdate struct {
	Fence
	State string `json:"state"` // accepted | running
}

// StatusResponse tells the worker whether to continue.
type StatusResponse struct {
	Cancel bool   `json:"cancel,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// InputsResponse lists what the worker must materialize: the snapshot
// entries in scope (declared inputs only, if any) and the manifests of the
// consumed artifacts. Every object listed is downloadable for the
// assignment; nothing else is.
type InputsResponse struct {
	Snapshot  string           `json:"snapshot"`
	Entries   []snapshot.Entry `json:"entries"`
	Artifacts []ArtifactInput  `json:"artifacts,omitempty"`
}

// ArtifactInput is a consumed artifact's verified manifest.
type ArtifactInput struct {
	Input
	Entries []snapshot.Entry `json:"entries"`
}

// Output is a published output a worker reports (content already uploaded).
type Output struct {
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Digest         string `json:"digest"`
	ManifestObject string `json:"manifest_object,omitempty"`
	Path           string `json:"path,omitempty"`
	Size           int64  `json:"size"`
	Files          int    `json:"files,omitempty"`
	// Images
	Platform       string                  `json:"platform,omitempty"`
	Builder        string                  `json:"builder,omitempty"`
	BaseImages     []executor.BaseImage    `json:"base_images,omitempty"`
	Identity       *executor.ImageIdentity `json:"identity,omitempty"`
	Provenance     string                  `json:"provenance_object,omitempty"`
	TransferObject string                  `json:"transfer_object,omitempty"`
	TransferDigest string                  `json:"transfer_digest,omitempty"`
}

// ResultSubmission is a worker's structured result.
type ResultSubmission struct {
	Fence
	Result  executor.Result `json:"result"`
	Outputs []Output        `json:"outputs,omitempty"`
	// Observed is the environment the worker actually used (verified by the
	// server against the expected one).
	Observed evidence.Environment `json:"observed"`
	LogBytes int64                `json:"log_bytes"`
	// Transfer and materialization (measured by the worker).
	Transfer *TransferStats `json:"transfer,omitempty"`
}

// TransferStats measures one assignment's content movement.
type TransferStats struct {
	BytesDownloaded int64   `json:"bytes_downloaded"`
	ObjectsReused   int     `json:"objects_reused"` // already in the worker's store
	ObjectsFetched  int     `json:"objects_fetched"`
	BytesUploaded   int64   `json:"bytes_uploaded"`
	TreeReused      bool    `json:"tree_reused"`      // a verified input tree was reused
	MaterializeMode string  `json:"materialize_mode"` // copy | reflink | readonly-shared | none
	MaterializeMs   float64 `json:"materialize_ms"`
	FetchMs         float64 `json:"fetch_ms"`
}

// ResultResponse acknowledges a result.
type ResultResponse struct {
	Accepted  bool   `json:"accepted"`
	Duplicate bool   `json:"duplicate,omitempty"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
}

// ResolveResult answers a resolve job.
type ResolveResult struct {
	Fence
	Environment evidence.Environment `json:"environment"`
	Error       string               `json:"error,omitempty"`
}

// LogAck acknowledges a log chunk with the server's log size.
type LogAck struct {
	Size      int64 `json:"size"`
	Truncated bool  `json:"truncated,omitempty"`
	Cancel    bool  `json:"cancel,omitempty"`
}

// ---------- content transfer ----------

// MissingRequest asks which digests the caller must upload in a scope
// (a client's session, or a worker's assignment generation).
type MissingRequest struct {
	Session    string   `json:"session,omitempty"`
	Assignment string   `json:"assignment,omitempty"`
	Generation int      `json:"generation,omitempty"`
	Digests    []string `json:"digests"`
}

// MissingResponse lists the digests to upload. An object is "missing" for
// a project until content with that digest was uploaded or produced for
// it, even if the store holds it for another project: knowing a digest
// never grants access to its content.
type MissingResponse struct {
	Missing []string `json:"missing"`
}

// SnapshotRegistration submits a client's workspace manifest.
type SnapshotRegistration struct {
	Manifest snapshot.Manifest `json:"manifest"`
	// Snapshot is the identity the client computed: the server
	// recomputes the canonical manifest hash and refuses a mismatch.
	Snapshot string `json:"snapshot"`
}

// SnapshotRegistered confirms a registered snapshot.
type SnapshotRegistered struct {
	Snapshot string `json:"snapshot"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
}

// CaptureOptions are the approved policy's snapshot rules for a session.
type CaptureOptions struct {
	Project  string   `json:"project"`
	Policy   string   `json:"policy_revision"`
	Exclude  []string `json:"exclude,omitempty"`
	MaxFile  int64    `json:"max_file"`
	MaxTotal int64    `json:"max_total"`
	MaxFiles int      `json:"max_files"`
}

// ---------- observability ----------

// WhoAmI describes the caller (connection diagnostics).
type WhoAmI struct {
	Name          string    `json:"name"`
	Role          string    `json:"role"`
	Projects      []string  `json:"projects,omitempty"`
	Permissions   []string  `json:"permissions,omitempty"`
	NotAfter      time.Time `json:"not_after"`
	ServerVersion string    `json:"server_version"`
	Protocols     []string  `json:"protocols"`
	Epoch         string    `json:"epoch"`
}

// WorkerInfo is a registered worker as the server sees it.
type WorkerInfo struct {
	ID            string       `json:"id"`
	Instance      string       `json:"instance,omitempty"`
	Version       string       `json:"version,omitempty"`
	Protocol      string       `json:"protocol,omitempty"`
	State         string       `json:"state"` // healthy | unavailable | draining | drained | disabled | incompatible | revoked
	Reason        string       `json:"reason,omitempty"`
	Class         string       `json:"class,omitempty"` // environment class
	Admin         string       `json:"admin,omitempty"` // administrative state: "" | draining | disabled
	AdminReason   string       `json:"admin_reason,omitempty"`
	ReservedSlots int          `json:"reserved_slots"`
	LocalityTrees int          `json:"locality_trees,omitempty"`
	Capabilities  Capabilities `json:"capabilities"`
	RegisteredAt  time.Time    `json:"registered_at"`
	LastHeartbeat time.Time    `json:"last_heartbeat,omitzero"`
	UsedSlots     int          `json:"used_slots"`
	UsedCPUs      float64      `json:"used_cpus"`
	UsedMemoryMB  int          `json:"used_memory_mb"`
	Active        []string     `json:"active,omitempty"`
	Completed     int          `json:"completed"`
	Lost          int          `json:"lost"`
	StaleRejected int          `json:"stale_rejected"`
}

// Transition is one recorded assignment state change.
type Transition struct {
	State      string    `json:"state"`
	Generation int       `json:"generation"`
	Worker     string    `json:"worker,omitempty"`
	At         time.Time `json:"at"`
	Reason     string    `json:"reason,omitempty"`
}

// AssignmentInfo is an assignment record (observability and recovery).
type AssignmentInfo struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Attempt    string         `json:"attempt"`
	Project    string         `json:"project"`
	Session    string         `json:"session,omitempty"`
	Check      string         `json:"check"`
	Snapshot   string         `json:"snapshot,omitempty"`
	Worker     string         `json:"worker,omitempty"`
	Generation int            `json:"generation"`
	State      string         `json:"state"`
	Reason     string         `json:"reason,omitempty"`
	Outcome    string         `json:"outcome,omitempty"`
	RetrySafe  bool           `json:"retry_safe"`
	Requires   string         `json:"requires,omitempty"` // compatibility summary
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	LeaseUntil time.Time      `json:"lease_until,omitzero"`
	History    []Transition   `json:"history,omitempty"`
	Epoch      string         `json:"epoch"`
	ResultHash string         `json:"result_hash,omitempty"`
	BytesIn    int64          `json:"bytes_in,omitempty"`
	BytesOut   int64          `json:"bytes_out,omitempty"`
	DispatchMs float64        `json:"dispatch_ms,omitempty"`
	Placement  string         `json:"placement,omitempty"` // why this worker
	Class      string         `json:"class,omitempty"`
	CPUs       float64        `json:"reserved_cpus,omitempty"`
	MemoryMB   int            `json:"reserved_memory_mb,omitempty"`
	Transfer   *TransferStats `json:"transfer,omitempty"`
}
