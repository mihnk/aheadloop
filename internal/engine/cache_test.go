package engine

// Correctness and security tests for result reuse, incremental
// verification, dependency caches and the object store (fake executor).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/storage"
)

const reuseConfig = `{"version": 2, "project": {"id": "rc"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [
  {"name": "build", "run": ["fake", "sleep=30", "contains=main.txt=ok"], "reuse": "result"},
  {"name": "test", "run": ["fake", "sleep=30", "contains=main.txt=ok"], "depends_on": ["build"], "reuse": "result"},
  {"name": "integration", "run": ["fake", "pass"], "reuse": "none"},
  {"name": "lint", "run": ["fake", "pass"], "required": false}
 ]}`

const monoConfig = `{"version": 2, "project": {"id": "mono"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [
  {"name": "billing", "run": ["fake", "contains=svc/billing/b.txt=ok", "contains=lib/money/m.txt=ok", "absent=svc/catalog/c.txt"],
   "inputs": ["go.mod", "svc/billing/", "lib/money/"], "reuse": "result"},
  {"name": "catalog", "run": ["fake", "contains=svc/catalog/c.txt=ok", "absent=lib/money/m.txt"], "inputs": ["go.mod", "svc/catalog/"], "reuse": "result"},
  {"name": "money", "run": ["fake", "contains=lib/money/m.txt=ok"], "inputs": ["go.mod", "go.sum", "lib/money/"], "reuse": "result"}
 ]}`

