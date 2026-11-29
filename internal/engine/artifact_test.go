package engine

// Tests: artifacts (produce, consume, identity, reuse, integrity),
// image builds, storage limits and the snapshot lifecycle (fake executor;
// real Docker in test/e2e/artifacts_test.go).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/storage"
)

// pipeline: deps (network, lockfile; executes on every request since) -> build (consumes deps, publishes bin) -> test (consumes bin),
// both reusable.
const pipeline = `{"version": 2, "project": {"id": "pipe"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [
  {"name": "deps", "kind": "dependencies", "network": "bridge", "inputs": ["lock.txt", "notes.txt"], "reuse": "in_flight",
   "run": ["fake", "copy=lock.txt=deps/lock.txt"], "outputs": [{"name": "deps", "path": "deps/"}]},
  {"name": "build", "uses": [{"artifact": "deps.deps", "path": "deps/"}], "reuse": "result", "inputs": ["main.txt"],
   "run": ["fake", "contains=main.txt=ok", "artifact=/workspace/deps/lock.txt=v", "write=out/bin=okbin"], "outputs": [{"name": "bin", "path": "out/bin"}]},
  {"name": "test", "uses": [{"artifact": "build.bin", "path": "/artifacts/bin"}], "reuse": "result", "inputs": ["main.txt"],
   "run": ["fake", "artifact=/artifacts/bin=okbin"]}
 ]}`

func (h *harness) pipe(cfg string) (string, *Session) {
	ws := h.workspace(cfg, "ok")
	writeFile(h.t, ws, "lock.txt", "v1")
	writeFile(h.t, ws, "notes.txt", "n1")
	return ws, h.session(ws, "a")
}

func outputDigest(r *Request, check string) string {
	if o := r.check(check).Outputs; len(o) > 0 {
		return o[0].Digest
	}
	return ""
}

func TestArtifactPipelineProducesConsumesAndReuses(t *testing.T) {
	h := newHarness(t, nil)
	ws, s := h.pipe(pipeline)
	r1 := h.submit(s, SubmitInput{})
	if r1.Result != ResultPassed {
		t.Fatalf("pipeline: %+v", r1.Checks)
	}
	for _, c := range []string{"deps", "build"} {
		if outputDigest(r1, c) == "" || len(r1.check(c).Outputs) != 1 {
			t.Fatalf("%s published no artifact", c)
		}
	}
	if cs := r1.check("test"); len(cs.Consumes) != 1 || cs.Consumes[0].Digest != outputDigest(r1, "build") || cs.Inputs.Artifacts["/artifacts/bin"] != outputDigest(r1, "build") {
		t.Fatalf("consumer identity does not name the artifact: %+v %+v", cs.Consumes, cs.Inputs.Artifacts)
	}
	g := h.gate(s, gate.Passed)
	agree(t, g, ws)
	// Identical inputs: network preparation executes again (
	// A) and publishes identical bytes; its consumers are reused.
	before := h.f.count("build")
	r2 := h.submit(s, SubmitInput{})
	if disp(r2, "deps") != DispExecuted || outputDigest(r2, "deps") != outputDigest(r1, "deps") {
		t.Fatalf("network preparation must execute again: %s", disp(r2, "deps"))
	}
	for _, c := range []string{"build", "test"} {
		if disp(r2, c) != DispReused {
			t.Fatalf("%s not reused: %s %+v", c, disp(r2, c), r2.check(c).Cache)
		}
	}
	if h.f.count("build") != before {
		t.Fatal("reused producer executed")
	}
	// Producer inputs change, artifact identical: the producer executes, its
	// consumers are reused (identity by content).
	writeFile(t, ws, "notes.txt", "n2")
	r3 := h.submit(s, SubmitInput{})
	if disp(r3, "deps") != DispExecuted || outputDigest(r3, "deps") != outputDigest(r1, "deps") || disp(r3, "build") != DispReused {
		t.Fatalf("early cutoff: deps=%s build=%s", disp(r3, "deps"), disp(r3, "build"))
	}
	// Artifact content changes: dependants are invalidated, naming the artifact.
	writeFile(t, ws, "lock.txt", "v2")
	r4 := h.submit(s, SubmitInput{})
	if disp(r4, "deps") != DispExecuted || disp(r4, "build") != DispExecuted || !strings.Contains(r4.check("build").Cache.Reason, "artifact at /workspace/deps") {
		t.Fatalf("changed artifact: build=%s %+v", disp(r4, "build"), r4.check("build").Cache)
	}
	if disp(r4, "test") != DispReused { // build produced the same bin (main.txt unchanged)
		t.Fatalf("test should be reused for an identical bin: %s", disp(r4, "test"))
	}
	agree(t, h.gate(s, gate.Passed), ws)
	// Restart: records and reuse survive.
	h.shutdown()
	h.e = h.open(nil)
	r5 := h.submit(s, SubmitInput{})
	if disp(r5, "build") != DispReused || disp(r5, "test") != DispReused {
		t.Fatalf("after restart: build=%s test=%s", disp(r5, "build"), disp(r5, "test"))
	}
	arts := h.e.Artifacts(ArtifactFilter{Project: "pipe"})
	if len(arts) < 3 {
		t.Fatalf("artifact records: %d", len(arts))
	}
	d, err := h.e.Artifact(r1.check("build").Outputs[0].Artifact)
	if err != nil || !d.Present || len(d.Entries) != 1 || len(d.Consumers) == 0 || d.Check != "build" || d.Evidence == "" || d.Policy == "" {
		t.Fatalf("artifact detail: %+v %v", d, err)
	}
}

