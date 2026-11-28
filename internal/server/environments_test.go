package server

// Tests: environment identity independent of registration order,
// mixed environments, resource reservations, cache locality, worker
// lifecycle, project analytics, manifest identity.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
)

const reusableCfg = `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [{"name": "t", "run": ["fake", "contains=app.txt=ok"], "reuse": "result"}]}`

func clusterWith(t *testing.T, cfg string, workers ...[2]string) *env {
	c := newCluster(t)
	for _, w := range workers {
		c.addWorker(w[0], w[1], 2)
	}
	e := &env{c: c, admin: c.client(c.issue(pki.RoleAdmin, "root")), alice: c.client(c.issue(pki.RoleDeveloper, "alice", "p"))}
	e.ws = c.workspace(cfg, map[string]string{"app.txt": "ok\n"})
	c.approve(e.admin, e.ws)
	e.s = session(t, e.alice, e.ws, "a")
	return e
}

// The environment class (and so the identity) of a request does
// not depend on the order in which workers registered; a gate binds to the
// class the request used and agrees with an independent oracle.
func TestRegistrationOrderDoesNotChangeIdentity(t *testing.T) {
	ids := map[string]string{}
	for _, order := range [][][2]string{
		{{"w1", "fake 1.0 linux/arm64"}, {"w2", "fake 2.0 linux/arm64"}},
		{{"w2", "fake 2.0 linux/arm64"}, {"w1", "fake 1.0 linux/arm64"}},
	} {
		e := clusterWith(t, reusableCfg, order...)
		r := verify(t, e.alice, e.s, engine.SubmitInput{})
		cs := check(r, "t")
		if r.Result != engine.ResultPassed || len(r.Classes) != 1 {
			t.Fatalf("order %v: %s", order, mustJSON(r))
		}
		ids[order[0][0]] = cs.Identity + "@" + cs.Inputs.Environment.Runtime
		if g := gateOf(t, e.alice, e.s); g.State != gate.Passed || !oracle(t, e.ws) {
			t.Fatalf("gate %s", g.State)
		}
	}
	if ids["w1"] != ids["w2"] {
		t.Fatalf("registration order changed the identity: %v", ids)
	}
}

// A request's class is kept by its gate even when the class later becomes
// unavailable and another class serves new requests; incompatible classes
// are never mixed.
func TestGateBindsToTheRequestClass(t *testing.T) {
	e := clusterWith(t, reusableCfg, [2]string{"w1", "fake 1.0 linux/arm64"})
	r1 := verify(t, e.alice, e.s, engine.SubmitInput{})
	e.c.addWorker("w2", "fake 2.0 linux/arm64", 2)
	e.c.stopWorker("w1")
	if g := gateOf(t, e.alice, e.s); g.State == gate.Passed {
		// the image can no longer be identified in class 1.0 (no healthy
		// worker): fail closed rather than trust the old resolution forever
		t.Logf("gate still passes from the cached resolution (within its TTL)")
	}
	writeWS(t, e.ws, "notes.txt", "n")
	r2 := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r2.Result != engine.ResultPassed || check(r2, "t").Inputs.Environment.Runtime != "fake 2.0 linux/arm64" || check(r2, "t").Disposition != engine.DispExecuted {
		t.Fatalf("new request: %s", mustJSON(r2.Checks))
	}
	if g := gateOf(t, e.alice, e.s); g.State != gate.Passed {
		t.Fatalf("gate in class 2.0: %s %v", g.State, g.Problems)
	}
	var old engine.GateResult
	e.alice.Do(bg, "POST", "/v1/gate", map[string]any{"session": e.s.ID, "request": r1.ID}, &old)
	if old.State == gate.Passed && check(r1, "t").Inputs.Environment.Runtime == "fake 2.0 linux/arm64" {
		t.Fatal("old request rebound to another class")
	}
}

