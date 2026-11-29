package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/scheduler"
	"github.com/mihnk/aheadloop/internal/snapshot"
	"github.com/mihnk/aheadloop/internal/storage"
)

// fake is a deterministic executor for engine tests. A check's run[0] is
// "fake" and run[1..] are directives:
//
//	pass | fail | crash | sleep=<ms> | contains=<path>=<text> | external=<abs path>
//	absent=<path> (fails if the workspace contains path: undeclared inputs must be invisible)
//	cachewrite=<cache> (writes a file into the cache directory and records concurrent writers)
//	write=<path>=<text> (writes a workspace file: an output)
//	artifact=<container path>=<text> (fails unless the mounted artifact file contains text)
//
// external= passes only while the file outside the snapshot contains "ok":
// state a check reads from outside the snapshot (non-cacheable checks).
// Sleep-based work is used only in these unit tests, never for measurements.
type fake struct {
	mu       sync.Mutex
	image    map[string]string // ref -> id override
	runs     map[string]int    // check -> executions
	inflight int
	maxIn    int
	platform string                     // image platform reported by Resolve
	runtime  string                     // runtime identity reported by Resolve
	baseSalt string                     // changes every built image ID (a moved base image)
	dirs     map[string]int             // cache dir -> concurrent writers now
	maxDir   map[string]int             // cache dir -> max concurrent writers seen
	seenDirs map[string]map[string]bool // check -> cache dirs it was given
	profile  string                     // execution profile reported by Resolve ("" = fake/v1)
}

func newFake() *fake {
	return &fake{image: map[string]string{}, runs: map[string]int{}, platform: "linux/arm64", runtime: "fake 1",
		dirs: map[string]int{}, maxDir: map[string]int{}, seenDirs: map[string]map[string]bool{}}
}

func (f *fake) Name() string { return "fake" }

func (f *fake) Resolve(ctx context.Context, ref string) (evidence.Environment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ref == "missing:image" {
		return evidence.Environment{}, errors.New("image not available")
	}
	id, ok := f.image[ref]
	if !ok {
		s := sha256.Sum256([]byte(ref))
		id = "sha256:" + hex.EncodeToString(s[:])
	}
	prof := f.profile
	if prof == "" {
		prof = "fake/v1"
	}
	return evidence.Environment{Executor: "fake", ImageRef: ref, ImageID: id, Platform: f.platform, Runtime: f.runtime, Profile: prof}, nil
}

func (f *fake) Cleanup(context.Context) (int, error) { return 0, nil }

func (f *fake) BuildEnvironment(context.Context) (evidence.Environment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return evidence.Environment{Executor: "fake", Runtime: f.runtime, Profile: "fake-build/v1", Platform: f.platform}, nil
}

// Build hashes the build context: the image ID changes exactly when the
// context changes. A Dockerfile containing FAIL fails; SLEEP=<ms> delays.
func (f *fake) Build(ctx context.Context, s executor.BuildSpec) executor.BuildResult {
	f.mu.Lock()
	f.runs[s.Check.Name]++
	platform := f.platform
	f.mu.Unlock()
	res := executor.BuildResult{Result: executor.Result{StartedAt: time.Now().UTC(), ExitCode: 0}}
	h := sha256.New()
	f.mu.Lock()
	h.Write([]byte(f.baseSalt))
	f.mu.Unlock()
	filepath.WalkDir(s.Context, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(s.Context, p)
			fmt.Fprintf(h, "%s\x00%s\x00", rel, b)
		}
		return nil
	})
	df, _ := os.ReadFile(filepath.Join(s.Context, s.Check.Build.Dockerfile))
	os.WriteFile(s.LogPath, []byte("#1 building\n"), 0o600)
	if i := strings.Index(string(df), "SLEEP="); i >= 0 {
		ms, _ := strconv.Atoi(strings.Fields(string(df)[i+6:])[0])
		select {
		case <-time.After(time.Duration(ms) * time.Millisecond):
		case <-ctx.Done():
			res.Outcome, res.Reason, res.FinishedAt = evidence.Cancelled, "cancelled", time.Now().UTC()
			return res
		}
	}
	if strings.Contains(string(df), "FAIL") {
		res.Outcome, res.ExitCode, res.Reason, res.FinishedAt = evidence.Failed, 1, "image build failed", time.Now().UTC()
		return res
	}
	if s.OCIDest != "" {
		os.WriteFile(s.OCIDest, []byte(hex.EncodeToString(h.Sum(nil))), 0o600)
	}
	res.Outcome, res.FinishedAt = evidence.Passed, time.Now().UTC()
	res.ImageID, res.Platform, res.Builder = "sha256:"+hex.EncodeToString(h.Sum(nil)), platform, "fake builder"
	return res
}

