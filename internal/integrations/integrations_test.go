package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/feedback"
	"github.com/mihnk/aheadloop/internal/gate"
)

func TestParsePayload(t *testing.T) {
	ok := `{"session_id":"abc-123","cwd":"/tmp/x","hook_event_name":"PostToolUse","tool_name":"Edit","tool_use_id":"toolu_1"}`
	p, err := ParsePayload(ClaudeCode, EvPostToolUse, strings.NewReader(ok))
	if err != nil || p.ToolName != "Edit" || p.ToolUseID != "toolu_1" {
		t.Fatalf("%v %+v", err, p)
	}
	bad := map[string]string{
		"malformed":       `{"session_id":`,
		"not object":      `[1,2]`,
		"wrong event":     `{"session_id":"a","hook_event_name":"Stop"}`,
		"no session":      `{"cwd":"/tmp"}`,
		"traversal id":    `{"session_id":"../../etc"}`,
		"relative cwd":    `{"session_id":"a","cwd":"rel/dir"}`,
		"oversized input": `{"session_id":"a","x":"` + strings.Repeat("a", MaxPayload) + `"}`,
	}
	for name, in := range bad {
		if _, err := ParsePayload(ClaudeCode, EvPostToolUse, strings.NewReader(in)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := ParsePayload("other", EvStop, strings.NewReader(ok)); err == nil {
		t.Error("unknown provider accepted")
	}
	// Unsafe optional ids are dropped, not trusted.
	p, _ = ParsePayload(Codex, EvStop, strings.NewReader(`{"session_id":"thr_1","turn_id":"a b/c","hook_event_name":"Stop"}`))
	if p.TurnID != "" {
		t.Fatalf("unsafe turn id kept: %q", p.TurnID)
	}
}

func TestChangeTools(t *testing.T) {
	for _, c := range []struct {
		p, tool string
		want    bool
	}{{ClaudeCode, "Edit", true}, {ClaudeCode, "Bash", true}, {ClaudeCode, "Read", false}, {ClaudeCode, "Grep", false},
		{Codex, "apply_patch", true}, {Codex, "Bash", true}, {Codex, "update_plan", false}} {
		if ChangeTool(c.p, c.tool) != c.want {
			t.Errorf("%s %s", c.p, c.tool)
		}
	}
}

const userSettings = `{
  "permissions": {"allow": ["Bash(make *)"]},
  "model": "opus",
  "hooks": {
    "PostToolUse": [
      {"matcher": "Write", "hooks": [{"type": "command", "command": "./format.sh"}]}
    ],
    "Stop": [
      {"hooks": [{"type": "command", "command": "say done"}, {"type": "command", "command": "/old/bin/aheadloop", "args": ["hook", "claude-code", "stop"]}]}
    ]
  },
  "zzz": [1, 2, 3]
}
`

func TestClaudeInstallPreservesIdempotentUninstall(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, ".claude", "settings.local.json")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(userSettings), 0o640)
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	o := InstallOptions{Root: root, Binary: "/opt/bin/aheadloop", Now: func() time.Time { return now }}

	// Dry run changes nothing.
	dry := o
	dry.DryRun = true
	res, err := Install(ClaudeCode, dry)
	if err != nil || res.Changes[0].Action != "update" || res.Changes[0].Diff == "" {
		t.Fatalf("%v %+v", err, res)
	}
	if b, _ := os.ReadFile(file); string(b) != userSettings {
		t.Fatal("dry run wrote the file")
	}

	res, err = Install(ClaudeCode, o)
	if err != nil {
		t.Fatal(err)
	}
	backup := res.Changes[0].Backup
	if b, _ := os.ReadFile(backup); string(b) != userSettings {
		t.Fatal("backup is not the original")
	}
	b, _ := os.ReadFile(file)
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	// User settings survive, including key order.
	s := string(b)
	if !(strings.Index(s, `"permissions"`) < strings.Index(s, `"model"`) && strings.Index(s, `"model"`) < strings.Index(s, `"hooks"`) && strings.Index(s, `"hooks"`) < strings.Index(s, `"zzz"`)) {
		t.Fatalf("key order changed:\n%s", s)
	}
	for _, keep := range []string{"./format.sh", "say done", "Bash(make *)"} {
		if !strings.Contains(s, keep) {
			t.Fatalf("lost %q", keep)
		}
	}
	if strings.Contains(s, "/old/bin/aheadloop") {
		t.Fatal("stale managed hook not replaced")
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode changed: %v", fi.Mode())
	}
	st := Status(ClaudeCode, o)
	if st.Installed != "yes" || st.Stale || len(st.Events) != len(claudeHooks) {
		t.Fatalf("status %+v", st)
	}
	hooks := got["hooks"].(map[string]any)
	post := hooks["PostToolUse"].([]any)
	if len(post) != 2 {
		t.Fatalf("PostToolUse groups %d", len(post))
	}
	ours := post[1].(map[string]any)["hooks"].([]any)[0].(map[string]any)
	if ours["async"] != true || ours["asyncRewake"] != true || ours["command"] != "/opt/bin/aheadloop" {
		t.Fatalf("handler %+v", ours)
	}

	// Idempotent.
	res, _ = Install(ClaudeCode, o)
	if res.Changes[0].Action != "unchanged" || res.Changes[0].Backup != "" {
		t.Fatalf("second install: %+v", res.Changes[0])
	}

	// Uninstall removes only managed entries.
	res, err = Uninstall(ClaudeCode, o)
	if err != nil || res.Changes[0].Action != "update" {
		t.Fatalf("%v %+v", err, res)
	}
	b, _ = os.ReadFile(file)
	s = string(b)
	if strings.Contains(s, "hook\", \"claude-code") || strings.Contains(s, "aheadloop") {
		t.Fatalf("managed entries left:\n%s", s)
	}
	for _, keep := range []string{"./format.sh", "say done", "Bash(make *)", `"zzz"`} {
		if !strings.Contains(s, keep) {
			t.Fatalf("uninstall lost %q:\n%s", keep, s)
		}
	}
	if Status(ClaudeCode, o).Installed != "no" {
		t.Fatal("still installed")
	}
}

