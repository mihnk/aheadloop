package server

// Content transfer integrity, artifacts across workers, images,
// compatibility, capacity, scheduling, reuse and gate correctness.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/remote"
)

func hexsha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// Corrupted uploaded object, unknown objects in a manifest, corrupted
// stored object at download.
func TestCorruptedUploadAndDownloadFailClosed(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	body := []byte("real content")
	wrong := hexsha([]byte("other content"))
	err := e.alice.Put(bg, "/v2/objects/"+wrong+"?session="+e.s.ID, bytes.NewReader(body), int64(len(body)))
	if apiCode(err) != protocol.CodeMismatch {
		t.Fatalf("mismatched upload: %v", err)
	}
	if e.c.srv.snaps.Objects().Has(wrong) || e.c.srv.snaps.Objects().Has(hexsha(body)) {
		t.Fatal("a mismatched upload was published")
	}
	// A manifest naming content that was never uploaded.
	m := snapManifest(t, e.ws)
	m.Entries[0].Digest = hexsha([]byte("never uploaded"))
	if err := e.alice.Do(bg, "POST", "/v2/sessions/"+e.s.ID+"/snapshot", protocol.SnapshotRegistration{Manifest: m, Snapshot: m.Hash()}, nil); err == nil {
		t.Fatal("manifest with unknown content registered")
	}
	// A malformed manifest (path traversal).
	m = snapManifest(t, e.ws)
	m.Entries[0].Path = "../escape"
	if err := e.alice.Do(bg, "POST", "/v2/sessions/"+e.s.ID+"/snapshot", protocol.SnapshotRegistration{Manifest: m, Snapshot: m.Hash()}, nil); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("traversal manifest: %v", err)
	}
	// Corrupt the stored copy of app.txt on the server: the worker's
	// download fails verification and the check errors (fail closed).
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r.Result != engine.ResultPassed {
		t.Fatal(mustJSON(r.Checks))
	}
	writeWS(t, e.ws, "app.txt", "ok, changed\n")
	st, err := e.alice.Sync(bg, e.s.ID)
	if err != nil {
		t.Fatal(err)
	}
	d := hexsha([]byte("ok, changed\n"))
	obj := filepath.Join(e.c.srv.snaps.Objects().Dir(), "objects", "sha256", d[:2], d)
	os.Chmod(obj, 0o644)
	if err := os.WriteFile(obj, []byte("ok, CHANGED\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	r2 := verify(t, e.alice, e.s, engine.SubmitInput{Snapshot: st.Snapshot})
	if r2.Result == engine.ResultPassed || check(r2, "lint").Status != string(evidence.Errored) {
		t.Fatalf("corrupted object: %s", mustJSON(r2.Checks))
	}
	if g := gateOf(t, e.alice, e.s); g.State == gate.Passed {
		t.Fatal("gate passed with corrupted inputs")
	}
}

// Missing artifact content: the consumer errors, never runs on partial input.
func TestMissingArtifactContentFailsConsumer(t *testing.T) {
	cfg := strings.Replace(pipelineCfg, `"run": ["fake", "artifact=/artifacts/app=ok"], "reuse": "result"`, `"run": ["fake", "artifact=/artifacts/app=okbin"], "reuse": "in_flight"`, 1)
	cfg = strings.Replace(cfg, `"copy=app.txt=out/app"`, `"write=out/app=okbin"`, 1)
	e := setup(t, cfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r.Result != engine.ResultPassed {
		t.Fatal(mustJSON(r.Checks))
	}
	d := hexsha([]byte("okbin")) // the artifact's single file (not in the workspace)
	os.Remove(filepath.Join(e.c.srv.snaps.Objects().Dir(), "objects", "sha256", d[:2], d))
	r2 := verify(t, e.alice, e.s, engine.SubmitInput{})
	cs := check(r2, "test")
	if r2.Result == engine.ResultPassed || cs.Status != string(evidence.Errored) || !strings.Contains(cs.Reason, "inputs unavailable") {
		t.Fatalf("missing artifact content: %+v", cs)
	}
}

// Incompatible platform and insufficient resources are rejected, never
// silently weakened.
func TestIncompatibleRequirementsAreRejected(t *testing.T) {
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [
  {"name": "amd", "image": "amd64only:1", "run": ["fake", "pass"]},
  {"name": "huge", "memory_mb": 99999, "run": ["fake", "pass"]},
  {"name": "ok", "run": ["fake", "pass"]}
 ]}`
	e := setup(t, cfg, nil)
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	for _, n := range []string{"amd", "huge"} {
		if cs := check(r, n); cs.Status != string(evidence.Errored) || !strings.Contains(cs.Reason, "no registered worker can run this check") {
			t.Fatalf("%s: %+v", n, cs)
		}
	}
	if check(r, "ok").Status != string(evidence.Passed) || e.c.fakes["w1"].count("amd")+e.c.fakes["w2"].count("amd")+e.c.fakes["w1"].count("huge")+e.c.fakes["w2"].count("huge") != 0 {
		t.Fatal("an incompatible check ran")
	}
}

// Bounded worker concurrency and capacity waits.
func TestWorkerSlotsBoundConcurrency(t *testing.T) {
	var checks []string
	for i := 0; i < 6; i++ {
		checks = append(checks, `{"name": "c`+string(rune('a'+i))+`", "run": ["fake", "sleep=150"], "reuse": "none"}`)
	}
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256}, "checks": [` + strings.Join(checks, ",") + `]}`
	c := newCluster(t)
	f1 := c.addWorker("w1", "fake 1.0 linux/arm64", 1)
	f2 := c.addWorker("w2", "fake 1.0 linux/arm64", 2)
	e := &env{c: c, admin: c.client(c.issue(pki.RoleAdmin, "root")), alice: c.client(c.issue(pki.RoleDeveloper, "alice", "p"))}
	e.ws = c.workspace(cfg, nil)
	c.approve(e.admin, e.ws)
	e.s = session(t, e.alice, e.ws, "a")
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r.Result != engine.ResultPassed {
		t.Fatal(mustJSON(r.Checks))
	}
	if f1.maxIn > 1 || f2.maxIn > 2 || f1.maxIn+f2.maxIn < 2 {
		t.Fatalf("concurrency: w1 %d (1 slot), w2 %d (2 slots)", f1.maxIn, f2.maxIn)
	}
	var sv engine.SchedulerView
	e.alice.Do(bg, "GET", "/v1/scheduler", nil, &sv)
	for _, d := range sv.Decisions {
		if d.Worker == "" {
			t.Fatalf("decision without a worker: %+v", d)
		}
	}
}

// Global agent-aware scheduling: a blocked agent's work goes first when a
// slot frees.
func TestAgentAwareSchedulingAcrossWorkers(t *testing.T) {
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [{"name": "hog", "run": ["fake", "block"], "reuse": "none", "required": false},
            {"name": "bg1", "run": ["fake", "sleep=50"], "reuse": "none"}, {"name": "bg2", "run": ["fake", "sleep=50"], "reuse": "none"},
            {"name": "urgent", "inputs": ["u.txt"], "run": ["fake", "sleep=50"], "reuse": "none"}]}`
	c := newCluster(t)
	f := c.addWorker("w1", "fake 1.0 linux/arm64", 1)
	admin := c.client(c.issue(pki.RoleAdmin, "root"))
	alice := c.client(c.issue(pki.RoleDeveloper, "alice", "p"))
	bob := c.client(c.issue(pki.RoleDeveloper, "bob", "p"))
	ws := c.workspace(cfg, map[string]string{"u.txt": "u"})
	c.approve(admin, ws)
	sa, sb := session(t, alice, ws, "background"), session(t, bob, ws, "blocked")
	var ra engine.Request
	alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sa.ID, Checks: []string{"hog", "bg1", "bg2"}}, &ra)
	c.waitFor("hog running", func() bool { return f.count("hog") == 1 })
	var rb engine.Request
	if err := bob.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sb.ID, Checks: []string{"urgent"}}, &rb); err != nil {
		t.Fatal(err)
	}
	go bob.Do(bg, "POST", "/v1/requests/"+rb.ID+"/wait", map[string]any{"timeout_seconds": 20}, nil) // bob's agent blocks
	time.Sleep(300 * time.Millisecond)
	close(f.block)
	wait(t, bob, rb.ID)
	wait(t, alice, ra.ID)
	var sv engine.SchedulerView
	admin.Do(bg, "GET", "/v1/scheduler", nil, &sv)
	var order []string
	for i := len(sv.Decisions) - 1; i >= 0; i-- {
		order = append(order, sv.Decisions[i].Check)
	}
	if len(order) < 2 || order[0] != "hog" || order[1] != "urgent" {
		t.Fatalf("dispatch order %v: the blocked agent's check should run first", order)
	}
}

// Repeated non-cacheable requests execute independently.
func TestRepeatedNonCacheableRequestsAreIndependent(t *testing.T) {
	e := setup(t, cfgOf("pass", "none", ""), nil)
	r1 := verify(t, e.alice, e.s, engine.SubmitInput{})
	r2 := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r1.Result != engine.ResultPassed || r2.Result != engine.ResultPassed || check(r1, "t").EvidenceID == check(r2, "t").EvidenceID {
		t.Fatalf("non-cacheable results shared: %s %s", check(r1, "t").EvidenceID, check(r2, "t").EvidenceID)
	}
	if n := e.c.fakes["w1"].count("t") + e.c.fakes["w2"].count("t"); n != 2 {
		t.Fatalf("%d executions for two non-cacheable requests", n)
	}
}

// An old snapshot that passed never satisfies the gate of the current,
// failing workspace.
func TestOldSnapshotNeverPassesCurrentGate(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	r1 := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r1.Result != engine.ResultPassed {
		t.Fatal(mustJSON(r1.Checks))
	}
	writeWS(t, e.ws, "app.txt", "bad\n")
	if g := gateOf(t, e.alice, e.s); g.State == gate.Passed || g.Snapshot == r1.Snapshot {
		t.Fatalf("current (unverified, failing) workspace gate: %s on %s", g.State, g.Snapshot)
	}
	verify(t, e.alice, e.s, engine.SubmitInput{})
	if g := gateOf(t, e.alice, e.s); g.State != gate.Failed || oracle(t, e.ws) {
		t.Fatalf("gate: %s, oracle %v", g.State, oracle(t, e.ws))
	}
	var old engine.GateResult
	e.alice.Do(bg, "POST", "/v1/gate", map[string]any{"session": e.s.ID, "request": r1.ID}, &old)
	if old.State != gate.Passed || old.Snapshot != r1.Snapshot {
		t.Fatalf("the old request's own gate: %s", old.State)
	}
}

// Results are not reused across incompatible environments (another
// container runtime class).
func TestNoReuseAcrossEnvironmentClasses(t *testing.T) {
	e := setup(t, cfgOf("pass", "result", ""), nil)
	if r := verify(t, e.alice, e.s, engine.SubmitInput{}); r.Result != engine.ResultPassed {
		t.Fatal(mustJSON(r.Checks))
	}
	e.c.stopWorker("w1")
	e.c.stopWorker("w2")
	f3 := e.c.addWorker("w3", "fake 2.0 linux/arm64", 2)
	e.c.waitFor("old workers unhealthy", func() bool {
		for _, w := range e.c.srv.Pool().Workers() {
			if (w.ID == "w1" || w.ID == "w2") && w.State == "healthy" {
				return false
			}
		}
		return true
	})
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	cs := check(r, "t")
	if cs.Disposition != engine.DispExecuted || f3.count("t") != 1 || cs.Inputs.Environment.Runtime != "fake 2.0 linux/arm64" {
		t.Fatalf("reused across environments: %s on %s", cs.Disposition, cs.Inputs.Environment.Runtime)
	}
}

// Garbage collection during transfers never removes content in flight.
func TestCollectionDuringTransfer(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	for i := 0; i < 40; i++ {
		writeWS(t, e.ws, filepath.Join("data", string(rune('a'+i%26))+strings.Repeat("x", i)+".txt"), strings.Repeat("data", 1000+i))
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				e.c.srv.collectNow()
			}
		}
	}()
	for i := 0; i < 5; i++ {
		writeWS(t, e.ws, "notes.txt", "round "+string(rune('0'+i)))
		if r := verify(t, e.alice, e.s, engine.SubmitInput{}); r.Result != engine.ResultPassed {
			close(stop)
			t.Fatalf("round %d under collection: %s", i, mustJSON(r.Checks))
		}
	}
	close(stop)
	wg.Wait()
}

// The object store's hard limit refuses uploads (capacity error).
func TestObjectStoreCapacityRefusesUploads(t *testing.T) {
	c := newCluster(t)
	c.stop()
	c.cfg.ObjectsMaxMB = 1
	c.cfg.Listen = "127.0.0.1:0"
	c.start()
	c.addWorker("w1", "fake 1.0 linux/arm64", 1)
	admin, alice := c.client(c.issue(pki.RoleAdmin, "root")), c.client(c.issue(pki.RoleDeveloper, "alice", "p"))
	ws := c.workspace(cfgOf("pass", "in_flight", ""), map[string]string{"big.bin": strings.Repeat("z", 3<<20)})
	c.approve(admin, ws)
	s := session(t, alice, ws, "a")
	_, err := alice.Sync(bg, s.ID)
	if apiCode(err) != protocol.CodeCapacity {
		t.Fatalf("over the object store limit: %v", err)
	}
}

// Image build on one worker, consumption on another through the verified
// portable archive.
func TestImageBuildConsumedOnAnotherWorker(t *testing.T) {
	cfg := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [{"name": "hog", "memory_mb": 3000, "run": ["fake", "block"], "reuse": "none", "required": false},
            {"name": "image", "kind": "image", "build": {"context": "app"}},
            {"name": "smoke", "image_from": "image", "run": ["fake", "pass"], "reuse": "none"}]}`
	c := newCluster(t)
	f1 := c.addWorkerWith("w1", "fake 1.0 linux/arm64", 2, workerOpts{memoryMB: 4096})
	f2 := c.addWorkerWith("w2", "fake 1.0 linux/arm64", 2, workerOpts{memoryMB: 2048, noBuilder: true})
	admin, alice := c.client(c.issue(pki.RoleAdmin, "root")), c.client(c.issue(pki.RoleDeveloper, "alice", "p"))
	ws := c.workspace(cfg, map[string]string{"app/Dockerfile": "FROM scratch\n"})
	c.approve(admin, ws)
	s := session(t, alice, ws, "a")
	var r engine.Request
	alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, &r)
	c.waitFor("smoke done", func() bool {
		x := wait0(t, alice, r.ID)
		return check(x, "smoke").Status == string(evidence.Passed) || check(x, "smoke").Status == string(evidence.Errored) || check(x, "smoke").Status == "failed"
	})
	close(f1.block)
	x := wait(t, alice, r.ID)
	img, smoke := check(x, "image"), check(x, "smoke")
	if img.Worker != "w1" || smoke.Worker != "w2" || smoke.Status != string(evidence.Passed) || f2.count("smoke") != 1 {
		t.Fatalf("image on %s, smoke on %s (%s): %s", img.Worker, smoke.Worker, smoke.Status, smoke.Reason)
	}
	if len(img.Outputs) != 1 || smoke.ImageID != img.Outputs[0].Digest {
		t.Fatalf("consumer identity does not name the image: %s vs %+v", smoke.ImageID, img.Outputs)
	}
	var d engine.ArtifactDetail
	alice.Do(bg, "GET", "/v1/artifacts/"+img.Outputs[0].Artifact, nil, &d)
	if d.TransferObject == "" || d.Worker != "w1" || d.ImageIdentity == nil || d.ImageIdentity.Kind != "oci-manifest" {
		t.Fatalf("image artifact record: %+v", d.ArtifactRecord)
	}
}

func wait0(t *testing.T, cl *remote.Client, id string) *engine.Request {
	t.Helper()
	var r engine.Request
	cl.Do(bg, "GET", "/v1/requests/"+id, nil, &r)
	return &r
}