func (f *fake) Run(ctx context.Context, s executor.Spec) executor.Result {
	f.mu.Lock()
	f.runs[s.Check.Name]++
	if f.seenDirs[s.Check.Name] == nil {
		f.seenDirs[s.Check.Name] = map[string]bool{}
	}
	for _, d := range s.CacheDirs {
		f.seenDirs[s.Check.Name][d] = true
	}
	f.inflight++
	if f.inflight > f.maxIn {
		f.maxIn = f.inflight
	}
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.inflight--; f.mu.Unlock() }()
	res := executor.Result{StartedAt: time.Now().UTC(), ExitCode: 0}
	done := func(o evidence.Outcome, code int, reason string) executor.Result {
		res.Outcome, res.ExitCode, res.Reason, res.FinishedAt = o, code, reason, time.Now().UTC()
		os.WriteFile(s.LogPath, []byte(reason+"\n"), 0o600)
		return res
	}
	timeout := time.Duration(s.Check.TimeoutSeconds) * time.Second
	deadline := time.After(timeout)
	for _, d := range s.Check.Run[1:] {
		switch {
		case d == "pass":
		case d == "fail":
			return done(evidence.Failed, 1, "exit code 1")
		case d == "crash":
			return done(evidence.Errored, -1, "container did not start")
		case strings.HasPrefix(d, "sleep="):
			ms, _ := strconv.Atoi(strings.TrimPrefix(d, "sleep="))
			select {
			case <-time.After(time.Duration(ms) * time.Millisecond):
			case <-deadline:
				return done(evidence.TimedOut, -1, "exceeded timeout")
			case <-ctx.Done():
				return done(evidence.Cancelled, -1, "cancelled")
			}
		case strings.HasPrefix(d, "external="):
			if b, _ := os.ReadFile(strings.TrimPrefix(d, "external=")); strings.TrimSpace(string(b)) != "ok" {
				return done(evidence.Failed, 1, "external state is not ok")
			}
		case strings.HasPrefix(d, "fetch="):
			// fetch=<host file>=<dst>: a download of external (mutable)
			// content, e.g. what a registry serves.
			p := strings.SplitN(strings.TrimPrefix(d, "fetch="), "=", 2)
			b, _ := os.ReadFile(p[0])
			full := filepath.Join(s.Workspace, p[1])
			os.MkdirAll(filepath.Dir(full), 0o755)
			os.WriteFile(full, b, 0o644)
		case strings.HasPrefix(d, "copy="):
			p := strings.SplitN(strings.TrimPrefix(d, "copy="), "=", 2)
			b, _ := os.ReadFile(filepath.Join(s.Workspace, p[0]))
			full := filepath.Join(s.Workspace, p[1])
			os.MkdirAll(filepath.Dir(full), 0o755)
			os.WriteFile(full, b, 0o644)
		case strings.HasPrefix(d, "big="):
			p := strings.SplitN(strings.TrimPrefix(d, "big="), "=", 2)
			n, _ := strconv.Atoi(p[1])
			full := filepath.Join(s.Workspace, p[0])
			os.MkdirAll(filepath.Dir(full), 0o755)
			b := make([]byte, n)
			for i := range b {
				b[i] = byte(i * 7)
			}
			os.WriteFile(full, b, 0o644)
		case strings.HasPrefix(d, "symlink="):
			p := strings.SplitN(strings.TrimPrefix(d, "symlink="), "=", 2)
			full := filepath.Join(s.Workspace, p[0])
			os.MkdirAll(filepath.Dir(full), 0o755)
			os.Symlink(p[1], full)
		case strings.HasPrefix(d, "write="):
			p := strings.SplitN(strings.TrimPrefix(d, "write="), "=", 2)
			full := filepath.Join(s.Workspace, p[0])
			os.MkdirAll(filepath.Dir(full), 0o755)
			os.WriteFile(full, []byte(p[1]), 0o644)
		case strings.HasPrefix(d, "artifact="):
			p := strings.SplitN(strings.TrimPrefix(d, "artifact="), "=", 2)
			var b []byte
			for _, m := range s.Mounts {
				if p[0] == m.Target {
					b, _ = os.ReadFile(m.Source)
				} else if strings.HasPrefix(p[0], m.Target+"/") {
					b, _ = os.ReadFile(filepath.Join(m.Source, strings.TrimPrefix(p[0], m.Target+"/")))
				}
			}
			if !strings.Contains(string(b), p[1]) {
				return done(evidence.Failed, 1, fmt.Sprintf("artifact %s does not contain %q", p[0], p[1]))
			}
		case strings.HasPrefix(d, "absent="):
			if _, err := os.Lstat(filepath.Join(s.Workspace, strings.TrimPrefix(d, "absent="))); err == nil {
				return done(evidence.Failed, 1, "an undeclared input is visible: "+strings.TrimPrefix(d, "absent="))
			}
		case strings.HasPrefix(d, "cachewrite="):
			dir := s.CacheDirs[strings.TrimPrefix(d, "cachewrite=")]
			f.mu.Lock()
			f.dirs[dir]++
			if f.dirs[dir] > f.maxDir[dir] {
				f.maxDir[dir] = f.dirs[dir]
			}
			f.mu.Unlock()
			os.WriteFile(filepath.Join(dir, s.AttemptID), []byte("x"), 0o600)
			time.Sleep(80 * time.Millisecond)
			f.mu.Lock()
			f.dirs[dir]--
			f.mu.Unlock()
		case strings.HasPrefix(d, "contains="):
			p := strings.SplitN(strings.TrimPrefix(d, "contains="), "=", 2)
			b, _ := os.ReadFile(filepath.Join(s.Workspace, p[0]))
			if !strings.Contains(string(b), p[1]) {
				return done(evidence.Failed, 1, fmt.Sprintf("%s does not contain %q", p[0], p[1]))
			}
		}
	}
	return done(evidence.Passed, 0, "")
}

func (f *fake) count(check string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[check]
}

const baseConfig = `{
 "version": 1,
 "project": {"id": "demo"},
 "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [
  {"name": "build", "run": ["fake", "sleep=50", "contains=main.txt=ok"]},
  {"name": "test", "run": ["fake", "sleep=100", "contains=main.txt=ok"], "depends_on": ["build"]},
  {"name": "integration", "run": ["fake", "sleep=50"], "cacheable": false},
  {"name": "lint", "run": ["fake", "pass"], "required": false}
 ]
}`

