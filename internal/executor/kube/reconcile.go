package kube

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/kube"
)

// Workload states (KubeStatus.States).
const (
	stateCreating      = "creating"
	statePending       = "pending"       // created, not scheduled yet
	stateUnschedulable = "unschedulable" // the scheduler reported it cannot place the Pod
	stateStarting      = "starting"      // scheduled: pulling images, staging inputs
	stateRunning       = "running"       // the check container runs
	stateCollecting    = "collecting"    // the check ended; outputs and logs are collected
	stateFinished      = "finished"
)

// jobState is one Job of this worker instance.
type jobState struct {
	name, namespace string
	assignment      string
	generation      int
	kind            string
	cpus            float64
	mem             int
	token           string
	created         time.Time

	// staging and collection (stage.go)
	stageDir  string // the materialized workspace (run) or context root (build)
	artifacts []stagedArtifact
	outDir    string   // where uploaded outputs are extracted
	outPaths  []string // declared output paths to collect
	outMax    int64
	// outRegularOnly: uploaded outputs must be regular files (build
	// outputs: the image archive), never links or directories.
	outRegularOnly bool
	staged         bool
	decision       chan collectDecision // set once main terminated
	decided        bool
	readOnce       sync.Once
	read           chan struct{} // closed when the collector received the decision
	uploaded       chan struct{}
	uploadErr      error
	uploadDone     bool

	// observed (reconciler; mu of Backend)
	state     string
	reason    string
	node      string
	scheduled time.Time
	started   time.Time
	podUID    string
	pod       *kube.Pod
	podGone   bool // the Pod was deleted (not by us)
	replaced  bool // Kubernetes created a second Pod for the Job
	notify    chan struct{}
	deleting  bool
}

type stagedArtifact struct {
	index  int
	src    string // local directory or file
	file   bool
	target string // container path
}

type collectDecision struct {
	Collect bool     `json:"collect"`
	Paths   []string `json:"paths,omitempty"`
	Reason  string   `json:"reason,omitempty"`
}

func (j *jobState) wake() {
	select {
	case j.notify <- struct{}{}:
	default:
	}
}

// watchPods keeps the Pods of this worker's Jobs in a namespace up to
// date: a list, then a watch from its resource version; on a 410 (expired
// version) or error it lists again with backoff. Every Job's state is
// derived only from what the API reports.
func (b *Backend) watchPods(ctx context.Context, ns string) {
	backoff := time.Second
	for ctx.Err() == nil {
		pods, rv, err := b.api.ListPods(ctx, ns, selector(b.worker, ""))
		if err != nil {
			b.watchFailed(err)
			sleepCtx(ctx, backoff)
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		b.watchOK()
		seen := map[string]bool{}
		for i := range pods {
			seen[pods[i].Metadata.UID] = true
			b.observe("MODIFIED", &pods[i])
		}
		b.forgetMissing(ns, seen)
		for ctx.Err() == nil {
			rv, err = b.api.WatchPods(ctx, ns, selector(b.worker, ""), rv, func(ev kube.WatchEvent[kube.Pod]) {
				b.watchOK()
				b.observe(ev.Type, &ev.Object)
			})
			if err != nil {
				if !kube.IsGone(err) {
					b.watchFailed(err)
					sleepCtx(ctx, backoff)
					backoff = min(backoff*2, 30*time.Second)
				}
				break // list again
			}
			backoff = time.Second
		}
	}
}

func (b *Backend) watchFailed(err error) {
	b.mu.Lock()
	if b.watchErr.IsZero() {
		b.watchErr = time.Now()
		b.log("kubernetes watch: %v", err)
	}
	for _, j := range b.jobs {
		j.wake()
	}
	b.mu.Unlock()
}

func (b *Backend) watchOK() {
	b.mu.Lock()
	b.watchErr = time.Time{}
	b.mu.Unlock()
}

// apiOutage is how long the API has been failing (0: healthy).
func (b *Backend) apiOutage() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.watchErr.IsZero() {
		return 0
	}
	return time.Since(b.watchErr)
}

