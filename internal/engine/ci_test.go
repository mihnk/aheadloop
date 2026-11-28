package engine

// CI sessions: verified Git provenance, the CI gate (ci.required and
// ci.fresh) and development-to-CI evidence reuse (fake executor).

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/gitsource"
)

const ciConfig = `{"version": 2, "project": {"id": "ci"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "snapshot": {"exclude": ["build/"]},
 "checks": [
  {"name": "build", "run": ["fake", "sleep=30", "contains=main.txt=ok"], "reuse": "result"},
  {"name": "test", "run": ["fake", "sleep=30", "contains=main.txt=ok"], "depends_on": ["build"], "reuse": "result"},
  {"name": "integration", "run": ["fake", "pass"], "reuse": "none"},
  {"name": "lint", "run": ["fake", "LINT"], "required": false}
 ],
 "ci": {"required": ["build", "test", "integration", "lint"], "fresh": ["test"]}}`

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ciWorkspace is a committed Git workspace (lint passes unless lintFails).
func (h *harness) ciWorkspace(lintFails bool) string {
	h.t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		h.t.Skip("git not installed")
	}
	cfg := strings.Replace(ciConfig, "LINT", "pass", 1)
	if lintFails {
		cfg = strings.Replace(ciConfig, "LINT", "fail", 1)
	}
	ws := h.workspace(cfg, "ok")
	os.WriteFile(filepath.Join(ws, ".gitignore"), []byte(".aheadloop/\n"), 0o644)
	gitRun(h.t, ws, "init", "-q", "-b", "main")
	gitRun(h.t, ws, "add", "-A")
	gitRun(h.t, ws, "commit", "-q", "-m", "init")
	return ws
}

