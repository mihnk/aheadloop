package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// GateInput selects what to evaluate.
type GateInput struct {
	Session  string `json:"session"`
	Snapshot string `json:"snapshot,omitempty"` // empty: the live workspace
	// Request evaluates the gate for one verification request: its snapshot,
	// with its results. Read-only; it never starts work.
	Request string `json:"request,omitempty"`
	Wait    bool   `json:"wait,omitempty"`
	// Quiet evaluations (observers such as the web UI) emit no event, so
	// looking at a gate never produces activity that triggers another look.
	Quiet bool `json:"quiet,omitempty"`
	// Observe (observers only; implies Quiet) identifies the live workspace
	// from file stat data, re-reading only files that may have changed
	// since the previous observation. The result is labelled as an
	// observation and is not authoritative; explicit evaluations read
	// every file.
	Observe bool `json:"observe,omitempty"`
}

const advisory = "local advisory gate; it does not replace required CI or merge controls"

// Gate evaluates the project's approved required checks against a
// snapshot. By default the snapshot is the workspace as it is now (every
// file is read), so earlier evidence can never authorise a changed
// workspace.
//
// Every required check is bound to one request: in.Request, else the
// session's latest request for the snapshot that includes the check. Only
// evidence that applies to that request counts (see package gate). Gate
// evaluation is read-only: it never submits verification.
func (e *Engine) Gate(ctx context.Context, in GateInput) (GateResult, error) {
	if in.Observe {
		in.Quiet = true
	}
	if in.Request != "" {
		r, err := e.Request(in.Request)
		if err != nil {
			return GateResult{}, err
		}
		if in.Session == "" {
			in.Session = r.SessionID
		}
		if r.SessionID != in.Session || (in.Snapshot != "" && in.Snapshot != r.Snapshot) {
			return GateResult{}, fmt.Errorf("%w: request %s does not belong to this session and snapshot", ErrInvalid, r.ID)
		}
		in.Snapshot = r.Snapshot
	}
	s, err := e.Session(in.Session)
	if err != nil {
		return GateResult{}, err
	}
	rev, cfg, perr := e.approved(s.ProjectID)
	if perr != nil {
		// No approved policy: nothing is required that could be satisfied,
		// so the gate is unknown (never passed).
		return GateResult{Result: gate.Result{State: gate.Unknown, Snapshot: in.Snapshot}, Session: s.ID, Mode: "workspace",
			Problems: []string{perr.Error()}, Advisory: advisory}, nil
	}
	snap, mode := in.Snapshot, "snapshot"
	if in.Request != "" {
		mode = "request"
	}
	var m snapshot.Manifest
	var obs *snapshot.Observation
	var problems []string
	if snap == "" && s.Remote {
		// Remote session: the workspace identity is the snapshot the
		// client computed (reading every file) and registered last.
		mode = "client-snapshot"
		h, mm, err := e.wsHash(ctx, s, snapOpts(cfg))
		if err != nil {
			return GateResult{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		snap, m = h, mm
	} else if snap == "" {
		mode = "workspace"
		if _, err := resolveWorkspace(s.Workspace); err != nil {
			return GateResult{}, fmt.Errorf("%w: the session's workspace %s no longer exists", ErrInvalid, s.Workspace)
		}
		if in.Observe {
			o, err := e.observer.Observe(ctx, s.Workspace, snapOpts(cfg))
			if err != nil {
				return GateResult{}, fmt.Errorf("%w: %v", ErrInvalid, err)
			}
			snap, m, obs = o.Hash, o.Manifest, &o
			mode = "observed"
		} else {
			h, mm, err := snapshot.Hash(ctx, s.Workspace, snapOpts(cfg))
			if err != nil {
				return GateResult{}, fmt.Errorf("%w: %v", ErrInvalid, err)
			}
			snap, m = h, mm
		}
	} else {
		mm, err := e.o.Snapshots.Manifest(snap)
		if err != nil {
			problems = append(problems, "the snapshot is not stored (pruned or never captured): its identity cannot be recomputed; verify again")
		} else if s.Remote && in.Request == "" && !e.SnapshotOwned(snap, s.ProjectID) {
			// Knowing a snapshot hash is not access to it.
			problems, mm = append(problems, "the snapshot was not registered for this project"), snapshot.Manifest{}
		}
		m = mm
	}
	var required []gate.Required
	var plans map[string]*planned
	var rg *remoteGate
	if e.remote() {
		required, rg = e.remoteRequirements(ctx, s, rev.ID, cfg, snap, m, problems != nil)
	} else {
		required, plans = e.requirements(ctx, s, rev.ID, cfg, snap, m, problems != nil)
	}
	_, mismatch, _ := e.observedFor(s, cfg, rev.Digest)
	// eval runs on the loop. The binding is recomputed on every evaluation,
	// so a waiting gate follows the session's newest request for the snapshot.
	eval := func() GateResult {
		// The requirements above belong to revision rev. If another revision
		// was approved since (a waiting gate, or an approval between the
		// lookup and this loop step), they are obsolete: unknown, never a
		// pass under a superseded policy.
		if p := e.projects[s.ProjectID]; p == nil || p.Approved != rev.ID {
			now := ""
			if p != nil {
				now = p.Approved
			}
			return GateResult{Result: gate.Result{State: gate.Unknown, Snapshot: snap}, Session: s.ID, Mode: mode, Request: in.Request,
				PolicyRevision: rev.ID, ConfigDigest: rev.Digest, PolicyMismatch: mismatch, Advisory: advisory,
				Problems: append(append([]string(nil), problems...), fmt.Sprintf("the approved policy changed during the evaluation (now %s); evaluate the gate again", short(now)))}
		}
		qs := make([]gate.Required, len(required))
		for i, q := range required {
			q.Request = in.Request
			if q.Request == "" {
				q.Request = e.bindRequest(s.ID, snap, q.Check)
			}
			if rg != nil && q.Problem == "" {
				// the identity is recomputed in the environment class
				// the bound request used (validated as compatible).
				q = rg.bind(e, q)
				qs[i] = q
				continue
			}
			if p := plans[q.Check]; q.Problem == "" && p != nil && p.pending {
				// A consumer's identity is recomputed from the sealed evidence
				// its producers left in the bound request.
				if r := e.requests[q.Request]; r != nil {
					id, problem := e.expectedIdentity(r, q.Check, plans, map[string][2]string{})
					q.Identity, q.Problem = id, problem
				} else {
					q.Identity, q.Problem = "", "no verification request of this session covers this snapshot (verify it)"
				}
			}
			qs[i] = q
		}
		r := gate.Evaluate(snap, qs, e.lookup)
		g := GateResult{Result: r, Session: s.ID, Mode: mode, Request: in.Request, PolicyRevision: rev.ID, ConfigDigest: rev.Digest,
			PolicyMismatch: mismatch, Problems: problems, Advisory: advisory}
		if obs != nil {
			g.Observation = &GateObservation{Basis: obs.Basis, Rehashed: obs.Rehashed, Files: obs.Files, At: obs.At,
				Note: "stat-validated observation for display; not authoritative (explicit gate evaluations read every file)"}
		}
		return g
	}
	reply := make(chan GateResult, 1)
	derr := e.do(func() {
		res := eval()
		if res.State == gate.Pending && in.Wait {
			e.gates = append(e.gates, &gateWaiter{eval: eval, reply: reply})
			return
		}
		if !in.Quiet {
			e.emitGate(s, res)
		}
		reply <- res
	})
	if derr != nil {
		return GateResult{}, derr
	}
	select {
	case res := <-reply:
		if err := e.do(func() {}); err != nil { // durable before it is returned
			return GateResult{}, err
		}
		return res, nil
	case <-ctx.Done():
		var res GateResult
		if e.do(func() {
			res = eval()
			if !in.Quiet {
				e.emitGate(s, res)
			}
		}) != nil {
			return GateResult{}, ErrStopped
		}
		return res, nil
	}
}

// GateObservation qualifies a gate evaluated from a stat-validated
// observation of the workspace.
type GateObservation struct {
	Basis    string    `json:"basis"` // stat-validated | full
	Rehashed int       `json:"rehashed"`
	Files    int       `json:"files"`
	At       time.Time `json:"at"`
	Note     string    `json:"note"`
}

// requirements computes the expected identity of every required check for
// a snapshot under the approved revision. Non-cacheable checks are
// request-scoped; reuse-eligible checks may be satisfied by reused results.
func (e *Engine) requirements(ctx context.Context, s *Session, revision string, cfg *config.Config, snap string, m snapshot.Manifest, noManifest bool) ([]gate.Required, map[string]*planned) {
	all := cfg.Resolve()
	envs := map[string]evidence.Environment{}
	problems := map[string]string{}
	var buildEnv *evidence.Environment
	for _, c := range all {
		if c.IsImage() || c.ImageFrom != "" {
			if buildEnv == nil && problems["(builder)"] == "" {
				if be, err := e.buildEnv(ctx); err == nil {
					buildEnv = &be
				} else {
					problems["(builder)"] = err.Error()
				}
			}
			continue
		}
		if _, ok := envs[c.Image]; ok || problems[c.Image] != "" {
			continue
		}
		// Gate evaluation never pulls: an unavailable image means the
		// environment cannot be identified, which fails closed.
		env, err := e.resolveEnv(executor.WithoutPull(ctx), c.Image)
		if err != nil {
			problems[c.Image] = err.Error()
			continue
		}
		envs[c.Image] = env
	}
	var plans map[string]*planned
	if !noManifest {
		plans = plan(s.ProjectID, revision, all, m, snap, envs, buildEnv)
	}
	var required []gate.Required
	for _, c := range all {
		req, fresh := gateRequirement(s, cfg, c)
		if !req {
			continue
		}
		q := gate.Required{Check: c.Name, RequestScoped: !c.Cacheable(), Fresh: fresh}
		switch p := plans[c.Name]; {
		case noManifest:
			q.Problem = "the snapshot is not stored; its identity cannot be recomputed"
		case problems[c.Image] != "":
			q.Problem = problems[c.Image]
		case (c.IsImage() || c.ImageFrom != "") && problems["(builder)"] != "":
			q.Problem = problems["(builder)"]
		case p == nil:
			q.Problem = "a dependency of this check could not be identified (image unavailable)"
		default:
			q.Identity, q.Reusable = p.identity, p.reusable // empty while pending: finalised in eval
		}
		required = append(required, q)
	}
	return required, plans
}

// expectedIdentity recomputes a check's identity for request r (loop):
// planned identities as planned, pending ones from the producers' sealed
// evidence in r, recursively. It never trusts the identity the request
// recorded for the consumer.
func (e *Engine) expectedIdentity(r *Request, name string, plans map[string]*planned, memo map[string][2]string) (string, string) {
	if v, ok := memo[name]; ok {
		return v[0], v[1]
	}
	p := plans[name]
	if p == nil {
		return "", "check " + name + " could not be identified"
	}
	if !p.pending {
		return p.identity, ""
	}
	memo[name] = [2]string{"", "dependency cycle"}
	in, _, problem := e.finalize(r, p.def, p.inputs, func(d string) (string, string) { return e.expectedIdentity(r, d, plans, memo) })
	id := ""
	if problem == "" {
		id = in.Identity()
	}
	memo[name] = [2]string{id, problem}
	return id, problem
}

// bindRequest returns the session's latest request for the snapshot that
// includes the check (loop only): the verification a gate on that snapshot
// is about. An earlier request is never consulted once a newer one exists.
func (e *Engine) bindRequest(session, snap, check string) string {
	var best *Request
	for _, r := range e.requests {
		if r.SessionID != session || r.Snapshot != snap || r.check(check) == nil {
			continue
		}
		if best == nil || r.CreatedAt.After(best.CreatedAt) || (r.CreatedAt.Equal(best.CreatedAt) && r.ID > best.ID) {
			best = r
		}
	}
	if best == nil {
		return ""
	}
	return best.ID
}

// lookup implements gate.Lookup (loop only): what the bound request
// recorded for the check.
func (e *Engine) lookup(q gate.Required) gate.Applied {
	r := e.requests[q.Request]
	if r == nil {
		return gate.Applied{Reason: "the bound request is no longer retained"}
	}
	cs := r.check(q.Check)
	switch {
	case cs == nil:
		return gate.Applied{Reason: "the bound request did not include this check"}
	case cs.Identity != q.Identity:
		return gate.Applied{Reason: "the bound request verified another identity (policy, image, platform or inputs differ)"}
	case !cs.Terminal():
		return gate.Applied{InFlight: r.State == RequestActive}
	}
	ev := e.evidence[cs.EvidenceID]
	if ev == nil {
		reason := "the check ended without a result (" + cs.Status + ")"
		if cs.EvidenceID != "" {
			reason = "the evidence of this check is no longer stored"
		}
		return gate.Applied{Reason: reason}
	}
	return gate.Applied{Evidence: ev, Reused: cs.Disposition == DispReused}
}

func (e *Engine) emitGate(s *Session, r GateResult) {
	ev := e.sessEvent(events.GateEvaluated, s)
	ev.Snapshot = r.Snapshot
	ev.Request = r.Request
	if ev.Request == "" {
		for _, v := range r.Verdicts {
			if v.Request != "" {
				ev.Request = v.Request
			}
		}
	}
	ev.Data = map[string]any{"state": r.State, "mode": r.Mode, "policy_revision": r.PolicyRevision, "policy_mismatch": r.PolicyMismatch}
	e.emit(ev)
}

func (e *Engine) checkGates() {
	kept := e.gates[:0]
	for _, g := range e.gates {
		res := g.eval()
		if res.State == gate.Pending {
			kept = append(kept, g)
			continue
		}
		if s, ok := e.sessions[res.Session]; ok {
			e.emitGate(s, res)
		}
		g.reply <- res
	}
	e.gates = kept
}

// remoteGate holds, per compatible environment class, the identities of a
// snapshot's checks. A gate binds each check to a request and
// recomputes the identity in the class that request used, after checking
// that the class is compatible with the check's platform: never the class
// of whichever worker registered first.
type remoteGate struct {
	ce       *classEnvs
	plans    map[string]map[string]*planned // class key -> check -> plan
	platform map[string]string              // check -> platform
}

func (e *Engine) remoteRequirements(ctx context.Context, s *Session, revision string, cfg *config.Config, snap string, m snapshot.Manifest, noManifest bool) ([]gate.Required, *remoteGate) {
	all := cfg.Resolve()
	rg := &remoteGate{plans: map[string]map[string]*planned{}, platform: map[string]string{}}
	var required []gate.Required
	if !noManifest {
		rg.ce = e.resolveClasses(ctx, s.ProjectID, all)
		for _, c := range all {
			rg.platform[c.Name] = e.platformOf(c)
		}
		// One plan set per class combination is enough when every check of a
		// request shares a class per platform (as submitRemote chooses).
		for p, ks := range rg.ce.classes {
			for _, k := range ks {
				choice := map[string]EnvClass{p: k}
				for q, qks := range rg.ce.classes {
					if q != p && len(qks) > 0 {
						choice[q] = qks[0]
					}
				}
				rg.plans[k.Key()] = planWith(s.ProjectID, revision, all, m, snap, e.envFor(rg.ce, choice))
			}
		}
	}
	for _, c := range all {
		req, fresh := gateRequirement(s, cfg, c)
		if !req {
			continue
		}
		q := gate.Required{Check: c.Name, RequestScoped: !c.Cacheable(), Fresh: fresh}
		switch {
		case noManifest:
			q.Problem = "the snapshot is not stored; its identity cannot be recomputed"
		case len(rg.ce.classes[rg.platform[c.Name]]) == 0:
			q.Problem = "no registered worker environment provides platform " + rg.platform[c.Name]
		}
		required = append(required, q)
	}
	return required, rg
}

// bind computes a required check's expected identity in the environment
// class of its bound request (loop).
func (rg *remoteGate) bind(e *Engine, q gate.Required) gate.Required {
	r := e.requests[q.Request]
	if r == nil {
		q.Problem = "no verification request of this session covers this snapshot (verify it)"
		return q
	}
	cs := r.check(q.Check)
	if cs == nil || cs.Inputs == nil {
		q.Problem = "the bound request did not plan this check"
		return q
	}
	k, ok := rg.ce.classOf(rg.platform[q.Check], cs.Inputs.Environment)
	if !ok {
		q.Problem = "the request's execution environment (" + cs.Inputs.Environment.Runtime + ", " + cs.Inputs.Environment.Platform +
			") is not a registered environment class for platform " + rg.platform[q.Check]
		return q
	}
	plans := rg.plans[k.Key()]
	if why := rg.ce.problems[k.Key()][q.Check]; why != "" {
		q.Problem = why // e.g. the image cannot be identified in that class now
		return q
	}
	p := plans[q.Check]
	switch {
	case p == nil:
		q.Problem = "a dependency of this check could not be identified"
	case p.pending:
		q.Identity, q.Problem = e.expectedIdentity(r, q.Check, plans, map[string][2]string{})
		q.Reusable = p.reusable
	default:
		q.Identity, q.Reusable = p.identity, p.reusable
	}
	return q
}