// forgetMissing marks Pods that disappeared while no watch was running.
func (b *Backend) forgetMissing(ns string, seen map[string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, j := range b.jobs {
		if j.namespace == ns && j.podUID != "" && !seen[j.podUID] && !j.deleting {
			j.podGone = true
			j.wake()
		}
	}
}

// observe applies one Pod event to its Job's state.
func (b *Backend) observe(typ string, p *kube.Pod) {
	name := p.Metadata.Labels[labelJob]
	b.mu.Lock()
	defer b.mu.Unlock()
	j := b.jobs[name]
	if j == nil || p.Metadata.Labels[labelInstance] != b.instance {
		return // not ours (another instance, or already finished)
	}
	if j.podUID != "" && j.podUID != p.Metadata.UID {
		if typ != "DELETED" {
			j.replaced = true // never accepted: only the first Pod of a generation counts
			j.wake()
		}
		return
	}
	j.podUID = p.Metadata.UID
	if typ == "DELETED" {
		if !j.deleting {
			j.podGone = true
		}
		j.wake()
		return
	}
	cp := *p
	j.pod = &cp
	j.node = p.Spec.NodeName
	if c := p.Condition("PodScheduled"); c != nil {
		switch {
		case c.Status == "True" && j.scheduled.IsZero():
			// Measured when the watch delivers it: API timestamps have
			// one-second resolution, finer than the latencies measured.
			j.scheduled = time.Now()
			b.lat.observe("schedule", j.scheduled.Sub(j.created))
		case c.Status == "False" && c.Reason == "Unschedulable":
			j.state, j.reason = stateUnschedulable, c.Message
		}
	}
	if cs := p.ContainerStatus(cMain); cs != nil && cs.State.Terminated != nil && j.started.IsZero() {
		// A check that ended before a watch event showed it running.
		j.started = time.Now()
		b.lat.observe("start", j.started.Sub(j.created))
	}
	if j.state != stateCollecting && j.state != stateFinished {
		switch {
		case p.Status.Phase == "Pending" && j.scheduled.IsZero() && j.state != stateUnschedulable:
			j.state, j.reason = statePending, ""
		case p.Status.Phase == "Pending" && !j.scheduled.IsZero():
			j.state, j.reason = stateStarting, waitingReason(p)
		case p.Status.Phase == "Running":
			if cs := p.ContainerStatus(cMain); cs != nil && cs.State.Running != nil {
				if j.started.IsZero() {
					j.started = time.Now() // as observed (see schedule)
					b.lat.observe("start", j.started.Sub(j.created))
				}
				j.state, j.reason = stateRunning, ""
			} else {
				j.state, j.reason = stateStarting, waitingReason(p)
			}
		}
	}
	j.wake()
}

// waitingReason is the first waiting container's reason (image pull,
// container creation), as the kubelet reports it.
func waitingReason(p *kube.Pod) string {
	all := append(append([]kube.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...)
	for _, cs := range all {
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" {
			if w.Message != "" {
				return w.Reason + ": " + w.Message
			}
			return w.Reason
		}
	}
	return ""
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// ---------- measurements ----------

// latencies keep recent measured latencies (bounded) for reports.
type latencies struct {
	mu sync.Mutex
	v  map[string][]time.Duration
}

func (l *latencies) observe(kind string, d time.Duration) {
	if d < 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.v == nil {
		l.v = map[string][]time.Duration{}
	}
	s := append(l.v[kind], d)
	if len(s) > 512 {
		s = s[len(s)-512:]
	}
	l.v[kind] = s
}

// Latencies returns p50/p95 (ms) of each measured latency kind.
func (b *Backend) Latencies() map[string][3]float64 {
	b.lat.mu.Lock()
	defer b.lat.mu.Unlock()
	out := map[string][3]float64{}
	for k, s := range b.lat.v {
		c := append([]time.Duration(nil), s...)
		sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
		p := func(q float64) float64 { return float64(c[int(q*float64(len(c)-1))].Microseconds()) / 1000 }
		out[k] = [3]float64{p(0.5), p(0.95), float64(len(c))}
	}
	return out
}

// ---------- rate ----------

// rate is a token bucket for Job creation.
type rate struct {
	mu     sync.Mutex
	r, cap float64
	tokens float64
	last   time.Time
}

func newRate(r float64, burst int) *rate {
	return &rate{r: r, cap: float64(burst), tokens: float64(burst), last: time.Now()}
}

func (r *rate) wait(ctx context.Context) error {
	for {
		r.mu.Lock()
		now := time.Now()
		r.tokens = min(r.cap, r.tokens+now.Sub(r.last).Seconds()*r.r)
		r.last = now
		if r.tokens >= 1 {
			r.tokens--
			r.mu.Unlock()
			return nil
		}
		d := time.Duration((1 - r.tokens) / r.r * float64(time.Second))
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
	}
}
