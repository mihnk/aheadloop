// Package executor defines the execution backend boundary. Everything below
// it (container runtime, images, toolchains) is integrated infrastructure.
package executor

import (
	"context"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
)

// Spec describes one execution attempt.
type Spec struct {
	AttemptID string
	Check     config.Resolved
	Env       evidence.Environment // resolved image
	Workspace string               // host directory mounted read-write at /workspace (a private copy of the snapshot)
	CacheDirs map[string]string    // cache name -> host directory
	// ScratchCaches names the caches that live only for this execution
	// (execution scope, or an empty cache instead of a project one): an
	// executor that keeps caches outside CacheDirs removes them afterwards.
	ScratchCaches map[string]bool
	// Mounts are additional read-only bind mounts (consumed artifacts):
	// private copies the daemon materialised and verified.
	Mounts   []Mount
	LogPath  string
	LogLimit int64
	// ReadOnlyWorkspace mounts Workspace read-only (a shared,
	// verified input tree; "workspace": "readonly" checks).
	ReadOnlyWorkspace bool
	// RunImage, if set, is the local reference the container runs (a
	// built image consumed with image_from): Env.ImageID is then the
	// image's content identity, which is not a runnable reference.
	RunImage string
	// Assignment and Generation (remote workers) name the assignment
	// generation this execution belongs to: backends that create external
	// workloads derive deterministic names from them.
	Assignment string
	Generation int
}

// Mount is one read-only bind mount.
type Mount struct {
	Source string `json:"source"` // host path created by the daemon
	Target string `json:"target"` // absolute container path
}

// BuildSpec describes one image build.
type BuildSpec struct {
	AttemptID string
	Check     config.Resolved
	Context   string // host directory: a private copy of the build context
	Tag       string // local tag applied to the built image (image output)
	OCIDest   string // destination of the OCI layout tarball (oci output)
	LogPath   string
	LogLimit  int64
	// see Spec.Assignment.
	Assignment string
	Generation int
}

// BaseImage is an image a build started FROM, as resolved locally after
// the build (best effort; provenance, not identity).
type BaseImage struct {
	Ref string `json:"ref"`
	ID  string `json:"id,omitempty"`
}

// BuildResult is a build's outcome and output.
type BuildResult struct {
	Result
	// ImageID is the built image's content identity (image output): the
	// platform image manifest digest where the image store exposes it, else
	// the image configuration digest. Never a tag, never the image index
	// digest (which changes with attestations). See ImageIdentity.
	ImageID    string         `json:"image_id,omitempty"`
	Identity   *ImageIdentity `json:"identity,omitempty"`
	Platform   string         `json:"platform,omitempty"`
	Builder    string         `json:"builder,omitempty"` // builder identity (e.g. "docker 29.9.3 linux/arm64 (docker-build/v2)")
	BaseImages []BaseImage    `json:"base_images,omitempty"`
	// Provenance is the builder's provenance attestation predicate (raw
	// JSON, bounded), when the builder produced one. Metadata, not identity.
	Provenance []byte `json:"-"`
}

// ImageIdentity distinguishes the identifiers of a built image.
// They are not interchangeable: the local image ID depends on
// the image store (containerd: the index or manifest digest; classic: the
// configuration digest); the index digest changes whenever attestations
// change; the manifest digest covers the configuration and the compressed
// layers; the configuration digest covers the runtime configuration and the
// uncompressed layers.
type ImageIdentity struct {
	Kind           string `json:"kind"` // what ImageID is: oci-manifest | image-config
	LocalID        string `json:"local_id,omitempty"`
	IndexDigest    string `json:"index_digest,omitempty"`
	ManifestDigest string `json:"manifest_digest,omitempty"`
	ConfigDigest   string `json:"config_digest,omitempty"`
	// Attestations: "provenance (mode=min)" when the builder attached one,
	// "not supported by this builder" otherwise.
	Attestations string `json:"attestations,omitempty"`
}

// Identity kinds.
const (
	IdentityManifest = "oci-manifest"
	IdentityConfig   = "image-config"
)

// BuilderLimits describes a builder that enforces CPU and memory limits.
// Zero means no limit is enforced.
type BuilderLimits struct {
	Name     string  `json:"name,omitempty"`
	CPUs     float64 `json:"cpus,omitempty"`
	MemoryMB int     `json:"memory_mb,omitempty"`
}

// Enforced reports whether both CPU and memory limits are enforced.
func (b BuilderLimits) Enforced() bool { return b.CPUs > 0 && b.MemoryMB > 0 }

// Satisfies reports whether the builder's limits are at most the
// requested ones (a build on it can never use more).
func (b BuilderLimits) Satisfies(cpus float64, memoryMB int) bool {
	return b.Enforced() && b.CPUs <= cpus && b.MemoryMB <= memoryMB
}

// Result of an attempt.
type Result struct {
	Outcome      evidence.Outcome `json:"outcome"`
	ExitCode     int              `json:"exit_code"`
	Reason       string           `json:"reason,omitempty"`
	StartedAt    time.Time        `json:"started_at"`
	FinishedAt   time.Time        `json:"finished_at"`
	LogDigest    string           `json:"log_digest,omitempty"`
	LogBytes     int64            `json:"log_bytes"`
	LogTruncated bool             `json:"log_truncated,omitempty"`
	Tail         string           `json:"tail,omitempty"`
}

// Node equivalence markers of an execution profile. An executor whose
// executions may run on nodes it cannot show to be equivalent (Kubernetes
// without the operator's equivalent_nodes statement) marks its profile
// NodesUnverified, and results executed there are never reused: the
// identity cannot capture the node environment that ran them.
const (
	NodesUnverified = "nodes=unverified"
	NodesAsserted   = "nodes=asserted-equivalent"
)

// ProfileReusable reports whether results executed under this execution
// profile may be reused.
func ProfileReusable(profile string) bool {
	return !strings.Contains(profile, ";"+NodesUnverified)
}

type noPullKey struct{}

// WithoutPull marks a context whose Resolve calls must never pull an image
// (gate evaluation and read-only views: an image that is not present means
// the environment cannot be identified, which fails closed).
func WithoutPull(ctx context.Context) context.Context {
	return context.WithValue(ctx, noPullKey{}, true)
}

// PullAllowed reports whether Resolve may pull for this context.
func PullAllowed(ctx context.Context) bool { return ctx.Value(noPullKey{}) == nil }

// Executor runs checks.
type Executor interface {
	Name() string
	// Resolve returns the execution environment identity for an image reference.
	Resolve(ctx context.Context, imageRef string) (evidence.Environment, error)
	// Run executes a check. Cancelling ctx stops the execution; the result is
	// then Cancelled (or TimedOut when the check's own timeout expired).
	Run(ctx context.Context, s Spec) Result
	// Cleanup removes leftovers of previous daemon runs (crash recovery).
	Cleanup(ctx context.Context) (int, error)
	// Build builds a container image. Cancelling ctx stops it.
	Build(ctx context.Context, s BuildSpec) BuildResult
	// BuildEnvironment identifies the builder for image builds (executor,
	// runtime and build profile; no image).
	BuildEnvironment(ctx context.Context) (evidence.Environment, error)
}
