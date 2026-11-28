package server

import (
	"context"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/remote"
)

const pipelineCfg = `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [
  {"name": "lint", "run": ["fake", "contains=app.txt=ok"], "reuse": "result"},
  {"name": "build", "inputs": ["app.txt"], "run": ["fake", "contains=app.txt=ok", "copy=app.txt=out/app"], "outputs": [{"name": "bin", "path": "out/app"}], "reuse": "result"},
  {"name": "test", "inputs": ["notes.txt"], "uses": [{"artifact": "build.bin", "path": "/artifacts/app"}], "run": ["fake", "artifact=/artifacts/app=ok"], "reuse": "result"}
 ]}`

type env struct {
	c     *cluster
	admin *remote.Client
	alice *remote.Client
	ws    string
	s     *engine.Session
}

func setup(t *testing.T, cfg string, files map[string]string) *env {
	c := newCluster(t)
	c.addWorker("w1", "fake 1.0 linux/arm64", 2)
	c.addWorker("w2", "fake 1.0 linux/arm64", 2)
	e := &env{c: c, admin: c.client(c.issue(pki.RoleAdmin, "root")), alice: c.client(c.issue(pki.RoleDeveloper, "alice", "p"))}
	e.ws = c.workspace(cfg, files)
	c.approve(e.admin, e.ws)
	e.s = session(t, e.alice, e.ws, "agent-a")
	return e
}

func TestRemotePipelineAcrossWorkers(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "status ok\n", "notes.txt": "n1\n", "empty.txt": ""}) // an empty file: zero-length upload
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r.Result != engine.ResultPassed {
		t.Fatalf("remote verification: %s", mustJSON(r.Checks))
	}
	for _, n := range []string{"lint", "build", "test"} {
		cs := check(r, n)
		if cs.Worker == "" || cs.Assignment == "" || cs.Generation != 1 {
			t.Fatalf("%s: no worker/assignment recorded: %+v", n, cs)
		}
	}
	if len(check(r, "build").Outputs) != 1 || check(r, "test").Inputs.Artifacts["/artifacts/app"] != check(r, "build").Outputs[0].Digest {
		t.Fatalf("artifact identity not in the consumer identity")
	}
	g := gateOf(t, e.alice, e.s)
	if g.State != gate.Passed || !oracle(t, e.ws) {
		t.Fatalf("gate %s (oracle %v): %v", g.State, oracle(t, e.ws), g.Problems)
	}
	// The client sent only missing content the second time.
	if st := e.alice.LastSync(); st.Missing != 0 {
		t.Fatalf("unchanged workspace re-uploaded %d objects", st.Missing)
	}
	// Result reuse across sessions of the same project (another agent).
	s2 := session(t, e.alice, e.ws, "agent-b")
	r2 := verify(t, e.alice, s2, engine.SubmitInput{})
	for _, n := range []string{"lint", "build", "test"} {
		if check(r2, n).Disposition != engine.DispReused {
			t.Fatalf("%s not reused across sessions: %s", n, check(r2, n).Disposition)
		}
	}
	// A failing change: the gate fails and agrees with the oracle.
	writeWS(t, e.ws, "app.txt", "status bad\n")
	r3 := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r3.Result != engine.ResultFailed || check(r3, "build").Status != "failed" || check(r3, "test").Status != "skipped" {
		t.Fatalf("failing change: %s", mustJSON(r3.Checks))
	}
	if g := gateOf(t, e.alice, e.s); g.State != gate.Failed || oracle(t, e.ws) {
		t.Fatalf("gate after failing change: %s (oracle %v)", g.State, oracle(t, e.ws))
	}
	_ = context.Background
	_ = strings.Contains
}