// Missing, failed, cancelled producers: consumers never run on untrusted input.
func TestMissingFailedAndCancelledProducers(t *testing.T) {
	h := newHarness(t, nil)
	missing := strings.Replace(pipeline, `"write=out/bin=okbin"`, `"pass"`, 1)
	_, s := h.pipe(missing)
	r := h.submit(s, SubmitInput{})
	if st := r.check("build"); st.Status != "error" || !strings.Contains(st.Reason, "declared output was not produced") {
		t.Fatalf("missing output: %+v", st)
	}
	if r.check("test").Status != "skipped" || len(r.check("build").Outputs) != 0 {
		t.Fatal("consumer of a missing artifact ran")
	}
	h.gate(s, gate.Unknown)

	failing := strings.Replace(pipeline, `"contains=main.txt=ok"`, `"fail"`, 1)
	_, s2 := h.pipe(strings.Replace(failing, `"pipe"`, `"pipe2"`, 1))
	r2 := h.submit(s2, SubmitInput{})
	if r2.check("build").Status != "failed" || r2.check("test").Status != "skipped" {
		t.Fatalf("failed producer: %+v", r2.Checks)
	}
	if n := len(h.e.Artifacts(ArtifactFilter{Project: "pipe2", Check: "build"})); n != 0 {
		t.Fatalf("a failed execution published %d artifacts", n)
	}
	h.gate(s2, gate.Failed)

	slow := strings.Replace(pipeline, `"contains=main.txt=ok"`, `"sleep=3000"`, 1)
	_, s3 := h.pipe(strings.Replace(slow, `"pipe"`, `"pipe3"`, 1))
	q, _ := h.e.Submit(context.Background(), SubmitInput{Session: s3.ID})
	time.Sleep(300 * time.Millisecond)
	h.e.Cancel(q.ID)
	got := h.done(q)
	if got.check("test").Status != "cancelled" || len(h.e.Artifacts(ArtifactFilter{Project: "pipe3", Check: "build"})) != 0 {
		t.Fatalf("cancellation: %+v", got.Checks)
	}
}

