package kube

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/imagearchive"
	"github.com/mihnk/aheadloop/internal/kube"
)

// Run executes one check as a Kubernetes Job.
func (b *Backend) Run(ctx context.Context, s executor.Spec) executor.Result {
	res := executor.Result{StartedAt: time.Now().UTC(), ExitCode: -1}
	errored := func(why string) executor.Result {
		res.Outcome, res.Reason, res.FinishedAt = evidence.Errored, why, time.Now().UTC()
		return res
	}
	if s.RunImage != "" {
		return errored(errImageFrom.Error())
	}
	c := s.Check
	if !digestRef.MatchString(s.Env.ImageRef) || !strings.HasSuffix(s.Env.ImageRef, "@"+s.Env.ImageID) {
		return errored(fmt.Sprintf("image %s: the Kubernetes executor runs only images pinned by digest", s.Env.ImageRef))
	}
	name, err := jobName(s.Assignment, s.Generation)
	if err != nil {
		return errored(err.Error())
	}
	user, err := parseUser(c.User, b.cfg.RunAsUser)
	if err != nil {
		return errored(err.Error())
	}
	w := &workload{kind: "run", name: name, namespace: b.cfg.Namespace, assignment: s.Assignment, generation: s.Generation, image: s.Env.ImageRef,
		command: c.Run, env: c.Env, workingDir: "/workspace", cpus: c.CPUs, memMB: c.MemoryMB, network: c.Network == "bridge", tmpMB: c.TmpMB,
		readOnlyWS: s.ReadOnlyWorkspace, readOnlyFS: c.ReadOnlyRootFS, user: user, caches: c.Caches,
		deadline: int64(c.TimeoutSeconds + b.cfg.ImagePullSeconds + 120)}
	js := &jobState{name: name, namespace: w.namespace, assignment: s.Assignment, generation: s.Generation, kind: "run", cpus: c.CPUs, mem: c.MemoryMB,
		stageDir: s.Workspace, outDir: s.Workspace, outMax: 0}
	for i, m := range s.Mounts {
		fi, err := os.Stat(m.Source)
		if err != nil {
			return errored("artifact: " + err.Error())
		}
		am := artifactMount{index: i, target: m.Target, file: !fi.IsDir(), name: filepath.Base(m.Source)}
		w.artifacts = append(w.artifacts, am)
		js.artifacts = append(js.artifacts, stagedArtifact{index: i, src: m.Source, file: am.file, target: m.Target})
	}
	if !s.ReadOnlyWorkspace {
		for _, o := range c.Outputs {
			js.outPaths = append(js.outPaths, o.Path)
			js.outMax += int64(max(o.MaxMB, 1)) << 20
		}
	}
	out := b.execute(ctx, w, js, s.LogPath, s.LogLimit, time.Duration(c.TimeoutSeconds)*time.Second)
	res.ExitCode, res.LogBytes, res.LogTruncated, res.Tail, res.LogDigest = out.exit, out.logBytes, out.logTruncated, out.tail, out.logDigest
	res.Outcome, res.Reason, res.FinishedAt = out.outcome, out.reason, time.Now().UTC()
	if out.outcome == evidence.Passed && len(js.outPaths) > 0 && out.collectErr != nil {
		res.Outcome, res.Reason = evidence.Errored, "outputs could not be collected: "+out.collectErr.Error()
	}
	return res
}

type outcome struct {
	outcome      evidence.Outcome
	reason       string
	exit         int
	logBytes     int64
	logTruncated bool
	tail         string
	logDigest    string
	collectErr   error
}