func writeFile(t *testing.T, ws, rel, content string) {
	t.Helper()
	p := filepath.Join(ws, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) mono() string {
	ws := h.workspace(monoConfig, "readme")
	for rel, c := range map[string]string{"go.mod": "module m", "go.sum": "v1", "svc/billing/b.txt": "ok", "svc/catalog/c.txt": "ok", "lib/money/m.txt": "ok"} {
		writeFile(h.t, ws, rel, c)
	}
	return ws
}

func (h *harness) submit(s *Session, in SubmitInput) *Request {
	h.t.Helper()
	in.Session = s.ID
	r, err := h.e.Submit(context.Background(), in)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.done(r)
}

// done waits until every check of the request is terminal.
func (h *harness) done(r *Request) *Request {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		got, err := h.e.Request(r.ID)
		if err != nil {
			h.t.Fatal(err)
		}
		if got.State != RequestActive {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatal("request did not finish")
	return nil
}

func cs(r *Request, check string) *CheckState { return r.check(check) }

func disp(r *Request, check string) string { return r.check(check).Disposition }

func cacheStatus(r *Request, check string) string {
	if c := r.check(check).Cache; c != nil {
		return c.Status
	}
	return ""
}

// oracle verifies the workspace with a fresh daemon home (no stored
// results, no shared executions) and returns the gate state: the
// independent fresh-execution reference for cache-hit cases.
func oracle(t *testing.T, ws string) gate.State {
	t.Helper()
	o := newHarness(t, nil)
	s := o.session(ws, "oracle")
	o.submit(s, SubmitInput{NoReuse: true})
	g, err := o.e.Gate(context.Background(), GateInput{Session: s.ID})
	if err != nil {
		t.Fatal(err)
	}
	return g.State
}

// agree fails the test on a false gate acceptance (release-blocking).
func agree(t *testing.T, g GateResult, ws string) {
	t.Helper()
	if want := oracle(t, ws); g.State == gate.Passed && want != gate.Passed {
		t.Fatalf("FALSE GATE ACCEPTANCE: cached gate passed, fresh oracle says %s", want)
	}
}

// 1. Identical eligible inputs across daemon restarts; fresh execution on
// demand; the fresh result equals the reused one.
func TestResultReuseAcrossRestartAndFreshComparison(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "ok")
	a := h.session(ws, "a")
	r1 := h.submit(a, SubmitInput{})
	if disp(r1, "build") != DispExecuted || cacheStatus(r1, "build") != CacheMiss || h.f.count("build") != 1 {
		t.Fatalf("first run: %s %s %d", disp(r1, "build"), cacheStatus(r1, "build"), h.f.count("build"))
	}
	h.shutdown()
	h.e = h.open(nil)
	b := h.session(ws, "b")
	r2 := h.submit(b, SubmitInput{})
	for _, c := range []string{"build", "test"} {
		if disp(r2, c) != DispReused || cacheStatus(r2, c) != CacheHit || cs(r2, c).Cache.Origin.Evidence != cs(r1, c).EvidenceID {
			t.Fatalf("%s not reused across restart: %+v", c, cs(r2, c))
		}
	}
	if h.f.count("build") != 1 || h.f.count("test") != 1 {
		t.Fatalf("reused checks executed again: %v", h.f.runs)
	}
	if disp(r2, "integration") != DispExecuted || cacheStatus(r2, "integration") != CacheNotApplicable || h.f.count("integration") != 2 {
		t.Fatal("non-cacheable check was not executed for the request")
	}
	if cacheStatus(r2, "lint") != CacheIneligible {
		t.Fatalf("in_flight check: %s", cacheStatus(r2, "lint"))
	}
	g := h.gate(b, gate.Passed)
	if v := verdict(g, "build"); v.Applied != gate.AppliedReused || v.Origin != cs(r1, "build").AttemptID {
		t.Fatalf("reused verdict not labelled with its origin: %+v", v)
	}
	agree(t, g, ws)
	// Fresh execution on demand, compared with the reused result.
	r3 := h.submit(b, SubmitInput{NoReuse: true})
	if disp(r3, "build") != DispExecuted || cacheStatus(r3, "build") != CacheBypassed || h.f.count("build") != 2 {
		t.Fatalf("--no-reuse did not execute: %+v", cs(r3, "build"))
	}
	for _, c := range []string{"build", "test"} {
		if cs(r3, c).Status != cs(r2, c).Status || cs(r3, c).Identity != cs(r2, c).Identity {
			t.Fatalf("fresh %s differs from reused: %s vs %s", c, cs(r3, c).Status, cs(r2, c).Status)
		}
	}
	// Executions are never duplicated to represent reuse: r1 executed all
	// four checks, r2 only integration and lint, r3 (--no-reuse) all four.
	got := map[string]int{}
	h.e.do(func() {
		for _, a := range h.e.attempts {
			got[a.Check.Name]++
		}
	})
	for k, v := range map[string]int{"build": 2, "test": 2, "integration": 3, "lint": 3} {
		if got[k] != v {
			t.Fatalf("attempt records %v (reuse must not create attempts)", got)
		}
	}
}

// 2, 8, 19. A changed source invalidates; old success never applies to a
// failing workspace; reverting to verified content reuses again.
func TestSourceChangeInvalidatesAndOldSuccessNeverApplies(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "ok")
	s := h.session(ws, "a")
	r1 := h.submit(s, SubmitInput{})
	writeFile(t, ws, "main.txt", "bad")
	r2 := h.submit(s, SubmitInput{})
	if disp(r2, "build") != DispExecuted || cs(r2, "build").Status != "failed" {
		t.Fatalf("changed source reused or passed: %+v", cs(r2, "build"))
	}
	if cl := cs(r2, "build").Cache; cl.Status != CacheMiss || !strings.Contains(cl.Reason, "source inputs") {
		t.Fatalf("invalidation reason: %+v", cl)
	}
	if ch := cs(r2, "build").Change; ch == nil || ch.Unchanged || len(ch.Paths) == 0 || ch.Paths[0] != "main.txt" {
		t.Fatalf("changed paths: %+v", ch)
	}
	g := h.gate(s, gate.Failed)
	agree(t, g, ws)
	// Added file outside nothing (whole-snapshot check): invalidated as well.
	writeFile(t, ws, "main.txt", "ok")
	writeFile(t, ws, "new.txt", "x")
	r3 := h.submit(s, SubmitInput{})
	if disp(r3, "build") != DispExecuted {
		t.Fatal("added file did not invalidate a whole-snapshot check")
	}
	os.Remove(filepath.Join(ws, "new.txt"))
	r4 := h.submit(s, SubmitInput{}) // content identical to r1 again
	if r4.Snapshot != r1.Snapshot || disp(r4, "build") != DispReused {
		t.Fatalf("revert to verified content not reused: %s %s", disp(r4, "build"), cacheStatus(r4, "build"))
	}
	agree(t, h.gate(s, gate.Passed), ws)
}