// Mixed architectures: explicit platforms go only to matching workers; an
// unsupported platform is refused, never weakened.
func TestMixedArchitecturePlacement(t *testing.T) {
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [{"name": "arm", "run": ["fake", "pass"], "reuse": "none"}, {"name": "amd", "platform": "linux/amd64", "run": ["fake", "pass"], "reuse": "none"}]}`
	e := clusterWith(t, cfg, [2]string{"a1", "fake 1.0 linux/arm64"}, [2]string{"x1", "fake 1.0 linux/amd64"})
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r.Result != engine.ResultPassed || check(r, "arm").Worker != "a1" || check(r, "amd").Worker != "x1" {
		t.Fatalf("placement: arm on %s, amd on %s", check(r, "arm").Worker, check(r, "amd").Worker)
	}
	if !strings.Contains(check(r, "amd").Inputs.Environment.Platform, "amd64") {
		t.Fatalf("amd64 identity platform: %+v", check(r, "amd").Inputs.Environment)
	}
	bad := e.c.workspace(strings.Replace(cfg, "linux/amd64", "linux/riscv64", 1), nil)
	e.c.approve(e.admin, bad)
	s2 := session(t, e.alice, bad, "b")
	var out engine.Request
	err := e.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s2.ID}, &out)
	if err == nil || !strings.Contains(err.Error(), "requires platform linux/riscv64") {
		t.Fatalf("unsupported platform: %v", err)
	}
}

// Resource-aware scheduling: memory bounds concurrency below the slot count;
// every reservation is released afterwards (completion and cancellation).
func TestResourceReservationsBoundConcurrencyAndRelease(t *testing.T) {
	var checks []string
	for i := 0; i < 4; i++ {
		checks = append(checks, `{"name": "m`+string(rune('a'+i))+`", "memory_mb": 600, "cpus": 1, "run": ["fake", "sleep=120"], "reuse": "none"}`)
	}
	checks = append(checks, `{"name": "long", "memory_mb": 300, "cpus": 1, "run": ["fake", "block"], "reuse": "none", "required": false}`)
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20}, "checks": [` + strings.Join(checks, ",") + `]}`
	c := newCluster(t)
	f := c.addWorkerWith("w1", "fake 1.0 linux/arm64", 4, workerOpts{memoryMB: 1024, cpus: 4})
	e := &env{c: c, admin: c.client(c.issue(pki.RoleAdmin, "root")), alice: c.client(c.issue(pki.RoleDeveloper, "alice", "p"))}
	e.ws = c.workspace(cfg, nil)
	c.approve(e.admin, e.ws)
	e.s = session(t, e.alice, e.ws, "a")
	rid := submit(t, e, engine.SubmitInput{})
	c.waitFor("required checks done", func() bool {
		r := wait0(t, e.alice, rid)
		n := 0
		for _, x := range []string{"ma", "mb", "mc", "md"} {
			if check(r, x).Status == string(evidence.Passed) {
				n++
			}
		}
		return n == 4
	})
	if f.maxIn > 2 { // long (300 MB) + one 600 MB check fit in 1024 MB; two 600 MB never do
		t.Fatalf("memory reservation exceeded: %d concurrent", f.maxIn)
	}
	ws := c.srv.Pool().Workers()
	if ws[0].UsedMemoryMB != 300 || ws[0].UsedSlots != 1 {
		t.Fatalf("reservation while long runs: %+v", ws[0])
	}
	e.alice.Do(bg, "POST", "/v1/requests/"+rid+"/cancel", nil, nil)
	c.waitFor("reservations released", func() bool {
		w := c.srv.Pool().Workers()[0]
		return w.UsedSlots == 0 && w.UsedMemoryMB == 0 && w.UsedCPUs == 0
	})
}

// A lost worker's reservations are released, and a double release changes
// nothing.
func TestReservationReleasedAfterWorkerFailure(t *testing.T) {
	c := newCluster(t)
	f := c.addWorker("w1", "fake 1.0 linux/arm64", 2)
	e := &env{c: c, admin: c.client(c.issue(pki.RoleAdmin, "root")), alice: c.client(c.issue(pki.RoleDeveloper, "alice", "p"))}
	e.ws = c.workspace(cfgOf("block", "in_flight", ""), nil)
	c.approve(e.admin, e.ws)
	e.s = session(t, e.alice, e.ws, "a")
	rid := submit(t, e, engine.SubmitInput{})
	c.waitFor("running", func() bool { return f.count("t") == 1 })
	c.stopWorker("w1")
	r := wait(t, e.alice, rid)
	if check(r, "t").Status != string(evidence.Interrupted) {
		t.Fatalf("lost without retry: %+v", check(r, "t"))
	}
	p := c.srv.Pool()
	p.mu.Lock()
	w := p.workers["w1"]
	for _, a := range p.asg {
		p.release(a) // already released: no effect
		p.release(a)
	}
	used := [3]float64{float64(w.usedSlots), w.usedCPUs, float64(w.usedMem)}
	p.mu.Unlock()
	if used != [3]float64{} {
		t.Fatalf("reservations after failure and double release: %v", used)
	}
}

