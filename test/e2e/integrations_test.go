package e2e

// End-to-end tests with the real binary and real Docker. The hook
// tests feed recorded-shape provider payloads to `aheadloop hook` (fixture
// events, not a live agent); real agent sessions are exercised separately.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (e *env) hook(ws, provider, event, payload string, extra ...string) (string, string, int) {
	e.t.Helper()
	cmd := exec.Command(bin, append([]string{"hook", provider, event}, extra...)...)
	cmd.Dir = ws
	cmd.Env = append(os.Environ(), "AHEADLOOP_HOME="+e.home)
	cmd.Stdin = strings.NewReader(payload)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func payload(ws, event string, kv ...string) string {
	m := map[string]any{"session_id": "e2e-provider-session-1", "cwd": ws, "hook_event_name": event}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestPolicyApprovalIsRequiredAndExplicit(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, defaultChecks(), "status=ok\n")
	e.must(ws, 0, "session", "start", "--agent", "a")
	_, se, code := e.run(ws, "verify")
	if code != 8 || !strings.Contains(se, "policy approve") {
		t.Fatalf("verify without policy: exit %d %s", code, se)
	}
	e.gate(ws, "unknown")
	// Non-interactive approval needs --yes.
	if _, se, code := e.run(ws, "policy", "approve"); code != 2 || !strings.Contains(se, "--yes") {
		t.Fatalf("approve without confirmation: %d %s", code, se)
	}
	e.must(ws, 0, "policy", "approve", "--yes", "--note", "initial")
	e.must(ws, 0, "verify")
	e.gate(ws, "passed")

	// An agent removes the required "test" check: the approved policy still
	// runs it and the gate still requires it.
	cfgPath := filepath.Join(ws, "aheadloop.json")
	var cfg map[string]any
	b, _ := os.ReadFile(cfgPath)
	json.Unmarshal(b, &cfg)
	checks := defaultChecks()
	cfg["checks"] = []check{checks[0], checks[2]}
	nb, _ := json.MarshalIndent(cfg, "", " ")
	os.WriteFile(cfgPath, nb, 0o644)
	var w struct{ Request request }
	e.jsonOut(ws, 0, &w, "verify")
	if w.Request.status("test") != "passed" {
		t.Fatalf("removed required check did not run: %+v", w.Request.Checks)
	}
	diff := e.must(ws, 0, "policy", "diff")
	if !strings.Contains(diff, "- check test (required)  [WEAKENS VERIFICATION]") {
		t.Fatalf("diff:\n%s", diff)
	}
	if _, se, code := e.run(ws, "policy", "approve", "--yes"); code != 2 || !strings.Contains(se, "--allow-weakening") {
		t.Fatalf("weakening approved silently: %d %s", code, se)
	}
	e.must(ws, 0, "policy", "approve", "--yes", "--allow-weakening")
	var hist []struct {
		Source    string   `json:"source"`
		Weakening []string `json:"weakening"`
	}
	e.jsonOut(ws, 0, &hist, "policy", "history")
	if len(hist) != 2 || len(hist[1].Weakening) != 1 {
		t.Fatalf("history %+v", hist)
	}
}

func TestOptionalFailureDoesNotFailVerify(t *testing.T) {
	e := newEnv(t)
	f := false
	checks := append(defaultChecks(), check{Name: "style", Run: []string{"sh", "-c", "echo 'style: trailing spaces'; exit 1"}, Required: &f})
	ws := workspace(t, alpine, checks, "status=ok\n")
	e.start(ws, "a")
	// verify returns when the required checks are resolved; the optional
	// check's failure does not change the exit code.
	var vr request
	e.jsonOut(ws, 0, &vr, "verify", "--async", "--checks", "lint,style")
	out := e.must(ws, 0, "wait", "--request", vr.ID, "--all")
	if !strings.Contains(out, "optional: does not fail the request") || !strings.Contains(out, "required checks: passed") {
		t.Fatalf("optional failure not labelled:\n%s", out)
	}
	// Explicitly selected optional checks decide the exit code of wait.
	var r request
	e.jsonOut(ws, 0, &r, "verify", "--async", "--checks", "style")
	e.must(ws, 1, "wait", "--request", r.ID, "--checks", "style")
	var fb struct {
		Result         string            `json:"result"`
		FailedOptional []json.RawMessage `json:"failed_optional"`
	}
	e.jsonOut(ws, 0, &fb, "feedback", "--request", r.ID)
	if fb.Result != "passed" || len(fb.FailedOptional) != 1 {
		t.Fatalf("feedback %+v", fb)
	}
}

