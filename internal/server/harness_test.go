package server

// Test harness for distributed operation: a real server (TLS, registry,
// engine, pool, object store) with real worker processes' code (internal/
// worker) running in goroutines over a fake execution backend, and real
// mTLS clients. Real Docker is exercised in test/e2e/distributed_test.go.

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/imagearchive"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/remote"
	"github.com/mihnk/aheadloop/internal/snapshot"
	wk "github.com/mihnk/aheadloop/internal/worker"
)

// ---------- fake backend ----------

type fakeBackend struct {
	runtime  string
	platform string
	mu       sync.Mutex
	runs     map[string]int
	inflight int
	maxIn    int
	images   map[string]fakeImage // tag or id -> image
	loaded   map[string]bool
	block    chan struct{}   // "block" directive waits on it
	readOnly map[string]bool // check -> last Spec.ReadOnlyWorkspace
}

type fakeImage struct {
	archive  []byte
	manifest string
	config   string
	top      string
}

func newFake(runtime string) *fakeBackend {
	pl := "linux/arm64"
	if f := strings.Fields(runtime); len(f) == 3 {
		pl = f[2]
	}
	return &fakeBackend{runtime: runtime, platform: pl, runs: map[string]int{}, images: map[string]fakeImage{}, loaded: map[string]bool{}, block: make(chan struct{})}
}

func (f *fakeBackend) Name() string { return "docker" }

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func (f *fakeBackend) Resolve(ctx context.Context, ref string) (evidence.Environment, error) {
	if strings.HasPrefix(ref, "missing") {
		return evidence.Environment{}, fmt.Errorf("image %s is not available", ref)
	}
	pl := f.platform
	if strings.HasPrefix(ref, "amd64only") {
		pl = "linux/amd64"
	}
	return evidence.Environment{Executor: "docker", ImageRef: ref, ImageID: "sha256:" + sha(ref), Platform: pl, Runtime: f.runtime, Profile: f.RunProfile()}, nil
}

func (f *fakeBackend) RunProfile() string { return "fake/v1;pids=1024" }

func (f *fakeBackend) RuntimeID(ctx context.Context) (string, error) { return f.runtime, nil }

func (f *fakeBackend) Available(ctx context.Context) error { return nil }

func (f *fakeBackend) Cleanup(ctx context.Context) (int, error) { return 0, nil }

func (f *fakeBackend) EnsureBuilder(ctx context.Context) (executor.BuilderLimits, error) {
	return executor.BuilderLimits{}, nil
}

func (f *fakeBackend) BuildEnvironment(ctx context.Context) (evidence.Environment, error) {
	return evidence.Environment{Executor: "docker", Runtime: f.runtime, Profile: "fake-build/v1", Platform: f.platform}, nil
}

func (f *fakeBackend) count(check string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[check]
}