// execute creates the Job and follows it to a terminal state. Only the
// kubelet's terminated state of the main container decides passed or
// failed; everything else (image pull, scheduling, eviction, deletion, API
// outage, staging) ends as errored or interrupted, never as a verdict.
func (b *Backend) execute(ctx context.Context, w *workload, js *jobState, logPath string, logLimit int64, timeout time.Duration) outcome {
	o := outcome{exit: -1}
	fail := func(oc evidence.Outcome, why string) outcome { o.outcome, o.reason = oc, why; return o }
	job, err := b.job(w)
	if err != nil {
		return fail(evidence.Errored, err.Error())
	}
	tok := make([]byte, 32)
	rand.Read(tok)
	js.token = hex.EncodeToString(tok)
	js.notify, js.decision, js.uploaded, js.read = make(chan struct{}, 1), make(chan collectDecision, 1), make(chan struct{}), make(chan struct{})
	js.state, js.created = stateCreating, time.Now()
	b.mu.Lock()
	if _, dup := b.jobs[js.name]; dup {
		b.mu.Unlock()
		return fail(evidence.Errored, "this generation is already running here")
	}
	b.jobs[js.name] = js
	b.mu.Unlock()
	b.stage.register(js)
	defer func() {
		b.stage.unregister(js)
		b.mu.Lock()
		delete(b.jobs, js.name)
		b.mu.Unlock()
	}()
	// Creation is rate-limited (no Pod creation storm from a large queue).
	t0 := time.Now()
	if err := b.createLim.wait(ctx); err != nil {
		return fail(evidence.Cancelled, "cancelled")
	}
	b.lat.observe("admission-wait", time.Since(t0))
	t1 := time.Now()
	created, err := b.create(ctx, job)
	if err != nil {
		if ctx.Err() != nil {
			return fail(evidence.Cancelled, "cancelled")
		}
		return fail(evidence.Errored, "create Job: "+err.Error())
	}
	b.lat.observe("create", time.Since(t1))
	b.mu.Lock()
	js.created = t1 // schedule and start latencies count from the Job's creation
	b.mu.Unlock()
	defer b.cleanup(js)
	// Only a Pod whose controller is this Job object (by UID) can decide
	// the outcome: labels are copied by anyone who can create Pods.
	jobUID := created.Metadata.UID
	if jobUID == "" {
		return fail(evidence.Errored, "the Kubernetes API returned the Job without a UID")
	}
	// The Pod's credential: token, the staging server's certificate and URL,
	// owned by the Job (garbage-collected with it). Never read back.
	sec := &kube.Secret{Metadata: kube.ObjectMeta{Name: js.name, Namespace: js.namespace, Labels: job.Metadata.Labels,
		OwnerReferences: []kube.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: created.Metadata.Name, UID: created.Metadata.UID, Controller: kube.Ptr(true)}}},
		Type: "Opaque", Immutable: kube.Ptr(true), StringData: map[string]string{"token": js.token, "ca.crt": string(b.stage.caPEM), "url": b.stage.url}}
	if w.kind == "build" {
		// rootlesskit maps the build user to 0 and these ids to 1..64535,
		// all inside the Pod user namespace (hostUsers: false).
		sec.StringData["subuid"], sec.StringData["subgid"] = "user:1001:64535\n", "user:1001:64535\n"
	}
	if err := b.api.CreateSecret(ctx, sec); err != nil && !kube.IsAlreadyExists(err) {
		return fail(evidence.Errored, "create the Pod credential: "+err.Error())
	}
	b.mu.Lock()
	if js.state == stateCreating {
		js.state = statePending
	}
	b.mu.Unlock()

	var timer <-chan time.Time
	var killedByUs bool
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	lastJobCheck := time.Now()
	logs := &logFollower{}
	defer logs.stop()
	var term *kube.StateTerminated
	for term == nil {
		select {
		case <-ctx.Done():
			killedByUs = true
			b.deleteNow(js)
			o.exit = -1
			if logs.started() {
				b.finishLogs(js, logs, logPath, logLimit, &o)
			}
			if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
				return fail(evidence.TimedOut, fmt.Sprintf("exceeded timeout of %ds", int(timeout.Seconds())))
			}
			return fail(evidence.Cancelled, "cancelled")
		case <-timer:
			killedByUs = true
			b.deleteNow(js)
			b.finishLogs(js, logs, logPath, logLimit, &o)
			return fail(evidence.TimedOut, fmt.Sprintf("exceeded timeout of %ds", int(timeout.Seconds())))
		case <-js.notify:
		case <-tick.C:
		}
		if d := b.apiOutage(); d > time.Duration(b.cfg.APIOutageSeconds)*time.Second {
			return fail(evidence.Interrupted, fmt.Sprintf("the Kubernetes API has been unavailable for %s", d.Round(time.Second)))
		}
		if time.Since(lastJobCheck) > 10*time.Second {
			lastJobCheck = time.Now()
			if why, oc := b.checkJob(ctx, js); why != "" {
				return fail(oc, why)
			}
		}
		b.mu.Lock()
		pod, replaced, gone, state, reason, scheduled := js.pod, js.replaced, js.podGone, js.state, js.reason, js.scheduled
		b.mu.Unlock()
		switch {
		case replaced:
			return fail(evidence.Interrupted, "Kubernetes replaced the Pod of this generation (eviction or node loss); a replacement is never accepted")
		case gone:
			return fail(evidence.Interrupted, "the Pod was deleted outside Aheadloop")
		case pod == nil:
			if time.Since(js.created) > time.Duration(b.cfg.ImagePullSeconds)*time.Second {
				return fail(evidence.Errored, "Kubernetes did not create a Pod for the Job (admission, ResourceQuota or LimitRange?)")
			}
			continue
		case state == stateUnschedulable && time.Since(js.created) > time.Duration(b.cfg.UnschedulableSeconds)*time.Second:
			return fail(evidence.Errored, "unschedulable: "+reason)
		}
		if why := foreignPod(pod, jobUID, job); why != "" {
			killedByUs = true
			b.deleteNow(js)
			return fail(evidence.Errored, why)
		}
		if why := disrupted(pod); why != "" {
			return fail(evidence.Interrupted, why)
		}
		if cs := pod.ContainerStatus(cStage); cs != nil && cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			return fail(evidence.Errored, "staging the inputs failed: "+firstLine(cs.State.Terminated.Message, cs.State.Terminated.Reason))
		}
		if why := stuck(pod, scheduled, b.cfg.ImagePullSeconds); why != "" {
			return fail(evidence.Errored, why)
		}
		cs := pod.ContainerStatus(cMain)
		if cs == nil {
			continue
		}
		if (cs.State.Running != nil || cs.State.Terminated != nil) && !logs.started() {
			logs.start(b, js, pod.Metadata.Name, logPath, logLimit)
			if timeout > 0 {
				timer = time.After(timeout)
			}
		}
		if cs.State.Terminated != nil {
			if err := verifyImage(cs, w.image); err != nil {
				killedByUs = true
				b.deleteNow(js)
				return fail(evidence.Errored, err.Error())
			}
			term = cs.State.Terminated
		}
	}
	if ctx.Err() != nil {
		// Cancelled while the check ended: the cancellation wins, as with
		// the Docker executor; the server ignores a late result anyway.
		b.deleteNow(js)
		return fail(evidence.Cancelled, "cancelled")
	}
	o.exit = int(term.ExitCode)
	switch {
	case term.Reason == "OOMKilled":
		o.outcome, o.reason = evidence.Failed, fmt.Sprintf("killed: out of memory (limit %d MiB)", w.memMB)
	case term.Reason == "StartError" || term.Reason == "ContainerCannotRun":
		o.outcome, o.reason = evidence.Errored, "command could not be executed in the image: "+firstLine(term.Message, term.Reason)
	case term.ExitCode == 137 && !killedByUs:
		o.outcome, o.reason = evidence.Errored, "container was killed externally (SIGKILL)"
	case term.ExitCode == 0:
		o.outcome = evidence.Passed
	default:
		o.outcome, o.reason = evidence.Failed, fmt.Sprintf("exit code %d", term.ExitCode)
	}
	// Collection: only a passed execution publishes outputs.
	d := collectDecision{Collect: o.outcome == evidence.Passed && len(js.outPaths) > 0, Paths: js.outPaths}
	if !d.Collect {
		d.Paths = nil
	}
	b.mu.Lock()
	js.state = stateCollecting
	js.decided = true
	b.mu.Unlock()
	js.decision <- d
	if !d.Collect {
		// Let the collector learn it may exit (the Pod then ends cleanly);
		// deleting the Job stops it anyway.
		select {
		case <-js.read:
		case <-time.After(5 * time.Second):
		}
	}
	if d.Collect {
		select {
		case <-js.uploaded:
			o.collectErr = js.uploadErr
		case <-time.After(5 * time.Minute):
			o.collectErr = errors.New("the collector did not upload the outputs in time")
		case <-ctx.Done():
			o.collectErr = errors.New("cancelled during collection")
		}
	}
	b.finishLogs(js, logs, logPath, logLimit, &o)
	return o
}

