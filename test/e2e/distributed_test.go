package e2e

// End-to-end tests with real processes and real Docker: a central
// server, worker processes and developer clients, each with its own state
// directory, connected only through mutually authenticated HTTPS (no shared
// input directories). All processes run on this host (local multi-process
// testing, not multi-host validation). Policy approvals below approve the
// synthetic test projects of these temporary servers (test fixtures).

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type dist struct {
	t       *testing.T
	dir     string
	cfg     string
	server  *exec.Cmd
	workers map[string]*exec.Cmd
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func newDist(t *testing.T, project string) *dist {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e requires docker")
	}
	if err := exec.Command("docker", "version").Run(); err != nil {
		t.Skip("docker unavailable")
	}
	dir, err := os.MkdirTemp("/tmp", "al-dist-")
	if err != nil {
		t.Fatal(err)
	}
	d := &dist{t: t, dir: dir, cfg: filepath.Join(dir, "server", "server.json"), workers: map[string]*exec.Cmd{}}
	t.Cleanup(func() {
		for n := range d.workers {
			d.stopWorker(n, syscall.SIGTERM)
		}
		if d.server != nil {
			d.server.Process.Signal(syscall.SIGTERM)
			d.server.Wait()
		}
		if !t.Failed() {
			os.RemoveAll(dir)
		} else {
			t.Logf("state kept in %s", dir)
		}
	})
	port := freePort(t)
	d.al("", "server", "init", "--dir", filepath.Join(dir, "server"), "--listen", fmt.Sprintf("127.0.0.1:%d", port))
	var cfg map[string]any
	b, _ := os.ReadFile(d.cfg)
	json.Unmarshal(b, &cfg)
	cfg["lease_seconds"], cfg["heartbeat_seconds"], cfg["ack_seconds"] = 3, 1, 5
	b, _ = json.Marshal(cfg)
	os.WriteFile(d.cfg, b, 0o600)
	for _, w := range []string{"w1", "w2"} {
		d.al("", "server", "credential", "issue", "--config", d.cfg, "--role", "worker", "--name", w, "--out", filepath.Join(dir, w))
	}
	d.al("", "server", "credential", "issue", "--config", d.cfg, "--role", "developer", "--name", "alice", "--project", project, "--out", filepath.Join(dir, "alice"))
	d.al("", "server", "credential", "issue", "--config", d.cfg, "--role", "admin", "--name", "root", "--out", filepath.Join(dir, "admin"))
	d.server = d.spawn(filepath.Join(dir, "server.log"), "server", "start", "--config", d.cfg)
	deadline := time.Now().Add(15 * time.Second)
	for {
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return d
}

func (d *dist) spawn(logf string, args ...string) *exec.Cmd {
	f, _ := os.Create(logf)
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.Env = append(os.Environ(), "AHEADLOOP_HOME="+filepath.Join(d.dir, "unused-home"))
	if err := cmd.Start(); err != nil {
		d.t.Fatal(err)
	}
	return cmd
}

// al runs the CLI with a client home ("" = no client configuration).
func (d *dist) al(home string, args ...string) string {
	d.t.Helper()
	out, se, code := d.run(home, "", args...)
	if code != 0 {
		d.t.Fatalf("aheadloop %v: exit %d\n%s\n%s", args, code, out, se)
	}
	return out
}

func (d *dist) run(home, dir string, args ...string) (string, string, int) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	h := home
	if h == "" {
		h = filepath.Join(d.dir, "unused-home")
	} else {
		h = filepath.Join(d.dir, home)
	}
	cmd.Env = append(os.Environ(), "AHEADLOOP_HOME="+h)
	var out, se strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &se
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		d.t.Fatal(err)
	}
	return out.String(), se.String(), code
}

func (d *dist) jsonAl(home, dir string, v any, args ...string) {
	d.t.Helper()
	out, se, code := d.run(home, dir, append([]string{"--json"}, args...)...)
	if code != 0 {
		d.t.Fatalf("aheadloop %v: exit %d\n%s\n%s", args, code, out, se)
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		d.t.Fatalf("decode %v: %v\n%s", args, err, out)
	}
}

