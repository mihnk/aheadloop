package kube

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/kube"
)

// fakeAPI is an in-memory Kubernetes API for the executor's calls (Jobs,
// Pods, Secrets, logs, watch). Tests drive Pod status the way the kubelet
// and controllers would. It is a test double for reconciliation logic,
// never evidence of Kubernetes behaviour (that is the kind cluster's job).
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	rv       int
	jobs     map[string]*kube.Job
	pods     map[string]*kube.Pod // by pod name
	secrets  map[string]*kube.Secret
	logs     map[string]string // pod -> main log
	watchers []chan watchMsg
	creates  int
	down     bool              // every call fails with 503
	kill     chan struct{}     // closed: open watches end
	onJob    func(j *kube.Job) // called on create (tests create the Pod)
}

// setDown makes every call fail with 503 and ends open watches.
func (f *fakeAPI) setDown(down bool) {
	f.mu.Lock()
	f.down = down
	if down && f.kill != nil {
		close(f.kill)
		f.kill = nil
	}
	f.mu.Unlock()
}

type watchMsg struct {
	typ string
	pod kube.Pod
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t, jobs: map[string]*kube.Job{}, pods: map[string]*kube.Pod{}, secrets: map[string]*kube.Secret{}, logs: map[string]string{}, kill: make(chan struct{})}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) config(t *testing.T) *kube.Config {
	dir := t.TempDir()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw})
	os.WriteFile(filepath.Join(dir, "ca.crt"), ca, 0o600)
	os.WriteFile(filepath.Join(dir, "token"), []byte("test-token"), 0o600)
	return &kube.Config{Server: f.srv.URL, TokenFile: filepath.Join(dir, "token"), CAFile: filepath.Join(dir, "ca.crt"), QPS: 1000, Burst: 1000}
}

func (f *fakeAPI) serve(rw http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	down := f.down
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer test-token" {
		http.Error(rw, `{"reason":"Unauthorized","message":"no"}`, 401)
		return
	}
	if down {
		http.Error(rw, `{"reason":"ServiceUnavailable","message":"api down"}`, 503)
		return
	}
	p := r.URL.Path
	switch {
	case p == "/version":
		json.NewEncoder(rw).Encode(map[string]string{"gitVersion": "v1.37.0-fake"})
	case strings.HasSuffix(p, "/jobs") && r.Method == "POST":
		var j kube.Job
		json.NewDecoder(r.Body).Decode(&j)
		f.mu.Lock()
		if _, ok := f.jobs[j.Metadata.Name]; ok {
			f.mu.Unlock()
			rw.WriteHeader(409)
			io.WriteString(rw, `{"reason":"AlreadyExists","message":"exists"}`)
			return
		}
		f.rv++
		f.creates++
		j.Metadata.UID = fmt.Sprintf("uid-%d", f.rv)
		f.jobs[j.Metadata.Name] = &j
		cb := f.onJob
		f.mu.Unlock()
		json.NewEncoder(rw).Encode(j)
		if cb != nil {
			go cb(&j)
		}
	case strings.Contains(p, "/jobs/") && r.Method == "GET":
		name := p[strings.LastIndex(p, "/")+1:]
		f.mu.Lock()
		j := f.jobs[name]
		f.mu.Unlock()
		if j == nil {
			rw.WriteHeader(404)
			io.WriteString(rw, `{"reason":"NotFound","message":"no job"}`)
			return
		}
		json.NewEncoder(rw).Encode(j)
	case strings.Contains(p, "/jobs/") && r.Method == "DELETE":
		name := p[strings.LastIndex(p, "/")+1:]
		f.deleteJob(name)
		io.WriteString(rw, `{}`)
	case strings.HasSuffix(p, "/jobs") && r.Method == "GET":
		f.mu.Lock()
		var items []kube.Job
		for _, j := range f.jobs {
			items = append(items, *j)
		}
		f.mu.Unlock()
		json.NewEncoder(rw).Encode(map[string]any{"metadata": map[string]string{"resourceVersion": "1"}, "items": items})
	case strings.HasSuffix(p, "/secrets") && r.Method == "POST":
		var s kube.Secret
		json.NewDecoder(r.Body).Decode(&s)
		f.mu.Lock()
		f.secrets[s.Metadata.Name] = &s
		f.mu.Unlock()
		io.WriteString(rw, `{}`)
	case strings.Contains(p, "/secrets/"):
		io.WriteString(rw, `{}`)
	case strings.HasSuffix(p, "/log"):
		parts := strings.Split(p, "/")
		pod := parts[len(parts)-2]
		f.mu.Lock()
		l := f.logs[pod]
		f.mu.Unlock()
		io.WriteString(rw, l)
	case strings.HasSuffix(p, "/pods") && r.URL.Query().Get("watch") == "1":
		ch := make(chan watchMsg, 64)
		f.mu.Lock()
		f.watchers = append(f.watchers, ch)
		kill := f.kill
		// A real watch from the list's resource version misses nothing:
		// replay the current Pods (the fake has no versions).
		for _, x := range f.pods {
			ch <- watchMsg{"MODIFIED", *x}
		}
		f.mu.Unlock()
		rw.WriteHeader(200)
		fl := rw.(http.Flusher)
		fl.Flush()
		for {
			select {
			case m := <-ch:
				b, _ := json.Marshal(map[string]any{"type": m.typ, "object": m.pod})
				rw.Write(append(b, '\n'))
				fl.Flush()
			case <-r.Context().Done():
				return
			case <-kill:
				return
			case <-time.After(30 * time.Second):
				return
			}
		}
	case strings.HasSuffix(p, "/pods"):
		f.mu.Lock()
		var items []kube.Pod
		for _, x := range f.pods {
			items = append(items, *x)
		}
		f.mu.Unlock()
		json.NewEncoder(rw).Encode(map[string]any{"metadata": map[string]string{"resourceVersion": "1"}, "items": items})
	default:
		f.t.Errorf("fake API: unexpected %s %s", r.Method, p)
		rw.WriteHeader(404)
	}
}

