package kube

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/kube"
)

// Fixture-driven reconciliation tests: the fake API stands in for the
// kubelet and the Job controller. Real-cluster behaviour is covered by
// test/e2e/kubernetes_test.go and the Kubernetes demos.

// collector plays the trusted collect container: waits for the decision
// and uploads the given files if asked.
func (h *harness) collector(j *kube.Job, files map[string]string) (collectDecision, error) {
	sec := h.api.secret(j.Metadata.Name)
	c := h.podClient(sec)
	for {
		resp, err := c.req(context.Background(), "GET", "/v1/collect", nil)
		if err != nil {
			return collectDecision{}, err
		}
		var raw map[string]json.RawMessage
		json.NewDecoder(resp.Body).Decode(&raw)
		resp.Body.Close()
		if _, ok := raw["wait"]; ok {
			continue
		}
		b, _ := json.Marshal(raw)
		var d collectDecision
		json.Unmarshal(b, &d)
		if !d.Collect {
			return d, nil
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for name, content := range files {
			tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))})
			io.WriteString(tw, content)
		}
		tw.Close()
		resp, err = c.req(context.Background(), "PUT", "/v1/outputs", &buf)
		if err != nil {
			return d, err
		}
		resp.Body.Close()
		return d, nil
	}
}

// lifecycle plays a full successful Pod: staged, running, terminated with
// code, then collection.
func (h *harness) lifecycle(code int32, reason string, files map[string]string) chan collectDecision {
	dec := make(chan collectDecision, 1)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", func(p *kube.Pod) { p.Status.Phase = "Pending" })
		h.api.setPod(j, "a", scheduled)
		if err := h.stagePod(j); err != nil {
			h.t.Errorf("stage: %v", err)
			return
		}
		h.api.mu.Lock()
		h.api.logs[j.Metadata.Name+"-a"] = "line 1\nline 2\n"
		h.api.mu.Unlock()
		h.api.setPod(j, "a", running)
		time.Sleep(100 * time.Millisecond)
		h.api.setPod(j, "a", terminated(code, reason))
		d, err := h.collector(j, files)
		if err != nil {
			h.t.Errorf("collect: %v", err)
		}
		dec <- d
	}
	return dec
}

func TestRunPassesCollectsOutputsAndCleansUp(t *testing.T) {
	h := newHarness(t, nil)
	dec := h.lifecycle(0, "Completed", map[string]string{"out/svc": "binary"})
	s := h.spec("asg_000000000000000000000001", 1, func(s *executor.Spec) { s.Check.Outputs = []config.Output{{Name: "svc", Path: "out/svc", MaxMB: 1}} })
	r := h.waitDone(h.run(s))
	if r.Outcome != evidence.Passed || r.ExitCode != 0 {
		t.Fatalf("want passed, got %+v", r)
	}
	if d := <-dec; !d.Collect || len(d.Paths) != 1 {
		t.Fatalf("decision %+v", d)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Workspace, "out/svc")); string(b) != "binary" {
		t.Fatalf("output not collected: %q", b)
	}
	if b, _ := os.ReadFile(s.LogPath); !strings.Contains(string(b), "line 2") || r.LogBytes == 0 || r.LogDigest == "" {
		t.Fatalf("logs: %q %+v", b, r)
	}
	h.api.mu.Lock()
	left := len(h.api.jobs)
	h.api.mu.Unlock()
	if left != 0 {
		t.Fatalf("the finished Job was not deleted")
	}
	if len(h.b.jobs) != 0 {
		t.Fatal("job state leaked")
	}
}

func TestNonZeroExitIsAFailureAndCollectsNothing(t *testing.T) {
	h := newHarness(t, nil)
	dec := h.lifecycle(3, "Error", nil)
	s := h.spec("asg_000000000000000000000002", 1, func(s *executor.Spec) { s.Check.Outputs = []config.Output{{Name: "svc", Path: "out/svc", MaxMB: 1}} })
	r := h.waitDone(h.run(s))
	if r.Outcome != evidence.Failed || r.ExitCode != 3 || r.Reason != "exit code 3" {
		t.Fatalf("got %+v", r)
	}
	if d := <-dec; d.Collect {
		t.Fatal("a failed execution must not publish outputs")
	}
}

func TestOOMKilledIsAFailureWithReason(t *testing.T) {
	h := newHarness(t, nil)
	h.lifecycle(137, "OOMKilled", nil)
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000003", 1, nil)))
	if r.Outcome != evidence.Failed || !strings.Contains(r.Reason, "out of memory") {
		t.Fatalf("got %+v", r)
	}
}

