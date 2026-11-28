package server

// Lifecycle and failure tests: fencing, duplicates, leases,
// crashes, partitions, cancellation, server restart, version mismatch.

import (
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
)

const oneCheck = `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [{"name": "t", "run": ["fake", "RUN"], "reuse": "REUSE"NET}]}`

// cfgOf: net "" = no network, "retry" = no network and "retry": "lost".
func cfgOf(run, reuse, net string) string {
	s := strings.Replace(oneCheck, "RUN", run, 1)
	s = strings.Replace(s, "REUSE", reuse, 1)
	switch net {
	case "":
	case "retry":
		net = `, "retry": "lost"`
	default:
		net = `, "network": "` + net + `"`
	}
	return strings.Replace(s, "NET", net, 1)
}

// rawSetup: a cluster whose only worker is driven by hand.
func rawSetup(t *testing.T, cfg string) (*env, *rawWorker) {
	c := newCluster(t)
	rw, err := c.rawWorker("raw", []string{protocol.WorkerV1})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{c: c, admin: c.client(c.issue(pki.RoleAdmin, "root")), alice: c.client(c.issue(pki.RoleDeveloper, "alice", "p"))}
	e.ws = c.workspace(cfg, map[string]string{"app.txt": "ok\n"})
	c.approve(e.admin, e.ws)
	e.s = session(t, e.alice, e.ws, "agent")
	return e, rw
}