// 3, 4, 8, 9. Declared inputs: only affected checks execute; a shared
// library change invalidates its dependants; lockfile, add, delete and
// rename are handled; undeclared files are invisible to the check.
func TestIncrementalDeclaredInputs(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.mono()
	s := h.session(ws, "a")
	r1 := h.submit(s, SubmitInput{})
	if r1.Mode != "incremental" || r1.Result != ResultPassed {
		t.Fatalf("baseline: %s %s %+v", r1.Mode, r1.Result, r1.Checks)
	}
	// Undeclared files are not in the execution workspace (absent= passed).
	// Files outside every declaration change: everything is reused.
	writeFile(t, ws, "README.md", "docs only")
	r2 := h.submit(s, SubmitInput{})
	for _, c := range []string{"billing", "catalog", "money"} {
		if disp(r2, c) != DispReused || !cs(r2, c).Change.Unchanged {
			t.Fatalf("%s not reused after an unrelated change: %s %+v", c, disp(r2, c), cs(r2, c).Change)
		}
	}
	agree(t, h.gate(s, gate.Passed), ws)
	// One service changes: only it executes.
	writeFile(t, ws, "svc/catalog/c.txt", "ok v2")
	r3 := h.submit(s, SubmitInput{})
	if disp(r3, "catalog") != DispExecuted || disp(r3, "billing") != DispReused || disp(r3, "money") != DispReused {
		t.Fatalf("service change: catalog=%s billing=%s money=%s", disp(r3, "catalog"), disp(r3, "billing"), disp(r3, "money"))
	}
	if p := cs(r3, "catalog").Change.Paths; len(p) != 1 || p[0] != "svc/catalog/c.txt" {
		t.Fatalf("changed paths %v", p)
	}
	// The shared library changes: its dependants are invalidated.
	writeFile(t, ws, "lib/money/m.txt", "ok v2")
	r4 := h.submit(s, SubmitInput{})
	if disp(r4, "billing") != DispExecuted || disp(r4, "money") != DispExecuted || disp(r4, "catalog") != DispReused {
		t.Fatalf("shared change: billing=%s money=%s catalog=%s", disp(r4, "billing"), disp(r4, "money"), disp(r4, "catalog"))
	}
	agree(t, h.gate(s, gate.Passed), ws)
	// Lockfile: only the check that declares it.
	writeFile(t, ws, "go.sum", "v2")
	r5 := h.submit(s, SubmitInput{})
	if disp(r5, "money") != DispExecuted || disp(r5, "billing") != DispReused {
		t.Fatalf("lockfile: money=%s billing=%s", disp(r5, "money"), disp(r5, "billing"))
	}
	// Added, deleted and renamed files inside a declared directory.
	writeFile(t, ws, "svc/billing/extra.txt", "x")
	r6 := h.submit(s, SubmitInput{})
	os.Rename(filepath.Join(ws, "svc/billing/extra.txt"), filepath.Join(ws, "svc/billing/renamed.txt"))
	r7 := h.submit(s, SubmitInput{})
	os.Remove(filepath.Join(ws, "svc/billing/renamed.txt"))
	r8 := h.submit(s, SubmitInput{})
	for i, r := range []*Request{r6, r7, r8} {
		if disp(r, "billing") == DispExecuted {
			continue
		}
		// r8 equals r5's billing inputs again: reuse is correct there.
		if i == 2 && disp(r, "billing") == DispReused {
			continue
		}
		t.Fatalf("add/rename %d not invalidated: %s", i, disp(r, "billing"))
	}
	if p := cs(r7, "billing").Change.Paths; len(p) != 2 {
		t.Fatalf("rename should name both paths: %v", p)
	}
	// A failing shared library is never masked by reused dependants.
	writeFile(t, ws, "lib/money/m.txt", "bad")
	h.submit(s, SubmitInput{})
	g := h.gate(s, gate.Failed)
	agree(t, g, ws)
	if verdict(g, "catalog").Applied != gate.AppliedReused {
		t.Fatalf("unaffected check should still be reused: %+v", verdict(g, "catalog"))
	}
}

// 9. A check cannot read undeclared workspace files.
func TestUndeclaredInputsAreNotVisible(t *testing.T) {
	h := newHarness(t, nil)
	cfg := `{"version": 2, "project": {"id": "u"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "narrow", "run": ["fake", "contains=other/secret.txt=ok"], "inputs": ["main.txt"], "reuse": "result"},
            {"name": "wide", "run": ["fake", "contains=other/secret.txt=ok"]}]}`
	ws := h.workspace(cfg, "x")
	writeFile(t, ws, "other/secret.txt", "ok")
	s := h.session(ws, "a")
	r := h.submit(s, SubmitInput{})
	if cs(r, "narrow").Status != "failed" || cs(r, "wide").Status != "passed" {
		t.Fatalf("narrow=%s wide=%s: an undeclared file was readable", cs(r, "narrow").Status, cs(r, "wide").Status)
	}
	if cs(r, "narrow").Inputs.Source != evidence.SourceDeclared || cs(r, "narrow").Inputs.SourceFiles != 1 {
		t.Fatalf("declared identity: %+v", cs(r, "narrow").Inputs)
	}
}