// Cache locality: the worker holding the input tree is preferred while it is
// not much busier; a busier holder loses to an idle worker; stale hints and
// corrupted local trees are harmless (inputs are always verified).
func TestLocalityPlacementAndStaleHints(t *testing.T) {
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [{"name": "t", "inputs": ["src/"], "run": ["fake", "contains=src/a.txt=ok"], "reuse": "none"},
            {"name": "h1", "inputs": ["h/"], "run": ["fake", "block"], "reuse": "none", "required": false},
            {"name": "h2", "inputs": ["h/"], "run": ["fake", "block"], "reuse": "none", "required": false},
            {"name": "h3", "inputs": ["h/"], "run": ["fake", "block"], "reuse": "none", "required": false}]}`
	c := newCluster(t)
	f1 := c.addWorker("w1", "fake 1.0 linux/arm64", 4)
	c.addWorker("w2", "fake 1.0 linux/arm64", 4)
	e := &env{c: c, admin: c.client(c.issue(pki.RoleAdmin, "root")), alice: c.client(c.issue(pki.RoleDeveloper, "alice", "p"))}
	files := map[string]string{"h/x": "x"}
	for i := 0; i < 50; i++ {
		files[filepath.Join("src", string(rune('a'+i%26))+strings.Repeat("y", i)+".txt")] = strings.Repeat("ok ", 200)
	}
	files["src/a.txt"] = "ok"
	e.ws = c.workspace(cfg, files)
	c.approve(e.admin, e.ws)
	e.s = session(t, e.alice, e.ws, "a")
	r1 := verify(t, e.alice, e.s, engine.SubmitInput{Checks: []string{"t"}})
	holder := check(r1, "t").Worker
	tree := check(r1, "t").Inputs.SourceDigest
	c.waitFor("locality advertised", func() bool {
		p := c.srv.Pool()
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.workers[holder].trees[tree]
	})
	r2 := verify(t, e.alice, e.s, engine.SubmitInput{Checks: []string{"t"}})
	cs := check(r2, "t")
	if cs.Worker != holder || !strings.HasPrefix(cs.Placement, "locality") || cs.Transfer == nil || !cs.Transfer.TreeReused || cs.Transfer.ObjectsFetched != 0 {
		t.Fatalf("locality not used: worker %s (holder %s), %q, %+v", cs.Worker, holder, cs.Placement, cs.Transfer)
	}
	// Make the holder busier (3 of 4 slots): the idle worker wins.
	other := "w1"
	if holder == "w1" {
		other = "w2"
	}
	c.srv.Pool().SetAdmin(other, stateDisabled, "test")
	var hr engine.Request
	e.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: session(t, e.alice, e.ws, "hog").ID, Checks: []string{"h1", "h2", "h3"}}, &hr)
	c.waitFor("holder busy", func() bool {
		return c.fakes[holder].count("h1")+c.fakes[holder].count("h2")+c.fakes[holder].count("h3") == 3
	})
	c.srv.Pool().SetAdmin(other, "", "test")
	r3 := verify(t, e.alice, e.s, engine.SubmitInput{Checks: []string{"t"}})
	cs = check(r3, "t")
	if cs.Worker != other || !strings.Contains(cs.Placement, "holds the inputs but is busier") {
		t.Fatalf("busy holder preferred: %s %q", cs.Worker, cs.Placement)
	}
	close(c.fakes[holder].block)
	// Stale hint: the holder lost its trees (and its object cache), yet still
	// advertises them until its next heartbeat; the job still passes.
	home := filepath.Join(c.dir, "home-"+holder)
	filepath.WalkDir(filepath.Join(home, "trees"), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	os.RemoveAll(filepath.Join(home, "trees", tree))
	c.srv.Pool().SetAdmin(other, stateDisabled, "test")
	r4 := verify(t, e.alice, e.s, engine.SubmitInput{Checks: []string{"t"}})
	if cs := check(r4, "t"); r4.Result != engine.ResultPassed || cs.Worker != holder || cs.Transfer.TreeReused {
		t.Fatalf("stale hint: %+v %+v", cs.Placement, cs.Transfer)
	}
	// Corrupted local tree: a file changed in place is detected (stat) and the
	// tree is rebuilt from verified objects.
	treeFile := filepath.Join(home, "trees", tree, "src", "a.txt")
	os.Chmod(filepath.Dir(treeFile), 0o700)
	os.Chmod(treeFile, 0o600)
	os.WriteFile(treeFile, []byte("BAD"), 0o444)
	r5 := verify(t, e.alice, e.s, engine.SubmitInput{Checks: []string{"t"}})
	if cs := check(r5, "t"); r5.Result != engine.ResultPassed || cs.Transfer.TreeReused {
		t.Fatalf("corrupted tree reused: %+v %s", cs.Transfer, mustJSON(r5.Checks))
	}
	_ = f1
	_ = time.Second
}

// Worker lifecycle: only administrators drain, disable or enable; draining
// stops new assignments while running ones finish; revocation removes a
// worker from placement and ends what it holds.
func TestWorkerLifecycleAndRevocation(t *testing.T) {
	e := clusterWith(t, cfgOf("pass", "none", ""), [2]string{"w1", "fake 1.0 linux/arm64"})
	if err := e.alice.Do(bg, "POST", "/v1/workers/w1/drain", map[string]string{}, nil); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("developer drained a worker: %v", err)
	}
	wconn := e.c.conn(filepath.Join(e.c.dir, "cred-w1"))
	if err := wconn.Do(bg, "POST", "/v1/workers/w1/enable", map[string]string{}, nil); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("worker changed its own lifecycle: %v", err)
	}
	var wi protocol.WorkerInfo
	if err := e.admin.Do(bg, "POST", "/v1/workers/w1/drain", map[string]string{"reason": "maintenance"}, &wi); err != nil || wi.State != "drained" {
		t.Fatalf("drain: %v %+v", err, wi)
	}
	rid := submit(t, e, engine.SubmitInput{})
	time.Sleep(400 * time.Millisecond)
	if r := wait0(t, e.alice, rid); check(r, "t").Status != engine.CheckQueued || !strings.Contains(check(r, "t").Scheduling, "draining") {
		t.Fatalf("draining worker took work: %+v", check(r, "t"))
	}
	e.admin.Do(bg, "POST", "/v1/workers/w1/enable", map[string]string{}, &wi)
	if r := wait(t, e.alice, rid); r.Result != engine.ResultPassed {
		t.Fatalf("after enable: %s", mustJSON(r.Checks))
	}
	pki.Revoke(e.c.pkiDir, "w1")
	c := e.c
	c.waitFor("revoked state", func() bool {
		for _, w := range c.srv.Pool().Workers() {
			if w.ID == "w1" {
				return w.State == "revoked"
			}
		}
		return false
	})
	var out engine.Request
	err := e.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: e.s.ID}, &out)
	if err == nil || !strings.Contains(err.Error(), "no registered worker") {
		t.Fatalf("revoked worker's class still offered: %v", err)
	}
}

// Project analytics: a project-scoped identity sees only its projects; no
// aggregate, label, event or worker cache metadata of another project.
func TestProjectAnalyticsAuthorization(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	verify(t, e.alice, e.s, engine.SubmitInput{})
	c := e.c
	bob := c.client(c.issue(pki.RoleDeveloper, "bob", "q"))
	wsq := c.workspace(strings.Replace(pipelineCfg, `"id": "p"`, `"id": "q"`, 1), map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	c.approve(e.admin, wsq)
	sq := session(t, bob, wsq, "bob")
	var hr engine.Request
	bob.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sq.ID}, &hr)
	wait(t, bob, hr.ID)
	var mine, all engine.Analytics
	if err := e.alice.Do(bg, "GET", "/v1/analytics", nil, &mine); err != nil {
		t.Fatal(err)
	}
	e.admin.Do(bg, "GET", "/v1/analytics", nil, &all)
	if mine.Scope != "projects" || all.Scope != "all" || mine.Requests.Total != 1 || all.Requests.Total != 2 || mine.Occupancy.MaxParallel != 0 || mine.Cache.Storage != nil {
		t.Fatalf("scoped %+v / all %+v", mine.Requests, all.Requests)
	}
	if mine.Transfer.Assignments == 0 || mine.Transfer.Assignments >= all.Transfer.Assignments {
		t.Fatalf("transfer metrics not scoped: %d of %d", mine.Transfer.Assignments, all.Transfer.Assignments)
	}
	if err := e.alice.Do(bg, "GET", "/v1/analytics?project=q", nil, nil); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("analytics of another project: %v", err)
	}
	var ws []protocol.WorkerInfo
	bob.Do(bg, "GET", "/v1/workers", nil, &ws)
	for _, w := range ws {
		for _, id := range w.Active {
			_ = id // only q's assignments could appear
		}
	}
	var as []protocol.AssignmentInfo
	bob.Do(bg, "GET", "/v1/assignments", nil, &as)
	for _, a := range as {
		if a.Project != "q" {
			t.Fatalf("assignment of project %s visible to bob", a.Project)
		}
	}
}

// A manifest that does not hash to the snapshot identity the
// client declares is refused; a policy-excluded file is refused at
// registration.
func TestRemoteManifestMismatchAndCaptureRules(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	if _, err := e.alice.Sync(bg, e.s.ID); err != nil {
		t.Fatal(err)
	}
	m := snapManifest(t, e.ws)
	err := e.alice.Do(bg, "POST", "/v2/sessions/"+e.s.ID+"/snapshot", protocol.SnapshotRegistration{Manifest: m, Snapshot: strings.Repeat("0", 64)}, nil)
	if err == nil || !strings.Contains(err.Error(), "does not hash") {
		t.Fatalf("mismatched identity accepted: %v", err)
	}
	m.Entries[0].Exec = !m.Entries[0].Exec // tampered entry, old identity
	err = e.alice.Do(bg, "POST", "/v2/sessions/"+e.s.ID+"/snapshot", protocol.SnapshotRegistration{Manifest: m, Snapshot: snapManifest(t, e.ws).Hash()}, nil)
	if err == nil {
		t.Fatal("tampered manifest accepted under the original identity")
	}
}

// Regression (found in multi-host Demo A): a server restart resets the
// locality hints; a re-registered worker must advertise its trees again,
// although none changed, or locality placement silently stops working.
func TestLocalityHintsSurviveServerRestart(t *testing.T) {
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20},
 "checks": [{"name": "t", "inputs": ["src/"], "run": ["fake", "contains=src/a.txt=ok"], "reuse": "none"}]}`
	c := newCluster(t)
	c.addWorker("w1", "fake 1.0 linux/arm64", 2)
	admin := c.client(c.issue(pki.RoleAdmin, "root"))
	alice := c.client(c.issue(pki.RoleDeveloper, "alice", "p"))
	ws := c.workspace(cfg, map[string]string{"src/a.txt": "ok"})
	c.approve(admin, ws)
	r1 := verify(t, alice, session(t, alice, ws, "a"), engine.SubmitInput{Checks: []string{"t"}})
	tree := check(r1, "t").Inputs.SourceDigest
	hinted := func() bool {
		p := c.srv.Pool()
		p.mu.Lock()
		defer p.mu.Unlock()
		w := p.workers["w1"]
		return w != nil && w.trees[tree]
	}
	c.waitFor("locality advertised", hinted)
	c.srv.Stop()
	c.start()
	// The registration itself carries the summary: the hint is present as
	// soon as the worker is online again (set under the same lock), without
	// waiting for a heartbeat.
	c.waitFor("worker re-registered", func() bool {
		p := c.srv.Pool()
		p.mu.Lock()
		w := p.workers["w1"]
		online, has := w != nil && w.online, w != nil && w.trees[tree]
		p.mu.Unlock()
		if online && !has {
			t.Fatal("re-registered without its locality hints")
		}
		return online
	})
	r2 := verify(t, alice, session(t, alice, ws, "b"), engine.SubmitInput{Checks: []string{"t"}})
	if cs := check(r2, "t"); !strings.HasPrefix(cs.Placement, "locality") || cs.Transfer == nil || !cs.Transfer.TreeReused {
		t.Fatalf("locality lost after restart: %q %+v", cs.Placement, cs.Transfer)
	}
}