func TestInstallIntoMissingAndInvalidFiles(t *testing.T) {
	root := t.TempDir()
	o := InstallOptions{Root: root, Binary: "/opt/bin/aheadloop"}
	res, err := Install(Codex, o)
	if err != nil || res.Changes[0].Action != "create" || res.Changes[0].Backup != "" {
		t.Fatalf("%v %+v", err, res)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".codex", "hooks.json"))
	var hf struct {
		Hooks map[string][]struct {
			Matcher string           `json:"matcher"`
			Hooks   []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &hf); err != nil {
		t.Fatal(err)
	}
	if len(hf.Hooks) != len(codexHooks) || hf.Hooks["PostToolUse"][0].Matcher != "Bash|apply_patch" {
		t.Fatalf("%s", b)
	}
	if cmd := hf.Hooks["Stop"][0].Hooks[0]["command"]; cmd != "/opt/bin/aheadloop hook codex stop" {
		t.Fatalf("command %v", cmd)
	}
	// Paths with spaces are shell-quoted for Codex ($SHELL -lc).
	if q := shellQuote("/Users/a b/aheadloop"); q != "'/Users/a b/aheadloop'" {
		t.Fatal(q)
	}
	// Uninstall of a file containing only our hooks removes it.
	res, _ = Uninstall(Codex, o)
	if res.Changes[0].Action != "remove" {
		t.Fatalf("%+v", res.Changes[0])
	}
	if _, err := os.Stat(filepath.Join(root, ".codex", "hooks.json")); !os.IsNotExist(err) {
		t.Fatal("file left")
	}
	// Invalid JSON is never overwritten.
	f := filepath.Join(root, ".claude", "settings.local.json")
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, []byte(`{"hooks": [`), 0o644)
	if _, err := Install(ClaudeCode, o); err == nil {
		t.Fatal("invalid settings overwritten")
	}
	if b, _ := os.ReadFile(f); string(b) != `{"hooks": [` {
		t.Fatal("file modified")
	}
	if _, err := Install(ClaudeCode, InstallOptions{Root: root, Binary: "aheadloop"}); err == nil {
		t.Fatal("relative binary accepted")
	}
}

func TestGenericBlock(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "AGENTS.md")
	orig := "# Project rules\n\nUse tabs.\n"
	os.WriteFile(f, []byte(orig), 0o644)
	o := InstallOptions{Root: root}
	Install(Generic, o)
	Install(Generic, o) // idempotent
	b, _ := os.ReadFile(f)
	if strings.Count(string(b), "aheadloop:begin") != 1 || !strings.HasPrefix(string(b), orig) {
		t.Fatalf("%s", b)
	}
	Uninstall(Generic, o)
	if b, _ := os.ReadFile(f); string(b) != orig {
		t.Fatalf("uninstall did not restore: %q", b)
	}
}

// ---------- hook runtime ----------

type fakeClient struct {
	unavailable bool
	calls       []string
	boundary    engine.BoundaryResult
	watch       engine.WatchResult
	attach      engine.AttachResult
	stale       bool // feedback: the request no longer applies to the workspace
}