// 5, 6, 7. Image, policy/check definition and platform/runtime changes
// invalidate, with the component named.
func TestEnvironmentAndPolicyChangesInvalidate(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "ok")
	s := h.session(ws, "a")
	h.submit(s, SubmitInput{})
	reason := func(r *Request) string { return cs(r, "build").Cache.Reason }
	h.f.mu.Lock()
	h.f.image["img:1"] = "sha256:moved"
	h.f.mu.Unlock()
	if r := h.submit(s, SubmitInput{}); disp(r, "build") != DispExecuted || !strings.Contains(reason(r), "container image") {
		t.Fatalf("image change: %s %q", disp(r, "build"), reason(r))
	}
	h.f.mu.Lock()
	h.f.platform = "linux/amd64"
	h.f.mu.Unlock()
	if r := h.submit(s, SubmitInput{}); disp(r, "build") != DispExecuted || !strings.Contains(reason(r), "platform") {
		t.Fatalf("platform change: %s %q", disp(r, "build"), reason(r))
	}
	h.f.mu.Lock()
	h.f.runtime = "fake 2"
	h.f.mu.Unlock()
	if r := h.submit(s, SubmitInput{}); disp(r, "build") != DispExecuted || !strings.Contains(reason(r), "execution environment") {
		t.Fatalf("runtime change: %s %q", disp(r, "build"), reason(r))
	}
	if r := h.submit(s, SubmitInput{}); disp(r, "build") != DispReused {
		t.Fatal("unchanged environment not reused")
	}
	// A changed check definition (approved): identity changes.
	writeFile(t, ws, "aheadloop.json", strings.Replace(reuseConfig, `"sleep=30", "contains=main.txt=ok"], "reuse"`, `"sleep=31", "contains=main.txt=ok"], "reuse"`, 1))
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Actor: "dev", Source: "cli"}); err != nil {
		t.Fatal(err)
	}
	r := h.submit(s, SubmitInput{})
	if disp(r, "build") != DispExecuted || !strings.Contains(reason(r), "check definition") || !strings.Contains(reason(r), "policy revision") {
		t.Fatalf("definition change: %s %q", disp(r, "build"), reason(r))
	}
	// test depends on build: its upstream identity changed too.
	if disp(r, "test") != DispExecuted || !strings.Contains(cs(r, "test").Cache.Reason, "dependency build") {
		t.Fatalf("dependent: %s %q", disp(r, "test"), cs(r, "test").Cache.Reason)
	}
}

// 10, 11. Non-cacheable checks execute on every request; checks that can
// read state outside their identity cannot opt into reuse.
func TestNonCacheableAndExternalStateNeverReused(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "ok")
	s := h.session(ws, "a")
	for i := 1; i <= 3; i++ {
		r := h.submit(s, SubmitInput{})
		if disp(r, "integration") != DispExecuted || h.f.count("integration") != i {
			t.Fatalf("non-cacheable check reused on request %d", i)
		}
	}
	for name, cfg := range map[string]string{
		"network":                 `{"version":2,"project":{"id":"x"},"defaults":{"image":"a","network":"bridge"},"checks":[{"name":"c","run":["x"],"reuse":"result"}]}`,
		"project cache":           `{"version":2,"project":{"id":"x"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/cache/k"}],"checks":[{"name":"c","run":["x"],"caches":["k"],"reuse":"result"}]}`,
		"read-only project cache": `{"version":2,"project":{"id":"x"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/cache/k"}],"checks":[{"name":"c","run":["x"],"caches":["k:ro"],"reuse":"result"}]}`,
		"credential env":          `{"version":2,"project":{"id":"x"},"defaults":{"image":"a"},"checks":[{"name":"c","run":["x"],"env":{"API_TOKEN":"t"},"reuse":"result"}]}`,
	} {
		ws := t.TempDir()
		os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(cfg), 0o644)
		if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test"}); err == nil {
			t.Errorf("%s: an ineligible check was allowed to opt into result reuse", name)
		}
	}
	// An execution-scoped cache keeps eligibility (it starts empty).
	ok := `{"version":2,"project":{"id":"y"},"defaults":{"image":"img:1","timeout_seconds":5},"caches":[{"name":"k","path":"/cache/k","scope":"execution"}],"checks":[{"name":"c","run":["fake","cachewrite=k"],"caches":["k"],"reuse":"result"}]}`
	ws2 := h.workspace(ok, "x")
	s2 := h.session(ws2, "b")
	h.submit(s2, SubmitInput{})
	if r := h.submit(s2, SubmitInput{}); disp(r, "c") != DispReused {
		t.Fatalf("execution-scoped cache check not reused: %s", cacheStatus(r, "c"))
	}
}