type harness struct {
	t    *testing.T
	home string
	e    *Engine
	f    *fake
	opts Options
	st   *storage.Store
}

func newHarness(t *testing.T, mod func(*Options)) *harness {
	t.Helper()
	home := t.TempDir()
	h := &harness{t: t, home: home, f: newFake()}
	h.e = h.open(mod)
	t.Cleanup(func() { h.shutdown() })
	return h
}

// shutdown stops the engine and closes its store (as the daemon does): the
// journal is checkpointed, so the state directory can be reopened.
func (h *harness) shutdown() {
	h.e.Shutdown()
	if h.st != nil {
		h.st.Close()
		h.st = nil
	}
}

func (h *harness) open(mod func(*Options)) *Engine {
	if h.st != nil {
		h.st.Close()
	}
	st, err := storage.Open(filepath.Join(h.home, "state"))
	if err != nil {
		h.t.Fatal(err)
	}
	h.st = st
	snaps, _ := snapshot.NewStore(filepath.Join(h.home, "snapshots"))
	ev, _ := events.Open(filepath.Join(h.home, "events"))
	o := Options{Home: h.home, Version: "test", MaxParallel: 4, MaxQueue: 100, Executor: h.f, Store: st, Snapshots: snaps, Events: ev}
	if mod != nil {
		mod(&o)
	}
	h.opts = o
	e, err := New(o)
	if err != nil {
		h.t.Fatal(err)
	}
	e.Start()
	return e
}

func (h *harness) workspace(cfg, content string) string {
	ws := h.t.TempDir()
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(cfg), 0o644)
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte(content), 0o644)
	return ws
}

// approve approves the workspace configuration if the project has no
// approved policy yet (tests that exercise approval call ApprovePolicy).
func (h *harness) approve(ws string) {
	h.t.Helper()
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test", OnlyIfUnset: true}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) session(ws, agent string) *Session {
	h.approve(ws)
	s, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: agent, Developer: "dev-" + agent, Team: "t"})
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

func (h *harness) verify(s *Session) *Request {
	r, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID})
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) waitAll(r *Request) WaitResult {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	w, err := h.e.Wait(ctx, WaitInput{Request: r.ID})
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

func (h *harness) gate(s *Session, want gate.State) GateResult {
	h.t.Helper()
	g, err := h.e.Gate(context.Background(), GateInput{Session: s.ID, Wait: true})
	if err != nil {
		h.t.Fatal(err)
	}
	if g.State != want {
		h.t.Fatalf("gate %s, want %s: %+v", g.State, want, g.Verdicts)
	}
	return g
}

func status(r *Request, check string) string { return r.check(check).Status }

func TestHappyPathAndDependencies(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(baseConfig, "ok"), "a")
	h.gate(s, gate.Unknown) // missing evidence before any verification
	r := h.verify(s)
	w := h.waitAll(r)
	if w.Released != "complete" || w.Request.State != RequestCompleted || w.Request.Result != "passed" {
		t.Fatalf("%+v", w.Request)
	}
	h.gate(s, gate.Passed)
}

func TestOldSuccessDoesNotAuthoriseChangedWorkspace(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	s := h.session(ws, "a")
	h.waitAll(h.verify(s))
	h.gate(s, gate.Passed)
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("bad"), 0o644)
	h.gate(s, gate.Unknown) // changed workspace: old evidence does not apply
	r := h.verify(s)
	w := h.waitAll(r)
	if w.Released != "failure" || status(w.Request, "build") != "failed" {
		t.Fatalf("%s %+v", w.Released, w.Request.Checks)
	}
	h.waitAll(r)
	r2, _ := h.e.Request(r.ID)
	if status(r2, "test") != "skipped" {
		t.Fatalf("dependent check must be skipped: %s", status(r2, "test"))
	}
	g := h.gate(s, gate.Failed)
	if g.Verdicts[0].Status != "failed" {
		t.Fatal(g.Verdicts)
	}
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("ok again"), 0o644)
	h.waitAll(h.verify(s))
	h.gate(s, gate.Passed)
}

func TestEnvironmentChangeInvalidatesEvidence(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(baseConfig, "ok"), "a")
	h.waitAll(h.verify(s))
	h.gate(s, gate.Passed)
	h.f.mu.Lock()
	h.f.image["img:1"] = "sha256:moved-tag"
	h.f.mu.Unlock()
	h.gate(s, gate.Unknown)
}

func TestConfigChangeRequiresApproval(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	s := h.session(ws, "a")
	h.waitAll(h.verify(s))
	h.gate(s, gate.Passed)
	changed := strings.Replace(baseConfig, `"sleep=50", "contains`, `"sleep=60", "contains`, 1)
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(changed), 0o644)
	// The workspace file is part of the snapshot, so the gate needs new
	// evidence; the approved policy still applies.
	g := h.gate(s, gate.Unknown)
	if !g.PolicyMismatch {
		t.Fatal("mismatch not reported by the gate")
	}
	r := h.verify(s)
	if !r.PolicyMismatch || len(r.PolicyChanges) == 0 || !strings.Contains(r.PolicyChanges[0], "build") {
		t.Fatalf("mismatch not recorded: %+v", r.PolicyChanges)
	}
	before := r.PolicyRevision
	h.waitAll(r)
	h.gate(s, gate.Passed) // verified with the approved (old) checks
	res, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Actor: "dev", Source: "cli"})
	if err != nil || !res.Changed || res.Previous != before {
		t.Fatalf("%v %+v", err, res)
	}
	// Different check definition: evidence of the old revision does not apply.
	h.gate(s, gate.Unknown)
	r = h.verify(s)
	if r.PolicyMismatch || r.PolicyRevision == before {
		t.Fatalf("after approval: %+v", r)
	}
	h.waitAll(r)
	h.gate(s, gate.Passed)
	// Approving the same content again is a no-op.
	if res, _ := h.e.ApprovePolicy(ApproveInput{Workspace: ws}); res.Changed {
		t.Fatal("re-approval changed the policy")
	}
}