// create creates the Job idempotently: an existing Job of the same name is
// adopted only if this instance created it for this generation (a create
// whose response was lost) and its Job spec, Pod template included, is
// exactly the one generated now (sameJob); anything else is a conflict and
// is never reused.
func (b *Backend) create(ctx context.Context, job *kube.Job) (*kube.Job, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	created, err := b.api.CreateJob(cctx, job)
	if err == nil {
		b.mu.Lock()
		b.created++
		b.mu.Unlock()
		return created, nil
	}
	if !kube.IsAlreadyExists(err) {
		return nil, err
	}
	ex, gerr := b.api.GetJob(cctx, job.Metadata.Namespace, job.Metadata.Name)
	if gerr != nil {
		return nil, gerr
	}
	if ex.Metadata.Labels[labelInstance] != b.instance || ex.Metadata.Labels[labelGeneration] != job.Metadata.Labels[labelGeneration] {
		return nil, fmt.Errorf("a Job named %s already exists and was not created by this worker instance", job.Metadata.Name)
	}
	if err := sameJob(ex, job); err != nil {
		return nil, fmt.Errorf("a Job named %s already exists with another spec; it is never adopted: %w", job.Metadata.Name, err)
	}
	return ex, nil
}

// foreignPod reports why a Pod that carries the Job's labels is not the
// Job's own Pod: its controller owner reference must name this Job's UID
// (the Job controller sets it; a bare Pod with copied labels has none or
// another), and its check container must run exactly the template's
// command and arguments. "" if it is the Job's Pod.
func foreignPod(p *kube.Pod, jobUID string, job *kube.Job) string {
	owned := false
	for _, r := range p.Metadata.OwnerReferences {
		if r.Controller != nil && *r.Controller {
			owned = r.APIVersion == "batch/v1" && r.Kind == "Job" && r.Name == job.Metadata.Name && r.UID == jobUID
			break // at most one controller reference
		}
	}
	if !owned {
		return fmt.Sprintf("Pod %s carries this Job's labels but is not controlled by it (owner reference); it is never accepted", p.Metadata.Name)
	}
	var want *kube.Container
	for i := range job.Spec.Template.Spec.Containers {
		if job.Spec.Template.Spec.Containers[i].Name == cMain {
			want = &job.Spec.Template.Spec.Containers[i]
		}
	}
	var got *kube.Container
	for i := range p.Spec.Containers {
		if p.Spec.Containers[i].Name == cMain {
			got = &p.Spec.Containers[i]
		}
	}
	if want == nil || got == nil || !slices.Equal(want.Command, got.Command) || !slices.Equal(want.Args, got.Args) {
		return fmt.Sprintf("Pod %s does not run the Job's check command; it is never accepted", p.Metadata.Name)
	}
	return ""
}