func (f *fakeBackend) Run(ctx context.Context, s executor.Spec) executor.Result {
	f.mu.Lock()
	f.runs[s.Check.Name]++
	if f.readOnly == nil {
		f.readOnly = map[string]bool{}
	}
	f.readOnly[s.Check.Name] = s.ReadOnlyWorkspace
	f.inflight++
	f.maxIn = max(f.maxIn, f.inflight)
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.inflight--; f.mu.Unlock() }()
	res := executor.Result{StartedAt: time.Now().UTC()}
	done := func(o evidence.Outcome, code int, reason string) executor.Result {
		res.Outcome, res.ExitCode, res.Reason, res.FinishedAt = o, code, reason, time.Now().UTC()
		os.WriteFile(s.LogPath, []byte("fake log of "+s.Check.Name+": "+reason+"\n"), 0o600)
		b, _ := os.ReadFile(s.LogPath)
		res.LogBytes = int64(len(b))
		return res
	}
	if s.RunImage != "" {
		f.mu.Lock()
		ok := f.loaded[s.RunImage]
		f.mu.Unlock()
		if !ok {
			return done(evidence.Errored, -1, "image "+s.RunImage+" is not loaded on this worker")
		}
	}
	for _, d := range s.Check.Run[1:] {
		k, v, _ := strings.Cut(d, "=")
		switch k {
		case "pass":
		case "fail":
			return done(evidence.Failed, 1, "exit code 1")
		case "sleep":
			ms, _ := strconv.Atoi(v)
			select {
			case <-time.After(time.Duration(ms) * time.Millisecond):
			case <-ctx.Done():
				return done(evidence.Cancelled, -1, "cancelled")
			}
		case "block":
			select {
			case <-f.block:
			case <-ctx.Done():
				return done(evidence.Cancelled, -1, "cancelled")
			}
		case "write":
			p, c, _ := strings.Cut(v, "=")
			full := filepath.Join(s.Workspace, p)
			os.MkdirAll(filepath.Dir(full), 0o755)
			os.WriteFile(full, []byte(c), 0o644)
		case "copy":
			p, dst, _ := strings.Cut(v, "=")
			b, _ := os.ReadFile(filepath.Join(s.Workspace, p))
			full := filepath.Join(s.Workspace, dst)
			os.MkdirAll(filepath.Dir(full), 0o755)
			os.WriteFile(full, b, 0o644)
		case "contains":
			p, sub, _ := strings.Cut(v, "=")
			b, _ := os.ReadFile(filepath.Join(s.Workspace, p))
			if !strings.Contains(string(b), sub) {
				return done(evidence.Failed, 1, p+" does not contain "+sub)
			}
		case "artifact":
			p, sub, _ := strings.Cut(v, "=")
			var b []byte
			for _, m := range s.Mounts {
				if p == m.Target {
					b, _ = os.ReadFile(m.Source)
				} else if strings.HasPrefix(p, m.Target+"/") {
					b, _ = os.ReadFile(filepath.Join(m.Source, strings.TrimPrefix(p, m.Target+"/")))
				}
			}
			if !strings.Contains(string(b), sub) {
				return done(evidence.Failed, 1, "artifact "+p+" does not contain "+sub)
			}
		}
	}
	return done(evidence.Passed, 0, "")
}

// imageArchive builds a valid OCI layout archive for a fake image.
func imageArchive(content, tag string) fakeImage {
	layer := []byte("layer:" + content)
	cfg := []byte(`{"architecture":"arm64","os":"linux","rootfs":{"type":"layers","diff_ids":["sha256:` + sha(string(layer)) + `"]}}`)
	man := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:` +
		sha(string(cfg)) + `"},"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"sha256:` + sha(string(layer)) + `"}]}`)
	idx := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:` +
		sha(string(man)) + `","platform":{"os":"linux","architecture":"arm64"}}]}`)
	top := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"sha256:` +
		sha(string(idx)) + `","annotations":{"io.containerd.image.name":"` + tag + `"}}]}`)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, b []byte) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg})
		tw.Write(b)
	}
	add("index.json", top)
	for _, b := range [][]byte{layer, cfg, man, idx} {
		add("blobs/sha256/"+sha(string(b)), b)
	}
	tw.Close()
	return fakeImage{archive: buf.Bytes(), manifest: "sha256:" + sha(string(man)), config: "sha256:" + sha(string(cfg)), top: "sha256:" + sha(string(idx))}
}

func (f *fakeBackend) Build(ctx context.Context, s executor.BuildSpec) executor.BuildResult {
	f.mu.Lock()
	f.runs[s.Check.Name]++
	f.mu.Unlock()
	res := executor.BuildResult{Result: executor.Result{StartedAt: time.Now().UTC()}}
	df, _ := os.ReadFile(filepath.Join(s.Context, s.Check.Build.Dockerfile))
	os.WriteFile(s.LogPath, []byte("build log\n"), 0o600)
	res.LogBytes = 10
	res.FinishedAt = time.Now().UTC()
	if strings.Contains(string(df), "RUN false") {
		res.Outcome, res.ExitCode, res.Reason = evidence.Failed, 1, "image build failed"
		return res
	}
	img := imageArchive(string(df), s.Tag)
	f.mu.Lock()
	f.images[s.Tag] = img
	f.mu.Unlock()
	res.Outcome, res.ExitCode = evidence.Passed, 0
	res.ImageID, res.Platform, res.Builder = img.manifest, f.platform, "fake builder"
	res.Identity = &executor.ImageIdentity{Kind: executor.IdentityManifest, LocalID: img.top, ManifestDigest: img.manifest}
	return res
}