func TestRequiredCheckRemovalIsNeverSilent(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	s := h.session(ws, "a")
	// An agent removes the required "test" check from the workspace file.
	weak := strings.Replace(baseConfig, `
  {"name": "test", "run": ["fake", "sleep=100", "contains=main.txt=ok"], "depends_on": ["build"]},`, "", 1)
	if weak == baseConfig {
		t.Fatal("fixture")
	}
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(weak), 0o644)
	r := h.verify(s)
	if r.check("test") == nil {
		t.Fatal("unapproved removal took effect")
	}
	h.waitAll(r)
	g := h.gate(s, gate.Passed)
	found := false
	for _, v := range g.Verdicts {
		found = found || v.Check == "test"
	}
	if !found {
		t.Fatal("gate stopped requiring the removed check")
	}
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "weaken") {
		t.Fatalf("weakening approved without acknowledgement: %v", err)
	}
	res, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, AllowWeakening: true, Actor: "dev"})
	if err != nil || !res.Changed || len(res.Diff.Weakening) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	st, _ := h.e.Policy(PolicyInput{Workspace: ws})
	last := st.History[len(st.History)-1]
	if !st.Matches || len(last.Weakening) != 1 || last.Actor != "dev" {
		t.Fatalf("history %+v", st)
	}
	// Integrations can never approve.
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "hook:claude-code"}); err == nil {
		t.Fatal("hook approval accepted")
	}
}

func TestNoApprovedPolicyFailsClosed(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	s, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID}); !errors.Is(err, ErrPolicy) {
		t.Fatalf("submit without policy: %v", err)
	}
	g, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID})
	if g.State != gate.Unknown || len(g.Problems) == 0 {
		t.Fatalf("gate without policy: %+v", g)
	}
	// Approval through init only applies when nothing is approved yet.
	h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "init", OnlyIfUnset: true})
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(strings.Replace(baseConfig, "sleep=50", "sleep=70", 1)), 0o644)
	if res, _ := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "init", OnlyIfUnset: true}); res.Changed {
		t.Fatal("init replaced an approved policy")
	}
}

// A configuration an earlier version pinned to a session is never approved
// by the migration: the project stays unapproved (verification refused,
// gate unknown) until a developer approves it.
func TestLegacySessionConfigIsNotApprovedByMigration(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	h.shutdown()
	st, _ := storage.Open(filepath.Join(h.home, "state"))
	old := Session{ID: "sess_0123456789abcdef01234567", ProjectID: "demo", Workspace: ws, Agent: "a", State: SessionActive,
		CreatedAt: time.Now().UTC(), ConfigRaw: []byte(baseConfig), ConfigDigest: "x"}
	st.Put(storage.Sessions, old.ID, old)
	st.Close() // checkpointed: the engine reopens the state
	h.e = h.open(nil)
	p, _ := h.e.Policy(PolicyInput{Workspace: ws})
	if p.Approved != "" || len(p.History) != 0 {
		t.Fatalf("the migration approved a policy: %+v", p)
	}
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: old.ID}); !errors.Is(err, ErrPolicy) {
		t.Fatalf("verification without an approval: %v", err)
	}
	if g, _ := h.e.Gate(context.Background(), GateInput{Session: old.ID}); g.State != gate.Unknown {
		t.Fatalf("gate without an approval: %s", g.State)
	}
	if _, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test"}); err != nil {
		t.Fatal(err)
	}
	h.waitAll(h.verify(&old))
	h.gate(&old, gate.Passed)
}

func TestImageUnavailableFailsClosed(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(strings.Replace(baseConfig, `"img:1"`, `"missing:image"`, 1), "ok"), "a")
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	h.gate(s, gate.Unknown)
}

func TestSharedExecutionAndNonCacheable(t *testing.T) {
	h := newHarness(t, nil)
	cfg := strings.Replace(baseConfig, "sleep=50", "sleep=600", 1) // keep build in flight while b submits
	a := h.session(h.workspace(cfg, "ok"), "a")
	b := h.session(h.workspace(cfg, "ok"), "b") // identical content in another workspace
	ra, rb := h.verify(a), h.verify(b)
	h.waitAll(ra)
	h.waitAll(rb)
	if h.f.count("build") != 1 || h.f.count("test") != 1 {
		t.Fatalf("cacheable checks should run once: %v", h.f.runs)
	}
	if h.f.count("integration") != 2 {
		t.Fatalf("non-cacheable check must run per request: %v", h.f.runs)
	}
	h.gate(a, gate.Passed)
	h.gate(b, gate.Passed)
}