// sameJob compares an existing Job's spec with the generated one in a
// canonical encoding: every field Aheadloop sets (parallelism, retries,
// deadlines, the whole Pod spec: containers, images, commands, arguments,
// environment, security contexts, volumes, mounts, placement) and every
// Aheadloop label of the Pod template. Fields the API server adds and
// Aheadloop does not model (the Job controller's selector labels, unmodeled
// defaults) are not compared; resource quantities and raw JSON (affinity,
// tolerations) are compared by value, since the API server re-encodes them.
// A difference in any modeled field (including one the API server
// defaulted) refuses adoption: fail closed.
func sameJob(ex, gen *kube.Job) error {
	a, err := canonicalJobSpec(ex.Spec, gen.Spec.Template.Metadata.Labels)
	if err != nil {
		return err
	}
	b, err := canonicalJobSpec(gen.Spec, gen.Spec.Template.Metadata.Labels)
	if err != nil {
		return err
	}
	if !bytes.Equal(a, b) {
		return errors.New("the Pod template differs from the generated one")
	}
	return nil
}

// canonicalJobSpec encodes a Job spec for comparison: the template's
// metadata is reduced to the given label keys, quantities are normalized to
// milli-units and raw JSON values are re-encoded with sorted keys.
func canonicalJobSpec(js kube.JobSpec, keys map[string]string) ([]byte, error) {
	raw, err := json.Marshal(js)
	if err != nil {
		return nil, err
	}
	var c kube.JobSpec // a deep copy: normalization never touches the original
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	labels := map[string]string{}
	for k := range keys {
		if v, ok := c.Template.Metadata.Labels[k]; ok {
			labels[k] = v
		}
	}
	c.Template.Metadata = kube.ObjectMeta{Labels: labels}
	ps := &c.Template.Spec
	for _, cs := range [][]kube.Container{ps.InitContainers, ps.Containers} {
		for i := range cs {
			for _, m := range []map[string]string{cs[i].Resources.Requests, cs[i].Resources.Limits} {
				for k, v := range m {
					if m[k], err = canonicalQuantity(v); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	for i := range ps.Volumes {
		if e := ps.Volumes[i].EmptyDir; e != nil && e.SizeLimit != "" {
			if e.SizeLimit, err = canonicalQuantity(e.SizeLimit); err != nil {
				return nil, err
			}
		}
	}
	if ps.Affinity, err = canonicalJSON(ps.Affinity); err != nil {
		return nil, err
	}
	for i := range ps.Tolerations {
		if ps.Tolerations[i], err = canonicalJSON(ps.Tolerations[i]); err != nil {
			return nil, err
		}
	}
	return json.Marshal(c)
}

func canonicalJSON(r json.RawMessage) (json.RawMessage, error) {
	if len(r) == 0 {
		return r, nil
	}
	var v any
	if err := json.Unmarshal(r, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v) // map keys sorted
}

var quantityRE = regexp.MustCompile(`^([0-9]+)(?:\.([0-9]+))?(m|k|M|G|T|P|E|Ki|Mi|Gi|Ti|Pi|Ei)?$`)

// canonicalQuantity writes a Kubernetes resource quantity (the plain,
// SI and binary-SI suffix forms; no exponents) as an exact integer of
// milli-units, so "4096Mi" and "4Gi", "1000m" and "1" compare equal. Any
// other form is an error (adoption is then refused).
func canonicalQuantity(q string) (string, error) {
	m := quantityRE.FindStringSubmatch(q)
	if m == nil || len(m[1])+len(m[2]) > 30 {
		return "", fmt.Errorf("unsupported quantity %q", q)
	}
	v, ok := new(big.Rat).SetString(m[1] + "." + m[2] + "0")
	if !ok {
		return "", fmt.Errorf("unsupported quantity %q", q)
	}
	mult := map[string]*big.Rat{"": big.NewRat(1000, 1), "m": big.NewRat(1, 1),
		"k": pow(10, 3), "M": pow(10, 6), "G": pow(10, 9), "T": pow(10, 12), "P": pow(10, 15), "E": pow(10, 18),
		"Ki": pow(2, 10), "Mi": pow(2, 20), "Gi": pow(2, 30), "Ti": pow(2, 40), "Pi": pow(2, 50), "Ei": pow(2, 60)}[m[3]]
	if m[3] != "" && m[3] != "m" {
		mult = new(big.Rat).Mul(mult, big.NewRat(1000, 1))
	}
	v.Mul(v, mult)
	return v.RatString(), nil
}

func pow(base, exp int64) *big.Rat {
	return new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(base), big.NewInt(exp), nil))
}

// checkJob reads the Job (bounded, every 10 s): deleted outside Aheadloop,
// or failed by its active deadline.
func (b *Backend) checkJob(ctx context.Context, js *jobState) (string, evidence.Outcome) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	j, err := b.api.GetJob(cctx, js.namespace, js.name)
	switch {
	case kube.IsNotFound(err):
		return "the Job was deleted outside Aheadloop", evidence.Interrupted
	case err != nil:
		return "", ""
	case j.Metadata.DeletionTimestamp != nil:
		return "the Job is being deleted outside Aheadloop", evidence.Interrupted
	}
	if c := j.Condition("Failed"); c != nil && c.Reason == "DeadlineExceeded" {
		return "the Job exceeded its active deadline", evidence.TimedOut
	}
	return "", ""
}

// disrupted reports an eviction, preemption or node loss of the Pod
// before the check ended.
func disrupted(p *kube.Pod) string {
	if c := p.Condition("DisruptionTarget"); c != nil && c.Status == "True" {
		return fmt.Sprintf("the Pod was disrupted by Kubernetes (%s: %s)", c.Reason, c.Message)
	}
	if p.Status.Phase == "Failed" {
		if cs := p.ContainerStatus(cMain); cs == nil || cs.State.Terminated == nil {
			return fmt.Sprintf("the Pod failed before the check ended (%s: %s)", p.Status.Reason, p.Status.Message)
		}
	}
	if p.Metadata.DeletionTimestamp != nil {
		if cs := p.ContainerStatus(cMain); cs == nil || cs.State.Terminated == nil {
			return "the Pod is being deleted (node drain or deletion outside Aheadloop)"
		}
	}
	return ""
}

// stuck reports a container that cannot start: image pull failures after
// a grace period, invalid images and container configuration errors.
func stuck(p *kube.Pod, scheduled time.Time, pullSeconds int) string {
	all := append(append([]kube.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...)
	for _, cs := range all {
		wt := cs.State.Waiting
		if wt == nil {
			continue
		}
		switch wt.Reason {
		case "InvalidImageName", "ErrImageNeverPull":
			return fmt.Sprintf("image of container %s cannot be used: %s", cs.Name, firstLine(wt.Message, wt.Reason))
		case "ErrImagePull", "ImagePullBackOff":
			if !scheduled.IsZero() && time.Since(scheduled) > time.Duration(pullSeconds)*time.Second {
				return fmt.Sprintf("image of container %s could not be pulled: %s", cs.Name, firstLine(wt.Message, wt.Reason))
			}
		case "CreateContainerConfigError", "CreateContainerError", "RunContainerError":
			if !scheduled.IsZero() && time.Since(scheduled) > 30*time.Second {
				return fmt.Sprintf("container %s could not be created: %s", cs.Name, firstLine(wt.Message, wt.Reason))
			}
		}
	}
	return ""
}

// verifyImage checks that the kubelet ran the identified image.
func verifyImage(cs *kube.ContainerStatus, ref string) error {
	want := ref[strings.LastIndex(ref, "@")+1:]
	if cs.ImageID == "" {
		// Fail closed: without the image ID the kubelet's report does not
		// show which image ran (CRI runtimes report it for every created
		// container).
		return errors.New("the kubelet did not report the image ID of the check container; the image that ran cannot be verified")
	}
	if !strings.HasSuffix(cs.ImageID, want) {
		return fmt.Errorf("the node ran image %s, not the identified %s", cs.ImageID, want)
	}
	return nil
}

func firstLine(s, def string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// deleteNow deletes the Job at once (cancellation, timeout, refusal).
func (b *Backend) deleteNow(js *jobState) {
	b.mu.Lock()
	js.deleting = true
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := b.api.DeleteJob(ctx, js.namespace, js.name); err != nil {
		b.log("delete Job %s: %v (the worker's next start removes it)", js.name, err)
	}
}

// cleanup deletes a finished Job after its logs, outputs and terminal state
// were collected (the Secret goes with it).
func (b *Backend) cleanup(js *jobState) {
	t0 := time.Now()
	b.deleteNow(js)
	b.lat.observe("cleanup", time.Since(t0))
	b.mu.Lock()
	b.deleted++
	js.state = stateFinished
	b.mu.Unlock()
}

// ---------- logs ----------

type logFollower struct {
	mu     sync.Mutex
	on     bool
	cancel context.CancelFunc
	done   chan struct{}
	out    *boundedLog
	err    error
	clean  bool
}

func (l *logFollower) started() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.on
}

func (l *logFollower) start(b *Backend, js *jobState, pod, logPath string, limit int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.on {
		return
	}
	l.on = true
	if limit <= 0 {
		limit = 8 << 20
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		l.err = err
		return
	}
	l.out = &boundedLog{w: f, h: sha256.New(), limit: limit, tailSize: 16 << 10}
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel, l.done = cancel, make(chan struct{})
	go func() {
		defer close(l.done)
		defer f.Close()
		rc, err := b.api.PodLog(ctx, js.namespace, pod, cMain, true, limit+1)
		if err != nil {
			l.mu.Lock()
			l.err = err
			l.mu.Unlock()
			return
		}
		defer rc.Close()
		_, err = io.Copy(l.out, rc)
		l.mu.Lock()
		l.err, l.clean = err, err == nil
		l.mu.Unlock()
	}()
}

func (l *logFollower) stop() {
	l.mu.Lock()
	c := l.cancel
	l.mu.Unlock()
	if c != nil {
		c()
	}
}

// finishLogs waits (bounded) for the log stream to end; if it did not end
// cleanly, the whole log is read once more.
func (b *Backend) finishLogs(js *jobState, l *logFollower, logPath string, limit int64, o *outcome) {
	if !l.started() {
		return
	}
	if l.done != nil {
		select {
		case <-l.done:
		case <-time.After(30 * time.Second):
			l.stop()
			<-l.done
		}
	}
	l.mu.Lock()
	clean, out := l.clean, l.out
	l.mu.Unlock()
	if !clean && js.pod != nil {
		if limit <= 0 {
			limit = 8 << 20
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if rc, err := b.api.PodLog(ctx, js.namespace, js.pod.Metadata.Name, cMain, false, limit+1); err == nil {
			if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
				out = &boundedLog{w: f, h: sha256.New(), limit: limit, tailSize: 16 << 10}
				io.Copy(out, rc)
				f.Close()
			}
			rc.Close()
		}
	}
	if out != nil {
		o.logBytes, o.logTruncated, o.tail, o.logDigest = out.written, out.truncated, string(out.tail), hex.EncodeToString(out.h.Sum(nil))
	}
}

// boundedLog writes at most limit bytes, hashes them, keeps the tail.
type boundedLog struct {
	mu        sync.Mutex
	w         io.Writer
	h         hash.Hash
	limit     int64
	written   int64
	truncated bool
	tail      []byte
	tailSize  int
}

func (b *boundedLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if room := b.limit - b.written; room > 0 {
		q := p
		if int64(len(q)) > room {
			q, b.truncated = q[:room], true
		}
		if _, err := b.w.Write(q); err != nil {
			return 0, err
		}
		b.h.Write(q)
		b.written += int64(len(q))
	} else if n > 0 {
		b.truncated = true
	}
	b.tail = append(b.tail, p...)
	if len(b.tail) > b.tailSize {
		b.tail = append([]byte(nil), b.tail[len(b.tail)-b.tailSize:]...)
	}
	return n, nil
}

// ---------- builds ----------

// Build builds an image with rootless BuildKit in a build Pod. The context
// is staged like a workspace; the build's own steps run inside BuildKit's
// sandbox without network unless the check opts into "bridge". The output
// (OCI layout or Docker archive) is uploaded by the trusted collector; its
// identity is computed here from the archive (every blob verified), never
// from metadata the build wrote. Nothing is pushed anywhere.
func (b *Backend) Build(ctx context.Context, s executor.BuildSpec) executor.BuildResult {
	res := executor.BuildResult{Result: executor.Result{StartedAt: time.Now().UTC(), ExitCode: -1}}
	errored := func(why string) executor.BuildResult {
		res.Outcome, res.Reason, res.FinishedAt = evidence.Errored, why, time.Now().UTC()
		return res
	}
	bk, bd := b.cfg.BuildKit, s.Check.Build
	if bk == nil || bd == nil {
		return errored("no BuildKit is configured for this Kubernetes executor")
	}
	if s.Check.CPUs < minBuildCPUs || s.Check.MemoryMB < minBuildMemMB {
		return errored(fmt.Sprintf("Kubernetes builds need at least cpus %g and memory_mb %d", minBuildCPUs, minBuildMemMB))
	}
	name, err := jobName(s.Assignment, s.Generation)
	if err != nil {
		return errored(err.Error())
	}
	rt, err := b.RuntimeID(ctx)
	if err != nil {
		return errored(err.Error())
	}
	dockerfile := path.Clean(bd.Dockerfile)
	if dockerfile == "" || dockerfile == "." {
		dockerfile = "Dockerfile"
	}
	if path.IsAbs(dockerfile) || strings.HasPrefix(dockerfile, "..") {
		return errored("the Dockerfile must be inside the build context")
	}
	// The build context is staged from this local copy: refuse a frontend
	// selection before any Pod exists.
	if err := executor.CheckBuildFrontend(s.Context, dockerfile, bd.Args); err != nil {
		return errored(err.Error())
	}
	outName, outDir := "image.tar", filepath.Join(filepath.Dir(s.Context), "kube-out-"+name)
	output := "type=docker,dest=" + outRoot + "/image.tar,name=" + s.Tag
	if bd.Output == config.ImageOutputOCI {
		outName, outDir = filepath.Base(s.OCIDest), filepath.Dir(s.OCIDest)
		output = "type=oci,dest=" + outRoot + "/" + outName
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return errored(err.Error())
	}
	args := []string{"build", "--progress=plain", "--frontend", "dockerfile.v0",
		"--local", "context=/workspace", "--local", "dockerfile=/workspace/" + path.Dir(dockerfile),
		"--opt", "filename=" + path.Base(dockerfile), "--opt", "attest:provenance=mode=min", "--output", output}
	if s.Check.Network != "bridge" {
		args = append(args, "--opt", "force-network-mode=none") // RUN steps get no network
	}
	if bd.Target != "" {
		args = append(args, "--opt", "target="+bd.Target)
	}
	platform := bd.Platform
	if platform == "" {
		platform = b.cfg.Platform
	}
	args = append(args, "--opt", "platform="+platform)
	for _, k := range sortedKeys(bd.Args) {
		args = append(args, "--opt", "build-arg:"+k+"="+bd.Args[k])
	}
	w := &workload{kind: "build", name: name, namespace: b.cfg.BuildNamespace, assignment: s.Assignment, generation: s.Generation, image: bk.Image,
		command: []string{"buildctl-daemonless.sh"}, args: args, cpus: s.Check.CPUs, memMB: s.Check.MemoryMB, network: true,
		user: &uidgid{1000, 1000}, deadline: int64(s.Check.TimeoutSeconds + b.cfg.ImagePullSeconds + 120)}
	js := &jobState{name: name, namespace: w.namespace, assignment: s.Assignment, generation: s.Generation, kind: "build", cpus: s.Check.CPUs,
		mem: s.Check.MemoryMB, stageDir: s.Context, outDir: outDir, outPaths: []string{outName}, outMax: int64(bk.OutputMB) << 20, outRegularOnly: true}
	out := b.execute(ctx, w, js, s.LogPath, s.LogLimit, time.Duration(s.Check.TimeoutSeconds)*time.Second)
	res.ExitCode, res.LogBytes, res.LogTruncated, res.Tail, res.LogDigest = out.exit, out.logBytes, out.logTruncated, out.tail, out.logDigest
	res.Outcome, res.Reason, res.FinishedAt = out.outcome, out.reason, time.Now().UTC()
	res.Builder = fmt.Sprintf("buildkit %s rootless on %s (%s)", bk.Version, rt, BuildProfile)
	res.Platform = platform
	if out.outcome != evidence.Passed {
		if out.outcome == evidence.Failed {
			res.Reason = "image build failed: " + firstLine(lastLines(out.tail), out.reason)
			if strings.Contains(out.reason, "out of memory") {
				res.Reason = "image build failed: " + out.reason
			}
		}
		return res
	}
	if out.collectErr != nil {
		return errored("build output could not be collected: " + out.collectErr.Error())
	}
	archive := filepath.Join(outDir, outName)
	f, err := openRegular(outDir, outName)
	if err != nil {
		return errored("build output: " + err.Error())
	}
	info, err := imagearchive.Inspect(f)
	f.Close()
	if err != nil {
		return errored("build output is not a valid image archive: " + err.Error())
	}
	attest := "no provenance attestation found in the output"
	for _, im := range info.Images {
		if im.Attestation {
			attest = "provenance (mode=min)"
		}
	}
	if bd.Output == config.ImageOutputOCI {
		res.Identity = &executor.ImageIdentity{Kind: "oci-layout", IndexDigest: info.TopDigest, Attestations: attest}
		return res
	}
	var img *imagearchive.Image
	for i := range info.Images {
		if !info.Images[i].Attestation && (img == nil || samePlatform(info.Images[i].Platform, platform)) {
			img = &info.Images[i]
		}
	}
	if img == nil {
		return errored("the build output contains no runnable image")
	}
	res.ImageID = img.ManifestDigest
	res.Identity = &executor.ImageIdentity{Kind: executor.IdentityManifest, ManifestDigest: img.ManifestDigest, ConfigDigest: img.ConfigDigest,
		IndexDigest: info.TopDigest, Attestations: attest}
	b.mu.Lock()
	b.images[s.Tag] = archive
	b.mu.Unlock()
	return res
}

// openRegular opens dir/name only if it is a regular file, without
// following a link (the collector uploaded it; the upload already refuses
// links for build outputs: defense in depth).
func openRegular(dir, name string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || !os.SameFile(fi, st) {
		f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	return f, nil
}

func samePlatform(a, b string) bool {
	fa, fb := strings.Split(a, "/"), strings.Split(b, "/")
	return len(fa) >= 2 && len(fb) >= 2 && fa[0] == fb[0] && fa[1] == fb[1]
}

func lastLines(s string) string {
	s = strings.TrimSpace(s)
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" && !strings.HasPrefix(l, "#") {
			return l
		}
	}
	if len(lines) > 0 {
		return lines[len(lines)-1]
	}
	return ""
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}