func TestHookFixtureCompletionBoundary(t *testing.T) {
	e := newEnv(t, "--debounce", "200ms", "--debounce-max", "1s")
	ws := workspace(t, alpine, defaultChecks(), "status=broken\n")
	e.approve(ws)
	out, _, code := e.hook(ws, "claude-code", "session-start", payload(ws, "SessionStart", "source", "startup"))
	if code != 0 || !strings.Contains(out, `"additionalContext"`) || !strings.Contains(out, "verification is active") {
		t.Fatalf("session-start: %d %s", code, out)
	}
	// A change signal without watching.
	if _, se, code := e.hook(ws, "claude-code", "post-tool-use", payload(ws, "PostToolUse", "tool_name", "Edit", "tool_use_id", "toolu_1"), "--no-watch"); code != 0 {
		t.Fatalf("post-tool-use: %d %s", code, se)
	}
	// Stop: the failing workspace blocks completion with actionable feedback.
	out, _, code = e.hook(ws, "claude-code", "stop", payload(ws, "Stop"))
	var d map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &d) != nil || d["decision"] != "block" || !strings.Contains(d["reason"].(string), "status is not ok") {
		t.Fatalf("stop on failure: %d %s", code, out)
	}
	// Agent made no change: never block again (no loop).
	out, _, _ = e.hook(ws, "claude-code", "stop", strings.Replace(payload(ws, "Stop"), "}", `,"stop_hook_active":true}`, 1))
	d = nil
	json.Unmarshal([]byte(out), &d)
	if d["decision"] != nil || !strings.Contains(d["systemMessage"].(string), "FAILED") {
		t.Fatalf("re-blocked an unchanged workspace: %s", out)
	}
	// Corrective change, then stop: passes for the current workspace.
	write(t, ws, "app.txt", "status=ok\n")
	out, _, _ = e.hook(ws, "claude-code", "stop", payload(ws, "Stop"))
	d = nil
	json.Unmarshal([]byte(out), &d)
	if d["decision"] != nil || !strings.Contains(d["systemMessage"].(string), "passed") {
		t.Fatalf("stop after fix: %s", out)
	}
	var sessions []struct {
		ID                   string `json:"id"`
		Provider             string `json:"provider"`
		BlockedIntegrationMs int64  `json:"blocked_integration_ms"`
		State                string `json:"state"`
	}
	e.jsonOut(ws, 0, &sessions, "session", "list")
	if len(sessions) != 1 || sessions[0].Provider != "claude-code" || sessions[0].BlockedIntegrationMs <= 0 {
		t.Fatalf("sessions %+v", sessions)
	}
	var g gateResult
	e.jsonOut(ws, 0, &g, "gate", "--wait", "--session", sessions[0].ID)
	if g.State != "passed" {
		t.Fatalf("gate %+v", g)
	}
	oracle(t, ws)
	e.hook(ws, "claude-code", "session-end", payload(ws, "SessionEnd", "reason", "other"))
	e.jsonOut(ws, 0, &sessions, "session", "list")
	if sessions[0].State != "ended" {
		t.Fatalf("session-end: %+v", sessions)
	}
	// Codex Stop with a malformed payload prints nothing (JSON or nothing).
	if out, _, code := e.hook(ws, "codex", "stop", "{not json"); code != 0 || out != "" {
		t.Fatalf("codex malformed: %d %q", code, out)
	}
}