// A non-cacheable result produced for one session's
// request never satisfies another session's gate, even for byte-identical
// content and an identical identity. no completed result of
// another session applies without this session's own request: in-flight
// checks (the default) are never borrowed from a completed execution.
func TestNonCacheableEvidenceDoesNotCrossRequests(t *testing.T) {
	h := newHarness(t, nil)
	a := h.session(h.workspace(baseConfig, "ok"), "a")
	b := h.session(h.workspace(baseConfig, "ok"), "b")
	h.waitAll(h.verify(a))
	h.gate(a, gate.Passed)
	g := h.gate(b, gate.Unknown)
	for _, v := range g.Verdicts {
		if v.Status != "missing" || v.Request != "" {
			t.Fatalf("another session's completed result applied without a request: %+v", v)
		}
	}
	// B verifies: integration runs again (no completed-result reuse) and only
	// then B's gate passes.
	before := h.f.count("integration")
	h.waitAll(h.verify(b))
	if h.f.count("integration") != before+1 {
		t.Fatalf("non-cacheable check was not executed for b: %v", h.f.runs)
	}
	h.gate(b, gate.Passed)
	// A later failure in A does not affect B, and vice versa.
	ra, _ := h.e.Submit(context.Background(), SubmitInput{Session: a.ID, Checks: []string{"integration"}})
	h.waitAll(ra)
	h.gate(b, gate.Passed)
}

// ---- non-cacheable evidence is request-scoped ----

// extConfig has one required non-cacheable check reading state outside the
// snapshot (the file at ext).
func extConfig(ext string) string {
	return `{"version": 1, "project": {"id": "ext"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "build", "run": ["fake", "pass"]},
            {"name": "integration", "run": ["fake", "sleep=150", "external=` + ext + `"], "cacheable": false}]}`
}

func verdict(g GateResult, check string) gate.Verdict {
	for _, v := range g.Verdicts {
		if v.Check == check {
			return v
		}
	}
	return gate.Verdict{}
}

// A new request in the same session, for the identical snapshot, must run
// the non-cacheable check itself: the earlier request's pass never
// satisfies the gate while the new request is pending, and its failure (the
// external state changed) is what the gate reports.
func TestNonCacheableIsRequestScopedWithinOneSession(t *testing.T) {
	h := newHarness(t, nil)
	ext := filepath.Join(t.TempDir(), "external")
	os.WriteFile(ext, []byte("ok"), 0o644)
	s := h.session(h.workspace(extConfig(ext), "x"), "a")
	r1 := h.verify(s)
	h.waitAll(r1)
	g := h.gate(s, gate.Passed)
	if v := verdict(g, "integration"); v.Request != r1.ID {
		t.Fatalf("gate not bound to r1: %+v", v)
	}
	// Repeated read-only evaluation of the same request reuses its result
	// and never starts work.
	runs := h.f.count("integration")
	for i := 0; i < 3; i++ {
		h.gate(s, gate.Passed)
		if g, _ := h.e.Gate(context.Background(), GateInput{Request: r1.ID}); g.State != gate.Passed || g.Mode != "request" {
			t.Fatalf("request-mode gate: %+v", g)
		}
	}
	if h.f.count("integration") != runs || len(h.e.Requests(RequestFilter{Session: s.ID})) != 1 {
		t.Fatal("a gate query started verification")
	}
	// The external state changes; a new independent request for the same
	// snapshot is pending -> the gate is pending, not passed from r1.
	os.WriteFile(ext, []byte("broken"), 0o644)
	r2 := h.verify(s)
	if r2.Snapshot != r1.Snapshot {
		t.Fatal("snapshot changed")
	}
	if g, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID}); g.State != gate.Pending || verdict(g, "integration").Request != r2.ID {
		t.Fatalf("earlier request satisfied the new request's gate: %+v", g)
	}
	h.waitAll(r2)
	if h.f.count("integration") != runs+1 {
		t.Fatal("non-cacheable check was not executed for the new request")
	}
	h.gate(s, gate.Failed)
	// r1 itself is still what it was (evaluated as a request).
	if g, _ := h.e.Gate(context.Background(), GateInput{Request: r1.ID}); g.State != gate.Passed {
		t.Fatalf("r1: %+v", g)
	}
	// The state recovers; only a new request can show it.
	os.WriteFile(ext, []byte("ok"), 0o644)
	h.gate(s, gate.Failed)
	h.waitAll(h.verify(s))
	h.gate(s, gate.Passed)
}