func submit(t *testing.T, e *env, in engine.SubmitInput) string {
	t.Helper()
	in.Session = e.s.ID
	var r engine.Request
	if err := e.alice.Do(bg, "POST", "/v1/requests", in, &r); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func TestFencingDuplicateStaleAndUnrelatedResults(t *testing.T) {
	e, rw := rawSetup(t, cfgOf("pass", "in_flight", ""))
	rid := submit(t, e, engine.SubmitInput{})
	a := rw.next()
	// Wrong generation: refused, nothing changes.
	if err := rw.call("/v2/assignments/"+a.ID+"/accept", protocol.StatusUpdate{Fence: protocol.Fence{Generation: a.Generation + 1, Instance: rw.inst}}); apiCode(err) != protocol.CodeStale {
		t.Fatalf("accept with a wrong generation: %v", err)
	}
	// Duplicate delivery: the unaccepted assignment is offered again.
	if b := rw.next(); b.ID != a.ID || b.Generation != a.Generation {
		t.Fatalf("redelivery: %s/%d", b.ID, b.Generation)
	}
	rw.start(a)
	// Another worker cannot act on it.
	other, err := e.c.rawWorker("other", []string{protocol.WorkerV1})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.result(a, a.Generation, evidence.Passed); apiCode(err) != protocol.CodeStale {
		t.Fatalf("result for an unrelated assignment: %v", err)
	}
	if err := rw.result(a, a.Generation, evidence.Passed); err != nil {
		t.Fatal(err)
	}
	if err := rw.result(a, a.Generation, evidence.Passed); err != nil {
		t.Fatalf("idempotent resubmission refused: %v", err)
	}
	if err := rw.result(a, a.Generation, evidence.Failed); apiCode(err) != protocol.CodeConflict {
		t.Fatalf("conflicting resubmission: %v", err)
	}
	r := wait(t, e.alice, rid)
	if r.Result != engine.ResultPassed || check(r, "t").Worker != "raw" {
		t.Fatalf("request: %s", mustJSON(r.Checks))
	}
	// The worker lost track of nothing else: the server tells it to drop
	// generations it does not hold.
	if hb := rw.heartbeat(protocol.Held{Assignment: a.ID, Generation: a.Generation}); len(hb.Release) != 1 {
		t.Fatalf("finished generation not released: %+v", hb)
	}
}

// Lease expiry (network partition): the generation is lost and, for a
// retry-safe check, reassigned to another worker; the partitioned worker's
// late result is rejected and never becomes evidence.
func TestLeaseExpiryReassignsAndRejectsStaleResult(t *testing.T) {
	e, rw := rawSetup(t, cfgOf("pass", "in_flight", "retry"))
	rid := submit(t, e, engine.SubmitInput{})
	a := rw.next()
	rw.start(a)
	e.c.addWorker("w1", "fake 1.0 linux/arm64", 2) // takes over after the lease
	r := wait(t, e.alice, rid)
	cs := check(r, "t")
	if r.Result != engine.ResultPassed || cs.Worker != "w1" || cs.Generation != 2 {
		t.Fatalf("after lease expiry: %s", mustJSON(r.Checks))
	}
	// The partitioned worker comes back with its old generation.
	if err := rw.result(a, a.Generation, evidence.Passed); apiCode(err) != protocol.CodeStale {
		t.Fatalf("stale result accepted: %v", err)
	}
	as := e.c.srv.Pool().Assignments(10, "", func(string) bool { return true })
	if len(as) == 0 || !contains(stateHistory(as[0]), protocol.StateLost) || as[0].State != protocol.StateCompleted {
		t.Fatalf("assignment history: %+v", as)
	}
	if g := gateOf(t, e.alice, e.s); g.State != gate.Passed {
		t.Fatalf("gate: %s", g.State)
	}
}

func stateHistory(a protocol.AssignmentInfo) []string {
	var s []string
	for _, h := range a.History {
		s = append(s, h.State)
	}
	return s
}

// A check with network access is not blindly retried: the lost generation
// ends the attempt as interrupted (never passed).
func TestLostNetworkCheckIsNotRetried(t *testing.T) {
	e, rw := rawSetup(t, cfgOf("pass", "in_flight", "bridge"))
	rid := submit(t, e, engine.SubmitInput{})
	a := rw.next()
	rw.start(a)
	e.c.addWorker("w1", "fake 1.0 linux/arm64", 2)
	r := wait(t, e.alice, rid)
	if cs := check(r, "t"); cs.Status != string(evidence.Interrupted) || !strings.Contains(cs.Reason, "not eligible for retry") || !strings.Contains(cs.Reason, "network") {
		t.Fatalf("network check after a lost worker: %+v", cs)
	}
	if g := gateOf(t, e.alice, e.s); g.State == gate.Passed {
		t.Fatal("interrupted work passed the gate")
	}
	if e.c.fakes["w1"].count("t") != 0 {
		t.Fatal("a check with network access was re-executed")
	}
}

// Worker crash during real (worker-code) execution: another worker takes
// over; the request passes once, on the survivor.
func TestWorkerCrashDuringExecution(t *testing.T) {
	c := newCluster(t)
	f1 := c.addWorker("w1", "fake 1.0 linux/arm64", 1)
	admin, alice := c.client(c.issue(pki.RoleAdmin, "root")), c.client(c.issue(pki.RoleDeveloper, "alice", "p"))
	ws := c.workspace(cfgOf("block", "in_flight", "retry"), nil)
	c.approve(admin, ws)
	s := session(t, alice, ws, "agent")
	e := &env{c: c, admin: admin, alice: alice, ws: ws, s: s}
	rid := submit(t, e, engine.SubmitInput{})
	c.waitFor("w1 running", func() bool { return f1.count("t") == 1 })
	f2 := c.addWorker("w2", "fake 1.0 linux/arm64", 1)
	close(f2.block) // the survivor completes
	c.stopWorker("w1")
	r := wait(t, alice, rid)
	if cs := check(r, "t"); r.Result != engine.ResultPassed || cs.Worker != "w2" {
		t.Fatalf("after a crash: %s", mustJSON(r.Checks))
	}
}

// Cancellation reaches a running remote execution.
func TestCancellationDuringRemoteExecution(t *testing.T) {
	c := newCluster(t)
	f := c.addWorker("w1", "fake 1.0 linux/arm64", 1)
	admin, alice := c.client(c.issue(pki.RoleAdmin, "root")), c.client(c.issue(pki.RoleDeveloper, "alice", "p"))
	ws := c.workspace(cfgOf("block", "in_flight", ""), nil)
	c.approve(admin, ws)
	e := &env{c: c, admin: admin, alice: alice, ws: ws, s: session(t, alice, ws, "agent")}
	rid := submit(t, e, engine.SubmitInput{})
	c.waitFor("running", func() bool { return f.count("t") == 1 })
	if err := alice.Do(bg, "POST", "/v1/requests/"+rid+"/cancel", nil, nil); err != nil {
		t.Fatal(err)
	}
	r := wait(t, alice, rid)
	if r.State != engine.RequestCancelled {
		t.Fatalf("request: %s", r.State)
	}
	c.waitFor("assignment cancelled", func() bool {
		as := c.srv.Pool().Assignments(1, "", func(string) bool { return true })
		return len(as) == 1 && as[0].State == protocol.StateCancelled
	})
	c.waitFor("worker stopped the execution", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.inflight == 0 })
	if g := gateOf(t, alice, e.s); g.State == gate.Passed {
		t.Fatal("cancelled work passed the gate")
	}
}

