package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/gate"
)

func fastDebounce(o *Options) { o.Debounce, o.DebounceMax = 60*time.Millisecond, 300*time.Millisecond }

func (h *harness) requestsOf(s *Session) []*Request {
	return h.e.Requests(RequestFilter{Session: s.ID})
}

func (h *harness) eventually(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %s", what)
}

func TestSignalStormCoalescesIntoOneRequest(t *testing.T) {
	h := newHarness(t, fastDebounce)
	ws := h.workspace(baseConfig, "ok")
	s := h.session(ws, "a")
	var last ChangeResult
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := h.e.Signal(ChangeInput{Session: s.ID, Source: "test", Dedup: fmt.Sprintf("tool-%d", i)})
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			if r.Token > last.Token {
				last = r
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	w, err := h.e.Watch(ctx, WatchInput{Session: s.ID, Token: last.Token})
	if err != nil || w.Status != WatchPassed {
		t.Fatalf("%v %+v", err, w)
	}
	if n := len(h.requestsOf(s)); n != 1 {
		t.Fatalf("storm produced %d requests", n)
	}
	// Duplicate delivery of an already-seen event is a no-op.
	if r, _ := h.e.Signal(ChangeInput{Session: s.ID, Dedup: "tool-7"}); !r.Duplicate || r.Token != last.Token {
		t.Fatalf("duplicate not detected: %+v", r)
	}
	// A signal for unchanged content does not create a request.
	r, _ := h.e.Signal(ChangeInput{Session: s.ID, Dedup: "tool-x"})
	w, _ = h.e.Watch(ctx, WatchInput{Session: s.ID, Token: r.Token})
	// The pass was already reported to the first watcher: told once only.
	if w.Status != WatchReported || len(h.requestsOf(s)) != 1 {
		t.Fatalf("unchanged workspace re-verified: %+v, %d requests", w, len(h.requestsOf(s)))
	}
	// New and deleted files are changes.
	os.WriteFile(filepath.Join(ws, "new.txt"), []byte("n"), 0o644)
	r, _ = h.e.Signal(ChangeInput{Session: s.ID})
	h.e.Watch(ctx, WatchInput{Session: s.ID, Token: r.Token})
	os.Remove(filepath.Join(ws, "new.txt"))
	r, _ = h.e.Signal(ChangeInput{Session: s.ID})
	w, _ = h.e.Watch(ctx, WatchInput{Session: s.ID, Token: r.Token})
	reqs := h.requestsOf(s)
	if len(reqs) != 2 || w.Request.ID != reqs[1].ID {
		// Deleting the file restores the first snapshot; the latest request
		// (for new.txt) differs, so a request is made... unless reused.
		if len(reqs) != 3 {
			t.Fatalf("new/deleted files: %d requests", len(reqs))
		}
	}
}

func TestWatchSupersededAndFailureDeliveredOnce(t *testing.T) {
	h := newHarness(t, fastDebounce)
	ws := h.workspace(baseConfig, "bad")
	s := h.session(ws, "a")
	r1, _ := h.e.Signal(ChangeInput{Session: s.ID})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	older := make(chan WatchResult, 1)
	go func() { w, _ := h.e.Watch(ctx, WatchInput{Session: s.ID, Token: r1.Token}); older <- w }()
	time.Sleep(20 * time.Millisecond)
	r2, _ := h.e.Signal(ChangeInput{Session: s.ID})
	if w := <-older; w.Status != WatchSuperseded {
		t.Fatalf("older watcher: %+v", w)
	}
	w, _ := h.e.Watch(ctx, WatchInput{Session: s.ID, Token: r2.Token})
	if w.Status != WatchFailed || w.Request == nil || status(w.Request, "build") != "failed" {
		t.Fatalf("latest watcher: %+v", w)
	}
	// Another watcher for the same state does not repeat the feedback.
	w, _ = h.e.Watch(ctx, WatchInput{Session: s.ID, Token: r2.Token})
	if w.Status != WatchReported {
		t.Fatalf("failure delivered twice: %+v", w)
	}
}

func TestBackgroundWaitDoesNotBlockOrProtect(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=2000", 1), "ok")
	s := h.session(ws, "a")
	r1 := h.verify(s)
	done := make(chan WaitResult, 1)
	go func() {
		w, _ := h.e.Wait(context.Background(), WaitInput{Request: r1.ID, Kind: WaitBackground})
		done <- w
	}()
	time.Sleep(100 * time.Millisecond)
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("ok 2"), 0o644)
	h.verify(s)
	if w := <-done; w.Released != "request_ended" || w.Request.State != RequestSuperseded {
		t.Fatalf("background wait protected its request: %+v", w)
	}
	sess, _ := h.e.Session(s.ID)
	if sess.BlockedMs != 0 {
		t.Fatalf("background wait counted as blocked: %d", sess.BlockedMs)
	}
	if _, err := h.e.Wait(context.Background(), WaitInput{Request: r1.ID, Kind: "bogus"}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestAttachIsIdempotentAndResumes(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	h.approve(ws)
	in := AttachInput{Provider: "claude-code", ProviderSession: "abc-123", Workspace: ws, Source: "startup"}
	a, err := h.e.Attach(in)
	if err != nil || !a.Created || !a.PolicyApproved || a.Session.Instrumentation != InstrIntegration {
		t.Fatalf("%v %+v", err, a)
	}
	b, _ := h.e.Attach(in) // duplicate start
	if b.Created || b.Session.ID != a.Session.ID {
		t.Fatalf("duplicate created a session: %+v", b)
	}
	h.e.EndSession(a.Session.ID, false)
	in.Source = "resume"
	c, _ := h.e.Attach(in)
	if !c.Resumed || c.Session.ID != a.Session.ID || c.Session.State != SessionActive {
		t.Fatalf("resume: %+v", c)
	}
	// Same provider session id in another workspace is another session.
	d, _ := h.e.Attach(AttachInput{Provider: "claude-code", ProviderSession: "abc-123", Workspace: h.workspace(baseConfig, "ok")})
	if d.Session.ID == a.Session.ID {
		t.Fatal("workspaces merged")
	}
	// Survives restart.
	h.shutdown()
	h.e = h.open(nil)
	e, _ := h.e.Attach(in)
	if e.Session.ID != a.Session.ID || e.Created {
		t.Fatalf("after restart: %+v", e)
	}
	for _, bad := range []AttachInput{{Provider: "x", ProviderSession: "../etc", Workspace: ws}, {Provider: "", ProviderSession: "a", Workspace: ws}} {
		if _, err := h.e.Attach(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %+v", bad)
		}
	}
	// Children: duplicates and out-of-order stop.
	sid := a.Session.ID
	h.e.Child(ChildInput{Session: sid, AgentID: "ag1", Type: "Explore", Event: "start"})
	h.e.Child(ChildInput{Session: sid, AgentID: "ag1", Event: "start"})
	h.e.Child(ChildInput{Session: sid, AgentID: "ag2", Event: "stop"})
	h.e.Child(ChildInput{Session: sid, AgentID: "ag1", Event: "stop"})
	got, _ := h.e.Session(sid)
	if len(got.Children) != 2 || got.Children[0].EndedAt.IsZero() || got.Children[1].StartedAt.IsZero() == false {
		t.Fatalf("children %+v", got.Children)
	}
}

func TestBoundaryBlocksOnlyWhenUsefulAndNeverLoops(t *testing.T) {
	h := newHarness(t, fastDebounce)
	ws := h.workspace(baseConfig, "bad")
	h.approve(ws)
	a, _ := h.e.Attach(AttachInput{Provider: "claude-code", ProviderSession: "s1", Workspace: ws})
	sid := a.Session.ID
	ctx := context.Background()
	b, err := h.e.Boundary(ctx, BoundaryInput{Session: sid, Block: true, MaxBlocks: 2, Correlation: "turn-1"})
	if err != nil || b.Decision != DecisionBlock || b.Gate.State != gate.Failed || b.Feedback == nil || b.Feedback.Result != "failed" {
		t.Fatalf("%v %+v", err, b)
	}
	// Same workspace, agent did not change anything: never block again.
	b, _ = h.e.Boundary(ctx, BoundaryInput{Session: sid, Block: true, MaxBlocks: 2})
	if b.Decision != DecisionAllow || b.Gate.State != gate.Failed || !strings.Contains(b.Why, "did not change") {
		t.Fatalf("looped: %+v", b)
	}
	// A different, still failing workspace blocks once more, then the limit applies.
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("bad 2"), 0o644)
	if b, _ = h.e.Boundary(ctx, BoundaryInput{Session: sid, Block: true, MaxBlocks: 2}); b.Decision != DecisionBlock {
		t.Fatalf("second failure: %+v", b)
	}
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("bad 3"), 0o644)
	if b, _ = h.e.Boundary(ctx, BoundaryInput{Session: sid, Block: true, MaxBlocks: 2}); b.Decision != DecisionAllow || !strings.Contains(b.Why, "limit") {
		t.Fatalf("limit: %+v", b)
	}
	// Fixed: passes and resets the counter.
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("ok"), 0o644)
	b, _ = h.e.Boundary(ctx, BoundaryInput{Session: sid, Block: true})
	if b.Decision != DecisionAllow || b.Gate.State != gate.Passed || b.WaitedMs <= 0 {
		t.Fatalf("fixed: %+v", b)
	}
	s, _ := h.e.Session(sid)
	if s.BoundaryBlocks != 0 || s.BlockedIntegrationMs <= 0 || s.BlockedDeclaredMs != 0 {
		t.Fatalf("session after boundary: %+v", s)
	}
	// Reporting-only mode never blocks.
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("bad 4"), 0o644)
	if b, _ = h.e.Boundary(ctx, BoundaryInput{Session: sid, Block: false}); b.Decision != DecisionAllow || b.Gate.State != gate.Failed {
		t.Fatalf("report mode: %+v", b)
	}
	// Freshness: the policy has a required non-cacheable check, so a
	// repeated boundary for the same content runs a new request, and the
	// gate is bound to it, not to the earlier request.
	n := len(h.requestsOf(s))
	b, _ = h.e.Boundary(ctx, BoundaryInput{Session: sid})
	if len(h.requestsOf(s)) != n+1 || b.Request == nil || !boundTo(b.Gate, "integration", b.Request.ID) {
		t.Fatalf("boundary with a non-cacheable required check reused a completed request: %+v", b)
	}
	if s, _ = h.e.Session(sid); s.Completion == nil || s.Completion.Gate != "failed" || s.Completion.Mode != "report" || s.Completion.Request != b.Request.ID {
		t.Fatalf("completion not recorded: %+v", s.Completion)
	}
}