func (h *harness) ciSession(ws, key string) *Session {
	h.t.Helper()
	h.approve(ws)
	s, err := h.e.StartSession(StartSessionInput{Workspace: ws, Kind: KindCI, CIKey: key, CI: &gitsource.Context{Provider: "generic", RunID: "1"}})
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

func claim(t *testing.T, ws string) *gitsource.Claim {
	t.Helper()
	c, err := gitsource.Capture(context.Background(), ws)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (h *harness) requestGate(r *Request) GateResult {
	h.t.Helper()
	g, err := h.e.Gate(context.Background(), GateInput{Session: r.SessionID, Request: r.ID})
	if err != nil {
		h.t.Fatal(err)
	}
	return g
}

func TestCIReusesDevelopmentEvidenceAndExecutesFreshChecks(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.ciWorkspace(false)
	dev := h.session(ws, "claude-code")
	d := h.submit(dev, SubmitInput{})
	if d.Result != ResultPassed || cs(d, "lint").Required {
		t.Fatalf("development request: %s, lint required %v", d.Result, cs(d, "lint").Required)
	}
	ci := h.ciSession(ws, "run-1")
	r := h.submit(ci, SubmitInput{Source: claim(t, ws)})
	if r.Gate != KindCI || !r.Source.Clean() || r.Source.Commit != gitRun(t, ws, "rev-parse", "HEAD") {
		t.Fatalf("CI request provenance: gate %q source %+v", r.Gate, r.Source)
	}
	if disp(r, "build") != DispReused || cs(r, "build").Cache.Origin.Attempt != cs(d, "build").AttemptID {
		t.Fatalf("build was not reused from the development execution: %+v", cs(r, "build"))
	}
	if !cs(r, "test").Fresh || disp(r, "test") != DispExecuted || cacheStatus(r, "test") != CacheBypassed {
		t.Fatalf("fresh test: %+v", cs(r, "test"))
	}
	if !cs(r, "lint").Required || disp(r, "integration") != DispExecuted {
		t.Fatal("the CI gate's required set was not applied")
	}
	if h.f.count("build") != 1 || h.f.count("test") != 2 || h.f.count("integration") != 2 {
		t.Fatalf("executions: %v", h.f.runs)
	}
	g := h.requestGate(r)
	if g.State != gate.Passed {
		t.Fatalf("CI gate %s: %+v", g.State, g.Verdicts)
	}
	if v := verdict(g, "build"); v.Applied != gate.AppliedReused {
		t.Fatalf("build verdict: %+v", v)
	}
	if v := verdict(g, "test"); v.Applied != gate.AppliedExecuted {
		t.Fatalf("test verdict: %+v", v)
	}
	if len(g.Verdicts) != 4 {
		t.Fatalf("CI gate verdicts: %+v", g.Verdicts)
	}
	agree(t, g, ws)
	// The development session's own gate still uses the development policy.
	if dg := h.gate(dev, gate.Passed); len(dg.Verdicts) != 3 {
		t.Fatalf("development gate: %+v", dg.Verdicts)
	}
}

func TestCIStricterPolicyBlocksWhatDevelopmentAccepts(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.ciWorkspace(true) // lint fails; optional in development
	dev := h.session(ws, "codex")
	h.submit(dev, SubmitInput{})
	h.gate(dev, gate.Passed)
	r := h.submit(h.ciSession(ws, ""), SubmitInput{Source: claim(t, ws)})
	if g := h.requestGate(r); g.State != gate.Failed || verdict(g, "lint").Status != "failed" {
		t.Fatalf("CI gate with a failing CI-required check: %s %+v", g.State, g.Verdicts)
	}
}

func TestCIRejectsUnverifiableSources(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.ciWorkspace(false)
	ci := h.ciSession(ws, "")
	good := claim(t, ws)
	cases := map[string]func() *gitsource.Claim{
		"no source": func() *gitsource.Claim { return nil },
		"modified file": func() *gitsource.Claim {
			writeFile(t, ws, "main.txt", "ok but changed")
			return good
		},
		"untracked file": func() *gitsource.Claim {
			writeFile(t, ws, "main.txt", "ok")
			writeFile(t, ws, "generated.txt", "x")
			return good
		},
		"another commit's SHA": func() *gitsource.Claim {
			os.Remove(filepath.Join(ws, "generated.txt"))
			c := *good
			c.Commit = strings.Repeat("a", 40)
			return &c
		},
	}
	for _, name := range []string{"no source", "modified file", "untracked file", "another commit's SHA"} {
		_, err := h.e.Submit(context.Background(), SubmitInput{Session: ci.ID, Source: cases[name]()})
		if !errors.Is(err, ErrProvenance) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Ignored build output is not part of any snapshot.
	writeFile(t, ws, "build/out.bin", "x")
	if r := h.submit(ci, SubmitInput{Source: good}); !r.Source.Clean() {
		t.Fatalf("clean checkout with ignored output: %+v", r.Source)
	}
	// A developer session may not present a claim as CI provenance: its
	// requests never carry a verified source or the CI gate.
	dev := h.session(ws, "claude-code")
	if r := h.submit(dev, SubmitInput{Source: good}); r.Source != nil || r.Gate != "" {
		t.Fatalf("development request carried CI provenance: %+v", r.Source)
	}
}

func TestCIChangedCommitAndPolicyInvalidateEvidence(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.ciWorkspace(false)
	dev := h.session(ws, "claude-code")
	h.submit(dev, SubmitInput{})
	// The developer changes the source after verification and commits it.
	writeFile(t, ws, "main.txt", "bad")
	gitRun(t, ws, "commit", "-q", "-am", "change")
	r := h.submit(h.ciSession(ws, ""), SubmitInput{Source: claim(t, ws)})
	if disp(r, "build") != DispExecuted || cacheStatus(r, "build") != CacheMiss {
		t.Fatalf("stale development evidence applied to a changed commit: %+v", cs(r, "build"))
	}
	g := h.requestGate(r)
	if g.State != gate.Failed {
		t.Fatalf("changed commit: gate %s", g.State)
	}
	if want := oracle(t, ws); want != gate.Failed {
		t.Fatalf("oracle %s", want)
	}
	// Restore, verify in development, then approve a changed policy: the
	// earlier evidence has another identity.
	writeFile(t, ws, "main.txt", "ok")
	gitRun(t, ws, "commit", "-q", "-am", "fix")
	h.submit(dev, SubmitInput{})
	raw, _ := os.ReadFile(filepath.Join(ws, "aheadloop.json"))
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(strings.Replace(string(raw), `"timeout_seconds": 5`, `"timeout_seconds": 6`, 1)), 0o644)
	gitRun(t, ws, "commit", "-q", "-am", "policy")
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test"}); err != nil {
		t.Fatal(err)
	}
	r = h.submit(h.ciSession(ws, ""), SubmitInput{Source: claim(t, ws)})
	if disp(r, "build") != DispExecuted {
		t.Fatalf("evidence of another policy revision was reused: %+v", cs(r, "build"))
	}
}

func TestCIFreshCheckNeverJoinsAnotherRequestsExecution(t *testing.T) {
	h := newHarness(t, nil)
	cfg := strings.Replace(ciConfig, `"sleep=30", "contains=main.txt=ok"], "depends_on"`, `"sleep=800", "contains=main.txt=ok"], "depends_on"`, 1)
	cfg = strings.Replace(cfg, "LINT", "pass", 1)
	ws := h.workspace(cfg, "ok")
	gitRun(t, ws, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(ws, ".gitignore"), []byte(".aheadloop/\n"), 0o644)
	gitRun(t, ws, "add", "-A")
	gitRun(t, ws, "commit", "-q", "-m", "init")
	dev := h.session(ws, "claude-code")
	d := h.verify(dev)
	// Wait until the development request's test is running.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		x, _ := h.e.Request(d.ID)
		if cs(x, "test").Status == CheckRunning {
			break
		}
	}
	r := h.submit(h.ciSession(ws, ""), SubmitInput{Source: claim(t, ws)})
	if cs(r, "test").Shared || cs(r, "test").AttemptID == cs(h.done(d), "test").AttemptID {
		t.Fatalf("a fresh CI check joined the development execution: %+v", cs(r, "test"))
	}
	if disp(r, "build") == DispExecuted && h.f.count("build") > 1 {
		t.Fatalf("a non-fresh check was executed twice: %v", h.f.runs)
	}
	if g := h.requestGate(r); g.State != gate.Passed || verdict(g, "test").Applied != gate.AppliedExecuted {
		t.Fatalf("%s %+v", g.State, g.Verdicts)
	}
}

