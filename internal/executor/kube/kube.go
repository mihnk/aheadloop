// Package kube is the Kubernetes execution backend. A worker with
// this backend (the "Kubernetes executor") registers with the central
// server like any worker and runs each assignment generation as one
// Kubernetes Job in a dedicated namespace. The Aheadloop engine stays
// authoritative for requests, policy, scheduling, quotas, identity,
// generations, cancellation, evidence and gates; Kubernetes places Pods,
// runs containers and enforces resources.
//
// Trust boundaries of one execution Pod:
//
//   - stage (init container, Aheadloop image, trusted): fetches the
//     verified inputs from this worker over TLS with a per-Job token and
//     verifies every file's digest while writing it into the workspace;
//   - main (the check's image, untrusted): runs the command with the
//     workspace, read-only artifacts and a scratch /tmp; it holds no
//     credential and no Kubernetes API token;
//   - collect (Aheadloop image, trusted): after the kubelet reports main
//     terminated and this worker decided to collect, uploads the declared
//     outputs (no symlink escapes) and exits.
//
// The exit status is the kubelet's terminated state of main, read from the
// Kubernetes API by this worker: never a file or message the check wrote.
// See docs/architecture/KUBERNETES_EXECUTOR.md.
package kube

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/kube"
	"github.com/mihnk/aheadloop/internal/protocol"
)

// Profile versions the execution profile (Pod template, isolation,
// mounts, environment): part of every verification identity.
// v2: the node selector is part of the profile. v3: so are the affinity,
// tolerations, priority class and the emptyDir size limits (podProfile).
const Profile = "kubernetes/v3"

// BuildProfile versions the BuildKit build Pod (v3: as Profile, plus the
// BuildKit state and output size limits).
const BuildProfile = "kubernetes-buildkit/v3"

// Config is the "kubernetes" section of worker.json.
type Config struct {
	Cluster        string `json:"cluster"`   // a name for the cluster (display, metrics)
	Namespace      string `json:"namespace"` // check executions
	BuildNamespace string `json:"build_namespace,omitempty"`
	Platform       string `json:"platform"` // os/arch of the execution nodes (nodeSelector)
	// Image is the Aheadloop image (pinned by digest) that runs the trusted
	// stage and collect containers.
	Image          string `json:"image"`
	ServiceAccount string `json:"service_account,omitempty"` // default "aheadloop-exec" (no RBAC)
	StageListen    string `json:"stage_listen,omitempty"`    // default ":7070"
	StageURL       string `json:"stage_url,omitempty"`       // default https://$POD_IP:<port>
	// Dynamic capacity: Jobs not yet running beyond MaxPending withhold
	// further slots; CreatePerSecond and CreateBurst bound Job creation.
	MaxPending      int     `json:"max_pending,omitempty"`
	CreatePerSecond float64 `json:"create_per_second,omitempty"`
	CreateBurst     int     `json:"create_burst,omitempty"`
	// Failure handling.
	UnschedulableSeconds int `json:"unschedulable_timeout_seconds,omitempty"`
	ImagePullSeconds     int `json:"image_pull_timeout_seconds,omitempty"`
	APIOutageSeconds     int `json:"api_outage_seconds,omitempty"`
	// Pod template (operator-controlled; never from repository configuration).
	RunAsUser       int64             `json:"run_as_user,omitempty"` // default 65532
	WorkspaceSizeMB int               `json:"workspace_size_mb,omitempty"`
	TmpSizeMB       int               `json:"tmp_size_mb,omitempty"`
	NodeSelector    map[string]string `json:"node_selector,omitempty"`
	// EquivalentNodes is the operator's statement that every node the
	// executions may be scheduled on is equivalent (operating system image,
	// kernel, container runtime). A namespaced executor cannot read Node
	// objects to check it, so without the statement results are never
	// reused (the profile says nodes=unverified).
	EquivalentNodes  bool              `json:"equivalent_nodes,omitempty"`
	Tolerations      []json.RawMessage `json:"tolerations,omitempty"`
	Affinity         json.RawMessage   `json:"affinity,omitempty"`
	RuntimeClass     string            `json:"runtime_class,omitempty"`
	PriorityClass    string            `json:"priority_class,omitempty"`
	ImagePullSecrets []string          `json:"image_pull_secrets,omitempty"`
	// BuildKit (optional): image builds in BuildNamespace.
	BuildKit *BuildKitConfig `json:"buildkit,omitempty"`
	// API (development only): an explicit API server instead of the Pod's
	// service account.
	API *kube.Config `json:"-"`
}