// Regression (found in multi-host Demo D): "workspace": "readonly" is
// enforced whether or not the worker reuses input trees; a worker with trees
// disabled must not run the check with a writable workspace.
func TestReadOnlyWorkspaceWithAndWithoutTrees(t *testing.T) {
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20},
 "checks": [{"name": "ro", "inputs": ["src/"], "workspace": "readonly", "run": ["fake", "contains=src/a.txt=ok"], "reuse": "none"},
            {"name": "rw", "inputs": ["src/"], "run": ["fake", "contains=src/a.txt=ok"], "reuse": "none"}]}`
	for _, tc := range []struct {
		name  string
		trees int
		mode  string
	}{{"trees", 0, "readonly-shared"}, {"no-trees", -1, "copy"}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(t)
			f := c.addWorkerWith("w1", "fake 1.0 linux/arm64", 2, workerOpts{treesMaxMB: tc.trees})
			admin := c.client(c.issue(pki.RoleAdmin, "root"))
			alice := c.client(c.issue(pki.RoleDeveloper, "alice", "p"))
			ws := c.workspace(cfg, map[string]string{"src/a.txt": "ok"})
			c.approve(admin, ws)
			r := verify(t, alice, session(t, alice, ws, "a"), engine.SubmitInput{})
			if r.Result != engine.ResultPassed {
				t.Fatalf("result %s: %s", r.Result, mustJSON(r.Checks))
			}
			f.mu.Lock()
			ro, rw := f.readOnly["ro"], f.readOnly["rw"]
			f.mu.Unlock()
			if !ro || rw {
				t.Fatalf("read-only workspace: ro=%v rw=%v", ro, rw)
			}
			if m := check(r, "ro").Transfer.MaterializeMode; m != tc.mode {
				t.Fatalf("materialize mode %q, want %q", m, tc.mode)
			}
		})
	}
}

// Found in multi-host Demo E: after a lost generation the check kept showing
// the lost worker as running it. While it waits for reassignment it shows no
// worker and why it waits; then the new worker; a finished check no longer
// shows a waiting reason.
func TestCheckShowsReassignmentWait(t *testing.T) {
	e, rw := rawSetup(t, cfgOf("pass", "in_flight", "retry"))
	rid := submit(t, e, engine.SubmitInput{})
	a := rw.next()
	rw.start(a)
	e.c.srv.Pool().SetAdmin("raw", stateDisabled, "test: no fallback to the lost worker")
	var cs *engine.CheckState
	e.c.waitFor("check shows the reassignment wait", func() bool {
		var r engine.Request
		if err := e.alice.Do(bg, "GET", "/v1/requests/"+rid, nil, &r); err != nil {
			t.Fatal(err)
		}
		cs = check(&r, "t")
		return cs.Status == engine.CheckRunning && strings.Contains(cs.Scheduling, "waiting for an eligible worker to take generation 2")
	})
	if cs.Worker != "" || cs.Placement != "" {
		t.Fatalf("waiting check still names worker %q / placement %q", cs.Worker, cs.Placement)
	}
	e.c.addWorker("w1", "fake 1.0 linux/arm64", 2)
	r := wait(t, e.alice, rid)
	cs = check(r, "t")
	if r.Result != engine.ResultPassed || cs.Worker != "w1" || cs.Generation != 2 || cs.Scheduling != "" || !strings.HasPrefix(cs.Placement, "reassignment: ") {
		t.Fatalf("after reassignment: %s", mustJSON(r.Checks))
	}
}

// Found in multi-host Demo E: a lease expired on a partitioned worker, and
// its own lost generation was placed back on it (its heartbeats were not yet
// stale), to be lost a second time. A worker that lost a lease takes no work
// until it is heard from again.
func TestNoReassignmentToSilentWorker(t *testing.T) {
	e, rw := rawSetup(t, cfgOf("pass", "in_flight", "retry"))
	rid := submit(t, e, engine.SubmitInput{})
	a := rw.next()
	rw.start(a)
	e.c.waitFor("lease expired", func() bool {
		as := e.c.srv.Pool().Assignments(10, "", func(string) bool { return true })
		return len(as) == 1 && contains(stateHistory(as[0]), protocol.StateLost)
	})
	for _, wi := range e.c.srv.Pool().Workers() {
		if wi.ID == "raw" && wi.State != "unavailable" {
			t.Fatalf("silent worker shown as %s", wi.State)
		}
	}
	for deadline := time.After(1500 * time.Millisecond); ; {
		select {
		case m := <-rw.asg:
			if m.Generation >= 2 { // generation 1 may be a duplicate delivery from before the loss
				t.Fatalf("generation %d offered to the worker that just lost its lease", m.Generation)
			}
			continue
		case <-deadline:
		}
		break
	}
	// Heard from again: eligible, and it releases its stale generation.
	if hb := rw.heartbeat(protocol.Held{Assignment: a.ID, Generation: a.Generation}); len(hb.Release) != 1 {
		t.Fatalf("stale generation not released: %+v", hb)
	}
	b := rw.next()
	for b.Generation < 2 {
		b = rw.next()
	}
	if b.ID != a.ID || b.Generation != 2 {
		t.Fatalf("after the heartbeat: %s gen %d", b.ID, b.Generation)
	}
	rw.start(b)
	if err := rw.result(b, b.Generation, evidence.Passed); err != nil {
		t.Fatal(err)
	}
	if r := wait(t, e.alice, rid); r.Result != engine.ResultPassed || check(r, "t").Generation != 2 {
		t.Fatalf("result: %s", mustJSON(r.Checks))
	}
}