// Identical snapshots in different sessions never share non-cacheable
// results, in flight or completed, while cacheable results are shared.
func TestNonCacheableIdenticalSnapshotsAcrossSessions(t *testing.T) {
	h := newHarness(t, nil)
	ext := filepath.Join(t.TempDir(), "external")
	os.WriteFile(ext, []byte("ok"), 0o644)
	cfg := extConfig(ext)
	a := h.session(h.workspace(cfg, "same"), "a")
	b := h.session(h.workspace(cfg, "same"), "b")
	ra, rb := h.verify(a), h.verify(b)
	if ra.Snapshot != rb.Snapshot {
		t.Fatal("expected identical snapshots")
	}
	if ra.check("integration").AttemptID == rb.check("integration").AttemptID {
		t.Fatal("non-cacheable execution shared across requests")
	}
	h.waitAll(ra)
	h.waitAll(rb)
	ga, gb := h.gate(a, gate.Passed), h.gate(b, gate.Passed)
	if verdict(ga, "integration").Request != ra.ID || verdict(gb, "integration").Request != rb.ID {
		t.Fatalf("bindings: %+v %+v", ga.Verdicts, gb.Verdicts)
	}
	// A third session with the same content and no request: unknown, and
	// nothing of A's or B's requests applies to it.
	c := h.session(h.workspace(cfg, "same"), "c")
	g := h.gate(c, gate.Unknown)
	if v := verdict(g, "integration"); v.Status != "missing" || verdict(g, "build").Status != "missing" {
		t.Fatalf("%+v", g.Verdicts)
	}
	// B's request asked about by A's session is rejected.
	if _, err := h.e.Gate(context.Background(), GateInput{Session: a.ID, Request: rb.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cross-session request gate: %v", err)
	}
}

// Request-scoped bindings survive a daemon restart; an interrupted newer
// request never falls back to the older passed one.
func TestNonCacheableBindingAcrossRestart(t *testing.T) {
	h := newHarness(t, nil)
	ext := filepath.Join(t.TempDir(), "external")
	os.WriteFile(ext, []byte("ok"), 0o644)
	s := h.session(h.workspace(strings.Replace(extConfig(ext), "sleep=150", "sleep=2000", 1), "x"), "a")
	r1 := h.verify(s)
	h.waitAll(r1)
	h.shutdown()
	h.e = h.open(nil)
	h.gate(s, gate.Passed)
	r2 := h.verify(s)
	time.Sleep(200 * time.Millisecond)
	h.shutdown()
	h.e = h.open(nil)
	if got, _ := h.e.Request(r2.ID); got.State != RequestInterrupted {
		t.Fatalf("r2 %s", got.State)
	}
	g := h.gate(s, gate.Unknown)
	if v := verdict(g, "integration"); v.Request != r2.ID {
		t.Fatalf("fell back to the older request: %+v", v)
	}
}

// Legacy evidence (no provenance; or a session but no request) for a
// non-cacheable check never authorises a current gate, even when a request
// record points at it; cacheable evidence of the bound request still does.
func TestLegacyNonCacheableEvidenceDoesNotAuthorise(t *testing.T) {
	h := newHarness(t, nil)
	ext := filepath.Join(t.TempDir(), "external")
	os.WriteFile(ext, []byte("ok"), 0o644)
	s := h.session(h.workspace(extConfig(ext), "x"), "a")
	r := h.waitAll(h.verify(s)).Request
	h.gate(s, gate.Passed)
	h.shutdown()
	// Rewrite the stored records without a request and without
	// session, no flag) would have sealed them.
	for _, legacy := range []func(*evidence.Evidence){
		func(e *evidence.Evidence) { e.Request = "" },
		func(e *evidence.Evidence) { e.Request, e.Session, e.NonCacheable = "", "", false },
	} {
		st, _ := storage.Open(filepath.Join(h.home, "state"))
		var ev evidence.Evidence
		id := r.check("integration").EvidenceID
		if err := st.Get(storage.Evidence, id, &ev); err != nil {
			t.Fatal(err)
		}
		legacy(&ev)
		ev.Seal()
		st.Put(storage.Evidence, id, &ev)
		st.Close() // checkpointed: the engine reopens the state
		h.e = h.open(nil)
		g := h.gate(s, gate.Unknown)
		if v := verdict(g, "integration"); (v.Status != "missing" && v.Status != "invalid_evidence") || !strings.Contains(v.Reason, "provenance") && !strings.Contains(v.Reason, "own verification request") {
			t.Fatalf("legacy evidence: %+v", v)
		}
		if verdict(g, "build").Status != "passed" {
			t.Fatalf("cacheable legacy evidence rejected: %+v", g.Verdicts)
		}
		h.shutdown()
	}
	h.e = h.open(nil)
	h.waitAll(h.verify(s))
	h.gate(s, gate.Passed)
}

func TestNonCacheableIsNeverSharedInFlight(t *testing.T) {
	h := newHarness(t, nil)
	cfg := strings.Replace(baseConfig, `"run": ["fake", "sleep=50"], "cacheable": false`, `"run": ["fake", "sleep=500"], "cacheable": false`, 1)
	a := h.session(h.workspace(cfg, "ok"), "a")
	b := h.session(h.workspace(cfg, "ok"), "b")
	ra, rb := h.verify(a), h.verify(b)
	wa, wb := h.waitAll(ra), h.waitAll(rb)
	ia, ib := wa.Request.check("integration"), wb.Request.check("integration")
	if ia.AttemptID == ib.AttemptID || ia.Shared || ib.Shared || ia.EvidenceID == ib.EvidenceID {
		t.Fatalf("non-cacheable shared: %+v %+v", ia, ib)
	}
}

func TestOptionalFailureDoesNotFailRequest(t *testing.T) {
	h := newHarness(t, nil)
	cfg := strings.Replace(baseConfig, `{"name": "lint", "run": ["fake", "pass"], "required": false}`, `{"name": "lint", "run": ["fake", "fail"], "required": false}`, 1)
	s := h.session(h.workspace(cfg, "ok"), "a")
	r := h.verify(s)
	w, _ := h.e.Wait(context.Background(), WaitInput{Request: r.ID, All: true})
	if w.Released != "complete" {
		t.Fatalf("optional failure released the wait early: %s", w.Released)
	}
	if w.Request.Result != ResultPassed || len(w.Request.OptionalFailed) != 1 || status(w.Request, "lint") != "failed" {
		t.Fatalf("%+v", w.Request)
	}
	h.gate(s, gate.Passed)
	// Waiting explicitly on the optional check reports its failure.
	r2, _ := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, Checks: []string{"lint"}})
	w2, _ := h.e.Wait(context.Background(), WaitInput{Request: r2.ID, Checks: []string{"lint"}})
	if w2.Released != "failure" {
		t.Fatal(w2.Released)
	}
}