func (f *fakeBackend) SaveImage(ctx context.Context, id, dst string) error {
	f.mu.Lock()
	img, ok := f.images[id]
	f.mu.Unlock()
	if !ok {
		return fmt.Errorf("no image %s", id)
	}
	return os.WriteFile(dst, img.archive, 0o644)
}

func (f *fakeBackend) LoadImage(ctx context.Context, archive string) error {
	fh, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer fh.Close()
	info, err := imagearchive.Inspect(fh)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.loaded[info.TopDigest] = true
	f.images[info.TopDigest] = fakeImage{manifest: info.Images[0].ManifestDigest, config: info.Images[0].ConfigDigest, top: info.TopDigest}
	f.mu.Unlock()
	return nil
}

func (f *fakeBackend) ImageIdentity(ctx context.Context, ref, platform string) (executor.ImageIdentity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	img, ok := f.images[ref]
	if !ok {
		return executor.ImageIdentity{}, fmt.Errorf("no image %s", ref)
	}
	return executor.ImageIdentity{Kind: executor.IdentityManifest, LocalID: img.top, ManifestDigest: img.manifest}, nil
}

func (f *fakeBackend) RemoveImage(ctx context.Context, ref string) error {
	f.mu.Lock()
	delete(f.images, ref)
	f.mu.Unlock()
	return nil
}

// ---------- harness ----------

type cluster struct {
	t       *testing.T
	dir     string
	pkiDir  string
	cfg     Config
	srv     *Server
	workers map[string]*runningWorker
	fakes   map[string]*fakeBackend
}

type runningWorker struct {
	w      *wk.Worker
	cancel context.CancelFunc
	done   chan struct{}
}

func newCluster(t *testing.T) *cluster { t.Helper(); return newClusterWith(t, nil) }

// newClusterWith is newCluster with configuration changes applied before the
// server starts.
func newClusterWith(t *testing.T, change func(*Config)) *cluster {
	t.Helper()
	dir := t.TempDir()
	c := &cluster{t: t, dir: dir, pkiDir: filepath.Join(dir, "pki"), workers: map[string]*runningWorker{}, fakes: map[string]*fakeBackend{}}
	if err := pki.Init(c.pkiDir, []string{"127.0.0.1", "localhost"}, 30); err != nil {
		t.Fatal(err)
	}
	zero := 2
	// The fake workers advertise linux/arm64; the default platform is fixed to
	// match, so the tests do not depend on the architecture of the host.
	c.cfg = Config{Listen: "127.0.0.1:0", Home: filepath.Join(dir, "server"), PKI: c.pkiDir, LeaseSeconds: 2, HeartbeatSeconds: 1, AckSeconds: 3, MaxRetries: &zero,
		DefaultPlatform: "linux/arm64"}
	if change != nil {
		change(&c.cfg)
	}
	c.start()
	t.Cleanup(c.stop)
	return c
}

func (c *cluster) start() {
	s, err := Start(c.cfg, "test", log.New(io.Discard, "", 0))
	if err != nil {
		c.t.Fatal(err)
	}
	c.srv = s
	c.cfg.Listen = s.Addr() // restarts keep the address
}