// Corrupted, deleted and tampered artifacts never satisfy a gate.
func TestCorruptedOrMissingArtifactsFailClosed(t *testing.T) {
	h := newHarness(t, nil)
	cfg := strings.Replace(pipeline, `"reuse": "result", "inputs": ["main.txt"],
   "run": ["fake", "artifact=/artifacts/bin=okbin"]`, `"reuse": "none",
   "run": ["fake", "artifact=/artifacts/bin=okbin"]`, 1)
	ws, s := h.pipe(cfg)
	r1 := h.submit(s, SubmitInput{})
	if r1.Result != ResultPassed {
		t.Fatalf("%+v", r1.Checks)
	}
	// Corrupt the bin object: test (reuse none) materialises it again.
	sum := mustDigest("okbin")
	obj := filepath.Join(h.home, "snapshots", ".cas", "objects", "sha256", sum[:2], sum)
	os.Chmod(obj, 0o644)
	os.WriteFile(obj, []byte("okbin, tampered"), 0o644)
	r2 := h.submit(s, SubmitInput{})
	if st := r2.check("test"); st.Status != "error" || !strings.Contains(st.Reason, "artifact") {
		t.Fatalf("corrupted artifact consumed: %+v", st)
	}
	if g := h.gate(s, gate.Unknown); verdict(g, "test").Status == "passed" {
		t.Fatal("gate accepted a check that consumed a corrupted artifact")
	}
	// The stored result that published the damaged artifact is discarded:
	// build executes again, and its publication repairs the stored object.
	if h.e.StoredResults("pipe") != 0 {
		t.Fatalf("stored result of the damaged artifact kept: %d", h.e.StoredResults("pipe"))
	}
	r2b := h.submit(s, SubmitInput{})
	if disp(r2b, "build") != DispExecuted || r2b.check("test").Status != "passed" || r2b.Result != ResultPassed {
		t.Fatalf("after a damaged artifact: build=%s %+v", disp(r2b, "build"), r2b.Checks)
	}
	if b, _ := os.ReadFile(obj); string(b) != "okbin" {
		t.Fatalf("damaged object not repaired: %q", b)
	}
	// The manifest object of the stored result goes missing: reuse of build
	// is rejected and build executes again (the content is stored again).
	a := h.e.Artifacts(ArtifactFilter{Project: "pipe", Check: "build"})[0]
	mo := filepath.Join(h.home, "snapshots", ".cas", "objects", "sha256", a.ManifestObject[:2], a.ManifestObject)
	os.Remove(mo)
	r3 := h.submit(s, SubmitInput{})
	if disp(r3, "build") != DispExecuted || r3.check("build").Cache.Status != CacheRejected || r3.Result != ResultPassed {
		t.Fatalf("missing artifact content: build=%s %+v %+v", disp(r3, "build"), r3.check("build").Cache, r3.Checks)
	}
	agree(t, h.gate(s, gate.Passed), ws)
	// A tampered evidence record listing another artifact digest is ignored.
	h.shutdown()
	st, _ := storage.Open(filepath.Join(h.home, "state"))
	var ev evidence.Evidence
	id := r3.check("build").EvidenceID
	st.Get(storage.Evidence, id, &ev)
	ev.Outputs[0].Digest = strings.Repeat("0", 64) // without resealing
	st.Put(storage.Evidence, id, &ev)
	st.Close() // checkpointed: the engine reopens the state
	h.e = h.open(nil)
	if g, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID}); g.State == gate.Passed {
		t.Fatal("tampered producer evidence produced a passed gate")
	}
}

func mustDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// 12, 13. Unsafe and oversized outputs are refused; secrets are not published.
func TestUnsafeOutputsAreRefused(t *testing.T) {
	h := newHarness(t, nil)
	for name, directive := range map[string]string{
		"escaping symlink": `"symlink=out/link=../../etc/passwd"`,
		"absolute symlink": `"symlink=out/link=/etc/passwd"`,
		"secret file":      `"write=out/server.key=secret"`,
		"oversized":        `"big=out/blob=2097152"`,
	} {
		cfg := `{"version": 2, "project": {"id": "unsafe"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "p", "run": ["fake", "write=out/a=1", ` + directive + `], "outputs": [{"name": "o", "path": "out/", "max_mb": 1}]}]}`
		ws := h.workspace(cfg, "x")
		h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test", AllowWeakening: true, Actor: "dev"})
		s, _ := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "a"})
		r := h.submit(s, SubmitInput{})
		if st := r.check("p"); st.Status != "error" || len(st.Outputs) != 0 {
			t.Errorf("%s published: %s %q", name, st.Status, st.Reason)
		}
	}
	// An inside symlink and an excluded secret are fine.
	cfg := `{"version": 2, "project": {"id": "safe"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "p", "run": ["fake", "write=out/a=1", "symlink=out/b=a", "write=out/test.pem=fixture"],
             "outputs": [{"name": "o", "path": "out/", "exclude": ["*.pem"]}]}]}`
	s := h.session(h.workspace(cfg, "x"), "b")
	if r := h.submit(s, SubmitInput{}); r.check("p").Status != "passed" || r.check("p").Outputs[0].Files != 2 {
		t.Fatalf("safe output refused: %+v", r.check("p"))
	}
	for name, bad := range map[string]string{
		"traversal output": `"outputs": [{"name": "o", "path": "../x"}]`,
		"absolute output":  `"outputs": [{"name": "o", "path": "/etc"}]`,
		"glob output":      `"outputs": [{"name": "o", "path": "out/*"}]`,
		"unknown artifact": `"uses": [{"artifact": "nope.o", "path": "x/"}]`,
		"system mount":     `"uses": [{"artifact": "p.o", "path": "/etc/x"}]`,
	} {
		cfg := `{"version": 2, "project": {"id": "v"}, "defaults": {"image": "a"}, "checks": [
 {"name": "p", "run": ["x"], "outputs": [{"name": "o", "path": "out/"}]}, {"name": "c", "run": ["x"], ` + bad + `}]}`
		ws := t.TempDir()
		os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(cfg), 0o644)
		if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test"}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// 14. Cross-project: identical configurations never share artifacts.
func TestArtifactsNeverCrossProjects(t *testing.T) {
	h := newHarness(t, nil)
	_, a := h.pipe(pipeline)
	ra := h.submit(a, SubmitInput{})
	_, b := h.pipe(strings.Replace(pipeline, `"pipe"`, `"other"`, 1))
	rb := h.submit(b, SubmitInput{})
	if disp(rb, "build") != DispExecuted || rb.check("test").Consumes[0].Artifact == ra.check("test").Consumes[0].Artifact {
		t.Fatal("an artifact crossed projects")
	}
}

// 11. GC during an active consumer keeps referenced artifacts.
func TestCollectionDuringActiveConsumer(t *testing.T) {
	h := newHarness(t, nil)
	cfg := strings.Replace(pipeline, `"run": ["fake", "artifact=/artifacts/bin=okbin"]`, `"run": ["fake", "sleep=800", "artifact=/artifacts/bin=okbin"]`, 1)
	cfg = strings.Replace(cfg, `"reuse": "result", "inputs": ["main.txt"],
   "run": ["fake", "sleep=800"`, `"reuse": "none",
   "run": ["fake", "sleep=800"`, 1)
	_, s := h.pipe(cfg)
	q, _ := h.e.Submit(context.Background(), SubmitInput{Session: s.ID})
	time.Sleep(300 * time.Millisecond)
	for i := 0; i < 3; i++ {
		h.e.o.Snapshots.CollectObjects(0, false) // no artifact marks: worst case, grace 0
		h.e.collectObjects()
		h.e.PruneCaches(context.Background(), PruneInput{})
	}
	if got := h.done(q); got.Result != ResultPassed {
		t.Fatalf("collection broke a running pipeline: %+v", got.Checks)
	}
}