// Server restart: interrupted work is never restored as successful, the
// old generation is fenced off, workers re-register, verification works.
func TestServerRestartFencesInterruptedWork(t *testing.T) {
	e, rw := rawSetup(t, cfgOf("pass", "in_flight", ""))
	rid := submit(t, e, engine.SubmitInput{})
	a := rw.next()
	rw.start(a)
	e.c.srv.Stop()
	e.c.start()
	r := wait(t, e.alice, rid)
	if r.State != engine.RequestInterrupted || check(r, "t").Status == string(evidence.Passed) {
		t.Fatalf("after restart: %s %s", r.State, mustJSON(r.Checks))
	}
	if err := rw.result(a, a.Generation, evidence.Passed); apiCode(err) != protocol.CodeStale && apiCode(err) != "not_found" {
		t.Fatalf("pre-restart result accepted: %v", err)
	}
	as := e.c.srv.Pool().Assignments(10, "", func(string) bool { return true })
	if len(as) != 1 || as[0].State != protocol.StateInterrupted {
		t.Fatalf("assignment after restart: %+v", as)
	}
	if hb := rw.heartbeat(protocol.Held{Assignment: a.ID, Generation: a.Generation}); !hb.Reregister || len(hb.Release) != 1 {
		t.Fatalf("worker not told to re-register and release: %+v", hb)
	}
	if g := gateOf(t, e.alice, e.s); g.State == gate.Passed {
		t.Fatal("interrupted work passed the gate after restart")
	}
	e.c.addWorker("w1", "fake 1.0 linux/arm64", 2)
	if r := verify(t, e.alice, e.s, engine.SubmitInput{}); r.Result != engine.ResultPassed {
		t.Fatalf("verify after restart: %s", mustJSON(r.Checks))
	}
}

// Mixed supported and unsupported worker versions.
func TestMixedWorkerProtocolVersions(t *testing.T) {
	c := newCluster(t)
	if _, err := c.rawWorker("old", []string{"aheadloop.worker/v0"}); apiCode(err) != protocol.CodeUnsupported {
		t.Fatalf("unsupported protocol registered: %v", err)
	}
	if _, err := c.rawWorker("new", []string{"aheadloop.worker/v2", protocol.WorkerV1}); err != nil {
		t.Fatalf("negotiation failed: %v", err)
	}
	ws := c.srv.Pool().Workers()
	if len(ws) != 1 || ws[0].ID != "new" || ws[0].Protocol != protocol.WorkerV1 {
		t.Fatalf("workers: %+v", ws)
	}
	_ = time.Second
}

// network isolation alone does not make a check
// retry-eligible; without the explicit opt-in a lost generation ends the
// attempt (interrupted), and an ineligible opt-in is a configuration error.
func TestRetryNeedsExplicitEligibility(t *testing.T) {
	e, rw := rawSetup(t, cfgOf("pass", "in_flight", "")) // no network, no opt-in
	rid := submit(t, e, engine.SubmitInput{})
	a := rw.next()
	rw.start(a)
	e.c.addWorker("w1", "fake 1.0 linux/arm64", 2)
	r := wait(t, e.alice, rid)
	if cs := check(r, "t"); cs.Status != string(evidence.Interrupted) || !strings.Contains(cs.Reason, "retry is not") {
		t.Fatalf("lost without opt-in: %+v", cs)
	}
	if e.c.fakes["w1"].count("t") != 0 {
		t.Fatal("re-executed without the retry opt-in")
	}
	bad := strings.Replace(cfgOf("pass", "in_flight", "retry"), `"retry": "lost"`, `"retry": "lost", "network": "bridge"`, 1)
	ws := e.c.workspace(bad, nil)
	err := e.admin.Do(bg, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: ws, AllowWeakening: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "retry \"lost\" is not allowed") {
		t.Fatalf("ineligible retry opt-in accepted: %v", err)
	}
}