func (d *dist) startWorker(name string, opts map[string]any) {
	d.t.Helper()
	p := filepath.Join(d.dir, name, "worker.json")
	var cfg map[string]any
	b, _ := os.ReadFile(p)
	json.Unmarshal(b, &cfg)
	for k, v := range opts {
		cfg[k] = v
	}
	b, _ = json.Marshal(cfg)
	os.WriteFile(p, b, 0o600)
	d.workers[name] = d.spawn(filepath.Join(d.dir, name+".log"), "worker", "start", "--config", p)
	d.waitWorker(name, "healthy")
}

func (d *dist) waitWorker(name, state string) {
	d.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		var ws []struct{ ID, State string }
		d.jsonAl("admin", "", &ws, "worker", "list")
		for _, w := range ws {
			if w.ID == name && w.State == state {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	d.t.Fatalf("worker %s did not become %s", name, state)
}

func (d *dist) stopWorker(name string, sig syscall.Signal) {
	if c := d.workers[name]; c != nil {
		c.Process.Signal(sig)
		if sig != syscall.SIGSTOP {
			c.Wait()
			delete(d.workers, name)
		}
	}
}

// project writes a workspace for alice and approves its policy with the
// administrator credential (fixture), then starts a session.
func (d *dist) project(id string, checks []check4, files map[string]string) string {
	d.t.Helper()
	ws := filepath.Join(d.dir, "ws-"+id)
	os.MkdirAll(ws, 0o755)
	cfg := map[string]any{"version": 2, "project": map[string]string{"id": id},
		"defaults": map[string]any{"image": alpine, "timeout_seconds": 120, "cpus": 1, "memory_mb": 256}, "checks": checks}
	b, _ := json.MarshalIndent(cfg, "", " ")
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), b, 0o644)
	for rel, c := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(ws, rel)), 0o755)
		os.WriteFile(filepath.Join(ws, rel), []byte(c), 0o644)
	}
	if _, se, code := d.run("alice", ws, "policy", "approve", "--yes"); code != 9 {
		d.t.Fatalf("an agent credential approved a policy: exit %d %s", code, se)
	}
	d.must("admin", ws, "policy", "approve", "--yes", "--allow-weakening", "--note", "e2e fixture")
	d.must("alice", ws, "session", "start", "--agent", "e2e")
	return ws
}

func (d *dist) must(home, dir string, args ...string) string {
	d.t.Helper()
	out, se, code := d.run(home, dir, args...)
	if code != 0 {
		d.t.Fatalf("aheadloop %v: exit %d\n%s\n%s", args, code, out, se)
	}
	return out
}

func (d *dist) verify(ws string, args ...string) request4 {
	d.t.Helper()
	var r request4
	d.jsonAl("alice", ws, &r, append([]string{"verify", "--async"}, args...)...)
	for i := 0; i < 900; i++ {
		var got request4
		d.jsonAl("alice", ws, &got, "status", "--request", r.ID)
		if got.State != "active" {
			return got
		}
		time.Sleep(200 * time.Millisecond)
	}
	d.t.Fatal("request did not finish")
	return r
}

type check20 struct {
	check4State
	Worker     string `json:"worker"`
	Generation int    `json:"generation"`
}

type request20 struct {
	ID     string    `json:"id"`
	State  string    `json:"state"`
	Result string    `json:"result"`
	Checks []check20 `json:"checks"`
}

func (r request20) of(n string) check20 {
	for _, c := range r.Checks {
		if c.Check == n {
			return c
		}
	}
	return check20{}
}

func (d *dist) status(ws, id string) request20 {
	var r request20
	d.jsonAl("alice", ws, &r, "status", "--request", id)
	return r
}