func TestExternalSIGKILLIsNotAVerdict(t *testing.T) {
	h := newHarness(t, nil)
	h.lifecycle(137, "Error", nil)
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000004", 1, nil)))
	if r.Outcome != evidence.Errored {
		t.Fatalf("got %+v", r)
	}
}

func TestUnschedulableEndsAsErroredNeverAVerdict(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", func(p *kube.Pod) {
			p.Status.Phase = "Pending"
			p.Status.Conditions = []kube.PodCondition{{Type: "PodScheduled", Status: "False", Reason: "Unschedulable", Message: "0/3 nodes are available: 3 Insufficient cpu."}}
		})
	}
	ch := h.run(h.spec("asg_000000000000000000000005", 1, nil))
	time.Sleep(500 * time.Millisecond)
	if st := h.b.Status(); st.States[stateUnschedulable] != 1 || !strings.Contains(st.Workloads[0].Reason, "Insufficient cpu") {
		t.Fatalf("status does not show the scheduling reason: %+v", st)
	}
	r := h.waitDone(ch)
	if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "Insufficient cpu") {
		t.Fatalf("got %+v", r)
	}
}

func TestImagePullFailureEndsAsErrored(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", func(p *kube.Pod) {
			scheduled(p)
			p.Status.InitContainerStatuses = []kube.ContainerStatus{{Name: cStage, State: kube.ContainerState{Terminated: &kube.StateTerminated{ExitCode: 0}}}}
			p.Status.ContainerStatuses = []kube.ContainerStatus{{Name: cMain, State: kube.ContainerState{Waiting: &kube.StateWaiting{Reason: "ImagePullBackOff", Message: "pull access denied"}}}}
		})
	}
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000006", 1, nil)))
	if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "could not be pulled") {
		t.Fatalf("got %+v", r)
	}
}

func TestStagingFailureEndsAsErrored(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", func(p *kube.Pod) {
			scheduled(p)
			p.Status.InitContainerStatuses = []kube.ContainerStatus{{Name: cStage, State: kube.ContainerState{Terminated: &kube.StateTerminated{ExitCode: 1, Message: "entry \"main.go\" does not match its digest"}}}}
		})
	}
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000007", 1, nil)))
	if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "does not match its digest") {
		t.Fatalf("got %+v", r)
	}
}

func TestEvictionAndNodeLossInterrupt(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(p *kube.Pod)
	}{
		{"eviction", func(p *kube.Pod) {
			running(p)
			p.Status.Conditions = append(p.Status.Conditions, kube.PodCondition{Type: "DisruptionTarget", Status: "True", Reason: "EvictionByEvictionAPI", Message: "Eviction API"})
		}},
		{"node lost", func(p *kube.Pod) { running(p); p.Status.Phase = "Failed"; p.Status.Reason = "NodeLost" }},
		{"pod deleting", func(p *kube.Pod) { running(p); p.Metadata.DeletionTimestamp = now() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.api.onJob = func(j *kube.Job) {
				h.api.setPod(j, "a", running)
				time.Sleep(100 * time.Millisecond)
				h.api.setPod(j, "a", tc.mut)
			}
			r := h.waitDone(h.run(h.spec("asg_000000000000000000000008", 1, nil)))
			if r.Outcome != evidence.Interrupted {
				t.Fatalf("got %+v", r)
			}
		})
	}
}

func TestReplacementPodIsNeverAccepted(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", running)
		time.Sleep(100 * time.Millisecond)
		h.api.setPod(j, "b", terminated(0, "Completed")) // a second Pod of the same Job "passes"
	}
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000009", 1, nil)))
	if r.Outcome != evidence.Interrupted || !strings.Contains(r.Reason, "replaced") {
		t.Fatalf("a replacement Pod's result was accepted: %+v", r)
	}
}

func TestJobDeletedOutsideAheadloopInterrupts(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", running)
		time.Sleep(100 * time.Millisecond)
		h.api.deleteJob(j.Metadata.Name)
	}
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000010", 1, nil)))
	if r.Outcome != evidence.Interrupted || !strings.Contains(r.Reason, "deleted outside") {
		t.Fatalf("got %+v", r)
	}
}

