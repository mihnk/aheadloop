package gate

import (
	"math/rand"
	"testing"

	"github.com/mihnk/aheadloop/internal/evidence"
)

var env = evidence.Environment{Executor: "docker", ImageID: "sha256:img"}

func ident(check, snap string) string {
	return evidence.Inputs{Project: "p", Policy: "pol_1", Check: check, CheckDigest: "d-" + check, Source: evidence.SourceSnapshot,
		SourceDigest: snap, Environment: env}.Identity()
}

// ev is evidence produced by req_1's own execution.
func ev(id string, o evidence.Outcome) *evidence.Evidence {
	e := &evidence.Evidence{ID: "ev_" + id[:4], Identity: id, Outcome: o, RequestIDs: []string{"req_1"}}
	e.Seal()
	return e
}

func req(checks ...string) []Required {
	var r []Required
	for _, c := range checks {
		r = append(r, Required{Check: c, Identity: ident(c, "s2"), Request: "req_1"})
	}
	return r
}

// store: what the bound request recorded, by check identity.
func store(evs ...*evidence.Evidence) Lookup {
	m := map[string]*evidence.Evidence{}
	for _, e := range evs {
		m[e.Identity] = e
	}
	return func(q Required) Applied { return Applied{Evidence: m[q.Identity]} }
}

func TestStates(t *testing.T) {
	rq := req("build", "test")
	pass := func(c string) *evidence.Evidence { return ev(ident(c, "s2"), evidence.Passed) }
	if r := Evaluate("s2", rq, store(pass("build"), pass("test"))); r.State != Passed {
		t.Fatal(r)
	}
	if r := Evaluate("s2", rq, store(pass("build"), ev(ident("test", "s2"), evidence.Failed))); r.State != Failed {
		t.Fatal(r)
	}
	if r := Evaluate("s2", rq, store(pass("build"), ev(ident("test", "s2"), evidence.TimedOut))); r.State != Failed {
		t.Fatal("timeout must not pass")
	}
	if r := Evaluate("s2", rq, store(pass("build"))); r.State != Unknown {
		t.Fatal("missing evidence must fail closed", r)
	}
	if r := Evaluate("s2", rq, store(pass("build"), ev(ident("test", "s2"), evidence.Interrupted))); r.State != Unknown {
		t.Fatal(r)
	}
	if r := Evaluate("s2", nil, store()); r.State != Unknown {
		t.Fatal("empty required set must not pass")
	}
	inflight := func(q Required) Applied { return Applied{InFlight: true} }
	if r := Evaluate("s2", rq, inflight); r.State != Pending {
		t.Fatal(r)
	}
	unbound := []Required{{Check: "build", Identity: ident("build", "s2")}}
	if r := Evaluate("s2", unbound, store(pass("build"))); r.State != Unknown {
		t.Fatal("a requirement without a bound request must not pass")
	}
}

func TestOldSnapshotEvidenceNeverApplies(t *testing.T) {
	old := ev(ident("build", "s1"), evidence.Passed)
	lookup := func(q Required) Applied { return Applied{Evidence: old} }
	if r := Evaluate("s2", req("build"), lookup); r.State == Passed {
		t.Fatal("old snapshot authorised new workspace")
	}
}

func TestTamperedEvidenceRejected(t *testing.T) {
	e := ev(ident("build", "s2"), evidence.Failed)
	e.Outcome = evidence.Passed // modified after sealing
	if r := Evaluate("s2", req("build"), store(e)); r.State == Passed {
		t.Fatal("tampered record accepted")
	}
}