// Without non-cacheable required checks, an immediately repeated boundary
// for the same content reuses the completed request (cacheable evidence
// is bound to the content identity).
func TestBoundaryReusesCompletedRequestForCacheableChecks(t *testing.T) {
	h := newHarness(t, fastDebounce)
	ws := h.workspace(strings.Replace(baseConfig, `"cacheable": false`, `"required": false, "cacheable": false`, 1), "ok")
	h.approve(ws)
	a, _ := h.e.Attach(AttachInput{Provider: "claude-code", ProviderSession: "s1", Workspace: ws})
	ctx := context.Background()
	b, _ := h.e.Boundary(ctx, BoundaryInput{Session: a.Session.ID, Block: true})
	if b.Gate.State != gate.Passed {
		t.Fatalf("%+v", b)
	}
	n := len(h.requestsOf(a.Session))
	h.e.Boundary(ctx, BoundaryInput{Session: a.Session.ID})
	if len(h.requestsOf(a.Session)) != n {
		t.Fatal("unchanged workspace re-verified at the boundary")
	}
}

func TestBoundaryTimeoutAndNoPolicyDoNotBlock(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=4000", 1), "ok")
	h.approve(ws)
	a, _ := h.e.Attach(AttachInput{Provider: "codex", ProviderSession: "t1", Workspace: ws})
	b, _ := h.e.Boundary(context.Background(), BoundaryInput{Session: a.Session.ID, Block: true, TimeoutSeconds: 1})
	if b.Decision != DecisionAllow || b.Gate.State != gate.Pending {
		t.Fatalf("timeout: %+v", b)
	}
	ws2 := h.workspace(strings.Replace(baseConfig, `"demo"`, `"other"`, 1), "ok")
	c, _ := h.e.Attach(AttachInput{Provider: "codex", ProviderSession: "t2", Workspace: ws2})
	if c.PolicyApproved {
		t.Fatal("policy approved implicitly")
	}
	b, _ = h.e.Boundary(context.Background(), BoundaryInput{Session: c.Session.ID, Block: true})
	if b.Decision != DecisionAllow || b.Feedback.NextAction != "ask_developer_to_approve_policy" {
		t.Fatalf("no policy: %+v", b)
	}
}