// Demo A/B core: real remote execution on two workers, an artifact
// produced on one worker and consumed (read-only) on the other, the
// developer client without Docker.
func TestRealDistributedPipelineAcrossWorkers(t *testing.T) {
	d := newDist(t, "pipe")
	d.startWorker("w1", nil)
	ws := d.project("pipe", []check4{
		{Name: "produce", Run: []string{"sh", "-c", "mkdir -p out && cp app.txt out/app.txt && echo built > out/stamp"},
			Inputs: []string{"app.txt"}, Reuse: "result", Outputs: []map[string]any{{"name": "out", "path": "out/"}}},
		{Name: "consume", Inputs: []string{"notes.txt"}, Reuse: "result", Uses: []map[string]any{{"artifact": "produce.out", "path": "/artifacts/out"}},
			Run: []string{"sh", "-c", "grep -q status=ok /artifacts/out/app.txt && ! touch /artifacts/out/x 2>/dev/null && test -f /artifacts/out/stamp"}},
	}, map[string]string{"app.txt": "status=ok\n", "notes.txt": "n1\n"})
	r1 := d.verify(ws)
	if r1.Result != "passed" {
		t.Fatalf("first: %+v", r1.Checks)
	}
	s1 := d.status(ws, r1.ID)
	if s1.of("produce").Worker != "w1" || s1.of("consume").Worker != "w1" {
		t.Fatalf("workers: %+v", s1.Checks)
	}
	// Worker B takes over; worker A stops. The consumer's input changes:
	// it executes on w2, which downloads the producer's artifact (stored in
	// the server's object store by w1) and mounts it read-only.
	d.startWorker("w2", nil)
	d.stopWorker("w1", syscall.SIGTERM)
	os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("n2\n"), 0o644)
	r2 := d.verify(ws)
	s2 := d.status(ws, r2.ID)
	if r2.Result != "passed" || s2.of("produce").Disposition != "reused" || s2.of("consume").Worker != "w2" || s2.of("consume").Disposition != "executed" {
		t.Fatalf("cross-worker artifact: %+v", s2.Checks)
	}
	// The gate of the client's current workspace (independently: the
	// client hashes every file; the server checks applicability).
	var g struct{ State string }
	d.jsonAl("alice", ws, &g, "gate")
	if g.State != "passed" {
		t.Fatalf("gate %s", g.State)
	}
	// A failing change fails on the remote worker, as a fresh local run
	// (oracle) would.
	os.WriteFile(filepath.Join(ws, "app.txt"), []byte("status=bad\n"), 0o644)
	r3 := d.verify(ws)
	if r3.Result != "failed" || d.status(ws, r3.ID).of("consume").Status != "failed" {
		t.Fatalf("failing change: %+v", r3.Checks)
	}
	if _, _, code := d.run("alice", ws, "gate"); code != 1 {
		t.Fatalf("gate exit %d after a failing change", code)
	}
	// The developer client never needed Docker.
	cmd := exec.Command(bin, "status")
	cmd.Dir = ws
	cmd.Env = append(os.Environ(), "AHEADLOOP_HOME="+filepath.Join(d.dir, "alice"), "DOCKER_HOST=unix:///nonexistent/docker.sock", "PATH=/usr/bin:/bin")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("client without docker: %v\n%s", err, out)
	}
}