// evidence applies to a request only if the request produced (or
// joined) the execution, or reused an eligible result.
func TestApplicability(t *testing.T) {
	id := ident("build", "s2")
	foreign := &evidence.Evidence{ID: "ev_f", Identity: id, Outcome: evidence.Passed, RequestIDs: []string{"req_9"}}
	foreign.Seal()
	if r := Evaluate("s2", req("build"), store(foreign)); r.State != Unknown || r.Verdicts[0].Status != "invalid_evidence" {
		t.Fatalf("another request's execution applied: %+v", r)
	}
	reusable := &evidence.Evidence{ID: "ev_r", Identity: id, Outcome: evidence.Passed, RequestIDs: []string{"req_9"}, Reusable: true, AttemptID: "att_9"}
	reusable.Seal()
	reused := func(e *evidence.Evidence) Lookup {
		return func(Required) Applied { return Applied{Evidence: e, Reused: true} }
	}
	q := req("build")
	if r := Evaluate("s2", q, reused(reusable)); r.State != Unknown {
		t.Fatalf("reuse accepted although the policy does not allow it: %+v", r)
	}
	q[0].Reusable = true
	r := Evaluate("s2", q, reused(reusable))
	if r.State != Passed || r.Verdicts[0].Applied != AppliedReused || r.Verdicts[0].Origin != "att_9" {
		t.Fatalf("eligible reuse rejected or not labelled: %+v", r)
	}
	notEligible := &evidence.Evidence{ID: "ev_n", Identity: id, Outcome: evidence.Passed, RequestIDs: []string{"req_9"}}
	notEligible.Seal()
	if r := Evaluate("s2", q, reused(notEligible)); r.State == Passed {
		t.Fatal("evidence of an ineligible execution reused")
	}
	failed := &evidence.Evidence{ID: "ev_x", Identity: id, Outcome: evidence.Failed, Reusable: true}
	failed.Seal()
	if r := Evaluate("s2", q, reused(failed)); r.State == Passed || r.State == Failed {
		t.Fatalf("a reused failure must be invalid, never a verdict: %+v", r)
	}
	nc := &evidence.Evidence{ID: "ev_c", Identity: id, Outcome: evidence.Passed, Reusable: true, NonCacheable: true, Request: "req_9"}
	nc.Seal()
	if r := Evaluate("s2", q, reused(nc)); r.State == Passed {
		t.Fatal("non-cacheable evidence reused")
	}
}

// Property: Evaluate never passes unless every required check has an
// intact, passed record under exactly its identity that applies to the
// bound request (produced for it, or an eligible reuse).
func TestPropertyFailsClosed(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	outs := []evidence.Outcome{evidence.Passed, evidence.Failed, evidence.TimedOut, evidence.Errored, evidence.Cancelled, evidence.Interrupted, evidence.Skipped}
	for i := 0; i < 20000; i++ {
		rq := req("a", "b", "c")
		applied := map[string]Applied{}
		complete := true
		for k := range rq {
			q := &rq[k]
			q.Reusable = rng.Intn(2) == 0
			if rng.Intn(6) == 0 {
				complete = false
				continue
			}
			id := q.Identity
			if rng.Intn(6) == 0 {
				id = ident(q.Check, "s1")
				complete = false
			}
			o := outs[rng.Intn(len(outs))]
			if o != evidence.Passed {
				complete = false
			}
			e := &evidence.Evidence{ID: "ev_" + q.Check, Identity: id, Outcome: o, Reusable: rng.Intn(2) == 0}
			reused := rng.Intn(3) == 0
			switch {
			case reused && !(q.Reusable && e.Reusable):
				complete = false
			case !reused && rng.Intn(4) == 0:
				e.RequestIDs = []string{"req_other"}
				complete = false
			case !reused:
				e.RequestIDs = []string{"req_1"}
			}
			e.Seal()
			if rng.Intn(8) == 0 && o != evidence.Passed {
				e.Outcome = evidence.Passed // tamper: the record no longer matches its digest
			}
			applied[q.Check] = Applied{Evidence: e, Reused: reused}
		}
		r := Evaluate("s2", rq, func(q Required) Applied { return applied[q.Check] })
		if (r.State == Passed) != complete {
			t.Fatalf("state %s complete=%v %+v", r.State, complete, r.Verdicts)
		}
	}
}

