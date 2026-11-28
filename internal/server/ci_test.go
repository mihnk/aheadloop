package server

// CI credentials: scope, provenance and development-to-CI reuse through
// the server (real mTLS, fake backend).

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/gitsource"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
)

const ciCfg = `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [
  {"name": "lint", "run": ["fake", "contains=app.txt=ok"], "reuse": "result"},
  {"name": "test", "run": ["fake", "contains=app.txt=ok"], "reuse": "result"},
  {"name": "e2e", "run": ["fake", "pass"], "required": false}
 ],
 "ci": {"required": ["lint", "test", "e2e"], "fresh": ["test"]}}`

func gitDo(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestCICredentialsAreScopedAndCannotForgeProvenance(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	c := newCluster(t)
	c.addWorker("w1", "fake 1.0 linux/arm64", 4)
	admin := c.client(c.issue(pki.RoleAdmin, "root"))
	alice := c.client(c.issue(pki.RoleDeveloper, "alice", "p"))
	bot := c.client(c.issue(pki.RoleCI, "ci-p", "p"))
	other := c.client(c.issue(pki.RoleCI, "ci-q", "q"))
	ws := c.workspace(ciCfg, map[string]string{"app.txt": "ok\n", ".gitignore": ".aheadloop/\n"})
	gitDo(t, ws, "init", "-q", "-b", "main")
	gitDo(t, ws, "add", "-A")
	gitDo(t, ws, "commit", "-q", "-m", "init")
	c.approve(admin, ws)
	claimed, err := gitsource.Capture(context.Background(), ws)
	if err != nil {
		t.Fatal(err)
	}

	// Development verification first.
	dev := session(t, alice, ws, "claude-code")
	if r := verify(t, alice, dev, engine.SubmitInput{}); r.Result != engine.ResultPassed {
		t.Fatalf("development: %s", mustJSON(r.Checks))
	}

	start := func(cl interface {
		Do(context.Context, string, string, any, any) error
	}, kind, project string) (*engine.Session, error) {
		var s engine.Session
		err := cl.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: ws, Agent: "ci", Kind: kind, Project: project}, &s)
		return &s, err
	}
	// Role separation for sessions.
	if _, err := start(bot, "", ""); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("a CI credential started a developer session: %v", err)
	}
	if _, err := start(alice, engine.KindCI, ""); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("a developer started a CI session: %v", err)
	}
	if _, err := start(other, engine.KindCI, ""); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("a CI credential of project q started a session of project p: %v", err)
	}
	ci, err := start(bot, engine.KindCI, "")
	if err != nil {
		t.Fatal(err)
	}
	if ci.Kind != engine.KindCI || ci.Client != "ci-p" {
		t.Fatalf("CI session: %+v", ci)
	}

	// A modified checkout with a real commit's SHA is refused.
	os.WriteFile(filepath.Join(ws, "app.txt"), []byte("ok, but not the commit\n"), 0o644)
	var r engine.Request
	err = bot.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: ci.ID, Source: claimed}, &r)
	if apiCode(err) != api.CodeProvenance {
		t.Fatalf("dirty checkout: %v", err)
	}
	os.WriteFile(filepath.Join(ws, "app.txt"), []byte("ok\n"), 0o644)

	// The clean checkout: reuse of development evidence, fresh test.
	if err := bot.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: ci.ID, Source: claimed}, &r); err != nil {
		t.Fatal(err)
	}
	done := wait(t, bot, r.ID)
	if check(done, "lint").Disposition != engine.DispReused || check(done, "test").Disposition != engine.DispExecuted || !check(done, "test").Fresh {
		t.Fatalf("CI request: %s", mustJSON(done.Checks))
	}
	if done.Source == nil || !done.Source.Clean() || done.Source.ReportedBy != "ci-p" {
		t.Fatalf("provenance: %+v", done.Source)
	}
	var g engine.GateResult
	if err := bot.Do(bg, "POST", "/v1/gate", api.GateBody{Session: ci.ID, Request: r.ID}, &g); err != nil || g.State != gate.Passed {
		t.Fatalf("CI gate: %v %s %+v", err, g.State, g.Verdicts)
	}

	// What a CI credential can never do.
	denied := map[string]func() error{
		"approve a policy": func() error {
			var x engine.ApproveResult
			return bot.Do(bg, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: ws, AllowWeakening: true}, &x)
		},
		"raise a quota": func() error {
			var x any
			return bot.Conn.Do(bg, "PUT", "/v1/org/quotas", map[string]any{"scope": "team:default", "quota": map[string]any{}}, &x)
		},
		"manage a pool": func() error {
			var x any
			return bot.Conn.Do(bg, "POST", "/v1/org/pools", map[string]any{"name": "mine"}, &x)
		},
		"register as a worker": func() error {
			var x protocol.RegisterResponse
			return bot.Conn.Do(bg, "POST", "/v2/worker/register", protocol.RegisterRequest{Protocols: []string{protocol.WorkerV1}, Instance: "x"}, &x)
		},
		"submit into a developer's session": func() error {
			var x engine.Request
			return bot.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: dev.ID, Source: claimed}, &x)
		},
		"attach an agent integration": func() error {
			var x any
			return bot.Conn.Do(bg, "POST", "/v1/integrations/attach", map[string]any{"workspace": ws, "provider": "claude-code", "provider_session": "x"}, &x)
		},
		"cancel another project's request": func() error {
			var x engine.Request
			return other.Do(bg, "POST", "/v1/requests/"+r.ID+"/cancel", nil, &x)
		},
		"read another project's request": func() error {
			var x engine.Request
			return other.Do(bg, "GET", "/v1/requests/"+r.ID, nil, &x)
		},
	}
	for what, f := range denied {
		if err := f(); apiCode(err) != protocol.CodeForbidden {
			t.Fatalf("a CI credential could %s: %v", what, err)
		}
	}
	// A CI credential cannot be issued without explicit projects.
	if _, err := pki.Issue(c.pkiDir, pki.IssueInput{Role: pki.RoleCI, Name: "ci-all", Projects: []string{pki.AllProjects}, Out: t.TempDir()}); err == nil {
		t.Fatal("a CI credential for every project was issued")
	}
	if _, err := pki.Issue(c.pkiDir, pki.IssueInput{Role: pki.RoleCI, Name: "ci-approve", Projects: []string{"p"}, Permissions: []string{pki.PermApprove}, Out: t.TempDir()}); err == nil {
		t.Fatal("a CI credential with policy:approve was issued")
	}
}