// Image builds: an image check and a check that runs in the built image.
const imageConfig = `{"version": 2, "project": {"id": "img"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [
  {"name": "image", "kind": "image", "build": {"context": "app", "dockerfile": "Dockerfile"}},
  {"name": "smoke", "image_from": "image", "run": ["fake", "pass"], "reuse": "result"}
 ]}`

func TestImageBuildAndConsumer(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(imageConfig, "x")
	writeFile(t, ws, "app/Dockerfile", "FROM base\n")
	writeFile(t, ws, "other.txt", "1")
	s := h.session(ws, "a")
	r1 := h.submit(s, SubmitInput{})
	if r1.Result != ResultPassed || r1.check("image").Outputs[0].Kind != evidence.ArtifactImage {
		t.Fatalf("build: %+v", r1.Checks)
	}
	img := r1.check("image").Outputs[0].Digest
	if r1.check("smoke").ImageID != img || r1.check("smoke").Inputs.Environment.ImageID != img {
		t.Fatal("the consumer does not run in (and is not identified by) the built image")
	}
	agree(t, h.gate(s, gate.Passed), ws)
	// Builds are never reused; an unchanged context gives the same image, so
	// the consumer is reused.
	r2 := h.submit(s, SubmitInput{})
	if disp(r2, "image") != DispExecuted || r2.check("image").Cache.Status != CacheIneligible || disp(r2, "smoke") != DispReused {
		t.Fatalf("rebuild: image=%s smoke=%s", disp(r2, "image"), disp(r2, "smoke"))
	}
	// Outside the build context: the build's identity is unchanged.
	writeFile(t, ws, "other.txt", "2")
	if r := h.submit(s, SubmitInput{}); !r.check("image").Change.Unchanged {
		t.Fatalf("a change outside the build context changed the build identity: %+v", r.check("image").Change)
	}
	// 17. Changed build context -> new image -> consumer invalidated.
	writeFile(t, ws, "app/main.go", "package main")
	r3 := h.submit(s, SubmitInput{})
	if r3.check("image").Outputs[0].Digest == img || disp(r3, "smoke") != DispExecuted {
		t.Fatal("a changed build context kept the image or the consumer result")
	}
	// 16. Base image moved (same context): new image ID, consumer re-executes.
	h.f.mu.Lock()
	h.f.baseSalt = "moved"
	h.f.mu.Unlock()
	r4 := h.submit(s, SubmitInput{})
	if r4.check("image").Outputs[0].Digest == r3.check("image").Outputs[0].Digest || disp(r4, "smoke") != DispExecuted {
		t.Fatal("a changed base image was not reflected")
	}
	// Failure and cancellation.
	writeFile(t, ws, "app/Dockerfile", "FROM base\nRUN FAIL\n")
	r5 := h.submit(s, SubmitInput{})
	if r5.check("image").Status != "failed" || r5.check("smoke").Status != "skipped" {
		t.Fatalf("failed build: %+v", r5.Checks)
	}
	h.gate(s, gate.Failed)
	writeFile(t, ws, "app/Dockerfile", "FROM base\nSLEEP=3000\n")
	q, _ := h.e.Submit(context.Background(), SubmitInput{Session: s.ID})
	time.Sleep(300 * time.Millisecond)
	h.e.Cancel(q.ID)
	if got := h.done(q); got.check("image").Status != "cancelled" {
		t.Fatalf("cancelled build: %+v", got.Checks)
	}
	// Builds cannot opt into result reuse.
	bad := strings.Replace(imageConfig, `"build": {"context"`, `"reuse": "result", "build": {"context"`, 1)
	wb := t.TempDir()
	os.WriteFile(filepath.Join(wb, "aheadloop.json"), []byte(bad), 0o644)
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: wb, Source: "test"}); err == nil {
		t.Fatal("a reusable image build was accepted")
	}
}