func TestAPIOutageInterruptsAfterTheConfiguredTime(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", running)
		time.Sleep(200 * time.Millisecond)
		h.api.setDown(true)
	}
	t0 := time.Now()
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000011", 1, nil)))
	if r.Outcome != evidence.Interrupted || !strings.Contains(r.Reason, "unavailable") {
		t.Fatalf("got %+v", r)
	}
	if time.Since(t0) < 3*time.Second {
		t.Fatalf("gave up before the configured outage time: %s", time.Since(t0))
	}
}

func TestCancellationDeletesTheJobAndWinsOverACompletion(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(h.ctx)
	started := make(chan *kube.Job, 1)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", running)
		started <- j
	}
	ch := make(chan executor.Result, 1)
	s := h.spec("asg_000000000000000000000012", 1, nil)
	go func() { ch <- h.b.Run(ctx, s) }()
	j := <-started
	time.Sleep(100 * time.Millisecond)
	cancel()
	h.api.setPod(j, "a", terminated(0, "Completed")) // races the cancellation
	r := h.waitDone(ch)
	if r.Outcome != evidence.Cancelled {
		t.Fatalf("a cancelled execution reported %s", r.Outcome)
	}
	h.api.mu.Lock()
	_, still := h.api.jobs[j.Metadata.Name]
	h.api.mu.Unlock()
	if still {
		t.Fatal("the cancelled Job was not deleted")
	}
}

func TestTimeoutDeletesTheJob(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) { h.api.setPod(j, "a", running) }
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000013", 1, func(s *executor.Spec) { s.Check.TimeoutSeconds = 1 })))
	if r.Outcome != evidence.TimedOut {
		t.Fatalf("got %+v", r)
	}
}

func TestDuplicateCreateAdoptsOnlyItsOwnJob(t *testing.T) {
	h := newHarness(t, nil)
	name, _ := jobName("asg_000000000000000000000014", 1)
	// A Job of the same name from another worker instance (stale): refused.
	h.api.jobs[name] = &kube.Job{Metadata: kube.ObjectMeta{Name: name, Labels: map[string]string{labelInstance: "wi-old", labelGeneration: "1"}}}
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000014", 1, nil)))
	if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "not created by this worker instance") {
		t.Fatalf("got %+v", r)
	}
	// Our own Job (a create whose response was lost): adopted, not recreated,
	// because its spec is exactly the one generated for this execution.
	h2 := newHarness(t, nil)
	h2.lifecycle(0, "Completed", nil)
	j, err := h2.b.job(specWorkload(name, "asg_000000000000000000000014", h2.b.cfg.ImagePullSeconds))
	if err != nil {
		t.Fatal(err)
	}
	// The API server re-encodes quantities (4096Mi as 4Gi, 1000m as 1):
	// still the same spec.
	for i := range j.Spec.Template.Spec.Volumes {
		if j.Spec.Template.Spec.Volumes[i].EmptyDir != nil && j.Spec.Template.Spec.Volumes[i].EmptyDir.SizeLimit == "4096Mi" {
			j.Spec.Template.Spec.Volumes[i].EmptyDir.SizeLimit = "4Gi"
		}
	}
	j.Spec.Template.Spec.Containers[0].Resources.Limits["cpu"] = "1"
	j.Spec.Template.Metadata.Labels["batch.kubernetes.io/controller-uid"] = "uid-pre" // added by the API server
	j.Metadata.UID = "uid-pre"
	h2.api.jobs[name] = j
	go func() { time.Sleep(200 * time.Millisecond); h2.api.onJob(j) }()
	r = h2.waitDone(h2.run(h2.spec("asg_000000000000000000000014", 1, nil)))
	if r.Outcome != evidence.Passed || h2.api.creates != 0 {
		t.Fatalf("adoption: %+v creates=%d", r, h2.api.creates)
	}
}

// specWorkload is the workload Run generates for h.spec(asg, 1, nil).
func specWorkload(name, asg string, pullSeconds int) *workload {
	return &workload{kind: "run", name: name, namespace: "aheadloop-exec", assignment: asg, generation: 1, image: "alpine@" + testDigest,
		command: []string{"go", "test"}, workingDir: "/workspace", cpus: 1, memMB: 256, readOnlyFS: true, user: &uidgid{65532, 65532},
		deadline: int64(30 + pullSeconds + 120)}
}

