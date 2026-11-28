package e2e

// End-to-end tests with real Docker: artifacts mounted read-only,
// a real image build consumed by a check, a daemon killed during capture,
// and the object store's hard limit.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type check4 struct {
	Name      string            `json:"name"`
	Kind      string            `json:"kind,omitempty"`
	Run       []string          `json:"run,omitempty"`
	Image     string            `json:"image,omitempty"`
	ImageFrom string            `json:"image_from,omitempty"`
	Inputs    []string          `json:"inputs,omitempty"`
	Reuse     string            `json:"reuse,omitempty"`
	Outputs   []map[string]any  `json:"outputs,omitempty"`
	Uses      []map[string]any  `json:"uses,omitempty"`
	Build     map[string]any    `json:"build,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	MemoryMB  int               `json:"memory_mb,omitempty"`
	Retry     string            `json:"retry,omitempty"` // reassignment opt-in
	DependsOn []string          `json:"depends_on,omitempty"`
}

func workspace4(t *testing.T, project string, checks []check4, files map[string]string) string {
	t.Helper()
	ws := t.TempDir()
	cfg := map[string]any{"version": 2, "project": map[string]string{"id": project},
		"defaults": map[string]any{"image": alpine, "timeout_seconds": 120, "cpus": 1, "memory_mb": 256}, "checks": checks}
	b, _ := json.MarshalIndent(cfg, "", " ")
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), b, 0o644)
	for rel, c := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(ws, rel)), 0o755)
		os.WriteFile(filepath.Join(ws, rel), []byte(c), 0o644)
	}
	return ws
}

type check4State struct {
	Check       string `json:"check"`
	Status      string `json:"status"`
	Reason      string `json:"reason"`
	Disposition string `json:"disposition"`
	ImageID     string `json:"image_id"`
	Outputs     []struct {
		Name, Kind, Digest, Artifact string
	} `json:"outputs"`
}

type request4 struct {
	ID     string        `json:"id"`
	State  string        `json:"state"`
	Result string        `json:"result"`
	Checks []check4State `json:"checks"`
}

func (r request4) of(n string) check4State {
	for _, c := range r.Checks {
		if c.Check == n {
			return c
		}
	}
	return check4State{}
}

// verify4 submits and polls until every check ended.
func (e *env) verify4(ws string, args ...string) request4 {
	e.t.Helper()
	var r request4
	e.jsonOut(ws, 0, &r, append([]string{"verify", "--async"}, args...)...)
	for i := 0; i < 600; i++ {
		var got request4
		e.jsonOut(ws, 0, &got, "status", "--request", r.ID)
		if got.State != "active" {
			return got
		}
		time.Sleep(200 * time.Millisecond)
	}
	e.t.Fatal("request did not finish")
	return r
}

func TestRealArtifactsAreReadOnlyAndIdentified(t *testing.T) {
	e := newEnv(t)
	ws := workspace4(t, "art", []check4{
		{Name: "produce", Run: []string{"sh", "-c", "mkdir -p out && cp app.txt out/app.txt && echo built > out/stamp"},
			Inputs: []string{"app.txt"}, Reuse: "result", Outputs: []map[string]any{{"name": "out", "path": "out/"}}},
		// The consumer can read the artifact but never write it.
		{Name: "consume", Inputs: []string{"notes.txt"}, Reuse: "result",
			Uses: []map[string]any{{"artifact": "produce.out", "path": "/artifacts/out"}},
			Run:  []string{"sh", "-c", "grep -q status=ok /artifacts/out/app.txt && ! touch /artifacts/out/x 2>/dev/null && ! rm -f /artifacts/out/stamp 2>/dev/null && test -f /artifacts/out/stamp"}},
	}, map[string]string{"app.txt": "status=ok\n", "notes.txt": "n1\n"})
	e.start(ws, "a")
	r1 := e.verify4(ws)
	if r1.Result != "passed" || len(r1.of("produce").Outputs) != 1 {
		t.Fatalf("pipeline: %+v", r1.Checks)
	}
	// The consumer depends on the artifact by content: an unrelated input of
	// the producer... the consumer's own input changes: it executes; the
	// producer is reused.
	os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("n2\n"), 0o644)
	r2 := e.verify4(ws)
	if r2.of("produce").Disposition != "reused" || r2.of("consume").Disposition != "executed" || r2.Result != "passed" {
		t.Fatalf("produce=%s consume=%s", r2.of("produce").Disposition, r2.of("consume").Disposition)
	}
	// Changed artifact content: the consumer is invalidated and fails.
	os.WriteFile(filepath.Join(ws, "app.txt"), []byte("status=bad\n"), 0o644)
	r3 := e.verify4(ws)
	if r3.of("produce").Outputs[0].Digest == r1.of("produce").Outputs[0].Digest || r3.of("consume").Status != "failed" {
		t.Fatalf("changed artifact: %+v", r3.Checks)
	}
	out := e.must(ws, 0, "artifacts", "ls", "--project", "art")
	if !strings.Contains(out, "produce") || !strings.Contains(out, "directory") {
		t.Fatalf("artifacts ls:\n%s", out)
	}
	dst := filepath.Join(t.TempDir(), "export")
	e.must(ws, 0, "artifacts", "export", r1.of("produce").Outputs[0].Artifact, "--output", dst)
	if b, _ := os.ReadFile(filepath.Join(dst, "app.txt")); string(b) != "status=ok\n" {
		t.Fatalf("export: %q", b)
	}
	if _, _, code := e.run(ws, "artifacts", "export", r1.of("produce").Outputs[0].Artifact, "--output", dst); code == 0 {
		t.Fatal("export overwrote an existing path")
	}
}

func TestRealImageBuildAndConsumer(t *testing.T) {
	e := newEnv(t)
	df := "FROM " + alpine + "\nCOPY msg.txt /msg.txt\nRUN cat /msg.txt > /built.txt\n"
	ws := workspace4(t, "img", []check4{
		{Name: "image", Kind: "image", Build: map[string]any{"context": "app"}},
		{Name: "smoke", ImageFrom: "image", Inputs: []string{"app/Dockerfile"}, Reuse: "result", Run: []string{"sh", "-c", "grep -q hello /built.txt"}},
	}, map[string]string{"app/Dockerfile": df, "app/msg.txt": "hello\n"})
	e.start(ws, "a")
	r1 := e.verify4(ws)
	img := r1.of("image").Outputs
	if r1.Result != "passed" || len(img) != 1 || img[0].Kind != "image" || r1.of("smoke").ImageID != img[0].Digest {
		t.Fatalf("build: %+v", r1.Checks)
	}
	r2 := e.verify4(ws) // unchanged context: same image, smoke reused
	if r2.of("image").Disposition != "executed" || r2.of("image").Outputs[0].Digest != img[0].Digest || r2.of("smoke").Disposition != "reused" {
		t.Fatalf("rebuild: %+v", r2.Checks)
	}
	os.WriteFile(filepath.Join(ws, "app/msg.txt"), []byte("goodbye\n"), 0o644)
	r3 := e.verify4(ws)
	if r3.of("image").Outputs[0].Digest == img[0].Digest || r3.of("smoke").Status != "failed" {
		t.Fatalf("changed context: %+v", r3.Checks)
	}
	os.WriteFile(filepath.Join(ws, "app/Dockerfile"), []byte(df+"RUN false\n"), 0o644)
	r4 := e.verify4(ws)
	if r4.of("image").Status != "failed" || r4.of("smoke").Status != "skipped" {
		t.Fatalf("failing build: %+v", r4.Checks)
	}
	out := e.must(ws, 0, "artifacts", "inspect", img[0].Artifact)
	if !strings.Contains(out, "aheadloop.local/img/image:") || !strings.Contains(out, "base image") {
		t.Fatalf("image provenance:\n%s", out)
	}
	exec.Command("docker", "image", "rm", "-f", img[0].Digest, r3.of("image").Outputs[0].Digest).Run()
}

// A daemon killed during a capture (process crash) leaves no
// usable partial state; the next verification is correct.
func TestRealDaemonKilledDuringCaptureRecovers(t *testing.T) {
	e := newEnv(t)
	files := map[string]string{}
	for i := 0; i < 3000; i++ {
		files[fmt.Sprintf("d%02d/f%04d.txt", i%30, i)] = strings.Repeat(strconv.Itoa(i), 2000)
	}
	ws := workspace4(t, "crash", []check4{{Name: "count", Run: []string{"sh", "-c", "test $(find d* -type f | wc -l) -eq 3000"}}}, files)
	e.start(ws, "a")
	cmd := exec.Command(bin, "verify", "--async")
	cmd.Dir = ws
	cmd.Env = append(os.Environ(), "AHEADLOOP_HOME="+e.home)
	cmd.Start()
	time.Sleep(400 * time.Millisecond)
	pid, _ := os.ReadFile(filepath.Join(e.home, "run", "daemon.pid"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(pid)))
	syscall.Kill(n, syscall.SIGKILL)
	cmd.Wait()
	time.Sleep(300 * time.Millisecond)
	e.must(ws, 0, "daemon", "start")
	e.must(ws, 0, "session", "start", "--agent", "b")
	r := e.verify4(ws)
	if r.Result != "passed" {
		t.Fatalf("after a crash during capture: %+v", r.Checks)
	}
	tmp, _ := os.ReadDir(filepath.Join(e.home, "snapshots", ".cas", "tmp"))
	t.Logf("temporary files left by the crash (removed once older than 1 h): %d", len(tmp))
}

// The object store's hard limit is enforced at admission.
func TestRealObjectStoreLimit(t *testing.T) {
	e := newEnv(t, "--objects-max-mb", "1")
	ws := workspace4(t, "limit", []check4{{Name: "a", Run: []string{"true"}}},
		map[string]string{"big.bin": strings.Repeat("x", 3<<20)})
	e.start(ws, "a")
	_, se, code := e.run(ws, "verify")
	if code != 7 || !strings.Contains(se, "capacity") {
		t.Fatalf("over the limit: exit %d: %s", code, se)
	}
	os.Remove(filepath.Join(ws, "big.bin"))
	e.must(ws, 0, "verify")
}