func TestOCIImageOutputIsAFileArtifact(t *testing.T) {
	h := newHarness(t, nil)
	cfg := strings.Replace(imageConfig, `"dockerfile": "Dockerfile"}`, `"dockerfile": "Dockerfile", "output": "oci"}`, 1)
	cfg = strings.Replace(cfg, `,
  {"name": "smoke", "image_from": "image", "run": ["fake", "pass"], "reuse": "result"}`, "", 1)
	ws := h.workspace(cfg, "x")
	writeFile(t, ws, "app/Dockerfile", "FROM base\n")
	s := h.session(ws, "a")
	r := h.submit(s, SubmitInput{})
	o := r.check("image").Outputs
	if r.Result != ResultPassed || len(o) != 1 || o[0].Kind != evidence.ArtifactOCI || o[0].Size == 0 {
		t.Fatalf("oci output: %+v", r.check("image"))
	}
	dst := filepath.Join(t.TempDir(), "image.tar")
	if err := h.e.Export(context.Background(), o[0].Artifact, dst); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Export(context.Background(), o[0].Artifact, dst); err == nil {
		t.Fatal("export overwrote an existing file")
	}
}

// Object-store admission and automatic dependency-cache bounds.
func TestStorageLimitsAreEnforced(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.ObjectsMaxBytes = 3000 })
	ws := h.workspace(baseConfig, "ok")
	s := h.session(ws, "a")
	h.submit(s, SubmitInput{Checks: []string{"lint"}})
	writeFile(t, ws, "big.txt", strings.Repeat("x", 5000))
	_, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID})
	if !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("admission: %v", err)
	}
	if st := h.e.o.Snapshots.Objects().Stats(); st.Bytes > 3000 || st.Reserved != 0 {
		t.Fatalf("store above its hard limit or leaking reservations: %+v", st)
	}
	os.Remove(filepath.Join(ws, "big.txt"))
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID}); err != nil {
		t.Fatalf("store did not recover below the limit: %v", err)
	}

	// Dependency caches: enforcement runs after executions, without a manual prune.
	h2 := newHarness(t, func(o *Options) { o.CacheMaxBytes = 1 })
	cfg := `{"version": 2, "project": {"id": "dc"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "caches": [{"name": "k", "path": "/cache/k"}], "checks": [{"name": "a", "run": ["fake", "cachewrite=k"], "caches": ["k"]}]}`
	s2 := h2.session(h2.workspace(cfg, "x"), "a")
	r := h2.submit(s2, SubmitInput{})
	dir := h2.e.cacheDir("dc", r.check("a").Mounts[0])
	h2.eventually("automatic cache enforcement", func() bool { _, err := os.Stat(dir); return err != nil })
}

// A captured snapshot cannot be pruned before its request
// references it; concurrent captures and pruning keep every referenced
// snapshot.
func TestSnapshotLeasesProtectCapturesFromPruning(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	snaps := h.e.o.Snapshots
	info, release, err := snaps.CaptureHeld(context.Background(), ws, snapOpts(mustCfg(t, ws)))
	if err != nil {
		t.Fatal(err)
	}
	snaps.PruneCount(1, func(string) bool { return false })
	snaps.Prune(0, func(string) bool { return false })
	if !snaps.Exists(info.Hash) {
		t.Fatal("a held snapshot was pruned")
	}
	release()
	snaps.Prune(0, func(string) bool { return false })
	if snaps.Exists(info.Hash) {
		t.Fatal("an unheld, unreferenced snapshot was kept")
	}
	// Stress: captures of changing content while pruning aggressively.
	s := h.session(ws, "a")
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				snaps.Prune(0, func(string) bool { return false })
				h.e.Prune()
			}
		}
	}()
	for i := 0; i < 15; i++ {
		writeFile(t, ws, "main.txt", "ok "+strings.Repeat("i", i))
		r, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, Checks: []string{"lint"}})
		if err != nil {
			t.Fatal(err)
		}
		if got := h.done(r); got.Result != ResultPassed {
			t.Fatalf("round %d: a pruned snapshot broke the request: %+v", i, got.Checks)
		}
	}
	close(stop)
}

