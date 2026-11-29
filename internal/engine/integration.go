package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/feedback"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/snapshot"
	"github.com/mihnk/aheadloop/internal/storage"
)

// ---------- provider sessions ----------

func providerKey(provider, providerSession, workspace string) string {
	return provider + "\x00" + providerSession + "\x00" + workspace
}

// AttachInput associates an agent provider's session with an Aheadloop
// session (created on first sight, reused on resume and duplicates).
type AttachInput struct {
	Provider        string `json:"provider"`
	ProviderSession string `json:"provider_session"`
	Workspace       string `json:"workspace"`
	Source          string `json:"source,omitempty"` // startup resume clear compact fork (provider-defined)
	Developer       string `json:"developer,omitempty"`
	Team            string `json:"team,omitempty"`
	// Remote sessions; see StartSessionInput.
	Project string `json:"project,omitempty"`
	Client  string `json:"-"`
}

// providerScope keys provider sessions: the workspace, and for remote
// sessions the client identity too (paths are only labels there).
func (s *Session) providerScope() string {
	if s.Remote {
		return s.Client + "@" + s.Workspace
	}
	return s.Workspace
}

func (e *Engine) attachScope(ws, client string) (string, error) {
	if !e.remote() {
		return resolveWorkspace(ws)
	}
	w, err := remoteWorkspace(ws)
	if err != nil {
		return "", err
	}
	return client + "@" + w, nil
}

// AttachResult is the associated session.
type AttachResult struct {
	Session *Session `json:"session"`
	Created bool     `json:"created"`
	Resumed bool     `json:"resumed"`
	// PolicyApproved is false when the project has no approved policy yet:
	// verification cannot run until a developer approves one.
	PolicyApproved bool   `json:"policy_approved"`
	PolicyRevision string `json:"policy_revision,omitempty"`
}

var providerSessionOK = func(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}

// Attach finds or creates the session for a provider session. Duplicate
// and out-of-order start events are idempotent: the same provider session
// in the same workspace always maps to the same Aheadloop session, and an
// ended session is reactivated when the provider resumes it.
func (e *Engine) Attach(in AttachInput) (*AttachResult, error) {
	if in.Provider == "" || len(in.Provider) > 32 || !providerSessionOK(in.ProviderSession) {
		return nil, fmt.Errorf("%w: provider and provider_session are required", ErrInvalid)
	}
	scope, err := e.attachScope(in.Workspace, in.Client)
	if err != nil {
		return nil, err
	}
	ws := scope
	if e.remote() {
		ws = strings.TrimPrefix(scope, in.Client+"@")
	}
	key := providerKey(in.Provider, in.ProviderSession, scope)
	var res *AttachResult
	derr := e.do(func() {
		id, ok := e.providers[key]
		s := e.sessions[id]
		if !ok || s == nil {
			return
		}
		res = &AttachResult{}
		if s.State == SessionEnded {
			s.State, s.EndedAt = SessionActive, time.Time{}
			res.Resumed = true
			e.persist(storage.Sessions, s.ID, s)
			ev := e.sessEvent(events.SessionResumed, s)
			ev.Data = map[string]any{"source": cleanLabel(in.Source, "")}
			e.emit(ev)
		}
		res.Session = copySession(s)
	})
	if derr != nil {
		return nil, derr
	}
	if res == nil {
		s, err := e.startSession(StartSessionInput{Workspace: ws, Agent: in.Provider, Developer: in.Developer, Team: in.Team, Project: in.Project, Client: in.Client}, in.Provider, in.ProviderSession)
		if err != nil {
			return nil, err
		}
		res = &AttachResult{Session: s, Created: true}
	}
	if rev, _, err := e.approved(res.Session.ProjectID); err == nil {
		res.PolicyApproved, res.PolicyRevision = true, rev.ID
	} else if errors.Is(err, ErrStopped) {
		return nil, err
	}
	return res, nil
}

// FindProviderSession returns the session for a provider session, if any.
func (e *Engine) FindProviderSession(provider, providerSession, workspace string) (*Session, error) {
	return e.FindProviderSessionFor(provider, providerSession, workspace, "")
}