// 12. Failed, interrupted and cancelled executions are never stored.
func TestOnlyPassedResultsAreStored(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "bad")
	s := h.session(ws, "a")
	h.submit(s, SubmitInput{})
	r := h.submit(s, SubmitInput{})
	if disp(r, "build") != DispExecuted || !strings.Contains(cs(r, "build").Cache.Reason, "failed") {
		t.Fatalf("failed result reused or unexplained: %s %+v", disp(r, "build"), cs(r, "build").Cache)
	}
	slow := strings.Replace(reuseConfig, `"sleep=30", "contains=main.txt=ok"], "reuse"`, `"sleep=3000", "contains=main.txt=ok"], "reuse"`, 1)
	ws2 := h.workspace(strings.Replace(slow, `"rc"`, `"rc2"`, 1), "ok")
	s2 := h.session(ws2, "b")
	q, _ := h.e.Submit(context.Background(), SubmitInput{Session: s2.ID})
	time.Sleep(200 * time.Millisecond)
	h.e.Cancel(q.ID)
	h.shutdown() // nothing else running
	h.e = h.open(nil)
	q2, _ := h.e.Submit(context.Background(), SubmitInput{Session: s2.ID})
	time.Sleep(200 * time.Millisecond)
	h.shutdown() // interrupts q2's build
	h.e = h.open(nil)
	n := 0
	h.e.do(func() {
		for _, ent := range h.e.results {
			if ent.ProjectID == "rc2" {
				n++
			}
		}
	})
	if n != 0 {
		t.Fatalf("%d result entries from cancelled/interrupted executions", n)
	}
	if got, _ := h.e.Request(q2.ID); got.State != RequestInterrupted {
		t.Fatalf("q2 %s", got.State)
	}
}

// 13. Corrupted evidence, result entries and objects are rejected.
func TestCorruptedCacheStateIsRejected(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "ok")
	s := h.session(ws, "a")
	r1 := h.submit(s, SubmitInput{})
	h.shutdown()
	// Tamper the origin evidence of build (still "passed", digest broken).
	path := filepath.Join(h.home, "state", "evidence", cs(r1, "build").EvidenceID+".json")
	b, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(b), `"exit_code":0`, `"exit_code":0,"reason":"x"`, 1)), 0o600)
	// Point the test entry at another check's evidence.
	var ent ResultEntry
	st, _ := storage.Open(filepath.Join(h.home, "state"))
	st.Get(storage.Results, resultID(cs(r1, "test").Identity), &ent)
	ent.Evidence = cs(r1, "integration").EvidenceID
	st.Put(storage.Results, ent.ID, &ent)
	st.Close() // checkpointed: the engine reopens the state
	h.e = h.open(nil)
	r2 := h.submit(s, SubmitInput{NoReuse: false})
	if disp(r2, "build") != DispExecuted || disp(r2, "test") != DispExecuted {
		t.Fatalf("corrupted entries reused: build=%s test=%s", disp(r2, "build"), disp(r2, "test"))
	}
	agree(t, h.gate(s, gate.Passed), ws)

	// A corrupted object fails materialisation (no verdict) and is quarantined;
	// the next capture stores the content again.
	writeFile(t, ws, "main.txt", "ok, again")
	sum := sha256.Sum256([]byte("ok, again"))
	d := hex.EncodeToString(sum[:])
	r3, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, Checks: []string{"lint"}})
	if err != nil {
		t.Fatal(err)
	}
	h.waitAll(r3)
	obj := filepath.Join(h.home, "snapshots", ".cas", "objects", "sha256", d[:2], d)
	os.Chmod(obj, 0o644)
	os.WriteFile(obj, []byte("tampered"), 0o644)
	r4 := h.submit(s, SubmitInput{Checks: []string{"lint"}, NoReuse: true})
	if st := cs(r4, "lint").Status; st != "error" || !strings.Contains(cs(r4, "lint").Reason, "does not match") {
		t.Fatalf("corrupted object used: %s %q", st, cs(r4, "lint").Reason)
	}
	if _, err := os.Stat(obj); err == nil {
		t.Fatal("corrupted object not quarantined")
	}
	r5 := h.submit(s, SubmitInput{})
	if r5.Result != ResultPassed {
		t.Fatalf("store did not recover: %+v", r5.Checks)
	}
}