func (f *fakeClient) Do(ctx context.Context, method, path string, in, out any) error {
	f.calls = append(f.calls, path)
	if f.unavailable {
		return api.ErrUnavailable
	}
	var v any
	switch path {
	case "/v1/integrations/attach":
		v = f.attach
	case "/v1/integrations/change":
		v = engine.ChangeResult{Token: 3, Pending: true}
	case "/v1/integrations/watch":
		v = f.watch
	case "/v1/integrations/boundary":
		v = f.boundary
	case "/v1/feedback":
		yes := !f.stale
		v = feedback.Feedback{Schema: feedback.Schema, Result: "failed", Request: "req_1", AppliesToCurrent: &yes,
			FailedRequired: []feedback.Check{{Check: "test", Required: true, Status: "failed", Class: "test_failure"}}, NextAction: feedback.ActionFix}
	default:
		return nil
	}
	if out != nil {
		b, _ := json.Marshal(v)
		return json.Unmarshal(b, out)
	}
	return nil
}

func project(t *testing.T) string {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "aheadloop.json"), []byte(`{}`), 0o644)
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	return root
}

func run(t *testing.T, provider, event string, c *fakeClient, payload string, mod func(*HookOptions)) (int, string, string) {
	var out, errb bytes.Buffer
	o := HookOptions{Provider: provider, Event: event, Stdin: strings.NewReader(payload), Stdout: &out, Stderr: &errb, Client: c,
		Getenv: func(string) string { return "" }}
	if mod != nil {
		mod(&o)
	}
	code := RunHook(o)
	return code, out.String(), errb.String()
}

func TestHookNeverBreaksTheAgent(t *testing.T) {
	root := project(t)
	c := &fakeClient{unavailable: true}
	p := `{"session_id":"s1","cwd":"` + root + `/sub","hook_event_name":"Stop"}`
	code, out, _ := run(t, Codex, EvStop, c, p, nil)
	var msg map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &msg) != nil || !strings.Contains(fmt.Sprint(msg["systemMessage"]), "NOT VERIFIED") || msg["decision"] != nil {
		t.Fatalf("codex stop with daemon down: %d %q (must allow, as JSON, and say the workspace is not verified)", code, out)
	}
	code, out, _ = run(t, ClaudeCode, EvSessionStart, c, `{"session_id":"s1","cwd":"`+root+`","hook_event_name":"SessionStart"}`, nil)
	if code != 0 || !strings.Contains(out, "daemon is not running") {
		t.Fatalf("session start: %d %q", code, out)
	}
	// Garbage input and non-projects are ignored silently.
	for _, in := range []string{"", "{", `{"session_id":"s1","cwd":"/"}`} {
		if code, out, _ := run(t, ClaudeCode, EvStop, &fakeClient{}, in, nil); code != 0 || out != "" {
			t.Fatalf("%q -> %d %q", in, code, out)
		}
	}
}

func TestHookStopBlockAndAllow(t *testing.T) {
	root := project(t)
	sess := &engine.Session{ID: "sess_x"}
	yes := true
	fb := feedback.Feedback{Schema: feedback.Schema, Result: "failed", Request: "req_1", AppliesToCurrent: &yes, NextAction: feedback.ActionFix,
		FailedRequired: []feedback.Check{{Check: "test", Required: true, Status: "failed", Class: "test_failure", Excerpt: "--- FAIL: TestTax"}}}
	g := &engine.GateResult{Result: gate.Result{State: gate.Failed, Snapshot: "abc"}, Session: "sess_x"}
	c := &fakeClient{attach: engine.AttachResult{Session: sess}, boundary: engine.BoundaryResult{Decision: engine.DecisionBlock, Gate: g, Feedback: &fb}}
	p := `{"session_id":"s1","cwd":"` + root + `","hook_event_name":"Stop","stop_hook_active":false}`
	for _, prov := range []string{ClaudeCode, Codex} {
		code, out, _ := run(t, prov, EvStop, c, p, nil)
		var d map[string]any
		if code != 0 || json.Unmarshal([]byte(out), &d) != nil || d["decision"] != "block" || !strings.Contains(d["reason"].(string), "TestTax") {
			t.Fatalf("%s block: %d %q", prov, code, out)
		}
	}
	c.boundary = engine.BoundaryResult{Decision: engine.DecisionAllow, Gate: &engine.GateResult{Result: gate.Result{State: gate.Passed, Snapshot: "abc"}}}
	code, out, _ := run(t, Codex, EvStop, c, p, nil)
	var d map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &d) != nil || d["decision"] != nil || !strings.Contains(d["systemMessage"].(string), "passed") {
		t.Fatalf("allow: %q", out)
	}
}