// A non-cacheable requirement accepts only evidence
// produced by its bound request, even when the identity matches exactly:
// not another request of the same session, not another session's request,
// and never a record without request provenance (legacy).
func TestRequestScopedRequiresBoundRequestEvidence(t *testing.T) {
	id := ident("integration", "s2")
	mk := func(sess, req string, nonCacheable bool, o evidence.Outcome) *evidence.Evidence {
		e := &evidence.Evidence{ID: "ev_x", Identity: id, Outcome: o, Session: sess, NonCacheable: nonCacheable, Request: req, RequestIDs: []string{"req_2"}}
		e.Seal()
		return e
	}
	q := []Required{{Check: "integration", Identity: id, RequestScoped: true, Request: "req_2"}}
	for name, foreign := range map[string]*evidence.Evidence{
		"earlier request, same session": mk("sess_b", "req_1", true, evidence.Passed),
		"other session":                 mk("sess_a", "req_9", true, evidence.Passed),
		"record without a request":      mk("sess_b", "", true, evidence.Passed),
		"record without provenance":     mk("", "", false, evidence.Passed),
		"failure of another request":    mk("sess_b", "req_1", true, evidence.Failed),
	} {
		if r := Evaluate("s2", q, store(foreign)); r.State != Unknown || r.Verdicts[0].Status != "invalid_evidence" {
			t.Fatalf("%s accepted or misreported: %+v", name, r)
		}
	}
	if r := Evaluate("s2", q, store(mk("sess_b", "req_2", true, evidence.Passed))); r.State != Passed {
		t.Fatalf("bound request evidence rejected: %+v", r)
	}
	if r := Evaluate("s2", q, store(mk("sess_b", "req_2", true, evidence.Failed))); r.State != Failed {
		t.Fatalf("bound request failure not reported: %+v", r)
	}
	// No bound request at all: unknown, never passed.
	none := []Required{{Check: "integration", Identity: id, RequestScoped: true}}
	if r := Evaluate("s2", none, store(mk("sess_b", "req_2", true, evidence.Passed))); r.State != Unknown {
		t.Fatalf("unbound requirement satisfied: %+v", r)
	}
}

// The CI policy's fresh checks accept only an execution owned by the bound
// request: never a reused result, never a shared or earlier execution.
func TestFreshRequiresTheRequestsOwnExecution(t *testing.T) {
	id := ident("test", "s1")
	q := []Required{{Check: "test", Identity: id, Request: "req_1", Reusable: true, Fresh: true}}
	eval := func(e *evidence.Evidence, reused bool) Result {
		e.Seal()
		return Evaluate("s1", q, func(Required) Applied { return Applied{Evidence: e, Reused: reused} })
	}
	reused := &evidence.Evidence{ID: "ev_r", Identity: id, Outcome: evidence.Passed, RequestIDs: []string{"req_9"}, Reusable: true, AttemptID: "att_9"}
	if r := eval(reused, true); r.State != Unknown || r.Verdicts[0].Status != "invalid_evidence" {
		t.Fatalf("reused result satisfied a fresh check: %+v", r)
	}
	shared := &evidence.Evidence{ID: "ev_s", Identity: id, Outcome: evidence.Passed, RequestIDs: []string{"req_9", "req_1"}, Request: "req_9"}
	if r := eval(shared, false); r.State != Unknown {
		t.Fatalf("an execution owned by another request satisfied a fresh check: %+v", r)
	}
	unowned := &evidence.Evidence{ID: "ev_u", Identity: id, Outcome: evidence.Passed, RequestIDs: []string{"req_1"}}
	if r := eval(unowned, false); r.State != Unknown {
		t.Fatalf("an execution without request ownership satisfied a fresh check: %+v", r)
	}
	own := &evidence.Evidence{ID: "ev_o", Identity: id, Outcome: evidence.Passed, RequestIDs: []string{"req_1"}, Request: "req_1"}
	if r := eval(own, false); r.State != Passed {
		t.Fatalf("the request's own fresh execution: %+v", r)
	}
	failed := &evidence.Evidence{ID: "ev_f", Identity: id, Outcome: evidence.Failed, RequestIDs: []string{"req_1"}, Request: "req_1"}
	if r := eval(failed, false); r.State != Failed {
		t.Fatalf("a failed fresh execution: %+v", r)
	}
}