// 14. Concurrent identical requests: one execution, consistent entries.
func TestConcurrentIdenticalRequests(t *testing.T) {
	h := newHarness(t, nil)
	slow := strings.Replace(reuseConfig, "sleep=30", "sleep=300", 2)
	var reqs []*Request
	for i := 0; i < 4; i++ {
		s := h.session(h.workspace(slow, "ok"), "agent")
		r, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID})
		if err != nil {
			t.Fatal(err)
		}
		reqs = append(reqs, r)
	}
	executed, joined := 0, 0
	for _, r := range reqs {
		got := h.done(r)
		switch disp(got, "build") {
		case DispExecuted:
			executed++
		case DispShared, DispReused: // joined in flight, or reused once it completed
			joined++
		}
	}
	if executed != 1 || joined != 3 || h.f.count("build") != 1 {
		t.Fatalf("executed=%d joined=%d runs=%d", executed, joined, h.f.count("build"))
	}
	n := 0
	h.e.do(func() { n = len(h.e.results) })
	if n != 2 {
		t.Fatalf("%d result entries, want 2 (build, test)", n)
	}
}

// 15, 16. Dependency caches: project and toolchain scoping, exclusive
// writers, fresh caches, and pruning that never touches active instances.
func TestDependencyCaches(t *testing.T) {
	h := newHarness(t, nil)
	cfg := `{"version": 2, "project": {"id": "dc"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "caches": [{"name": "mods", "path": "/cache/mods", "writers": "exclusive", "key_files": ["go.sum"]},
            {"name": "build", "path": "/cache/build"}],
 "checks": [{"name": "a", "run": ["fake", "cachewrite=mods"], "caches": ["mods", "build"]},
            {"name": "b", "run": ["fake", "cachewrite=mods"], "caches": ["mods"]},
            {"name": "c", "run": ["fake", "cachewrite=build", "sleep=1500"], "caches": ["build"]}]}`
	ws := h.workspace(cfg, "x")
	writeFile(t, ws, "go.sum", "v1")
	s := h.session(ws, "a")
	r1 := h.submit(s, SubmitInput{})
	if r1.Result != ResultPassed {
		t.Fatalf("%+v", r1.Checks)
	}
	modsDir := h.e.cacheDir("dc", cs(r1, "a").Mounts[0])
	if h.f.maxDir[modsDir] != 1 {
		t.Fatalf("exclusive cache had %d concurrent writers", h.f.maxDir[modsDir])
	}
	if cacheStatus(r1, "a") != CacheIneligible {
		t.Fatal("checks with mutable caches must not be reuse-eligible")
	}
	// Key file change: a new instance; another project never shares it.
	writeFile(t, ws, "go.sum", "v2")
	r2 := h.submit(s, SubmitInput{})
	if cs(r2, "a").Mounts[0].Instance == cs(r1, "a").Mounts[0].Instance {
		t.Fatal("key file change kept the cache instance")
	}
	other := h.session(h.workspace(strings.Replace(cfg, `"dc"`, `"dc2"`, 1), "x"), "b")
	writeFile(t, other.Workspace, "go.sum", "v2")
	r3 := h.submit(other, SubmitInput{})
	if h.e.cacheDir("dc2", cs(r3, "a").Mounts[0]) == h.e.cacheDir("dc", cs(r2, "a").Mounts[0]) {
		t.Fatal("cache directory shared across projects")
	}
	// Fresh caches: execution-scoped directories, not the project's.
	r4 := h.submit(s, SubmitInput{FreshCaches: true})
	if m := cs(r4, "a").Mounts[0]; m.Scope != "execution" || m.Instance != "" {
		t.Fatalf("fresh caches still mount the project cache: %+v", m)
	}
	// Prune during an active execution keeps the instance in use.
	q, _ := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, Checks: []string{"c"}})
	time.Sleep(400 * time.Millisecond)
	rep, err := h.e.PruneCaches(context.Background(), PruneInput{AllDependencies: true})
	if err != nil {
		t.Fatal(err)
	}
	buildDir := h.e.cacheDir("dc", cs(r1, "a").Mounts[1])
	if _, err := os.Stat(buildDir); err != nil || len(rep.Kept) == 0 {
		t.Fatalf("in-use cache removed (kept=%v): %v", rep.Kept, err)
	}
	if got := h.waitAll(q).Request; got.Result != ResultPassed {
		t.Fatalf("execution disturbed by prune: %+v", got.Checks)
	}
	rep, _ = h.e.PruneCaches(context.Background(), PruneInput{AllDependencies: true})
	if _, err := os.Stat(buildDir); err == nil {
		t.Fatalf("idle cache kept: %+v", rep)
	}
	// Legacy cache directories are reported and removed.
	legacy := filepath.Join(h.home, "caches", "dc", "go-build")
	writeFile(t, legacy, "x", "1")
	rep, _ = h.e.PruneCaches(context.Background(), PruneInput{DryRun: true})
	if _, err := os.Stat(legacy); err != nil || len(rep.Items) == 0 {
		t.Fatal("dry run removed data or listed nothing")
	}
	h.e.PruneCaches(context.Background(), PruneInput{})
	if _, err := os.Stat(legacy); err == nil {
		t.Fatal("legacy cache directory kept")
	}
}