func TestHookPostToolUseWatch(t *testing.T) {
	root := project(t)
	c := &fakeClient{attach: engine.AttachResult{Session: &engine.Session{ID: "sess_x"}},
		watch: engine.WatchResult{Status: engine.WatchFailed, Request: &engine.Request{ID: "req_1"}}}
	p := `{"session_id":"s1","cwd":"` + root + `","hook_event_name":"PostToolUse","tool_name":"Edit","tool_use_id":"t1"}`
	code, _, stderr := run(t, ClaudeCode, EvPostToolUse, c, p, func(o *HookOptions) { o.Watch = true })
	if code != 2 || !strings.Contains(stderr, "FAILED") {
		t.Fatalf("claude rewake: %d %q", code, stderr)
	}
	code, out, _ := run(t, Codex, EvPostToolUse, c, strings.Replace(p, `"Edit"`, `"apply_patch"`, 1), func(o *HookOptions) { o.Watch = true })
	if code != 0 || !strings.Contains(out, "additionalContext") {
		t.Fatalf("codex async: %d %q", code, out)
	}
	// Superseded or passed watches are silent.
	c.watch = engine.WatchResult{Status: engine.WatchSuperseded}
	if code, out, stderr := run(t, ClaudeCode, EvPostToolUse, c, p, func(o *HookOptions) { o.Watch = true }); code != 0 || out != "" || stderr != "" {
		t.Fatalf("superseded: %d %q %q", code, out, stderr)
	}
	// Read-only tools do nothing at all.
	c.calls = nil
	run(t, ClaudeCode, EvPostToolUse, c, strings.Replace(p, `"Edit"`, `"Read"`, 1), nil)
	if len(c.calls) != 0 {
		t.Fatalf("read-only tool contacted the daemon: %v", c.calls)
	}
}

func TestHookSessionStartWritesClaudeEnv(t *testing.T) {
	root := project(t)
	envFile := filepath.Join(t.TempDir(), "env")
	c := &fakeClient{attach: engine.AttachResult{Session: &engine.Session{ID: "sess_x", ProjectID: "p"}, PolicyApproved: true, PolicyRevision: "pol_1"}}
	p := `{"session_id":"s1","cwd":"` + root + `","hook_event_name":"SessionStart","source":"startup"}`
	code, out, _ := run(t, ClaudeCode, EvSessionStart, c, p, func(o *HookOptions) {
		o.Getenv = func(k string) string {
			if k == "CLAUDE_ENV_FILE" {
				return envFile
			}
			return ""
		}
	})
	if code != 0 || !strings.Contains(out, `"additionalContext"`) || !strings.Contains(out, "sess_x") {
		t.Fatalf("%d %q", code, out)
	}
	if b, _ := os.ReadFile(envFile); string(b) != "export AHEADLOOP_SESSION=sess_x\n" {
		t.Fatalf("env file %q", b)
	}
	c.attach.PolicyApproved = false
	_, out, _ = run(t, Codex, EvSessionStart, c, p, nil)
	if !strings.Contains(out, "no approved") || !strings.Contains(out, "systemMessage") {
		t.Fatalf("no policy: %q", out)
	}
}

// A background pass is announced only for the workspace as it is now, with
// its snapshot and approved policy; a pass of a snapshot the agent has since
// changed is never shown (stale success).
func TestHookAnnouncesOnlyCurrentSuccess(t *testing.T) {
	root := project(t)
	c := &fakeClient{attach: engine.AttachResult{Session: &engine.Session{ID: "sess_x"}, PolicyApproved: true, PolicyRevision: "pol_ok"},
		watch: engine.WatchResult{Status: engine.WatchPassed, Request: &engine.Request{ID: "req_2", Snapshot: "abcdef0123456789", PolicyRevision: "pol_ok"}}}
	p := `{"session_id":"s1","cwd":"` + root + `","hook_event_name":"PostToolUse","tool_name":"Edit","tool_use_id":"t1"}`
	code, out, _ := run(t, ClaudeCode, EvPostToolUse, c, p, func(o *HookOptions) { o.Watch = true })
	if code != 0 || !strings.Contains(out, "passed for the current workspace") || !strings.Contains(out, "pol_ok") || !strings.Contains(out, "abcdef012345") {
		t.Fatalf("current pass: %d %q", code, out)
	}
	// A pass under a policy revision that is no longer the approved one is
	// not announced, nor one when no policy is approved any more.
	for _, a := range []engine.AttachResult{{PolicyApproved: true, PolicyRevision: "pol_new"}, {PolicyApproved: false}} {
		a.Session = c.attach.Session
		c2 := *c
		c2.attach = a
		if code, out, stderr := run(t, ClaudeCode, EvPostToolUse, &c2, p, func(o *HookOptions) { o.Watch = true }); code != 0 || out != "" || stderr != "" {
			t.Fatalf("pass under a replaced policy announced: %d %q %q", code, out, stderr)
		}
	}
	c.stale = true
	if code, out, stderr := run(t, ClaudeCode, EvPostToolUse, c, p, func(o *HookOptions) { o.Watch = true }); code != 0 || out != "" || stderr != "" {
		t.Fatalf("stale pass announced: %d %q %q", code, out, stderr)
	}
}