// A Pod that is not the Job controller's (a bare Pod with copied labels, no
// owner reference, another command) never decides the outcome, even when it
// appears before the Job's own Pod and reports exit code 0.
func TestForeignPodWithTheJobsLabelsIsNeverAccepted(t *testing.T) {
	for name, mut := range map[string]func(p *kube.Pod, j *kube.Job){
		"no owner reference": func(p *kube.Pod, j *kube.Job) { p.Metadata.OwnerReferences = nil },
		"another Job's UID": func(p *kube.Pod, j *kube.Job) {
			p.Metadata.OwnerReferences = []kube.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: j.Metadata.Name, UID: "other-uid", Controller: kube.Ptr(true)}}
		},
		"not the controller": func(p *kube.Pod, j *kube.Job) { p.Metadata.OwnerReferences[0].Controller = nil },
		"another command": func(p *kube.Pod, j *kube.Job) {
			p.Spec.Containers = []kube.Container{{Name: cMain, Command: []string{"true"}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.api.onJob = func(j *kube.Job) {
				h.api.setPod(j, "forged", func(p *kube.Pod) {
					p.Spec.InitContainers = nil
					p.Spec.Containers = append([]kube.Container(nil), p.Spec.Containers...)
					mut(p, j)
					terminated(0, "Completed")(p)
				})
			}
			r := h.waitDone(h.run(h.spec("asg_000000000000000000000099", 1, nil)))
			if r.Outcome == evidence.Passed || r.Outcome == evidence.Failed {
				t.Fatalf("a Pod not created by the Job decided %s: %+v", r.Outcome, r)
			}
			if !strings.Contains(r.Reason, "never accepted") {
				t.Fatalf("reason: %q", r.Reason)
			}
		})
	}
}

// An existing Job of this instance and generation is adopted only if its
// spec is exactly the generated one: a Job with the copied labels but a
// different command (or any other template change) is refused.
func TestAdoptedJobWithAnotherSpecIsRefused(t *testing.T) {
	for name, mut := range map[string]func(j *kube.Job){
		"command": func(j *kube.Job) { j.Spec.Template.Spec.Containers[0].Command = []string{"sh", "-c", "exit 0"} },
		"image":   func(j *kube.Job) { j.Spec.Template.Spec.Containers[0].Image = "evil@" + testDigest },
		"security": func(j *kube.Job) {
			j.Spec.Template.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation = kube.Ptr(true)
		},
		"volume": func(j *kube.Job) { j.Spec.Template.Spec.Volumes[1].EmptyDir.SizeLimit = "1Ti" },
		"env": func(j *kube.Job) {
			j.Spec.Template.Spec.Containers[0].Env = append(j.Spec.Template.Spec.Containers[0].Env, kube.EnvVar{Name: "X", Value: "1"})
		},
		"stage removed":    func(j *kube.Job) { j.Spec.Template.Spec.InitContainers = nil },
		"label":            func(j *kube.Job) { j.Spec.Template.Metadata.Labels[labelNetwork] = "egress" },
		"retries":          func(j *kube.Job) { j.Spec.BackoffLimit = kube.Ptr(int32(3)) },
		"unknown quantity": func(j *kube.Job) { j.Spec.Template.Spec.Containers[0].Resources.Limits["memory"] = "2.68435456e8" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			jn, _ := jobName("asg_000000000000000000000098", 1)
			forged, err := h.b.job(specWorkload(jn, "asg_000000000000000000000098", h.b.cfg.ImagePullSeconds))
			if err != nil {
				t.Fatal(err)
			}
			mut(forged)
			forged.Metadata.UID = "uid-forged"
			h.api.jobs[jn] = forged
			r := h.waitDone(h.run(h.spec("asg_000000000000000000000098", 1, nil)))
			if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "never adopted") {
				t.Fatalf("adopted a Job with another %s: %+v", name, r)
			}
		})
	}
}

// Quantities compare by value (the API server re-encodes them); any form
// outside the plain and suffixed decimal ones is refused.
func TestCanonicalQuantity(t *testing.T) {
	same := [][2]string{{"4096Mi", "4Gi"}, {"1000m", "1"}, {"1500m", "1.5"}, {"1k", "1000"}, {"0.5Gi", "512Mi"}, {"64Mi", "67108864"}}
	for _, p := range same {
		a, err1 := canonicalQuantity(p[0])
		b, err2 := canonicalQuantity(p[1])
		if err1 != nil || err2 != nil || a != b {
			t.Errorf("%s vs %s: %q %q %v %v", p[0], p[1], a, b, err1, err2)
		}
	}
	if a, _ := canonicalQuantity("1Gi"); a == "1000000000000" {
		t.Error("binary and decimal suffixes are confused")
	}
	for _, q := range []string{"", "1e3", "-1", "1Mib", " 1", "1.", ".5", "0x10", strings.Repeat("9", 40)} {
		if _, err := canonicalQuantity(q); err == nil {
			t.Errorf("%q accepted", q)
		}
	}
}