// BuildKitConfig configures rootless BuildKit build Pods.
type BuildKitConfig struct {
	Image       string `json:"image"` // moby/buildkit:<version>-rootless, pinned by digest
	Version     string `json:"version"`
	CacheSizeMB int    `json:"cache_size_mb,omitempty"` // build state emptyDir bound (default 4096)
	OutputMB    int    `json:"output_mb,omitempty"`     // output emptyDir bound (default 4096)
	// ProcessSandbox false runs RUN steps without a separate PID namespace
	// (--oci-worker-no-process-sandbox): weaker; see BUILD docs.
	ProcessSandbox bool `json:"process_sandbox"`
}

var (
	digestRef = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*@sha256:[0-9a-f]{64}$`)
	nsRE      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

func (c *Config) validate() error {
	if !nsRE.MatchString(c.Namespace) {
		return fmt.Errorf("kubernetes.namespace %q is not a valid namespace", c.Namespace)
	}
	if c.BuildNamespace != "" && !nsRE.MatchString(c.BuildNamespace) {
		return fmt.Errorf("kubernetes.build_namespace %q is not a valid namespace", c.BuildNamespace)
	}
	if f := strings.Split(c.Platform, "/"); len(f) < 2 || f[0] != "linux" || f[1] == "" {
		return fmt.Errorf("kubernetes.platform must be linux/<arch>, not %q", c.Platform)
	}
	if !digestRef.MatchString(c.Image) {
		return fmt.Errorf("kubernetes.image must be the Aheadloop image pinned by digest (name@sha256:...), not %q", c.Image)
	}
	if c.BuildKit != nil {
		if c.BuildNamespace == "" {
			return errors.New("kubernetes.buildkit needs kubernetes.build_namespace")
		}
		if !digestRef.MatchString(c.BuildKit.Image) {
			return fmt.Errorf("kubernetes.buildkit.image must be pinned by digest, not %q", c.BuildKit.Image)
		}
	}
	if c.RunAsUser == 0 {
		c.RunAsUser = 65532
	}
	if c.RunAsUser < 0 {
		return errors.New("kubernetes.run_as_user must be a non-root uid")
	}
	if c.ServiceAccount == "" {
		c.ServiceAccount = "aheadloop-exec"
	}
	if c.StageListen == "" {
		c.StageListen = ":7070"
	}
	if c.MaxPending <= 0 {
		c.MaxPending = 4
	}
	if c.CreatePerSecond <= 0 {
		c.CreatePerSecond = 2
	}
	if c.CreateBurst <= 0 {
		c.CreateBurst = 4
	}
	if c.UnschedulableSeconds <= 0 {
		c.UnschedulableSeconds = 600
	}
	if c.ImagePullSeconds <= 0 {
		c.ImagePullSeconds = 180
	}
	if c.APIOutageSeconds <= 0 {
		c.APIOutageSeconds = 300
	}
	if c.WorkspaceSizeMB <= 0 {
		c.WorkspaceSizeMB = 4096
	}
	if c.TmpSizeMB <= 0 {
		c.TmpSizeMB = 1024
	}
	if c.BuildKit != nil {
		if c.BuildKit.CacheSizeMB <= 0 {
			c.BuildKit.CacheSizeMB = 4096
		}
		if c.BuildKit.OutputMB <= 0 {
			c.BuildKit.OutputMB = 4096
		}
	}
	return nil
}

// Backend implements the worker backend with Kubernetes Jobs.
type Backend struct {
	cfg      Config
	worker   string // worker name (label)
	instance string // worker process instance (label)
	api      *kube.Client
	stage    *stageServer
	slots    int
	log      func(format string, args ...any)

	rmu     sync.Mutex
	version string
	verAt   time.Time

	mu        sync.Mutex
	jobs      map[string]*jobState // Job name -> state (this instance)
	created   int64
	deleted   int64
	createLim *rate
	images    map[string]string // build tag -> local docker archive (image outputs)
	watchErr  time.Time         // first failed watch since the last success (zero: healthy)
	lat       latencies
}

// New prepares the backend (no API traffic yet).
func New(cfg Config, worker, instance string, slots int, logf func(string, ...any)) (*Backend, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	kc := cfg.API
	if kc == nil {
		ic, err := kube.InCluster()
		if err != nil {
			return nil, err
		}
		kc = &ic
	}
	api, err := kube.New(*kc)
	if err != nil {
		return nil, err
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	b := &Backend{cfg: cfg, worker: labelValue(worker), instance: labelValue(instance), api: api, slots: slots, log: logf,
		jobs: map[string]*jobState{}, images: map[string]string{}, createLim: newRate(cfg.CreatePerSecond, cfg.CreateBurst)}
	st, err := newStageServer(b, cfg.StageListen, cfg.StageURL)
	if err != nil {
		return nil, err
	}
	b.stage = st
	return b, nil
}

// Start begins watching this worker's Pods (call once; ends with ctx).
func (b *Backend) Start(ctx context.Context) {
	go b.stage.serve(ctx)
	for _, ns := range b.namespaces() {
		go b.watchPods(ctx, ns)
	}
}

func (b *Backend) namespaces() []string {
	ns := []string{b.cfg.Namespace}
	if b.cfg.BuildKit != nil && b.cfg.BuildNamespace != b.cfg.Namespace {
		ns = append(ns, b.cfg.BuildNamespace)
	}
	return ns
}

// Name implements executor.Executor.
func (b *Backend) Name() string { return "kubernetes" }

// RuntimeID identifies the cluster API (gitVersion) and platform:
// "kubernetes v1.37.0 linux/arm64" (cached for 30 s).
func (b *Backend) RuntimeID(ctx context.Context) (string, error) {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	if b.version != "" && time.Since(b.verAt) < 30*time.Second {
		return "kubernetes " + b.version + " " + b.cfg.Platform, nil
	}
	v, err := b.api.Version(ctx)
	if err != nil {
		return "", fmt.Errorf("kubernetes API is not available: %w", err)
	}
	b.version, b.verAt = v, time.Now()
	return "kubernetes " + v + " " + b.cfg.Platform, nil
}

// RunProfile is the execution profile: the template version and every
// operator setting that can change what a check computes.
func (b *Backend) RunProfile() string {
	p := fmt.Sprintf("%s;uid=%d;seccomp=RuntimeDefault", Profile, b.cfg.RunAsUser)
	if b.cfg.RuntimeClass != "" {
		p += ";runtimeClass=" + b.cfg.RuntimeClass
	}
	return p + b.nodeProfile() + b.podProfile(false)
}

// podProfile is a canonical digest of the operator's Pod settings that are
// not readable labels but change where a check runs or what it may use:
// node affinity, tolerations (both select node pools like a node
// selector), the priority class (preemption) and the emptyDir size limits
// of the workspace, artifacts, /tmp and caches (and, for build Pods, of the
// BuildKit state and output). Raw JSON is re-encoded with sorted keys, so
// equivalent configurations share a profile.
func (b *Backend) podProfile(build bool) string {
	canon := func(r json.RawMessage) any {
		var v any
		if len(r) == 0 || json.Unmarshal(r, &v) != nil {
			return string(r) // validated by the API server; kept verbatim
		}
		return v
	}
	tol := make([]any, 0, len(b.cfg.Tolerations))
	for _, t := range b.cfg.Tolerations {
		tol = append(tol, canon(t))
	}
	p := map[string]any{"affinity": canon(b.cfg.Affinity), "tolerations": tol, "priority_class": b.cfg.PriorityClass,
		"workspace_mb": b.cfg.WorkspaceSizeMB, "tmp_mb": b.cfg.TmpSizeMB}
	if build && b.cfg.BuildKit != nil {
		p["buildkit_cache_mb"], p["buildkit_output_mb"] = b.cfg.BuildKit.CacheSizeMB, b.cfg.BuildKit.OutputMB
	}
	raw, _ := json.Marshal(p) // map keys sorted
	sum := sha256.Sum256(raw)
	return ";pod=sha256:" + hex.EncodeToString(sum[:])
}

// nodeProfile names the nodes an execution may run on (operating system and
// architecture always, plus the operator's node selector): executions on
// differently selected node pools never share an identity, so their results
// are never reused for each other. Node-level details the API does not
// expose to a namespaced executor (container runtime and kernel versions)
// are not part of it (documented).
func (b *Backend) nodeProfile() string {
	keys := make([]string, 0, len(b.cfg.NodeSelector))
	for k := range b.cfg.NodeSelector {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(";node:" + k + "=" + b.cfg.NodeSelector[k])
	}
	if b.cfg.EquivalentNodes {
		sb.WriteString(";" + executor.NodesAsserted)
	} else {
		sb.WriteString(";" + executor.NodesUnverified)
	}
	return sb.String()
}

// Available reports whether the Kubernetes API answers.
func (b *Backend) Available(ctx context.Context) error {
	_, err := b.api.Version(ctx)
	return err
}

// Resolve identifies an image: Kubernetes execution needs references
// pinned by digest (the cluster pulls them; Aheadloop does not implement a
// registry client to resolve tags). The image ID is that digest.
func (b *Backend) Resolve(ctx context.Context, ref string) (evidence.Environment, error) {
	env := evidence.Environment{Executor: "kubernetes", ImageRef: ref, Profile: b.RunProfile(), Platform: b.cfg.Platform}
	if !digestRef.MatchString(ref) {
		return env, fmt.Errorf("image %s: the Kubernetes executor runs only images pinned by digest (name@sha256:...)", ref)
	}
	env.ImageID = ref[strings.LastIndex(ref, "@")+1:]
	rt, err := b.RuntimeID(ctx)
	if err != nil {
		return env, err
	}
	env.Runtime = rt
	return env, nil
}

// Cleanup removes every Job this worker created in earlier processes
// (their generations ended when the old instance stopped heartbeating).
func (b *Backend) Cleanup(ctx context.Context) (int, error) {
	n := 0
	var errs []error
	for _, ns := range b.namespaces() {
		jobs, _, err := b.api.ListJobs(ctx, ns, selector(b.worker, ""))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, j := range jobs {
			if j.Metadata.Labels[labelInstance] == b.instance {
				continue
			}
			if err := b.api.DeleteJob(ctx, ns, j.Metadata.Name); err != nil {
				errs = append(errs, err)
				continue
			}
			n++
		}
	}
	return n, errors.Join(errs...)
}

// Capacity is the number of slots to advertise now: the configured slots,
// minus those withheld while Kubernetes has more than max_pending of this
// worker's Jobs not yet running (backpressure: a large queue never turns
// into a Pod creation storm).
func (b *Backend) Capacity() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.slots - b.withheldLocked()
}

func (b *Backend) withheldLocked() int {
	notRunning, held := 0, len(b.jobs)
	for _, j := range b.jobs {
		if j.state == statePending || j.state == stateUnschedulable || j.state == stateStarting || j.state == stateCreating {
			notRunning++
		}
	}
	if notRunning < b.cfg.MaxPending {
		return 0
	}
	// Accept nothing beyond what is already held.
	return max(0, b.slots-held)
}

// Status reports the backend's state for heartbeats (observability).
func (b *Backend) Status() *protocol.KubeStatus {
	apiReqs, apiErrs := b.api.Stats()
	lat := map[string]protocol.KubeLatency{}
	for k, v := range b.Latencies() {
		lat[k] = protocol.KubeLatency{P50ms: v[0], P95ms: v[1], N: int(v[2])}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	st := &protocol.KubeStatus{Cluster: b.cfg.Cluster, APIVersion: b.version, Namespace: b.cfg.Namespace, BuildNamespace: b.cfg.BuildNamespace,
		States: map[string]int{}, MaxJobs: b.slots, MaxPending: b.cfg.MaxPending, Withheld: b.withheldLocked(), CreateRate: b.cfg.CreatePerSecond,
		Created: b.created, Deleted: b.deleted, APIErrors: apiErrs, APIRequests: apiReqs, Latency: lat, MeasuredAt: time.Now().UTC()}
	for name, j := range b.jobs {
		st.States[j.state]++
		w := protocol.KubeWorkload{Job: name, Assignment: j.assignment, Generation: j.generation, Kind: j.kind, State: j.state, Reason: j.reason,
			Node: j.node, CPUs: j.cpus, MemoryMB: j.mem, Created: j.created, Scheduled: j.scheduled, Started: j.started}
		st.Workloads = append(st.Workloads, w)
	}
	return st
}

// EnsureBuilder reports the per-Pod limits of build Pods: every build runs
// with exactly the check's CPU and memory as Kubernetes limits, so any
// build with at least the minimum below is enforced.
func (b *Backend) EnsureBuilder(ctx context.Context) (executor.BuilderLimits, error) {
	if b.cfg.BuildKit == nil {
		return executor.BuilderLimits{}, errors.New("no BuildKit configured")
	}
	return executor.BuilderLimits{Name: "kubernetes-pod-limits", CPUs: minBuildCPUs, MemoryMB: minBuildMemMB}, nil
}

// Builds report whether image builds are offered.
func (b *Backend) Builds() bool { return b.cfg.BuildKit != nil }

// PerJobLimits: build limits are per Pod (no shared limited builder).
func (b *Backend) PerJobLimits() bool { return true }

const (
	minBuildCPUs  = 0.25
	minBuildMemMB = 512
)

// BuildEnvironment identifies the BuildKit build environment.
func (b *Backend) BuildEnvironment(ctx context.Context) (evidence.Environment, error) {
	if b.cfg.BuildKit == nil {
		return evidence.Environment{}, errors.New("no BuildKit configured")
	}
	rt, err := b.RuntimeID(ctx)
	if err != nil {
		return evidence.Environment{}, err
	}
	sandbox := "process"
	if !b.cfg.BuildKit.ProcessSandbox {
		sandbox = "none"
	}
	return evidence.Environment{Executor: "kubernetes", Runtime: rt, Platform: b.cfg.Platform,
		Profile: fmt.Sprintf("%s;buildkit=%s;sandbox=%s", BuildProfile, b.cfg.BuildKit.Image[strings.LastIndex(b.cfg.BuildKit.Image, "@")+1:], sandbox) + b.nodeProfile() + b.podProfile(true)}, nil
}

// ImageIdentity, LoadImage: consuming a built image (image_from) needs
// the image in the node's image store; Kubernetes pulls from registries
// and Aheadloop never pushes. Not supported by this backend.
func (b *Backend) ImageIdentity(ctx context.Context, ref, platform string) (executor.ImageIdentity, error) {
	return executor.ImageIdentity{}, errImageFrom
}

// LoadImage is not supported (see ImageIdentity).
func (b *Backend) LoadImage(ctx context.Context, archive string) error { return errImageFrom }

var errImageFrom = errors.New("the Kubernetes executor cannot run a built image (image_from): Aheadloop never pushes images to a registry the cluster could pull from; run such checks on a Docker worker")

// SaveImage hands over the archive of an image-output build (built as a
// Docker archive by BuildKit).
func (b *Backend) SaveImage(ctx context.Context, id, dst string) error {
	b.mu.Lock()
	src, ok := b.images[id]
	b.mu.Unlock()
	if !ok {
		return fmt.Errorf("no built image %s", id)
	}
	return os.Rename(src, dst)
}

// RemoveImage forgets a build's archive.
func (b *Backend) RemoveImage(ctx context.Context, ref string) error {
	b.mu.Lock()
	src := b.images[ref]
	delete(b.images, ref)
	b.mu.Unlock()
	if src != "" {
		os.Remove(src)
	}
	return nil
}

// ---------- naming ----------

const (
	labelManaged    = "app.kubernetes.io/managed-by"
	labelWorker     = "aheadloop.mihnk.org/worker"
	labelInstance   = "aheadloop.mihnk.org/instance"
	labelAssignment = "aheadloop.mihnk.org/assignment"
	labelGeneration = "aheadloop.mihnk.org/generation"
	labelJob        = "aheadloop.mihnk.org/job"
	labelKind       = "aheadloop.mihnk.org/kind"
	labelNetwork    = "aheadloop.mihnk.org/network"
)

func selector(worker, job string) string {
	s := labelManaged + "=aheadloop," + labelWorker + "=" + worker
	if job != "" {
		s += "," + labelJob + "=" + job
	}
	return s
}

var labelBad = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// labelValue makes s a valid label value (≤ 63, alphanumeric ends).
func labelValue(s string) string {
	s = labelBad.ReplaceAllString(s, "-")
	if len(s) > 63 {
		s = s[:63]
	}
	return strings.Trim(s, "-._")
}

// jobName is deterministic per assignment generation: a retried create of
// the same generation finds the same Job; another generation never does.
func jobName(assignment string, generation int) (string, error) {
	a := strings.ToLower(strings.ReplaceAll(assignment, "_", "-"))
	if !nsRE.MatchString(a) || len(a) > 40 || generation <= 0 {
		return "", fmt.Errorf("invalid assignment %q generation %d", assignment, generation)
	}
	return "al-" + a + "-g" + strconv.Itoa(generation), nil
}