func TestCancellingOneSharedConsumerKeepsExecution(t *testing.T) {
	h := newHarness(t, nil)
	cfg := strings.Replace(baseConfig, "sleep=100", "sleep=800", 1)
	a := h.session(h.workspace(cfg, "ok"), "a")
	b := h.session(h.workspace(cfg, "ok"), "b")
	ra, rb := h.verify(a), h.verify(b)
	time.Sleep(300 * time.Millisecond) // test is running and shared
	if _, err := h.e.Cancel(ra.ID); err != nil {
		t.Fatal(err)
	}
	w := h.waitAll(rb)
	if w.Request.Result != "passed" || h.f.count("test") != 1 {
		t.Fatalf("shared execution lost: %+v runs=%v", w.Request.Checks, h.f.runs)
	}
	got, _ := h.e.Request(ra.ID)
	if got.State != RequestCancelled {
		t.Fatal(got.State)
	}
}

func TestCancellingSoleConsumerStopsExecution(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=5000", 1), "ok"), "a")
	r := h.verify(s)
	time.Sleep(300 * time.Millisecond)
	t0 := time.Now()
	h.e.Cancel(r.ID)
	for h.e.Status().Running > 0 && time.Since(t0) < 3*time.Second {
		time.Sleep(20 * time.Millisecond)
	}
	if h.e.Status().Running != 0 {
		t.Fatal("cancelled execution still running")
	}
	h.gate(s, gate.Unknown)
}

func TestSupersessionCancelsUnwatchedWork(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=3000", 1), "ok")
	s := h.session(ws, "a")
	r1 := h.verify(s)
	time.Sleep(200 * time.Millisecond)
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("ok v2"), 0o644)
	r2 := h.verify(s)
	got, _ := h.e.Request(r1.ID)
	if got.State != RequestSuperseded {
		t.Fatal(got.State)
	}
	h.waitAll(r2)
	h.gate(s, gate.Passed)
}

func TestWaitedRequestIsNotSuperseded(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=1000", 1), "ok")
	s := h.session(ws, "a")
	r1 := h.verify(s)
	res := make(chan WaitResult, 1)
	go func() { res <- h.waitAll(r1) }()
	time.Sleep(200 * time.Millisecond)
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("ok v2"), 0o644)
	h.verify(s)
	if w := <-res; w.Request.State != RequestCompleted || w.Request.Result != "passed" {
		t.Fatalf("waited request was disturbed: %+v", w.Request)
	}
}

func TestSnapshotIsImmutableDuringExecution(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(`{"version":1,"project":{"id":"demo"},"defaults":{"image":"img:1","timeout_seconds":5},"checks":[{"name":"check","run":["fake","sleep=500","contains=main.txt=v1"]}]}`, "v1")
	s := h.session(ws, "a")
	r := h.verify(s)
	time.Sleep(100 * time.Millisecond)
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("v2"), 0o644) // edit during execution
	w := h.waitAll(r)
	if w.Request.Result != "passed" {
		t.Fatalf("execution saw the live workspace: %+v", w.Request.Checks)
	}
	h.gate(s, gate.Unknown) // live workspace (v2) has no evidence
}

func TestWaitReleasesOnFirstFailureOfWaitedChecks(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(`{"version":1,"project":{"id":"demo"},"defaults":{"image":"img:1","timeout_seconds":10},"checks":[{"name":"quick","run":["fake","fail"]},{"name":"slow","run":["fake","sleep=3000"]}]}`, "x"), "a")
	r := h.verify(s)
	t0 := time.Now()
	w, _ := h.e.Wait(context.Background(), WaitInput{Request: r.ID})
	if w.Released != "failure" || time.Since(t0) > 2*time.Second {
		t.Fatalf("%s after %v", w.Released, time.Since(t0))
	}
	// Waiting on an unrelated check is not released by that failure.
	w2, _ := h.e.Wait(context.Background(), WaitInput{Request: r.ID, Checks: []string{"slow"}})
	if w2.Released != "complete" || status(w2.Request, "slow") != "passed" {
		t.Fatal(w2.Released)
	}
}

func TestWaitTimeoutDoesNotCancelRequest(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=1500", 1), "ok"), "a")
	r := h.verify(s)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	w, _ := h.e.Wait(ctx, WaitInput{Request: r.ID})
	if w.Released != "timeout" {
		t.Fatal(w.Released)
	}
	if w := h.waitAll(r); w.Request.Result != "passed" {
		t.Fatal("request did not continue after the waiter left")
	}
	sess, _ := h.e.Session(s.ID)
	if sess.BlockedMs < 150 || sess.BlockedDeclaredMs != sess.BlockedMs || sess.BlockedIntegrationMs != 0 {
		t.Fatalf("blocked time not recorded: %+v", sess)
	}
}

func TestCrashAndTimeoutFailClosed(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(`{"version":1,"project":{"id":"demo"},"defaults":{"image":"img:1","timeout_seconds":1},"checks":[{"name":"c","run":["fake","crash"]}]}`, "x"), "a")
	w := h.waitAll(h.verify(s))
	if status(w.Request, "c") != "error" || w.Request.Result != "incomplete" {
		t.Fatalf("%+v", w.Request.Checks[0])
	}
	h.gate(s, gate.Unknown)
	s2 := h.session(h.workspace(`{"version":1,"project":{"id":"demo2"},"defaults":{"image":"img:1","timeout_seconds":1},"checks":[{"name":"c","run":["fake","sleep=3000"]}]}`, "x"), "b")
	w = h.waitAll(h.verify(s2))
	if status(w.Request, "c") != "timed_out" {
		t.Fatal(status(w.Request, "c"))
	}
	h.gate(s2, gate.Failed)
}