// Demo D core: a worker partitioned (stopped) during real execution; its
// lease expires, the work is reassigned to the other worker, and the
// partitioned worker's late result is rejected.
func TestRealWorkerPartitionLeaseAndStaleResult(t *testing.T) {
	d := newDist(t, "fail")
	d.startWorker("w1", nil)
	ws := d.project("fail", []check4{{Name: "slow", Retry: "lost", Run: []string{"sh", "-c", "sleep 6; echo done"}}}, map[string]string{"a.txt": "a"})
	var r request20
	d.jsonAl("alice", ws, &r, "verify", "--async")
	deadline := time.Now().Add(60 * time.Second)
	for d.status(ws, r.ID).of("slow").Status != "running" {
		if time.Now().After(deadline) {
			t.Fatal("never started")
		}
		time.Sleep(100 * time.Millisecond)
	}
	d.startWorker("w2", nil)
	d.stopWorker("w1", syscall.SIGSTOP) // partition: no heartbeats, the container keeps running
	for i := 0; i < 900; i++ {
		if r = d.status(ws, r.ID); r.State != "active" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	cs := r.of("slow")
	if r.Result != "passed" || cs.Worker != "w2" || cs.Generation != 2 {
		t.Fatalf("after the partition: %+v", r.Checks)
	}
	// The partitioned worker resumes: it learns its generation was released
	// (or its result is refused); nothing it reports changes the result.
	d.workers["w1"].Process.Signal(syscall.SIGCONT)
	time.Sleep(9 * time.Second)
	r2 := d.status(ws, r.ID)
	if r2.of("slow").Worker != "w2" || r2.Result != "passed" {
		t.Fatalf("late result changed the request: %+v", r2.Checks)
	}
	b, _ := os.ReadFile(filepath.Join(d.dir, "w1.log"))
	if !strings.Contains(string(b), "discarded") && !strings.Contains(string(b), "refused") && !strings.Contains(string(b), "stopped") {
		t.Fatalf("w1 did not report its generation as stale:\n%s", b)
	}
	var evs []struct {
		Type string
		Data map[string]any
	}
	d.jsonAl("admin", "", &evs, "events", "--limit", "500")
	lost := false
	for _, e := range evs {
		lost = lost || e.Type == "assignment.lost"
	}
	if !lost {
		t.Fatal("no assignment.lost event")
	}
}

// Images across workers: built on w1 (the only builder), exported as a
// verified archive, loaded and run on w2.
func TestRealImageArchiveAcrossWorkers(t *testing.T) {
	d := newDist(t, "img")
	d.startWorker("w1", map[string]any{"memory_mb": 4096, "slots": 2})
	d.startWorker("w2", map[string]any{"memory_mb": 2048, "slots": 2, "no_builder": true})
	df := "FROM " + alpine + "\nCOPY msg.txt /msg.txt\n"
	ws := d.project("img", []check4{
		// hog fits only w1 (memory), keeping w1 busier so the consumer goes to w2.
		{Name: "hog", Run: []string{"sh", "-c", "sleep 8"}, Reuse: "none"},
		{Name: "image", Kind: "image", Build: map[string]any{"context": "app"}},
		{Name: "smoke", ImageFrom: "image", Reuse: "none", Run: []string{"sh", "-c", "grep -q hello /msg.txt"}},
	}, map[string]string{"app/Dockerfile": df, "app/msg.txt": "hello\n"})
	cfgp := filepath.Join(ws, "aheadloop.json")
	b, _ := os.ReadFile(cfgp)
	b = []byte(strings.Replace(string(b), `"name": "hog",`, `"name": "hog", "memory_mb": 3000, "required": false,`, 1))
	os.WriteFile(cfgp, b, 0o644)
	d.must("admin", ws, "policy", "approve", "--yes", "--allow-weakening")
	r := d.verify(ws)
	s := d.status(ws, r.ID)
	if r.Result != "passed" || s.of("image").Worker != "w1" || s.of("smoke").Worker != "w2" || s.of("hog").Worker != "w1" {
		t.Fatalf("image across workers: %+v", s.Checks)
	}
	img := s.of("image").Outputs
	if len(img) != 1 || s.of("smoke").ImageID != img[0].Digest {
		t.Fatalf("consumer identity: %+v", s.Checks)
	}
	out := d.must("alice", ws, "artifacts", "inspect", img[0].Artifact)
	for _, want := range []string{"oci-manifest", "portable copy", "provenance"} {
		if !strings.Contains(out, want) {
			t.Fatalf("inspect lacks %q:\n%s", want, out)
		}
	}
	// The client exports the image archive (verified download).
	dst := filepath.Join(d.dir, "image.tar")
	d.must("alice", ws, "artifacts", "export", img[0].Artifact, "--output", dst)
	if fi, err := os.Stat(dst); err != nil || fi.Size() == 0 {
		t.Fatalf("export: %v", err)
	}
	wl, _ := os.ReadFile(filepath.Join(d.dir, "w2.log"))
	if !strings.Contains(string(wl), "smoke") {
		t.Fatalf("w2 log:\n%s", wl)
	}
}

// a resource-limited builder enforces memory; a build
// that requires enforced limits is refused by the default builder.
func TestRealResourceLimitedBuilder(t *testing.T) {
	name := fmt.Sprintf("aheadloop-e2e-%d", time.Now().UnixNano()%1000000)
	t.Cleanup(func() { exec.Command("docker", "buildx", "rm", name).Run() })
	alloc := "FROM " + alpine + "\nRUN awk \"BEGIN{s=sprintf(\\\"%1000000000s\\\",\\\"\\\");print length(s)}\"\n"
	small := "FROM " + alpine + "\nRUN echo ok > /ok\n"
	checks := []check4{
		{Name: "small", Kind: "image", MemoryMB: 512, Build: map[string]any{"context": "small", "limits": "enforced"}},
		// after small: an allocation beyond the builder's limit can take
		// the builder itself down, which would end a concurrent build
		{Name: "big", Kind: "image", MemoryMB: 512, Build: map[string]any{"context": "big", "limits": "enforced"}, DependsOn: []string{"small"}},
	}
	files := map[string]string{"small/Dockerfile": small, "big/Dockerfile": alloc}
	// Default builder: refused (never run unbounded).
	e := newEnv(t)
	ws := workspace4(t, "limits", checks, files)
	e.start(ws, "a")
	r := e.verify4(ws)
	if c := r.of("small"); c.Status != "error" || !strings.Contains(c.Reason, "requires enforced limits") {
		t.Fatalf("default builder: %+v", c)
	}
	e.must(ws, 0, "daemon", "stop")
	// Limited builder: 1 CPU, 512 MB (the checks' cpus/memory_mb; BuildKit
	// itself needs part of it).
	e.must(ws, 0, "daemon", "start", "--builder-cpus", "1", "--builder-memory-mb", "512", "--builder-name", name)
	e.must(ws, 0, "session", "start", "--agent", "b")
	r = e.verify4(ws)
	if r.of("small").Status != "passed" {
		t.Fatalf("limited builder, small build: %+v", r.of("small"))
	}
	// The allocation never passes. The memory limit surfaces either as a
	// failed build step or, when it takes BuildKit itself down, as an
	// infrastructure error (no verdict); which one depends on the host.
	c := r.of("big")
	failedOnMemory := c.Status == "failed" && strings.Contains(c.Reason, "memory")
	builderLost := c.Status == "error" && strings.Contains(c.Reason, "the builder stopped during the build")
	if !failedOnMemory && !builderLost {
		t.Fatalf("limited builder, 1 GB allocation: %+v", c)
	}
	out, err := exec.Command("docker", "inspect", "buildx_buildkit_"+name+"0", "--format", "{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.CpuQuota}}").Output()
	if err != nil || strings.TrimSpace(string(out)) != "536870912 536870912 100000" {
		t.Fatalf("builder container limits: %q %v", out, err)
	}
}

// with BuildKit provenance kept, an unchanged rebuild
// gets a new image index (attestation timestamps) but the same platform
// manifest, which is the content identity; the identifiers are recorded
// separately and the provenance is stored as metadata.
func TestRealImageIdentityWithProvenance(t *testing.T) {
	e := newEnv(t)
	ws := workspace4(t, "prov", []check4{{Name: "image", Kind: "image", Build: map[string]any{"context": "app"}}},
		map[string]string{"app/Dockerfile": "FROM " + alpine + "\nRUN echo hi > /x\n"})
	e.start(ws, "a")
	type ident struct {
		Kind           string `json:"kind"`
		LocalID        string `json:"local_id"`
		IndexDigest    string `json:"index_digest"`
		ManifestDigest string `json:"manifest_digest"`
		Attestations   string `json:"attestations"`
	}
	type detail struct {
		Digest           string `json:"digest"`
		ProvenanceObject string `json:"provenance_object"`
		Identity         ident  `json:"image_identity"`
		Image            string `json:"image"`
	}
	var ds []detail
	for i := 0; i < 2; i++ {
		r := e.verify4(ws)
		if r.Result != "passed" {
			t.Fatalf("build %d: %+v", i, r.Checks)
		}
		var d detail
		e.jsonOut(ws, 0, &d, "artifacts", "inspect", r.of("image").Outputs[0].Artifact)
		ds = append(ds, d)
		exec.Command("docker", "image", "rm", d.Image).Run()
	}
	a, b := ds[0], ds[1]
	if a.Digest != b.Digest || a.Identity.Kind != "oci-manifest" || a.Identity.ManifestDigest != a.Digest {
		t.Fatalf("content identity: %+v %+v", a, b)
	}
	if a.Identity.LocalID == a.Digest || a.ProvenanceObject == "" || !strings.Contains(a.Identity.Attestations, "provenance") {
		t.Fatalf("identifiers and provenance not separated: %+v", a)
	}
	t.Logf("local IDs %s / %s, index %s / %s, manifest %s", a.Identity.LocalID, b.Identity.LocalID, a.Identity.IndexDigest, b.Identity.IndexDigest, a.Digest)
}