func TestImageMismatchIsRefused(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", func(p *kube.Pod) {
			terminated(0, "Completed")(p)
			p.Status.ContainerStatuses[0].ImageID = "docker.io/library/alpine@sha256:" + strings.Repeat("0", 64)
		})
	}
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000015", 1, nil)))
	if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "not the identified") {
		t.Fatalf("got %+v", r)
	}
}

func TestStagingTokenScope(t *testing.T) {
	h := newHarness(t, nil)
	got := make(chan error, 8)
	h.api.onJob = func(j *kube.Job) {
		sec := h.api.secret(j.Metadata.Name)
		for i := 0; sec == nil && i < 100; i++ {
			time.Sleep(20 * time.Millisecond)
			sec = h.api.secret(j.Metadata.Name)
		}
		c := h.podClient(sec)
		bad := *c
		bad.token = strings.Repeat("a", 64)
		_, err := bad.req(context.Background(), "GET", "/v1/stage", nil)
		got <- expectStatus(err, 401)
		_, err = c.req(context.Background(), "PUT", "/v1/outputs", strings.NewReader(""))
		got <- expectStatus(err, 409) // before the check ended
		got <- h.stagePod(j)
		_, err = c.req(context.Background(), "GET", "/v1/stage", nil)
		got <- expectStatus(err, 409) // inputs are served once
		h.api.setPod(j, "a", terminated(0, "Completed"))
		// An undeclared path is refused.
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644})
		tw.Write([]byte("x"))
		tw.Close()
		for i := 0; i < 50; i++ {
			resp, err := c.req(context.Background(), "GET", "/v1/collect", nil)
			if err == nil {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if !strings.Contains(string(b), "wait") {
					break
				}
			}
		}
		_, err = c.req(context.Background(), "PUT", "/v1/outputs", &buf)
		got <- expectStatus(err, 422)
		close(got)
	}
	s := h.spec("asg_000000000000000000000016", 1, func(s *executor.Spec) { s.Check.Outputs = []config.Output{{Name: "o", Path: "out", MaxMB: 1}} })
	r := h.waitDone(h.run(s))
	for err := range got {
		if err != nil {
			t.Error(err)
		}
	}
	if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "outputs could not be collected") {
		t.Fatalf("a refused upload must not pass: %+v", r)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(s.Workspace), "escape")); err == nil {
		t.Fatal("an output escaped the workspace")
	}
}

func expectStatus(err error, code int) error {
	if err == nil || !strings.Contains(err.Error(), ": "+itoa(code)+" ") {
		return &statusMismatch{want: code, err: err}
	}
	return nil
}

type statusMismatch struct {
	want int
	err  error
}

func (s *statusMismatch) Error() string {
	return "want HTTP " + itoa(s.want) + ", got " + func() string {
		if s.err == nil {
			return "success"
		}
		return s.err.Error()
	}()
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestRefusesUnpinnedImagesRootAndImageFrom(t *testing.T) {
	h := newHarness(t, nil)
	for name, mut := range map[string]func(*executor.Spec){
		"tag":        func(s *executor.Spec) { s.Env.ImageRef = "alpine:3"; s.Env.ImageID = "sha256:x" },
		"root":       func(s *executor.Spec) { s.Check.User = "0" },
		"named user": func(s *executor.Spec) { s.Check.User = "node" },
		"image_from": func(s *executor.Spec) { s.RunImage = "sha256:abc" },
	} {
		r := h.b.Run(h.ctx, h.spec("asg_000000000000000000000017", 1, mut))
		if r.Outcome != evidence.Errored {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if h.api.creates != 0 {
		t.Fatal("a refused execution created a Job")
	}
	if _, err := h.b.Resolve(h.ctx, "golang:1.27"); err == nil {
		t.Fatal("a tag resolved")
	}
}

func TestCapacityWithholdsSlotsWhileJobsDoNotStart(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MaxPending = 2; c.CreatePerSecond = 100; c.CreateBurst = 10 })
	h.api.onJob = func(j *kube.Job) { h.api.setPod(j, "a", func(p *kube.Pod) { p.Status.Phase = "Pending" }) }
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	for i := 1; i <= 2; i++ {
		go h.b.Run(ctx, h.spec("asg_00000000000000000000010"+itoa(i), 1, nil))
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.b.Capacity() != 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if c := h.b.Capacity(); c != 2 {
		t.Fatalf("with 2 Jobs pending (max_pending 2) of 4 slots, capacity should be the 2 held, got %d", c)
	}
	if st := h.b.Status(); st.Withheld != 2 {
		t.Fatalf("withheld %d", st.Withheld)
	}
}

func TestJobCreationIsRateLimited(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.CreatePerSecond = 4; c.CreateBurst = 1 })
	h.api.onJob = func(j *kube.Job) { h.api.setPod(j, "a", terminated(0, "Completed")) }
	t0 := time.Now()
	done := make(chan executor.Result, 5)
	for i := 1; i <= 5; i++ {
		s := h.spec("asg_00000000000000000000020"+itoa(i), 1, nil)
		go func() { done <- h.b.Run(h.ctx, s) }()
	}
	for i := 0; i < 5; i++ {
		h.waitDone(done)
	}
	if d := time.Since(t0); d < 900*time.Millisecond {
		t.Fatalf("5 creations at 4/s with burst 1 took only %s", d)
	}
}