func mustCfg(t *testing.T, ws string) *config.Config {
	c, _, _, err := loadWorkspaceConfig(ws)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// network-dependent preparation is never reused on the
// strength of its lockfile. When the external content changes behind an
// unchanged lockfile, preparation executes again, publishes different
// bytes and invalidates its consumers; when the content returns to the
// verified bytes, consumers are reused again (identity by content).
func TestNetworkPreparationWithMutableExternalContent(t *testing.T) {
	h := newHarness(t, nil)
	registry := filepath.Join(t.TempDir(), "registry.txt")
	os.WriteFile(registry, []byte("pkg@1 content A"), 0o644)
	cfg := strings.Replace(pipeline, `"run": ["fake", "copy=lock.txt=deps/lock.txt"]`,
		`"run": ["fake", "copy=lock.txt=deps/lock.txt", "fetch=`+registry+`=deps/pkg.txt"]`, 1)
	ws, s := h.pipe(cfg)
	r1 := h.submit(s, SubmitInput{})
	if r1.Result != ResultPassed {
		t.Fatalf("pipeline: %+v", r1.Checks)
	}
	// The opt-in itself is refused for network preparation.
	bad := strings.Replace(pipeline, `"network": "bridge", "inputs": ["lock.txt", "notes.txt"], "reuse": "in_flight"`,
		`"network": "bridge", "inputs": ["lock.txt", "notes.txt"], "reuse": "result"`, 1)
	if _, err := config.Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "dependency preparation is not reusable") {
		t.Fatalf("network preparation opted into result reuse: %v", err)
	}
	// Same lockfile, the registry now serves different bytes.
	os.WriteFile(registry, []byte("pkg@1 content B (republished)"), 0o644)
	r2 := h.submit(s, SubmitInput{})
	if disp(r2, "deps") != DispExecuted || outputDigest(r2, "deps") == outputDigest(r1, "deps") {
		t.Fatalf("changed external content was not detected: deps=%s", disp(r2, "deps"))
	}
	if disp(r2, "build") != DispExecuted || !strings.Contains(r2.check("build").Cache.Reason, "artifact at /workspace/deps") {
		t.Fatalf("consumer of mismatched dependency content was reused: build=%s %+v", disp(r2, "build"), r2.check("build").Cache)
	}
	// Back to the original bytes: consumers' stored results apply again.
	os.WriteFile(registry, []byte("pkg@1 content A"), 0o644)
	r3 := h.submit(s, SubmitInput{})
	if disp(r3, "deps") != DispExecuted || outputDigest(r3, "deps") != outputDigest(r1, "deps") || disp(r3, "build") != DispReused {
		t.Fatalf("identical artifact: deps=%s build=%s", disp(r3, "deps"), disp(r3, "build"))
	}
	agree(t, h.gate(s, gate.Passed), ws)
}

// A build context written with a trailing slash ("app/") names the same
// directory: the build sees its files (it saw an empty context before).
func TestImageBuildContextWithTrailingSlash(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(strings.Replace(imageConfig, `"context": "app"`, `"context": "app/"`, 1), "x")
	writeFile(t, ws, "app/Dockerfile", "FROM base\n")
	s := h.session(ws, "a")
	r := h.submit(s, SubmitInput{})
	if r.Result != ResultPassed || len(r.check("image").Outputs) != 1 {
		t.Fatalf("build with context \"app/\": %+v", r.Checks)
	}
	h2 := newHarness(t, nil)
	ws2 := h2.workspace(imageConfig, "x")
	writeFile(t, ws2, "app/Dockerfile", "FROM base\n")
	r2 := h2.submit(h2.session(ws2, "a"), SubmitInput{})
	if r2.check("image").Inputs.SourceDigest != r.check("image").Inputs.SourceDigest {
		t.Fatal("\"app/\" and \"app\" select different build contexts")
	}
}