func (c *cluster) stop() {
	for name := range c.workers {
		c.stopWorker(name)
	}
	// Verified input trees are read-only: make them removable.
	filepath.WalkDir(c.dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	if c.srv != nil {
		c.srv.Stop()
		c.srv = nil
	}
}

// issue creates a credential bundle.
func (c *cluster) issue(role, name string, projects ...string) string {
	c.t.Helper()
	out := filepath.Join(c.dir, "cred-"+name)
	in := pki.IssueInput{Role: role, Name: name, Projects: projects, Days: 1, Out: out}
	if len(projects) > 0 && projects[0] == "+approve" {
		in.Projects, in.Permissions = projects[1:], []string{pki.PermApprove}
	}
	if _, err := pki.Issue(c.pkiDir, in); err != nil {
		c.t.Fatal(err)
	}
	return out
}

func (c *cluster) conn(bundle string) *remote.Conn {
	c.t.Helper()
	conn, err := remote.Dial(remote.ClientConfig{Mode: remote.ModeRemote, Server: "https://" + c.srv.Addr(), CA: filepath.Join(bundle, pki.BundleCA),
		Cert: filepath.Join(bundle, pki.BundleCert), Key: filepath.Join(bundle, pki.BundleKey)})
	if err != nil {
		c.t.Fatal(err)
	}
	return conn
}

func (c *cluster) client(bundle string) *remote.Client { return remote.NewClient(c.conn(bundle)) }

// addWorker starts a worker with a fake backend of an environment class.
func (c *cluster) addWorker(name, runtime string, slots int) *fakeBackend {
	c.t.Helper()
	f := newFake(runtime)
	c.fakes[name] = f
	c.runWorker(name, f, slots)
	return f
}

// workerOpts adjusts a worker's configuration.
type workerOpts struct {
	memoryMB   int
	cpus       float64
	noBuilder  bool
	treesMaxMB int
}

func (c *cluster) addWorkerWith(name, runtime string, slots int, o workerOpts) *fakeBackend {
	c.t.Helper()
	f := newFake(runtime)
	c.fakes[name] = f
	c.runWorkerWith(name, f, slots, o)
	return f
}

func (c *cluster) runWorker(name string, f *fakeBackend, slots int) {
	c.runWorkerWith(name, f, slots, workerOpts{})
}

func (c *cluster) runWorkerWith(name string, f *fakeBackend, slots int, o workerOpts) {
	bundle := filepath.Join(c.dir, "cred-"+name)
	if _, err := os.Stat(bundle); err != nil {
		c.issue(pki.RoleWorker, name)
	}
	cfg := wk.Config{Server: "https://" + c.srv.Addr(), CA: filepath.Join(bundle, pki.BundleCA), Cert: filepath.Join(bundle, pki.BundleCert),
		Key: filepath.Join(bundle, pki.BundleKey), Home: filepath.Join(c.dir, "home-"+name), Slots: slots, CPUs: 4, MemoryMB: 4096, NoBuilder: o.noBuilder}
	if o.memoryMB > 0 {
		cfg.MemoryMB = o.memoryMB
	}
	if o.cpus > 0 {
		cfg.CPUs = o.cpus
	}
	cfg.TreesMaxMB = int64(o.treesMaxMB)
	w, err := wk.NewWithBackend(cfg, "test", log.New(io.Discard, "", 0), f)
	if err != nil {
		c.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rw := &runningWorker{w: w, cancel: cancel, done: make(chan struct{})}
	c.workers[name] = rw
	go func() { defer close(rw.done); w.Run(ctx) }()
	c.waitFor("worker "+name+" registered", func() bool {
		for _, wi := range c.srv.Pool().Workers() {
			if wi.ID == name && wi.State == "healthy" {
				return true
			}
		}
		return false
	})
}

// stopWorker ends a worker process abruptly (as a crash: no goodbye).
func (c *cluster) stopWorker(name string) {
	if rw := c.workers[name]; rw != nil {
		rw.cancel()
		<-rw.done
		delete(c.workers, name)
	}
}

func (c *cluster) waitFor(what string, f func() bool) {
	c.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// workspace writes a project workspace.
func (c *cluster) workspace(cfg string, files map[string]string) string {
	ws := filepath.Join(c.t.TempDir(), "ws")
	os.MkdirAll(ws, 0o755)
	os.WriteFile(filepath.Join(ws, config.FileName), []byte(cfg), 0o644)
	for p, s := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(ws, p)), 0o755)
		os.WriteFile(filepath.Join(ws, p), []byte(s), 0o644)
	}
	return ws
}

// approve is test fixture setup: an administrator credential approves the
// synthetic project's policy through the server API.
func (c *cluster) approve(admin *remote.Client, ws string) {
	c.t.Helper()
	var res engine.ApproveResult
	if err := admin.Do(context.Background(), "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: ws, AllowWeakening: true, Note: "test fixture"}, &res); err != nil {
		c.t.Fatal(err)
	}
}