func TestLimitsAndDrain(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.Limits.MaxActiveSessions = 2 })
	ws := h.workspace(strings.Replace(baseConfig, "sleep=100", "sleep=600", 1), "ok")
	s := h.session(ws, "a")
	h.session(ws, "b")
	if _, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "c"}); !errors.Is(err, ErrLimit) {
		t.Fatalf("session limit: %v", err)
	}
	r := h.verify(s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if left := h.e.Drain(ctx); left != 0 {
		t.Fatalf("drain left %d", left)
	}
	got, _ := h.e.Request(r.ID)
	if got.State != RequestCompleted || got.Result != ResultPassed {
		t.Fatalf("drain did not let the request finish: %+v", got)
	}
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID}); !errors.Is(err, ErrStopped) {
		t.Fatalf("draining accepted new work: %v", err)
	}
	if !h.e.Status().Draining {
		t.Fatal("status")
	}
}

func TestEventsCarryCorrelation(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(baseConfig, "ok"), "a")
	r := h.verify(s)
	h.e.Wait(context.Background(), WaitInput{Request: r.ID, Kind: WaitIntegration, Correlation: "turn-9"})
	found := false
	for _, ev := range h.opts.Events.Recent(0, nil) {
		if ev.Type == events.AgentWaitEnded && ev.Data["correlation"] == "turn-9" && ev.Data["kind"] == WaitIntegration {
			found = true
		}
	}
	if !found {
		t.Fatal("correlation id not recorded")
	}
}