func TestEventsSurviveRestartWithCursor(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, defaultChecks(), "status=ok\n")
	e.start(ws, "a")
	e.must(ws, 0, "verify")
	var p1 struct {
		Events []struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		} `json:"events"`
		Next int64 `json:"next"`
	}
	e.jsonOut(ws, 0, &p1, "events", "--after", "0", "--limit", "1000")
	if len(p1.Events) == 0 {
		t.Fatal("no events")
	}
	e.must("", 0, "daemon", "stop")
	e.must("", 0, "daemon", "start")
	var p2 = p1
	e.jsonOut(ws, 0, &p2, "events", "--after", "0", "--limit", "1000")
	if len(p2.Events) <= len(p1.Events) || p2.Events[0].Seq != p1.Events[0].Seq {
		t.Fatalf("events lost across restart: %d -> %d", len(p1.Events), len(p2.Events))
	}
	for i := 1; i < len(p2.Events); i++ {
		if p2.Events[i].Seq <= p2.Events[i-1].Seq {
			t.Fatal("sequence not monotonic across restart")
		}
	}
	var p3 = p1
	e.jsonOut(ws, 0, &p3, "events", "--after", jsonNum(p1.Next))
	if len(p3.Events) == 0 || p3.Events[0].Seq <= p1.Next {
		t.Fatalf("cursor page %+v", p3.Events)
	}
}

func jsonNum(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestDrainLetsActiveRequestsFinish(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, []check{{Name: "slow", Run: []string{"sh", "-c", "sleep 3"}}}, "x")
	e.start(ws, "a")
	var r request
	e.jsonOut(ws, 0, &r, "verify", "--async")
	time.Sleep(500 * time.Millisecond)
	out := e.must("", 0, "daemon", "stop", "--drain", "--timeout", "60s")
	if !strings.Contains(out, "draining") {
		t.Fatal(out)
	}
	e.must("", 0, "daemon", "start")
	var got request
	e.jsonOut(ws, 0, &got, "status", "--request", r.ID)
	if got.State != "completed" || got.Result != "passed" {
		t.Fatalf("drained request: %+v", got)
	}
}

func TestIntegrationInstallRoundTripAndDoctor(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, defaultChecks(), "status=ok\n")
	settings := filepath.Join(ws, ".claude", "settings.local.json")
	os.MkdirAll(filepath.Dir(settings), 0o755)
	orig := "{\n  \"model\": \"opus\"\n}\n"
	os.WriteFile(settings, []byte(orig), 0o644)
	out := e.must(ws, 0, "integration", "install", "claude-code", "--dry-run")
	if !strings.Contains(out, "would update") {
		t.Fatal(out)
	}
	if b, _ := os.ReadFile(settings); string(b) != orig {
		t.Fatal("dry run wrote")
	}
	e.must(ws, 0, "integration", "install", "claude-code")
	if out := e.must(ws, 0, "integration", "install", "claude-code"); !strings.Contains(out, "unchanged") {
		t.Fatalf("not idempotent: %s", out)
	}
	b, _ := os.ReadFile(settings)
	if !strings.Contains(string(b), `"model": "opus"`) || !strings.Contains(string(b), `"--home"`) {
		t.Fatalf("settings:\n%s", b)
	}
	e.must(ws, 0, "integration", "install", "codex")
	var st struct {
		Integrations []struct {
			Provider string `json:"provider"`
			Project  struct {
				Installed string `json:"installed"`
			} `json:"project"`
		} `json:"integrations"`
	}
	e.jsonOut(ws, 0, &st, "integration", "status")
	for _, r := range st.Integrations {
		if (r.Provider != "generic") != (r.Project.Installed == "yes") {
			t.Fatalf("status %+v", st)
		}
	}
	e.approve(ws)
	doc := e.must(ws, 0, "doctor")
	for _, want := range []string{"docker", "daemon", "policy"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("doctor:\n%s", doc)
		}
	}
	e.must(ws, 0, "integration", "uninstall", "claude-code")
	e.must(ws, 0, "integration", "uninstall", "codex")
	if b, _ := os.ReadFile(settings); string(b) != orig {
		t.Fatalf("uninstall did not restore user settings:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(ws, ".codex", "hooks.json")); !os.IsNotExist(err) {
		t.Fatal("codex hooks file left")
	}
}