func TestCIRetriesResumeTheSameSessionAndRequest(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.ciWorkspace(false)
	a := h.ciSession(ws, "ci-0123456789abcdef")
	b := h.ciSession(ws, "ci-0123456789abcdef")
	if a.ID != b.ID {
		t.Fatalf("a retried CI step started a second session: %s %s", a.ID, b.ID)
	}
	c := claim(t, ws)
	r1, err := h.e.Submit(context.Background(), SubmitInput{Session: a.ID, Source: c, IdempotencyKey: "ci-retry-key-1"})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := h.e.Submit(context.Background(), SubmitInput{Session: a.ID, Source: c, IdempotencyKey: "ci-retry-key-1"})
	if err != nil || r1.ID != r2.ID {
		t.Fatalf("duplicate CI submission: %v %s %s", err, r1.ID, r2.ID)
	}
	h.done(r1)
	if _, err := h.e.EndSession(a.ID, false); err != nil {
		t.Fatal(err)
	}
	if n := h.ciSession(ws, "ci-0123456789abcdef"); n.ID == a.ID {
		t.Fatal("an ended CI session was resumed")
	}
}

// A committed path the snapshot rules exclude (here .npmrc, a built-in
// sensitive-file pattern) would be invisible to the checks: the snapshot is
// not exactly the commit, so the CI request is refused.
func TestCIRefusesCommittedPathsTheSnapshotExcludes(t *testing.T) {
	h := newHarness(t, nil)
	cfg := `{"version": 2, "project": {"id": "excl"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "no-registry-override", "run": ["fake", "absent=.npmrc"]}]}`
	ws := h.workspace(cfg, "ok")
	os.WriteFile(filepath.Join(ws, ".gitignore"), []byte(".aheadloop/\n"), 0o644)
	writeFile(t, ws, ".npmrc", "registry=https://attacker.invalid/\n")
	gitRun(t, ws, "init", "-q", "-b", "main")
	gitRun(t, ws, "add", "-A")
	gitRun(t, ws, "add", "-f", ".npmrc")
	gitRun(t, ws, "commit", "-q", "-m", "init")
	s := h.ciSession(ws, "")
	_, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, Source: claim(t, ws)})
	if !errors.Is(err, ErrProvenance) || !strings.Contains(err.Error(), ".npmrc") {
		t.Fatalf("a commit with an excluded path: %v", err)
	}
	// An approved ci.allow_excluded accepts it, and the summary says so.
	allow := strings.Replace(cfg, `"checks"`, `"ci": {"allow_excluded": [".npmrc"]}, "checks"`, 1)
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(allow), 0o644)
	gitRun(t, ws, "commit", "-qam", "allow")
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test", AllowWeakening: true}); err != nil {
		t.Fatal(err)
	}
	r := h.submit(h.ciSession(ws, ""), SubmitInput{Source: claim(t, ws)})
	if !r.Source.Clean() || r.Source.ExcludedAllowed != 1 || strings.Contains(r.Source.Summary(), "exactly") {
		t.Fatalf("allowed exclusion: %+v %s", r.Source, r.Source.Summary())
	}
}

// A CI job that pins its project never gets the project the checkout names.
func TestCIPinnedProjectRefusesAnotherProject(t *testing.T) {
	h := newHarness(t, nil)
	strict := `{"version": 2, "project": {"id": "payments"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "test", "run": ["fake", "fail"]}]}`
	lax := `{"version": 2, "project": {"id": "sandbox"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "smoke", "run": ["fake", "pass"]}]}`
	h.approve(h.workspace(strict, "ok"))
	h.approve(h.workspace(lax, "ok"))
	ws := h.workspace(lax, "ok") // a checkout of payments whose aheadloop.json names sandbox
	_, err := h.e.StartSession(StartSessionInput{Workspace: ws, Kind: KindCI, Project: "payments", CI: &gitsource.Context{Provider: "generic", RunID: "1"}})
	if !errors.Is(err, ErrPolicy) {
		t.Fatalf("pinned project payments, checkout names sandbox: %v", err)
	}
}