// 16. Identical checks of two projects never share completed results.
func TestNoCrossProjectReuse(t *testing.T) {
	h := newHarness(t, nil)
	a := h.session(h.workspace(reuseConfig, "ok"), "a")
	h.submit(a, SubmitInput{})
	b := h.session(h.workspace(strings.Replace(reuseConfig, `"rc"`, `"other"`, 1), "ok"), "b")
	r := h.submit(b, SubmitInput{})
	if disp(r, "build") != DispExecuted || h.f.count("build") != 2 {
		t.Fatal("a completed result crossed projects")
	}
}

// 17. Symlink and traversal attacks on cache state.
func TestCacheSymlinkAndTraversal(t *testing.T) {
	h := newHarness(t, nil)
	cfg := `{"version": 2, "project": {"id": "sl"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "caches": [{"name": "k", "path": "/cache/k"}],
 "checks": [{"name": "a", "run": ["fake", "cachewrite=k"], "caches": ["k"]}]}`
	s := h.session(h.workspace(cfg, "x"), "a")
	r1 := h.submit(s, SubmitInput{})
	dir := h.e.cacheDir("sl", cs(r1, "a").Mounts[0])
	outside := t.TempDir()
	os.RemoveAll(dir)
	os.Symlink(outside, dir)
	r2 := h.submit(s, SubmitInput{})
	if cs(r2, "a").Status != "error" {
		t.Fatalf("symlinked cache directory was mounted: %s", cs(r2, "a").Status)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatal("a check wrote through a symlinked cache directory")
	}
	if err := h.e.removeCacheDir(filepath.Join(h.home, "caches", "..", "state")); err == nil {
		t.Fatal("removal outside the cache root accepted")
	}
	h.e.PruneCaches(context.Background(), PruneInput{AllDependencies: true})
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("prune followed a symlink out of the cache root")
	}
	// A tampered manifest with a traversal path is refused.
	m := filepath.Join(h.home, "snapshots", r1.Snapshot, "manifest.json")
	b, _ := os.ReadFile(m)
	os.WriteFile(m, []byte(strings.Replace(string(b), `"path":"main.txt"`, `"path":"../../escape.txt"`, 1)), 0o600)
	if _, err := h.e.o.Snapshots.Manifest(r1.Snapshot); err == nil {
		t.Fatal("traversal manifest accepted")
	}
}

// 18. Interrupted publication leaves no usable partial state.
func TestCrashDuringPublicationRecovers(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "ok")
	s := h.session(ws, "a")
	r1 := h.submit(s, SubmitInput{})
	h.shutdown()
	old := time.Now().Add(-2 * time.Hour)
	tmp := filepath.Join(h.home, "snapshots", ".cas", "tmp", "interrupted")
	os.WriteFile(tmp, []byte("partial"), 0o600)
	os.Chtimes(tmp, old, old)
	partial := filepath.Join(h.home, "snapshots", ".capture-crash")
	os.MkdirAll(partial, 0o700)
	os.Chtimes(partial, old, old)
	st, _ := storage.Open(filepath.Join(h.home, "state"))
	dangling := ResultEntry{ID: resultID(strings.Repeat("ab", 32)), Identity: strings.Repeat("ab", 32), ProjectID: "rc", Check: "build",
		Evidence: "ev_000000000000000000000000", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	st.Put(storage.Results, dangling.ID, &dangling)
	os.WriteFile(filepath.Join(h.home, "state", "results", ".tmp-crash"), []byte("{"), 0o600)
	st.Close() // checkpointed: the engine reopens the state
	h.e = h.open(nil)
	if _, err := os.Stat(tmp); err == nil {
		t.Fatal("interrupted object write not cleaned")
	}
	n := 0
	h.e.do(func() { n = len(h.e.results) })
	if n != 2 {
		t.Fatalf("%d entries after recovery, want 2 (dangling entry dropped)", n)
	}
	r2 := h.submit(s, SubmitInput{})
	if disp(r2, "build") != DispReused || r2.Snapshot != r1.Snapshot {
		t.Fatalf("valid entries lost: %s", disp(r2, "build"))
	}
}