func TestCompletedSessionWithFailedGate(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(baseConfig, "bad"), "a")
	h.waitAll(h.verify(s))
	if _, err := h.e.EndSession(s.ID, false); err != nil {
		t.Fatal(err)
	}
	g, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID})
	if g.State != gate.Failed {
		t.Fatalf("ended session gate %s", g.State)
	}
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID}); !errors.Is(err, ErrSessionEnded) {
		t.Fatal(err)
	}
}

func TestQueueSaturation(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.MaxParallel = 1; o.MaxQueue = 5 })
	s := h.session(h.workspace(strings.Replace(baseConfig, "sleep=50", "sleep=2000", 1), "ok"), "a")
	s2 := h.session(h.workspace(strings.Replace(baseConfig, "sleep=50", "sleep=2000", 1), "other"), "b")
	h.verify(s)
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s2.ID}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("expected queue full, got %v", err)
	}
}

func TestConcurrencyBoundAndManySessions(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.MaxParallel = 3; o.MaxQueue = 1000 })
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ws := h.workspace(baseConfig, fmt.Sprintf("ok %d", i))
			s := h.session(ws, fmt.Sprintf("agent%d", i))
			for k := 0; k < 3; k++ {
				os.WriteFile(filepath.Join(ws, "main.txt"), []byte(fmt.Sprintf("ok %d/%d", i, k)), 0o644)
				r, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID})
				if err != nil {
					t.Error(err)
					return
				}
				if k == 2 {
					h.waitAll(r)
				}
			}
			if g, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID, Wait: true}); g.State != gate.Passed {
				t.Errorf("session %d gate %s", i, g.State)
			}
		}()
	}
	wg.Wait()
	if h.f.maxIn > 3 {
		t.Fatalf("concurrency bound exceeded: %d", h.f.maxIn)
	}
}

func TestStarvationPrevention(t *testing.T) {
	// One slot, a noisy session keeps the queue full; a quiet session's
	// request must still complete thanks to fair share and queue ageing.
	h := newHarness(t, func(o *Options) {
		o.MaxParallel, o.MaxQueue = 1, 1000
		o.Sched = scheduler.Config{Kind: scheduler.AgentAware, Slack: 0.25, MaxQueueAge: 500 * time.Millisecond}
	})
	cfg := `{"version":1,"project":{"id":"demo"},"defaults":{"image":"img:1","timeout_seconds":5},"checks":[{"name":"c1","run":["fake","sleep=40"],"cacheable":false},{"name":"c2","run":["fake","sleep=40"],"cacheable":false}]}`
	noisy := h.session(h.workspace(cfg, "n"), "noisy")
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			r, err := h.e.Submit(context.Background(), SubmitInput{Session: noisy.ID})
			if err == nil {
				// Keeps itself blocked => preferred by agent-aware
				// scheduling. Not h.waitAll: its t.Fatal would run on this
				// goroutine when the engine shuts down after the test.
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				h.e.Wait(ctx, WaitInput{Request: r.ID})
				cancel()
			}
		}
	}()
	defer close(stop)
	time.Sleep(200 * time.Millisecond)
	quiet := h.session(h.workspace(strings.Replace(cfg, `"demo"`, `"demo"`, 1), "q"), "quiet")
	t0 := time.Now()
	r := h.verify(quiet) // not waited on: never "blocked"
	for time.Since(t0) < 10*time.Second {
		got, _ := h.e.Request(r.ID)
		if got.State == RequestCompleted {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("quiet session starved")
}

func TestGracefulShutdownInterruptsAndRestartRecovers(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=3000", 1), "ok"), "a")
	r := h.verify(s)
	time.Sleep(300 * time.Millisecond)
	h.shutdown()
	h.e = h.open(nil)
	got, err := h.e.Request(r.ID)
	if err != nil || got.State != RequestInterrupted || status(got, "test") != "interrupted" {
		t.Fatalf("%v %+v", err, got)
	}
	h.gate(s, gate.Unknown)
	h.waitAll(h.verify(s)) // a new request works after restart
	h.gate(s, gate.Passed)
}

func TestCrashRecoveryNeverRestoresRunningAsPassed(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=3000", 1), "ok"), "a")
	r := h.verify(s)
	time.Sleep(300 * time.Millisecond)
	// Simulate a crash: a second daemon opens the same state while the first
	// never shut down (its records still say queued/running).
	crashed := h.e
	h.e = h.open(nil)
	got, _ := h.e.Request(r.ID)
	if got.State != RequestInterrupted {
		t.Fatalf("recovered request state %s", got.State)
	}
	for _, c := range got.Checks {
		if c.Status == "passed" && c.Check == "test" {
			t.Fatal("running check restored as passed")
		}
	}
	h.gate(s, gate.Unknown)
	crashed.Shutdown()
}

func TestTamperedEvidenceIgnoredOnRecovery(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "bad")
	s := h.session(ws, "a")
	h.waitAll(h.verify(s))
	h.gate(s, gate.Failed)
	h.shutdown()
	// Flip a failed verdict to passed on disk.
	files, _ := filepath.Glob(filepath.Join(h.home, "state", "evidence", "*.json"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		os.WriteFile(f, []byte(strings.ReplaceAll(string(b), `"outcome":"failed"`, `"outcome":"passed"`)), 0o600)
	}
	h.e = h.open(nil)
	if g, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID}); g.State == gate.Passed {
		t.Fatal("tampered evidence produced a passed gate")
	}
}
