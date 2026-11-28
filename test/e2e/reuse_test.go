package e2e

// End-to-end tests with real Docker: completed-result reuse across a
// daemon restart (compared with an independent fresh execution), declared
// inputs enforced inside the container, corrupted object content never
// used, and dependency caches that persist, start cold on request and are
// pruned.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type check2 struct {
	Name      string   `json:"name"`
	Run       []string `json:"run"`
	DependsOn []string `json:"depends_on,omitempty"`
	Reuse     string   `json:"reuse,omitempty"`
	Inputs    []string `json:"inputs,omitempty"`
	Caches    []string `json:"caches,omitempty"`
	Required  *bool    `json:"required,omitempty"`
}

type cache2 struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Scope string `json:"scope,omitempty"`
}

func workspace2(t *testing.T, project string, caches []cache2, checks []check2, files map[string]string) string {
	t.Helper()
	ws := t.TempDir()
	cfg := map[string]any{"version": 2, "project": map[string]string{"id": project},
		"defaults": map[string]any{"image": alpine, "timeout_seconds": 60, "cpus": 1, "memory_mb": 256}, "checks": checks}
	if len(caches) > 0 {
		cfg["caches"] = caches
	}
	b, _ := json.MarshalIndent(cfg, "", " ")
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), b, 0o644)
	for rel, c := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(ws, rel)), 0o755)
		os.WriteFile(filepath.Join(ws, rel), []byte(c), 0o644)
	}
	return ws
}

type check2State struct {
	Check       string `json:"check"`
	Status      string `json:"status"`
	Identity    string `json:"identity"`
	AttemptID   string `json:"attempt_id"`
	Disposition string `json:"disposition"`
	Cache       *struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		Origin *struct {
			Attempt string `json:"attempt"`
		} `json:"origin"`
	} `json:"cache"`
}

type request2 struct {
	ID     string        `json:"id"`
	State  string        `json:"state"`
	Result string        `json:"result"`
	Checks []check2State `json:"checks"`
}

func (r request2) of(name string) check2State {
	for _, c := range r.Checks {
		if c.Check == name {
			return c
		}
	}
	return check2State{}
}

func (e *env) verify2(ws string, want int, args ...string) request2 {
	e.t.Helper()
	var w struct{ Request request2 }
	e.jsonOut(ws, want, &w, append([]string{"verify"}, args...)...)
	return w.Request
}

// oracleGate verifies a copy of ws with a fresh daemon home and no reuse.
func oracleGate(t *testing.T, ws string) string {
	t.Helper()
	o := newEnv(t)
	cp := t.TempDir()
	exec := func(src, dst string) {
		entries, _ := os.ReadDir(src)
		for _, en := range entries {
			if en.Name() == ".aheadloop" {
				continue
			}
			b, _ := os.ReadFile(filepath.Join(src, en.Name()))
			if en.IsDir() {
				os.MkdirAll(filepath.Join(dst, en.Name()), 0o755)
				continue
			}
			os.WriteFile(filepath.Join(dst, en.Name()), b, 0o644)
		}
	}
	exec(ws, cp)
	o.start(cp, "oracle")
	o.run(cp, "verify", "--no-cache")
	var g gateResult
	out, _, _ := o.run(cp, "--json", "gate")
	json.Unmarshal([]byte(out), &g)
	return g.State
}