func (f *fakeAPI) deleteJob(name string) {
	f.mu.Lock()
	delete(f.jobs, name)
	var gone []kube.Pod
	for n, p := range f.pods {
		if p.Metadata.Labels[labelJob] == name {
			gone = append(gone, *p)
			delete(f.pods, n)
		}
	}
	f.mu.Unlock()
	for _, p := range gone {
		f.push("DELETED", p)
	}
}

func (f *fakeAPI) push(typ string, p kube.Pod) {
	f.mu.Lock()
	ws := append([]chan watchMsg(nil), f.watchers...)
	f.mu.Unlock()
	for _, w := range ws {
		select {
		case w <- watchMsg{typ, p}:
		default:
		}
	}
}

// setPod creates or updates the Job's Pod and pushes a watch event.
func (f *fakeAPI) setPod(j *kube.Job, suffix string, mut func(p *kube.Pod)) kube.Pod {
	f.mu.Lock()
	name := j.Metadata.Name + "-" + suffix
	p := f.pods[name]
	if p == nil {
		f.rv++
		// As the Job controller does: the Pod's controller is the Job (by UID).
		p = &kube.Pod{Metadata: kube.ObjectMeta{Name: name, Namespace: j.Metadata.Namespace, UID: fmt.Sprintf("pod-%d", f.rv), Labels: j.Spec.Template.Metadata.Labels,
			OwnerReferences: []kube.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: j.Metadata.Name, UID: j.Metadata.UID, Controller: kube.Ptr(true), BlockOwnerDeletion: kube.Ptr(true)}}},
			Spec: j.Spec.Template.Spec}
		f.pods[name] = p
	}
	mut(p)
	cp := *p
	f.mu.Unlock()
	f.push("MODIFIED", cp)
	return cp
}

func (f *fakeAPI) secret(name string) *kube.Secret {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.secrets[name]
}

func now() *time.Time { t := time.Now(); return &t }

func scheduled(p *kube.Pod) {
	p.Status.Phase = "Pending"
	p.Spec.NodeName = "node-a"
	p.Status.Conditions = []kube.PodCondition{{Type: "PodScheduled", Status: "True", LastTransitionTime: now()}}
}