func session(t *testing.T, cl *remote.Client, ws, agent string) *engine.Session {
	t.Helper()
	var s engine.Session
	if err := cl.Do(context.Background(), "POST", "/v1/sessions", engine.StartSessionInput{Workspace: ws, Agent: agent}, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

// verify submits and waits for every check.
func verify(t *testing.T, cl *remote.Client, s *engine.Session, in engine.SubmitInput) *engine.Request {
	t.Helper()
	in.Session = s.ID
	var r engine.Request
	if err := cl.Do(context.Background(), "POST", "/v1/requests", in, &r); err != nil {
		t.Fatal(err)
	}
	return wait(t, cl, r.ID)
}

func wait(t *testing.T, cl *remote.Client, id string) *engine.Request {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var r engine.Request // fresh each poll: decoding into a reused value keeps omitted fields
		if err := cl.Do(context.Background(), "GET", "/v1/requests/"+id, nil, &r); err != nil {
			t.Fatal(err)
		}
		if r.State != engine.RequestActive || time.Now().After(deadline) {
			return &r
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func check(r *engine.Request, name string) *engine.CheckState {
	for _, c := range r.Checks {
		if c.Check == name {
			return c
		}
	}
	return &engine.CheckState{}
}

func gateOf(t *testing.T, cl *remote.Client, s *engine.Session) engine.GateResult {
	t.Helper()
	var g engine.GateResult
	if err := cl.Do(context.Background(), "POST", "/v1/gate", api.GateBody{Session: s.ID}, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func apiCode(err error) string {
	if e, ok := err.(*api.Error); ok {
		return e.Code
	}
	return ""
}

// oracle runs every required check of a workspace freshly with a fake
// backend, without the server, caches or reuse: the independent answer a
// gate must agree with.
func oracle(t *testing.T, ws string) bool {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(ws, config.FileName))
	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	f := newFake("oracle")
	tmp := t.TempDir()
	outs := map[string]string{} // check.output -> host path
	for _, ch := range cfg.Resolve() {
		dir := filepath.Join(tmp, ch.Name)
		copyTree(t, ws, dir)
		spec := executor.Spec{Check: ch, Workspace: dir, LogPath: filepath.Join(tmp, ch.Name+".log")}
		for _, u := range ch.Uses {
			spec.Mounts = append(spec.Mounts, executor.Mount{Source: outs[u.Producer+"."+u.Output], Target: u.ContainerPath()})
		}
		res := f.Run(context.Background(), spec)
		if res.Outcome != evidence.Passed && ch.Required {
			return false
		}
		for _, o := range ch.Outputs {
			outs[ch.Name+"."+o.Name] = filepath.Join(dir, strings.TrimSuffix(o.Path, "/"))
		}
	}
	return true
}

func copyTree(t *testing.T, src, dst string) {
	filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if fi.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, _ := os.ReadFile(p)
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func writeWS(t *testing.T, ws, p, s string) {
	t.Helper()
	full := filepath.Join(ws, p)
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// rawWorker speaks the worker protocol by hand (fencing tests): it answers
// resolve jobs and hands assignments to the test; it heartbeats only when
// asked to.
type rawWorker struct {
	t    *testing.T
	conn *remote.Conn
	inst string
	fake *fakeBackend
	asg  chan protocol.AssignmentMsg
	ctx  context.Context
	stop context.CancelFunc
}

func (c *cluster) rawWorker(name string, protocols []string) (*rawWorker, error) {
	bundle := filepath.Join(c.dir, "cred-"+name)
	if _, err := os.Stat(bundle); err != nil {
		c.issue(pki.RoleWorker, name)
	}
	f := newFake("fake 1.0 linux/arm64")
	ctx, cancel := context.WithCancel(context.Background())
	rw := &rawWorker{t: c.t, conn: c.conn(bundle), inst: "wi_" + sha(name)[:24], fake: f, asg: make(chan protocol.AssignmentMsg, 16), ctx: ctx, stop: cancel}
	c.t.Cleanup(cancel)
	be, _ := f.BuildEnvironment(ctx)
	caps := protocol.Capabilities{OS: "linux", Arch: "arm64", Backends: []string{"docker"}, Platforms: []string{"linux/arm64"}, Slots: 2, CPUs: 4, MemoryMB: 4096,
		RunLimits: true, Healthy: true, Build: be, Environment: evidence.Environment{Executor: "docker", Runtime: f.runtime, Profile: f.RunProfile()}}
	var out protocol.RegisterResponse
	if err := rw.conn.Do(ctx, "POST", "/v2/worker/register", protocol.RegisterRequest{Protocols: protocols, Version: "raw", Instance: rw.inst, Capabilities: caps}, &out); err != nil {
		return nil, err
	}
	go func() {
		for ctx.Err() == nil {
			var ar protocol.AcquireResponse
			if err := rw.conn.Do(ctx, "POST", "/v2/worker/acquire", protocol.Fence{Instance: rw.inst}, &ar); err != nil {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			for _, a := range ar.Assignments {
				if a.Job.Kind == protocol.KindResolve {
					env, _ := f.Resolve(ctx, a.Job.Ref)
					rw.conn.Do(ctx, "POST", "/v2/resolve/"+a.ID, protocol.ResolveResult{Fence: protocol.Fence{Generation: 1, Instance: rw.inst}, Environment: env}, nil)
					continue
				}
				rw.asg <- a
			}
		}
	}()
	return rw, nil
}

func (rw *rawWorker) next() protocol.AssignmentMsg {
	rw.t.Helper()
	select {
	case a := <-rw.asg:
		return a
	case <-time.After(20 * time.Second):
		rw.t.Fatal("no assignment")
	}
	return protocol.AssignmentMsg{}
}

func (rw *rawWorker) fence(a protocol.AssignmentMsg) protocol.Fence {
	return protocol.Fence{Generation: a.Generation, Instance: rw.inst}
}

func (rw *rawWorker) call(path string, in any) error {
	return rw.conn.Do(rw.ctx, "POST", path, in, nil)
}

// run accepts, marks running and returns the result submission to send.
func (rw *rawWorker) start(a protocol.AssignmentMsg) {
	rw.t.Helper()
	if err := rw.call("/v2/assignments/"+a.ID+"/accept", protocol.StatusUpdate{Fence: rw.fence(a), State: protocol.StateAccepted}); err != nil {
		rw.t.Fatal(err)
	}
	if err := rw.call("/v2/assignments/"+a.ID+"/status", protocol.StatusUpdate{Fence: rw.fence(a), State: protocol.StateRunning}); err != nil {
		rw.t.Fatal(err)
	}
}

var fixedTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func (rw *rawWorker) result(a protocol.AssignmentMsg, gen int, o evidence.Outcome) error {
	now := fixedTime
	return rw.call("/v2/assignments/"+a.ID+"/result", protocol.ResultSubmission{Fence: protocol.Fence{Generation: gen, Instance: rw.inst},
		Result: executor.Result{Outcome: o, StartedAt: now, FinishedAt: now}, Observed: a.Job.Environment})
}

func (rw *rawWorker) heartbeat(held ...protocol.Held) protocol.HeartbeatResponse {
	var out protocol.HeartbeatResponse
	be, _ := rw.fake.BuildEnvironment(rw.ctx)
	rw.conn.Do(rw.ctx, "POST", "/v2/worker/heartbeat", protocol.Heartbeat{Instance: rw.inst, Held: held, Capabilities: protocol.Capabilities{OS: "linux", Arch: "arm64",
		Backends: []string{"docker"}, Platforms: []string{"linux/arm64"}, Slots: 2, CPUs: 4, MemoryMB: 4096, RunLimits: true, Healthy: true, Build: be,
		Environment: evidence.Environment{Executor: "docker", Runtime: rw.fake.runtime, Profile: rw.fake.RunProfile()}}}, &out)
	return out
}

func snapManifest(t *testing.T, ws string) snapshot.Manifest {
	t.Helper()
	_, m, err := snapshot.Hash(context.Background(), ws, snapshot.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}