// FindProviderSessionFor is FindProviderSession for a remote client identity.
func (e *Engine) FindProviderSessionFor(provider, providerSession, workspace, client string) (*Session, error) {
	ws, err := e.attachScope(workspace, client)
	if err != nil {
		return nil, err
	}
	var out *Session
	if err := e.do(func() {
		if s := e.sessions[e.providers[providerKey(provider, providerSession, ws)]]; s != nil {
			out = copySession(s)
		}
	}); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrNotFound
	}
	return out, nil
}

// ChildInput reports a subagent starting or stopping.
type ChildInput struct {
	Session string `json:"session"`
	AgentID string `json:"agent_id"`
	Type    string `json:"agent_type,omitempty"`
	Event   string `json:"event"` // start | stop
}

// Child records a subagent. Duplicate starts are ignored; a stop without a
// start is recorded as a child that already ended.
func (e *Engine) Child(in ChildInput) error {
	if !providerSessionOK(in.AgentID) || (in.Event != "start" && in.Event != "stop") {
		return fmt.Errorf("%w: agent_id and event (start|stop) are required", ErrInvalid)
	}
	var err error
	derr := e.do(func() {
		s := e.sessions[in.Session]
		if s == nil {
			err = ErrNotFound
			return
		}
		now := time.Now().UTC()
		i := slices.IndexFunc(s.Children, func(c ChildAgent) bool { return c.ID == in.AgentID })
		if i < 0 {
			if len(s.Children) >= MaxChildren {
				s.Children = s.Children[1:]
			}
			s.Children = append(s.Children, ChildAgent{ID: in.AgentID, Type: cleanLabel(in.Type, "")})
			i = len(s.Children) - 1
		}
		c := &s.Children[i]
		typ := events.AgentChildStarted
		switch {
		case in.Event == "start" && c.StartedAt.IsZero():
			c.StartedAt = now
		case in.Event == "stop" && c.EndedAt.IsZero():
			c.EndedAt = now
			typ = events.AgentChildEnded
		default:
			return // duplicate
		}
		e.persist(storage.Sessions, s.ID, s)
		ev := e.sessEvent(typ, s)
		ev.Data = map[string]any{"agent_id": c.ID, "agent_type": c.Type}
		e.emit(ev)
	})
	if derr != nil {
		return derr
	}
	return err
}

// ---------- change coordination ----------

// changeState is a session's change debouncer (loop-owned).
type changeState struct {
	seq      int64 // last signal token issued
	covered  int64 // highest token whose workspace state has a request
	request  string
	first    time.Time // first signal of the current burst
	last     time.Time
	timer    *time.Timer
	flushing bool
	dirty    bool
	seen     []string // recent dedup keys (bounded)
	lastErr  string
}

const maxSeen = 256

func (s *Session) changes() *changeState {
	if s.ch == nil {
		s.ch = &changeState{}
	}
	return s.ch
}

// stopChanges cancels a pending debounce (loop only).
func (e *Engine) stopChanges(s *Session) {
	if s.ch != nil && s.ch.timer != nil {
		s.ch.timer.Stop()
		s.ch.timer = nil
	}
}

// ChangeInput signals that the workspace may have changed (for example
// after an agent's edit or shell command).
type ChangeInput struct {
	Session string `json:"session"`
	Source  string `json:"source,omitempty"` // e.g. claude-code:PostToolUse:Edit
	// Dedup, if set, makes repeated delivery of the same event a no-op
	// (for example the provider's tool_use_id).
	Dedup string `json:"dedup,omitempty"`
}

// ChangeResult acknowledges a signal.
type ChangeResult struct {
	Token     int64 `json:"token"`
	Duplicate bool  `json:"duplicate,omitempty"`
	Pending   bool  `json:"pending"`
}

