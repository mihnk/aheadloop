// Package gate evaluates advisory local verification gates. It fails closed:
// a gate passes only when every required check has an intact, passed
// evidence record whose identity equals the identity recomputed for the
// target snapshot, the approved policy and the execution environment, and
// that evidence applies to the verification request the gate is bound to.
// Session or agent state is never an input.
//
// Applicability. Evidence applies to a request only if
//   - the request's own execution produced it, or the request joined that
//     identical execution while it was queued or running (the evidence names
//     the request among its consumers), or
//   - the request recorded an eligible result-cache hit for it: the
//     evidence is a passed result of a reuse-eligible check, and the check is
//     still reuse-eligible under the current approved policy.
//
// Non-cacheable (reuse "none") evidence applies only to the request whose
// own execution produced it, never through sharing or reuse.
package gate

import (
	"slices"

	"github.com/mihnk/aheadloop/internal/evidence"
)

// State of a gate.
type State string

const (
	Passed  State = "passed"
	Failed  State = "failed"
	Pending State = "pending"
	Unknown State = "unknown"
)

// Applicability of evidence to the bound request.
const (
	AppliedExecuted = "executed" // produced by this request's execution (or one it joined in flight)
	AppliedReused   = "reused"   // a completed result reused through an eligible cache hit
)

// Verdict per required check.
type Verdict struct {
	Check    string `json:"check"`
	Status   string `json:"status"` // passed failed timed_out in_flight missing no_verdict invalid_evidence
	Outcome  string `json:"outcome,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// Request is the bound verification request for this check.
	Request string `json:"request,omitempty"`
	// Applied says how the evidence applies to the request (executed or
	// reused); Origin is the execution that produced reused evidence.
	Applied string `json:"applied,omitempty"`
	Origin  string `json:"origin_attempt,omitempty"`
}

// Result of an evaluation.
type Result struct {
	State    State     `json:"state"`
	Snapshot string    `json:"snapshot"`
	Verdicts []Verdict `json:"verdicts"`
}

// Required describes one required check with its expected identity.
type Required struct {
	Check    string
	Identity string // empty if the identity could not be computed (e.g. image unavailable)
	Problem  string
	// RequestScoped is set for non-cacheable checks: only evidence produced
	// by the execution of the bound request may satisfy the gate.
	RequestScoped bool
	// Reusable: the current approved policy allows completed-result reuse
	// for this check (reused evidence is accepted only then).
	Reusable bool
	// Request is the bound request; empty when no request of the evaluating
	// session verified the target snapshot.
	Request string
	// Fresh (CI policy): only evidence of an execution owned by the bound
	// request applies; reused results and shared executions do not.
	Fresh bool
}

// Applied is what the bound request recorded for a requirement.
type Applied struct {
	Evidence *evidence.Evidence
	// Reused: the request reused a completed result (a cache hit).
	Reused   bool
	InFlight bool
	// Reason explains why nothing applies (no check, other identity, ...).
	Reason string
}

// Lookup returns what the bound request recorded for a requirement.
type Lookup func(q Required) Applied

// Evaluate computes the gate. Precedence: failed > unknown > pending > passed.
func Evaluate(snapshot string, required []Required, lookup Lookup) Result {
	r := Result{Snapshot: snapshot}
	if len(required) == 0 {
		r.State = Unknown
		return r
	}
	var failed, unknown, pending int
	for _, q := range required {
		v := Verdict{Check: q.Check, Request: q.Request}
		var a Applied
		if q.Identity != "" && q.Request != "" {
			a = lookup(q)
		}
		ev := a.Evidence
		invalid := ""
		if ev != nil {
			switch {
			case ev.Identity != q.Identity || !ev.Intact():
				invalid = "evidence identity or record digest does not match"
			case a.Reused && q.Fresh:
				invalid = "the CI policy requires a fresh execution; a reused result does not satisfy it"
			case q.Fresh && ev.Request != q.Request:
				invalid = "the CI policy requires a fresh execution owned by this request; a shared or earlier execution does not satisfy it"
			case a.Reused && (q.RequestScoped || ev.NonCacheable):
				invalid = "a non-cacheable result is never reused"
			case a.Reused && (!q.Reusable || !ev.Reusable || ev.Outcome != evidence.Passed):
				invalid = "reused result is not eligible for reuse under the approved policy"
			case !a.Reused && !slices.Contains(ev.RequestIDs, q.Request):
				invalid = "evidence was not produced for this verification request"
			case q.RequestScoped && (!ev.NonCacheable || ev.Request == ""):
				invalid = "non-cacheable check: the evidence has no request provenance (recorded by earlier versions)"
			case q.RequestScoped && ev.Request != q.Request:
				invalid = "non-cacheable check: only the result of this gate's own verification request is accepted"
			}
		}
		if ev != nil && invalid == "" {
			v.Applied = AppliedExecuted
			if a.Reused {
				v.Applied, v.Origin = AppliedReused, ev.AttemptID
			}
		}
		switch {
		case q.Identity == "":
			v.Status, v.Reason = "missing", q.Problem
			unknown++
		case q.Request == "":
			v.Status, v.Reason = "missing", "no verification request of this session covers this snapshot (verify it)"
			unknown++
		case invalid != "":
			v.Status, v.Reason, v.Evidence = "invalid_evidence", invalid, ev.ID
			unknown++
		case ev != nil && ev.Outcome == evidence.Passed:
			v.Status, v.Outcome, v.Evidence = "passed", string(ev.Outcome), ev.ID
		case ev != nil && ev.Outcome.IsFailure():
			v.Status, v.Outcome, v.Evidence, v.Reason = string(ev.Outcome), string(ev.Outcome), ev.ID, ev.Reason
			failed++
		case a.InFlight:
			v.Status = "in_flight"
			pending++
		case ev != nil:
			v.Status, v.Outcome, v.Evidence, v.Reason = "no_verdict", string(ev.Outcome), ev.ID, ev.Reason
			unknown++
		default:
			v.Status, v.Reason = "missing", a.Reason
			if v.Reason == "" {
				v.Reason = "the bound verification request has no result for this check"
			}
			unknown++
		}
		r.Verdicts = append(r.Verdicts, v)
	}
	switch {
	case failed > 0:
		r.State = Failed
	case unknown > 0:
		r.State = Unknown
	case pending > 0:
		r.State = Pending
	default:
		r.State = Passed
	}
	return r
}