func TestCleanupRemovesOnlyEarlierInstancesJobs(t *testing.T) {
	h := newHarness(t, nil)
	lbl := func(inst string) map[string]string {
		return map[string]string{labelManaged: "aheadloop", labelWorker: "w1", labelInstance: inst}
	}
	h.api.jobs["old"] = &kube.Job{Metadata: kube.ObjectMeta{Name: "old", Labels: lbl("wi-previous")}}
	h.api.jobs["mine"] = &kube.Job{Metadata: kube.ObjectMeta{Name: "mine", Labels: lbl("wi-test")}}
	n, err := h.b.Cleanup(h.ctx)
	if err != nil || n != 1 {
		t.Fatalf("cleanup %d %v", n, err)
	}
	if _, ok := h.api.jobs["mine"]; !ok {
		t.Fatal("cleanup removed this instance's Job")
	}
}

// Without the kubelet's image ID the image that ran cannot be verified:
// the execution is errored, never a verdict (fail closed).
func TestMissingImageIDIsAnError(t *testing.T) {
	h := newHarness(t, nil)
	h.api.onJob = func(j *kube.Job) {
		h.api.setPod(j, "a", func(p *kube.Pod) {
			terminated(0, "Completed")(p)
			p.Status.ContainerStatuses[0].ImageID = ""
		})
	}
	r := h.waitDone(h.run(h.spec("asg_000000000000000000000016", 1, nil)))
	if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "image ID") {
		t.Fatalf("got %+v", r)
	}
}

// A build whose Dockerfile selects another frontend (syntax directive) or
// sets BUILDKIT_SYNTAX is refused before any Job exists.
func TestBuildRefusesFrontendSelectionBeforeCreatingAJob(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.BuildNamespace = "aheadloop-build"
		c.BuildKit = &BuildKitConfig{Image: "moby/buildkit@" + testDigest, Version: "v0", ProcessSandbox: true}
	})
	for name, c := range map[string]struct {
		df   string
		args map[string]string
	}{
		"directive": {"# syntax=evil/frontend\nFROM alpine\n", nil},
		"build arg": {"FROM alpine\n", map[string]string{"BUILDKIT_SYNTAX": "evil/frontend"}},
	} {
		dir := h.t.TempDir()
		ctxDir := filepath.Join(dir, "ctx")
		os.MkdirAll(ctxDir, 0o755)
		os.WriteFile(filepath.Join(ctxDir, "Dockerfile"), []byte(c.df), 0o644)
		r := h.b.Build(h.ctx, executor.BuildSpec{AttemptID: "att_1", Assignment: "asg_000000000000000000000017", Generation: 1, Context: ctxDir, Tag: "t",
			LogPath: filepath.Join(dir, "log"), Check: config.Resolved{Name: "img", TimeoutSeconds: 30, CPUs: 1, MemoryMB: 1024, Network: "none",
				Build: &config.Build{Dockerfile: "Dockerfile", Args: c.args}}})
		if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "frontend") {
			t.Errorf("%s: %+v", name, r.Result)
		}
	}
	if h.api.creates != 0 {
		t.Fatalf("%d Jobs created", h.api.creates)
	}
}
