package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/gate"
)

// Two projects on one daemon: "strict" fails on the workspace's code,
// "lenient" passes anything.
const (
	bindStrict = `{"version": 2, "project": {"id": "strict"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "test", "run": ["fake", "contains=main.txt=ok"]}]}`
	bindLenient = `{"version": 2, "project": {"id": "lenient"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "lint", "run": ["fake", "pass"]}]}`
)

func bindSetup(t *testing.T) (*harness, string) {
	h := newHarness(t, nil)
	h.session(h.workspace(bindLenient, "x"), "dev") // approves "lenient" elsewhere
	ws := h.workspace(bindStrict, "bad")
	s := h.session(ws, "agent-1") // approves "strict" here: binds ws to strict
	h.submit(s, SubmitInput{})
	h.gate(s, gate.Failed)
	return h, ws
}

// Editing project.id in a workspace never substitutes another project's
// approved policy: the session is refused (no gate can pass).
func TestProjectSwitchInBoundWorkspaceIsRefused(t *testing.T) {
	for name, cfg := range map[string]string{
		"project id edited":         strings.Replace(bindStrict, `"strict"`, `"lenient"`, 1),
		"other policy copied exact": bindLenient,
	} {
		t.Run(name, func(t *testing.T) {
			h, ws := bindSetup(t)
			os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(cfg), 0o644)
			s, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "agent-2"})
			if !errors.Is(err, ErrPolicy) || !strings.Contains(err.Error(), `belongs to project "strict"`) {
				t.Fatalf("session in a workspace bound to strict naming lenient: session=%v err=%v", s, err)
			}
		})
	}
}

// Moving a workspace to another project is an explicit, recorded approval
// that must allow weakening.
func TestApprovalMovesWorkspaceOnlyWithAllowWeakening(t *testing.T) {
	h, ws := bindSetup(t)
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(bindLenient), 0o644)
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test"}); err == nil || !strings.Contains(err.Error(), "moves from project") {
		t.Fatalf("moving the workspace without --allow-weakening: %v", err)
	}
	if _, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "agent-2"}); !errors.Is(err, ErrPolicy) {
		t.Fatalf("a refused move must not bind: %v", err)
	}
	res, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test", AllowWeakening: true, Actor: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Diff == nil || !slicesContain(res.Diff.Weakening, "moves from project") {
		t.Fatalf("the move is recorded as weakening: %+v", res.Diff)
	}
	s, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "agent-2"})
	if err != nil || s.ProjectID != "lenient" {
		t.Fatalf("after an explicit move: session=%+v err=%v", s, err)
	}
}

// A workspace never approved is bound by its first session.
func TestFirstSessionBindsWorkspace(t *testing.T) {
	h := newHarness(t, nil)
	h.session(h.workspace(bindLenient, "x"), "dev")
	h.session(h.workspace(bindStrict, "x"), "dev")
	ws := h.workspace(bindStrict, "bad") // a new clone: never approved here
	if _, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "agent-1"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(bindLenient), 0o644)
	if _, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "agent-2"}); !errors.Is(err, ErrPolicy) {
		t.Fatalf("first session bound the workspace to strict: %v", err)
	}
}

// Bindings are durable.
func TestBindingsSurviveRestart(t *testing.T) {
	h, ws := bindSetup(t)
	h.shutdown()
	h.e = h.open(nil)
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(bindLenient), 0o644)
	if _, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "agent-2"}); !errors.Is(err, ErrPolicy) {
		t.Fatalf("after a restart: %v", err)
	}
	// and the gate of the original project still fails
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(bindStrict), 0o644)
	s, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "agent-3"})
	if err != nil {
		t.Fatal(err)
	}
	h.submit(s, SubmitInput{})
	if g, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID}); g.State == gate.Passed {
		t.Fatal("broken code passed")
	}
}

func slicesContain(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