// Signal records a possible workspace change. Signals are coalesced: one
// verification runs after the burst settles (Debounce of quiet, at most
// DebounceMax after the first signal), and only if the workspace content
// differs from the session's latest request. Per session at most one timer
// and one capture are pending, so signal storms cannot queue work.
func (e *Engine) Signal(in ChangeInput) (ChangeResult, error) {
	var res ChangeResult
	var err error
	derr := e.do(func() {
		s := e.sessions[in.Session]
		switch {
		case s == nil:
			err = ErrNotFound
			return
		case s.State != SessionActive:
			err = ErrSessionEnded
			return
		case e.stopping || e.draining:
			err = ErrStopped
			return
		}
		ch := s.changes()
		if in.Dedup != "" {
			k := cleanLabel(in.Dedup, "")
			if slices.Contains(ch.seen, k) {
				res = ChangeResult{Token: ch.seq, Duplicate: true, Pending: ch.covered < ch.seq}
				return
			}
			ch.seen = append(ch.seen, k)
			if len(ch.seen) > maxSeen {
				ch.seen = ch.seen[len(ch.seen)-maxSeen:]
			}
		}
		now := time.Now()
		ch.seq++
		if ch.timer == nil && !ch.flushing {
			ch.first = now
		}
		ch.last = now
		e.scheduleFlush(s)
		ev := e.sessEvent(events.ChangeObserved, s)
		ev.Data = map[string]any{"source": cleanLabel(in.Source, ""), "token": ch.seq}
		e.emit(ev)
		res = ChangeResult{Token: ch.seq, Pending: true}
		e.releaseWatches() // older watchers are now superseded
	})
	if derr != nil {
		return res, derr
	}
	return res, err
}

func (e *Engine) scheduleFlush(s *Session) {
	ch := s.changes()
	if ch.flushing {
		ch.dirty = true
		return
	}
	due := ch.last.Add(e.o.Debounce)
	if lim := ch.first.Add(e.o.DebounceMax); lim.Before(due) {
		due = lim
	}
	d := max(time.Until(due), 0)
	if ch.timer != nil {
		ch.timer.Stop()
	}
	id := s.ID
	ch.timer = time.AfterFunc(d, func() { e.post(func() { e.startFlush(id) }) })
}

// startFlush runs on the loop when the debounce timer fires.
func (e *Engine) startFlush(id string) {
	s := e.sessions[id]
	if s == nil || s.State != SessionActive || e.stopping || e.draining {
		return
	}
	ch := s.changes()
	ch.timer = nil
	if ch.flushing {
		ch.dirty = true
		return
	}
	ch.flushing = true
	token := ch.seq
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		reqID, unchanged, err := e.flush(context.Background(), id, "change", false)
		e.post(func() { e.endFlush(id, token, reqID, unchanged, err) })
	}()
}

func (e *Engine) endFlush(id string, token int64, reqID string, unchanged bool, err error) {
	s := e.sessions[id]
	if s == nil {
		return
	}
	ch := s.changes()
	ch.flushing = false
	if err != nil {
		ch.lastErr = err.Error()
	} else {
		ch.lastErr = ""
		if token > ch.covered {
			ch.covered, ch.request = token, reqID
		}
		if unchanged {
			ev := e.sessEvent(events.ChangeCoalesced, s)
			ev.Request = reqID
			ev.Data = map[string]any{"token": token, "reason": "workspace content unchanged since request"}
			e.emit(ev)
		}
	}
	if ch.dirty || ch.seq > token {
		ch.dirty = false
		ch.first = time.Now()
		if s.State == SessionActive && !e.stopping && !e.draining {
			e.scheduleFlush(s)
		}
	}
	e.releaseWatches()
}