func running(p *kube.Pod) {
	scheduled(p)
	p.Status.Phase = "Running"
	p.Status.InitContainerStatuses = []kube.ContainerStatus{{Name: cStage, State: kube.ContainerState{Terminated: &kube.StateTerminated{ExitCode: 0}}}}
	p.Status.ContainerStatuses = []kube.ContainerStatus{{Name: cMain, ImageID: "docker.io/library/alpine@" + testDigest, State: kube.ContainerState{Running: &kube.StateRunning{StartedAt: now()}}},
		{Name: cCollect, State: kube.ContainerState{Running: &kube.StateRunning{StartedAt: now()}}}}
}

func terminated(code int32, reason string) func(p *kube.Pod) {
	return func(p *kube.Pod) {
		running(p)
		p.Status.ContainerStatuses[0].State = kube.ContainerState{Terminated: &kube.StateTerminated{ExitCode: code, Reason: reason, StartedAt: now(), FinishedAt: now()}}
	}
}

const testDigest = "sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"

// harness: a Backend against the fake API with a short failure timing.
type harness struct {
	t   *testing.T
	api *fakeAPI
	b   *Backend
	ctx context.Context
}

func newHarness(t *testing.T, mut func(*Config)) *harness {
	f := newFakeAPI(t)
	cfg := Config{Cluster: "fake", Namespace: "aheadloop-exec", Platform: "linux/arm64", Image: "aheadloop@" + testDigest,
		StageListen: "127.0.0.1:0", StageURL: "https://127.0.0.1:1", UnschedulableSeconds: 2, ImagePullSeconds: 2, APIOutageSeconds: 3, API: f.config(t)}
	if mut != nil {
		mut(&cfg)
	}
	b, err := New(cfg, "w1", "wi-test", 4, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	// The stage server listens on an ephemeral port; advertise it.
	b.stage.url = "https://" + b.stage.ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b.Start(ctx)
	return &harness{t: t, api: f, b: b, ctx: ctx}
}

func (h *harness) spec(asg string, gen int, mut func(*executor.Spec)) executor.Spec {
	ws := h.t.TempDir()
	os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0o644)
	s := executor.Spec{AttemptID: "att_1", Assignment: asg, Generation: gen, Workspace: ws, LogPath: filepath.Join(h.t.TempDir(), "log.txt"), LogLimit: 1 << 20,
		Env:   evidence.Environment{Executor: "kubernetes", ImageRef: "alpine@" + testDigest, ImageID: testDigest},
		Check: config.Resolved{Name: "test", Run: []string{"go", "test"}, TimeoutSeconds: 30, CPUs: 1, MemoryMB: 256, Network: "none", ReadOnlyRootFS: true}}
	if mut != nil {
		mut(&s)
	}
	return s
}

// stagePod plays the trusted stage container: downloads the inputs with
// the Job's token and verifies them.
func (h *harness) stagePod(j *kube.Job) error {
	sec := h.api.secret(j.Metadata.Name)
	for i := 0; sec == nil && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
		sec = h.api.secret(j.Metadata.Name)
	}
	if sec == nil {
		return fmt.Errorf("no secret")
	}
	c := h.podClient(sec)
	resp, err := c.req(context.Background(), "GET", "/v1/stage", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dir := h.t.TempDir()
	os.MkdirAll(filepath.Join(dir, "workspace"), 0o755)
	os.MkdirAll(filepath.Join(dir, "artifacts"), 0o755)
	ws, _ := os.OpenRoot(filepath.Join(dir, "workspace"))
	as, _ := os.OpenRoot(filepath.Join(dir, "artifacts"))
	defer ws.Close()
	defer as.Close()
	_, _, err = ExtractVerified(resp.Body, map[string]*os.Root{"workspace": ws, "artifacts": as})
	return err
}

func (h *harness) podClient(sec *kube.Secret) *podClient {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(sec.StringData["ca.crt"]))
	return &podClient{url: sec.StringData["url"], token: sec.StringData["token"],
		http: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"}}}}
}

func (h *harness) waitDone(ch chan executor.Result) executor.Result {
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		h.t.Fatal("execution did not end")
		return executor.Result{}
	}
}

func (h *harness) run(s executor.Spec) chan executor.Result {
	ch := make(chan executor.Result, 1)
	go func() { ch <- h.b.Run(h.ctx, s) }()
	return ch
}