// 20. Unknown or incomplete identity never reuses.
func TestIncompleteIdentityNeverReuses(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "ok")
	s := h.session(ws, "a")
	r1 := h.submit(s, SubmitInput{})
	// Evidence without identity components (as recorded by earlier versions).
	h.e.do(func() {
		ev := h.e.evidence[cs(r1, "build").EvidenceID]
		cp := *ev
		cp.Inputs = nil
		cp.Seal()
		h.e.evidence[cp.ID] = &cp
	})
	r2 := h.submit(s, SubmitInput{})
	if disp(r2, "build") != DispExecuted || cacheStatus(r2, "build") != CacheRejected {
		t.Fatalf("evidence without identity components reused: %s %s", disp(r2, "build"), cacheStatus(r2, "build"))
	}
	// An unresolvable image: no identity, no request, gate unknown.
	h.f.mu.Lock()
	h.f.image = map[string]string{}
	h.f.mu.Unlock()
	writeFile(t, ws, "aheadloop.json", strings.Replace(reuseConfig, `"img:1"`, `"missing:image"`, 1))
	h.e.ApprovePolicy(ApproveInput{Workspace: ws, Actor: "dev"})
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID}); err == nil {
		t.Fatal("request accepted without an identifiable environment")
	}
	h.gate(s, gate.Unknown)
}

// The observer gate is labelled and agrees with the authoritative gate.
func TestObservedGateIsLabelled(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(reuseConfig, "ok")
	s := h.session(ws, "a")
	h.submit(s, SubmitInput{})
	g1, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID, Observe: true})
	g2, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID, Observe: true})
	if g1.Mode != "observed" || g1.Observation == nil || g2.Observation.Basis != "stat-validated" || g1.State != gate.Passed {
		t.Fatalf("%+v %+v", g1, g2.Observation)
	}
	if g2.Observation.Rehashed >= g2.Observation.Files {
		t.Logf("note: all files re-read (recent mtimes): %+v", g2.Observation)
	}
	writeFile(t, ws, "main.txt", "changed")
	g3, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID, Observe: true})
	full, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID})
	if g3.State == gate.Passed || full.State == gate.Passed || g3.Snapshot != full.Snapshot {
		t.Fatalf("observation missed a change: %s %s", g3.State, full.State)
	}
}

// volumeFake keeps cache content outside the directories, as the Docker
// executor's cache volumes do.
type volumeFake struct {
	*fake
	vmu     sync.Mutex
	sizes   map[string]int64
	removed []string
}

func (v *volumeFake) CacheSizes(ctx context.Context, dirs []string) (map[string]int64, bool) {
	return v.sizes, true
}

func (v *volumeFake) RemoveCache(dir string) error {
	v.vmu.Lock()
	defer v.vmu.Unlock()
	v.removed = append(v.removed, dir)
	return nil
}

// Cache sizes count both the volume and the directory's own content (for
// example written before volumes were used), so neither escapes the size
// bound; a volume whose directory is gone is still removed.
func TestCacheVolumeSizesAddToDirectoryContent(t *testing.T) {
	var vf *volumeFake
	h := newHarness(t, func(o *Options) {
		vf = &volumeFake{fake: o.Executor.(*fake), sizes: map[string]int64{}}
		o.Executor = vf
	})
	dir := filepath.Join(h.home, "caches", cacheLayout, "p", "gocache", "inst1")
	writeFile(t, dir, "old/blob", strings.Repeat("x", 1000))
	vf.sizes[dir] = 5000
	list := h.e.scanCaches(context.Background(), nil)
	if len(list) != 1 || list[0].Bytes != 6000 {
		t.Fatalf("cache size: %+v", list)
	}
	gone := filepath.Join(h.home, "caches", cacheLayout, "p", "gocache", "inst2")
	if err := h.e.removeCacheDir(gone); err != nil {
		t.Fatal(err)
	}
	if len(vf.removed) != 1 || vf.removed[0] != gone {
		t.Fatalf("volume of a missing directory not removed: %v", vf.removed)
	}
}