func TestRealResultReuseAcrossRestartMatchesFreshExecution(t *testing.T) {
	e := newEnv(t)
	f := false
	ws := workspace2(t, "reuse", nil, []check2{
		{Name: "lint", Run: []string{"sh", "-c", "grep -q '^status=ok' app.txt"}, Reuse: "result"},
		{Name: "test", Run: []string{"sh", "-c", "sleep 1; grep -q '^dep=v1' deps.lock"}, DependsOn: []string{"lint"}, Reuse: "result"},
		{Name: "integration", Run: []string{"sh", "-c", "test -f app.txt"}, Reuse: "none"},
		{Name: "docs", Run: []string{"true"}, Required: &f},
	}, map[string]string{"app.txt": "status=ok\n", "deps.lock": "dep=v1\n"})
	e.start(ws, "a")
	r1 := e.verify2(ws, 0)
	if r1.of("test").Disposition != "executed" || r1.of("test").Cache.Status != "miss" {
		t.Fatalf("first run: %+v", r1.of("test"))
	}
	e.must(ws, 0, "daemon", "stop")
	e.must(ws, 0, "daemon", "start")
	e.must(ws, 0, "session", "start", "--agent", "b")
	r2 := e.verify2(ws, 0)
	for _, c := range []string{"lint", "test"} {
		got := r2.of(c)
		if got.Disposition != "reused" || got.Cache.Status != "hit" || got.Cache.Origin == nil || got.Cache.Origin.Attempt != r1.of(c).AttemptID {
			t.Fatalf("%s not reused across the restart with its origin: %+v", c, got)
		}
	}
	if r2.of("integration").Disposition != "executed" {
		t.Fatal("non-cacheable check reused")
	}
	var g gateResult
	e.jsonOut(ws, 0, &g, "gate")
	if g.State != "passed" {
		t.Fatalf("gate %s", g.State)
	}
	// Fresh execution equals the reused result.
	r3 := e.verify2(ws, 0, "--no-cache")
	for _, c := range []string{"lint", "test"} {
		if r3.of(c).Disposition != "executed" || r3.of(c).Status != r2.of(c).Status || r3.of(c).Identity != r2.of(c).Identity {
			t.Fatalf("fresh %s differs: %+v vs %+v", c, r3.of(c), r2.of(c))
		}
	}
	if o := oracleGate(t, ws); o != "passed" {
		t.Fatalf("FALSE GATE ACCEPTANCE: gate passed, oracle %s", o)
	}
	// A failing change is never satisfied by the earlier success.
	os.WriteFile(filepath.Join(ws, "deps.lock"), []byte("dep=v2\n"), 0o644)
	r4 := e.verify2(ws, 1)
	if r4.of("test").Disposition != "executed" || r4.of("test").Status != "failed" || !strings.Contains(r4.of("test").Cache.Reason, "source inputs") {
		t.Fatalf("changed lockfile: %+v %+v", r4.of("test"), r4.of("test").Cache)
	}
	e.jsonOut(ws, 1, &g, "gate")
	if g.State != "failed" {
		t.Fatalf("gate %s after a failing change", g.State)
	}
	if o := oracleGate(t, ws); o != "failed" {
		t.Fatalf("oracle %s", o)
	}
	out := e.must(ws, 0, "cache", "status")
	if !strings.Contains(out, "completed results") || !strings.Contains(out, "snapshot objects") {
		t.Fatalf("cache status:\n%s", out)
	}
}

func TestRealDeclaredInputsAreEnforcedInTheContainer(t *testing.T) {
	e := newEnv(t)
	ws := workspace2(t, "inputs", nil, []check2{
		// Passes only if deps.lock is NOT visible: undeclared inputs are absent.
		{Name: "narrow", Run: []string{"sh", "-c", "test -f app.txt && ! test -e deps.lock && ! test -e aheadloop.json"}, Inputs: []string{"app.txt"}, Reuse: "result"},
		{Name: "wide", Run: []string{"sh", "-c", "test -f deps.lock"}, Reuse: "result"},
	}, map[string]string{"app.txt": "status=ok\n", "deps.lock": "dep=v1\n"})
	e.start(ws, "a")
	r1 := e.verify2(ws, 0)
	if r1.Result != "passed" {
		t.Fatalf("an undeclared file was visible to the narrow check: %+v", r1.Checks)
	}
	os.WriteFile(filepath.Join(ws, "deps.lock"), []byte("dep=v2\n"), 0o644)
	r2 := e.verify2(ws, 0)
	if r2.of("narrow").Disposition != "reused" || r2.of("wide").Disposition != "executed" {
		t.Fatalf("narrow=%s wide=%s", r2.of("narrow").Disposition, r2.of("wide").Disposition)
	}
	os.WriteFile(filepath.Join(ws, "app.txt"), []byte("status=ok\nrev=2\n"), 0o644)
	if r3 := e.verify2(ws, 0); r3.of("narrow").Disposition != "executed" {
		t.Fatalf("declared input change not invalidated: %+v", r3.of("narrow"))
	}
}