func boundTo(g *GateResult, check, req string) bool {
	for _, v := range g.Verdicts {
		if v.Check == check {
			return v.Request == req
		}
	}
	return false
}

// A background pass is announced only when every required check passed: a
// required check that errored while an optional check still runs is not a
// pass (the request ends errored and the watcher hears no success).
func TestWatchNeverReportsPassForErroredRequiredCheck(t *testing.T) {
	h := newHarness(t, fastDebounce)
	ws := h.workspace(`{
 "version": 1,
 "project": {"id": "demo"},
 "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [
  {"name": "build", "run": ["fake", "crash"]},
  {"name": "lint", "run": ["fake", "sleep=600"], "required": false}
 ]
}`, "ok")
	s := h.session(ws, "a")
	r, _ := h.e.Signal(ChangeInput{Session: s.ID})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	w, err := h.e.Watch(ctx, WatchInput{Session: s.ID, Token: r.Token})
	if err != nil {
		t.Fatal(err)
	}
	if w.Status == WatchPassed || w.Status == WatchReported {
		t.Fatalf("errored required check announced as a pass: %+v", w)
	}
	if w.Request == nil || status(w.Request, "build") != "error" {
		t.Fatalf("unexpected watch result: %+v", w)
	}
}

// A request for content that an earlier, superseded request of the session
// is already verifying adopts the running execution instead of cancelling
// and restarting it; a request for changed content still cancels it.
func TestSupersedingRequestAdoptsIdenticalExecutions(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(`{"version": 2, "project": {"id": "adopt"}, "defaults": {"image": "img:1", "timeout_seconds": 10},
 "checks": [{"name": "slow", "run": ["fake", "sleep=700", "contains=main.txt=ok"]}]}`, "ok")
	s := h.session(ws, "a")
	runs := func() int { h.f.mu.Lock(); defer h.f.mu.Unlock(); return h.f.runs["slow"] }
	submit := func(in SubmitInput) *Request {
		in.Session = s.ID
		r, err := h.e.Submit(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r1 := submit(SubmitInput{})
	h.eventually("first execution running", func() bool { return runs() == 1 })
	r2 := submit(SubmitInput{Trigger: "manual"})
	if r2.check("slow").AttemptID != r1.check("slow").AttemptID || r2.check("slow").Disposition != DispShared {
		t.Fatalf("identical execution restarted: %s then %s (%s)", r1.check("slow").AttemptID, r2.check("slow").AttemptID, r2.check("slow").Disposition)
	}
	if w := h.waitAll(r2); w.Request.Result != ResultPassed || runs() != 1 {
		t.Fatalf("adopted execution: %s after %d runs", w.Request.Result, runs())
	}
	if old, _ := h.e.Request(r1.ID); old.State != RequestSuperseded {
		t.Fatalf("first request: %s", old.State)
	}
	// Changed content: the old execution no longer applies and is cancelled.
	r3 := submit(SubmitInput{NoReuse: true})
	h.eventually("third execution running", func() bool { return runs() == 2 })
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte("ok, changed"), 0o644)
	r4 := submit(SubmitInput{})
	if r4.check("slow").AttemptID == r3.check("slow").AttemptID {
		t.Fatal("changed content joined the old execution")
	}
	if w := h.waitAll(r4); w.Request.Result != ResultPassed || runs() != 3 {
		t.Fatalf("changed content: %s after %d runs", w.Request.Result, runs())
	}
	if old := h.done(r3); old.check("slow").Status != "superseded" {
		t.Fatalf("old execution for changed content: %s", old.check("slow").Status)
	}
}