// flush makes sure the session's current workspace content has a request:
// it hashes the workspace (no copy) and reuses the latest request when the
// content is unchanged; otherwise it submits a new request. Runs outside
// the loop.
// flush verifies the session's workspace, reusing the latest request when
// the content is unchanged. With fresh, only a request that is still active
// is reused: a completed one is not, because its non-cacheable results may
// depend on state outside the snapshot (completion-boundary freshness).
func (e *Engine) flush(ctx context.Context, id, trigger string, fresh bool) (reqID string, unchanged bool, err error) {
	s, err := e.Session(id)
	if err != nil {
		return "", false, err
	}
	_, cfg, err := e.approved(s.ProjectID)
	if err != nil {
		return "", false, err
	}
	var h string
	if s.Remote {
		// Remote session : the workspace is on the client; its
		// identity is the snapshot the client registered (its hook syncs
		// before every change and boundary call). The server never reads a
		// client path, even when one happens to exist on the server host.
		if s.Reported == "" {
			return "", false, fmt.Errorf("%w: %v", ErrInvalid, ErrNotReported)
		}
		h = s.Reported
	} else {
		if _, err := resolveWorkspace(s.Workspace); err != nil {
			return "", false, fmt.Errorf("%w: workspace %s no longer exists", ErrInvalid, s.Workspace)
		}
		h, _, err = snapshot.Hash(ctx, s.Workspace, snapOpts(cfg))
		if err != nil {
			return "", false, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	var reuse string
	if err := e.do(func() { reuse = e.reusable(id, h, fresh) }); err != nil {
		return "", false, err
	}
	if reuse != "" {
		return reuse, true, nil
	}
	r, err := e.Submit(ctx, SubmitInput{Session: id, Trigger: trigger})
	if err != nil {
		return "", false, err
	}
	return r.ID, false, nil
}

// reusable returns the session's latest request if it is for snapshot h,
// runs the current approved policy, and is active (or, unless activeOnly,
// completed).
func (e *Engine) reusable(id, h string, activeOnly bool) string {
	s := e.sessions[id]
	if s == nil {
		return ""
	}
	if r := e.requests[s.LastRequest]; r != nil && r.Snapshot == h && (r.State == RequestActive || (!activeOnly && r.State == RequestCompleted)) {
		if p := e.projects[r.ProjectID]; p != nil && p.Approved == r.PolicyRevision {
			return r.ID
		}
	}
	return ""
}

// ---------- background watch (asynchronous agent feedback) ----------

// Watch statuses.
const (
	WatchSuperseded = "superseded" // a newer change signal exists; a newer watcher reports
	WatchFailed     = "failed"     // required checks failed (feedback attached)
	WatchPassed     = "passed"
	WatchIncomplete = "incomplete" // required checks ended without verdicts
	WatchReported   = "already_reported"
	WatchTimeout    = "timeout"
	WatchEnded      = "session_ended"
	WatchStopped    = "daemon_stopping"
	WatchError      = "error" // the change could not be verified (see Error)
)

// WatchInput waits, without blocking the agent, for the verification of
// the workspace state a change signal (Token) observed.
type WatchInput struct {
	Session string `json:"session"`
	Token   int64  `json:"token"`
}

// WatchResult is the outcome of a watch.
type WatchResult struct {
	Status  string   `json:"status"`
	Request *Request `json:"request,omitempty"`
	Error   string   `json:"error,omitempty"`
}

type watcher struct {
	session string
	token   int64
	reply   chan WatchResult
}

// Watch blocks until the request covering the signal resolves its required
// checks, a newer signal supersedes this watcher, or ctx ends. A failure is
// reported to at most one watcher per request (deduplicated delivery).
func (e *Engine) Watch(ctx context.Context, in WatchInput) (WatchResult, error) {
	reply := make(chan WatchResult, 1)
	w := &watcher{session: in.Session, token: in.Token, reply: reply}
	var err error
	derr := e.do(func() {
		s := e.sessions[in.Session]
		if s == nil {
			err = ErrNotFound
			return
		}
		if in.Token <= 0 || in.Token > s.changes().seq {
			err = fmt.Errorf("%w: unknown change token %d", ErrInvalid, in.Token)
			return
		}
		e.watches = append(e.watches, w)
		e.releaseWatches()
	})
	if derr != nil {
		return WatchResult{}, derr
	}
	if err != nil {
		return WatchResult{}, err
	}
	select {
	case r := <-reply:
		if err := e.do(func() {}); err != nil { // durable before it is returned
			return WatchResult{}, err
		}
		return r, nil
	case <-ctx.Done():
		removed := false
		e.do(func() {
			if i := slices.Index(e.watches, w); i >= 0 {
				e.watches = slices.Delete(e.watches, i, i+1)
				removed = true
			}
		})
		if !removed {
			return <-reply, nil
		}
		return WatchResult{Status: WatchTimeout}, nil
	}
}

func (e *Engine) watchResult(w *watcher) (WatchResult, bool) {
	s := e.sessions[w.session]
	if s == nil || s.State != SessionActive {
		return WatchResult{Status: WatchEnded}, true
	}
	ch := s.changes()
	if ch.seq > w.token {
		return WatchResult{Status: WatchSuperseded}, true
	}
	if ch.covered < w.token {
		if ch.lastErr != "" && !ch.flushing && ch.timer == nil {
			return WatchResult{Status: WatchError, Error: ch.lastErr}, true
		}
		return WatchResult{}, false
	}
	r := e.requests[ch.request]
	if r == nil {
		return WatchResult{Status: WatchIncomplete}, true
	}
	required := 0
	for _, c := range r.Checks {
		if !c.Required {
			continue
		}
		required++
		if c.Terminal() && evidence.Outcome(c.Status).IsFailure() {
			if r.Notified {
				return WatchResult{Status: WatchReported, Request: copyRequest(r)}, true
			}
			r.Notified = true
			e.persist(storage.Requests, r.ID, r)
			return WatchResult{Status: WatchFailed, Request: copyRequest(r)}, true
		}
	}
	switch {
	case r.State == RequestActive:
		// Early pass (optional checks still running) only when every
		// required check passed: an errored, skipped or cancelled required
		// check is not a pass; the request's result decides when it ends.
		for _, c := range r.Checks {
			if c.Required && (!c.Terminal() || evidence.Outcome(c.Status) != evidence.Passed) {
				return WatchResult{}, false
			}
		}
		if required == 0 {
			return WatchResult{}, false
		}
		return e.passed(r), true
	case r.Result == ResultPassed:
		return e.passed(r), true
	case r.Result == ResultFailed && r.Notified:
		return WatchResult{Status: WatchReported, Request: copyRequest(r)}, true
	}
	return WatchResult{Status: WatchIncomplete, Request: copyRequest(r)}, true
}

// passed reports a passed request to the first watcher only; later watchers
// of the same request get already_reported, so an agent hears it once.
func (e *Engine) passed(r *Request) WatchResult {
	if r.PassNotified {
		return WatchResult{Status: WatchReported, Request: copyRequest(r)}
	}
	r.PassNotified = true
	e.persist(storage.Requests, r.ID, r)
	return WatchResult{Status: WatchPassed, Request: copyRequest(r)}
}

func (e *Engine) releaseWatches() {
	if len(e.watches) == 0 {
		return
	}
	kept := e.watches[:0]
	for _, w := range e.watches {
		if res, done := e.watchResult(w); done {
			w.reply <- res
			if res.Status == WatchFailed {
				if s := e.sessions[w.session]; s != nil {
					ev := e.sessEvent(events.FeedbackDelivered, s)
					ev.Request = res.Request.ID
					ev.Data = map[string]any{"channel": "watch"}
					e.emit(ev)
				}
			}
			continue
		}
		kept = append(kept, w)
	}
	e.watches = kept
}

// ---------- completion boundary ----------

// BoundaryInput evaluates the gate when an agent tries to finish its turn.
type BoundaryInput struct {
	Session string `json:"session"`
	// TimeoutSeconds bounds the integration-observed wait (default 300).
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// MaxBlocks bounds consecutive blocking decisions (default 3).
	MaxBlocks int `json:"max_blocks,omitempty"`
	// Block selects whether a failed gate may block completion (true) or is
	// only reported (false).
	Block       bool   `json:"block"`
	Correlation string `json:"correlation,omitempty"`
}

// Boundary decisions.
const (
	DecisionAllow = "allow"
	DecisionBlock = "block"
)

// BoundaryResult tells the integration whether to let the agent finish.
type BoundaryResult struct {
	Decision string             `json:"decision"`
	Why      string             `json:"why"`
	Gate     *GateResult        `json:"gate,omitempty"`
	Request  *Request           `json:"request,omitempty"`
	Feedback *feedback.Feedback `json:"feedback,omitempty"`
	WaitedMs int64              `json:"waited_ms"`
}

// recordCompletion records a boundary that could not evaluate the gate.
func (e *Engine) recordCompletion(id, why string) {
	e.do(func() {
		if cur := e.sessions[id]; cur != nil {
			cur.Completion = &Completion{At: time.Now().UTC(), Gate: "not_evaluated", Decision: DecisionAllow, Why: why}
			e.persist(storage.Sessions, cur.ID, cur)
		}
	})
}

// Boundary makes sure the current workspace is verified, waits (bounded,
// recorded as integration-observed blocking) for the required checks and
// evaluates the gate for exactly the current workspace content. It blocks
// only on a failed gate whose workspace changed since the last block and
// while fewer than MaxBlocks consecutive blocks happened, so an agent that
// cannot fix a failure is never trapped in a loop.
func (e *Engine) Boundary(ctx context.Context, in BoundaryInput) (*BoundaryResult, error) {
	if in.TimeoutSeconds <= 0 {
		in.TimeoutSeconds = 300
	}
	if in.MaxBlocks <= 0 {
		in.MaxBlocks = 3
	}
	s, err := e.Session(in.Session)
	if err != nil {
		return nil, err
	}
	out := &BoundaryResult{Decision: DecisionAllow}
	if _, _, err := e.approved(s.ProjectID); err != nil {
		if errors.Is(err, ErrStopped) {
			return nil, err
		}
		out.Why = "no approved policy; verification is not configured for this project"
		e.recordCompletion(s.ID, out.Why)
		fb := feedback.Build(feedback.Input{Session: s.ID, NoApprovedPolicy: true}, feedback.Limits{})
		out.Feedback = &fb
		return out, nil
	}
	if s.State != SessionActive {
		// Out-of-order events (the provider ended the session first):
		// evaluate, never block.
		in.Block = false
	}
	var reqID string
	derr := e.do(func() {
		if cur := e.sessions[s.ID]; cur != nil {
			e.stopChanges(cur) // the boundary flush replaces a pending debounce
		}
	})
	if derr != nil {
		return nil, derr
	}
	// Freshness at the completion boundary: cacheable results are reused by
	// identity, but a policy with a required non-cacheable check gets a new
	// request unless one is still running for this exact workspace content.
	fresh := false
	if _, cfg, err := e.approved(s.ProjectID); err == nil {
		for _, c := range cfg.Resolve() {
			if c.Required && !c.Cacheable() {
				fresh = true
			}
		}
	}
	if s.State == SessionActive {
		reqID, _, err = e.flush(ctx, s.ID, "boundary", fresh)
		if err != nil {
			if errors.Is(err, ErrStopped) || errors.Is(err, ErrLimit) || errors.Is(err, ErrQueueFull) {
				out.Why = "verification could not be scheduled: " + err.Error()
			} else {
				out.Why = "verification could not run: " + err.Error()
			}
			e.recordCompletion(s.ID, out.Why)
			return out, nil
		}
		wctx, cancel := context.WithTimeout(ctx, time.Duration(in.TimeoutSeconds)*time.Second)
		wr, err := e.Wait(wctx, WaitInput{Request: reqID, Kind: WaitIntegration, Correlation: in.Correlation})
		cancel()
		if err != nil {
			return nil, err
		}
		out.WaitedMs = wr.WaitedMs
	}
	g, err := e.Gate(ctx, GateInput{Session: s.ID})
	if err != nil {
		return nil, err
	}
	out.Gate = &g
	fb, _ := e.Feedback(ctx, FeedbackInput{Session: s.ID, Request: reqID})
	if fb != nil {
		out.Feedback = fb
	}
	derr = e.do(func() {
		cur := e.sessions[s.ID]
		if cur == nil {
			return
		}
		if reqID != "" {
			out.Request = copyRequest(e.requests[reqID])
		}
		switch g.State {
		case gate.Passed:
			cur.BoundaryBlocks, cur.LastBlockedSnapshot = 0, ""
			out.Why = "required gate passed for the current workspace"
		case gate.Failed:
			switch {
			case !in.Block:
				out.Why = "required gate failed (reporting only)"
			case cur.LastBlockedSnapshot == g.Snapshot:
				out.Why = "required gate still failed and the workspace did not change since the last block; not blocking again"
			case cur.BoundaryBlocks >= in.MaxBlocks:
				out.Why = fmt.Sprintf("required gate failed; block limit (%d) reached, not blocking again", in.MaxBlocks)
			default:
				out.Decision = DecisionBlock
				cur.BoundaryBlocks++
				cur.LastBlockedSnapshot = g.Snapshot
				out.Why = "required gate failed for the current workspace"
			}
		case gate.Pending:
			out.Why = fmt.Sprintf("verification still running after %ds; not blocking", in.TimeoutSeconds)
		default:
			out.Why = "required gate unknown (verification incomplete); not blocking"
		}
		if out.Decision == DecisionAllow && g.State != gate.Failed {
			cur.BoundaryBlocks = 0
		}
		mode := "block"
		if !in.Block {
			mode = "report"
		}
		cur.Completion = &Completion{At: time.Now().UTC(), Mode: mode, Gate: string(g.State), Decision: out.Decision, Snapshot: g.Snapshot,
			Request: reqID, WaitedMs: out.WaitedMs, Why: out.Why}
		e.persist(storage.Sessions, cur.ID, cur)
		ev := e.sessEvent(events.AgentBoundary, cur)
		ev.Request, ev.Snapshot = reqID, g.Snapshot
		ev.Data = map[string]any{"decision": out.Decision, "gate": g.State, "waited_ms": out.WaitedMs, "correlation": cleanLabel(in.Correlation, ""), "blocks": cur.BoundaryBlocks}
		e.emit(ev)
		if out.Decision == DecisionBlock && out.Request != nil {
			if r := e.requests[reqID]; r != nil && !r.Notified {
				r.Notified = true
				e.persist(storage.Requests, r.ID, r)
			}
			ev := e.sessEvent(events.FeedbackDelivered, cur)
			ev.Request = reqID
			ev.Data = map[string]any{"channel": "boundary"}
			e.emit(ev)
		}
	})
	if derr != nil {
		return nil, derr
	}
	return out, nil
}

// ---------- feedback ----------

// FeedbackInput selects the request to report (default: the session's
// latest request).
type FeedbackInput struct {
	Session string `json:"session"`
	Request string `json:"request,omitempty"`
	// Gate also evaluates the gate for the current workspace.
	Gate bool `json:"gate,omitempty"`
}

// Feedback builds the versioned feedback document for a request, including
// whether it applies to the workspace as it is now.
func (e *Engine) Feedback(ctx context.Context, in FeedbackInput) (*feedback.Feedback, error) {
	s, err := e.Session(in.Session)
	if err != nil {
		return nil, err
	}
	reqID := in.Request
	if reqID == "" {
		reqID = s.LastRequest
	}
	fin := feedback.Input{Session: s.ID}
	_, cfg, perr := e.approved(s.ProjectID)
	if perr != nil {
		if errors.Is(perr, ErrStopped) {
			return nil, perr
		}
		fin.NoApprovedPolicy = true
	}
	if reqID != "" {
		r, err := e.Request(reqID)
		if err != nil {
			return nil, err
		}
		if r.SessionID != s.ID {
			return nil, fmt.Errorf("%w: request %s belongs to another session", ErrInvalid, r.ID)
		}
		fin.Request, fin.Snapshot, fin.PolicyRevision, fin.RequestState = r.ID, r.Snapshot, r.PolicyRevision, r.State
		fin.SupersededBy, fin.PolicyMismatch, fin.PolicyChanges = r.SupersededBy, r.PolicyMismatch, r.PolicyChanges
		for _, c := range r.Checks {
			fin.Checks = append(fin.Checks, feedback.CheckInput{Name: c.Check, Required: c.Required, Status: c.Status, ExitCode: c.ExitCode, Reason: c.Reason, Tail: c.Tail})
		}
		fin.SnapshotPaths, _ = e.o.Snapshots.Paths(r.Snapshot)
	}
	if cfg != nil {
		if _, err := resolveWorkspace(s.Workspace); err == nil {
			if h, _, err := snapshot.Hash(ctx, s.Workspace, snapOpts(cfg)); err == nil {
				fin.Current = h
			}
		}
	}
	if in.Gate && cfg != nil {
		if g, err := e.Gate(ctx, GateInput{Session: s.ID}); err == nil {
			fin.GateState, fin.GateSnapshot = string(g.State), g.Snapshot
		}
	}
	fb := feedback.Build(fin, feedback.Limits{})
	return &fb, nil
}
