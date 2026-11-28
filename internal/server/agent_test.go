package server

// Agent integration in remote mode (fixture-driven hook payloads, not a
// provider run; the real Claude Code run is scripts/demo-remote-agent.sh).

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/integrations"
)

func TestAgentHooksUseTheServer(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	hook := func(event, payload string) (int, string) {
		var out bytes.Buffer
		code := integrations.RunHook(integrations.HookOptions{Provider: integrations.ClaudeCode, Event: event, Stdin: strings.NewReader(payload), Stdout: &out,
			Client: e.alice, Getenv: func(string) string { return "" }, WaitTimeout: 30 * time.Second})
		return code, out.String()
	}
	p := func(extra string) string { return `{"session_id":"cc-remote-1","cwd":"` + e.ws + `"` + extra + `}` }
	if code, out := hook(integrations.EvSessionStart, p(`,"hook_event_name":"SessionStart","source":"startup"`)); code != 0 || strings.Contains(out, "NOT VERIFIED") {
		t.Fatalf("session start: %d %s", code, out)
	}
	hook(integrations.EvPostToolUse, p(`,"hook_event_name":"PostToolUse","tool_name":"Edit","tool_use_id":"t1"`))
	code, out := hook(integrations.EvStop, p(`,"hook_event_name":"Stop"`))
	if code != 0 || strings.Contains(out, `"block"`) || strings.Contains(out, "NOT VERIFIED") {
		t.Fatalf("passing workspace blocked: %d %s", code, out)
	}
	// The agent breaks the code: the completion boundary blocks with the
	// failure that the remote worker produced.
	writeWS(t, e.ws, "app.txt", "bad\n")
	hook(integrations.EvPostToolUse, p(`,"hook_event_name":"PostToolUse","tool_name":"Edit","tool_use_id":"t2"`))
	code, out = hook(integrations.EvStop, p(`,"hook_event_name":"Stop"`))
	if !strings.Contains(out, `"block"`) || !strings.Contains(out, "build") {
		t.Fatalf("failing workspace not blocked: %d %s", code, out)
	}
	// Server unreachable: reported as not verified, never as passed.
	e.c.srv.Stop()
	e.c.srv = nil
	_, out = hook(integrations.EvStop, p(`,"hook_event_name":"Stop","stop_hook_active":true`))
	if !strings.Contains(out, "NOT VERIFIED") || !strings.Contains(out, "server") {
		t.Fatalf("unreachable server: %s", out)
	}
}

// Regression: the completion boundary of a remote session verifies the
// snapshot the client registered, never the path on the server's own file
// system (on Kubernetes the client path does not exist there; on a shared
// host it may hold different content).
func TestRemoteBoundaryUsesTheClientSnapshotNotAServerPath(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	hook := func(event, payload string) (int, string) {
		var out bytes.Buffer
		code := integrations.RunHook(integrations.HookOptions{Provider: integrations.ClaudeCode, Event: event, Stdin: strings.NewReader(payload), Stdout: &out,
			Client: e.alice, Getenv: func(string) string { return "" }, WaitTimeout: 30 * time.Second})
		return code, out.String()
	}
	p := func(extra string) string { return `{"session_id":"cc-remote-2","cwd":"` + e.ws + `"` + extra + `}` }
	hook(integrations.EvSessionStart, p(`,"hook_event_name":"SessionStart","source":"startup"`))
	hook(integrations.EvPostToolUse, p(`,"hook_event_name":"PostToolUse","tool_name":"Edit","tool_use_id":"t1"`)) // syncs "ok"
	ss := e.c.srv.eng.Sessions(engine.SessionFilter{})
	var sid, reported string
	for _, s := range ss {
		if s.Remote && s.Reported != "" {
			sid, reported = s.ID, s.Reported
		}
	}
	if sid == "" {
		t.Fatal("no reported remote session")
	}
	// The server-side path now holds other content (the client did not sync).
	writeWS(t, e.ws, "app.txt", "bad\n")
	res, err := e.c.srv.eng.Boundary(bg, engine.BoundaryInput{Session: sid, Block: true, TimeoutSeconds: 30})
	if err != nil {
		t.Fatalf("boundary: %v", err)
	}
	if res.Request == nil || res.Request.Snapshot != reported {
		t.Fatalf("the boundary verified %v, not the client's snapshot %s", res.Request, reported)
	}
	if res.Decision != engine.DecisionAllow || res.Gate == nil || string(res.Gate.State) != "passed" {
		t.Fatalf("the client's (passing) snapshot: %s %+v", res.Decision, res.Gate)
	}
	// And with the server path gone entirely, the boundary still evaluates.
	os.RemoveAll(e.ws)
	if res, err = e.c.srv.eng.Boundary(bg, engine.BoundaryInput{Session: sid, Block: true, TimeoutSeconds: 30}); err != nil || res.Gate == nil {
		t.Fatalf("boundary without a server path: %v", err)
	}
}