func TestRealCorruptedObjectIsNeverUsed(t *testing.T) {
	e := newEnv(t)
	ws := workspace2(t, "corrupt", nil, []check2{{Name: "lint", Run: []string{"sh", "-c", "grep -q '^status=ok' app.txt"}}},
		map[string]string{"app.txt": "status=ok\n"})
	e.start(ws, "a")
	e.verify2(ws, 0)
	objs, _ := filepath.Glob(filepath.Join(e.home, "snapshots", ".cas", "objects", "sha256", "*", "*"))
	for _, o := range objs {
		b, _ := os.ReadFile(o)
		if string(b) == "status=ok\n" {
			os.Chmod(o, 0o644)
			os.WriteFile(o, []byte("status=ok\nINJECTED\n"), 0o644) // same verdict if used: must still be refused
		}
	}
	r := e.verify2(ws, 4) // no verdict: the corrupted content is not materialised
	if c := r.of("lint"); c.Status != "error" {
		t.Fatalf("corrupted object used: %+v", c)
	}
	if r2 := e.verify2(ws, 0); r2.Result != "passed" {
		t.Fatalf("object store did not recover: %+v", r2.Checks)
	}
}

func TestRealDependencyCachePersistsStartsColdAndPrunes(t *testing.T) {
	e := newEnv(t)
	ws := workspace2(t, "deps", []cache2{{Name: "k", Path: "/cache/k"}}, []check2{
		{Name: "probe", Run: []string{"sh", "-c", "if test -f /cache/k/marker; then echo CACHE=warm; else echo CACHE=cold; touch /cache/k/marker; fi"}, Caches: []string{"k"}},
	}, map[string]string{"app.txt": "x\n"})
	e.start(ws, "a")
	logOf := func(r request2) string { return e.must(ws, 0, "logs", "--request", r.ID, "--check", "probe") }
	if l := logOf(e.verify2(ws, 0)); !strings.Contains(l, "CACHE=cold") {
		t.Fatalf("first run: %s", l)
	}
	if l := logOf(e.verify2(ws, 0)); !strings.Contains(l, "CACHE=warm") {
		t.Fatalf("project cache did not persist: %s", l)
	}
	if l := logOf(e.verify2(ws, 0, "--fresh-caches")); !strings.Contains(l, "CACHE=cold") {
		t.Fatalf("--fresh-caches used the warm cache: %s", l)
	}
	out := e.must(ws, 0, "cache", "ls", "--kind", "deps")
	if !strings.Contains(out, "deps") || !strings.Contains(out, "idle") {
		t.Fatalf("cache ls:\n%s", out)
	}
	dry := e.must(ws, 0, "cache", "prune", "--all-deps", "--dry-run")
	if !strings.Contains(dry, "would remove") {
		t.Fatalf("dry run:\n%s", dry)
	}
	if l := logOf(e.verify2(ws, 0)); !strings.Contains(l, "CACHE=warm") {
		t.Fatalf("dry run removed the cache: %s", l)
	}
	e.must(ws, 0, "cache", "prune", "--all-deps")
	if l := logOf(e.verify2(ws, 0)); !strings.Contains(l, "CACHE=cold") {
		t.Fatalf("pruned cache still warm: %s", l)
	}
}
