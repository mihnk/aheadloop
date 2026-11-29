package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/gate"
)

const failFastConfig = `{"version": 2, "project": {"id": "ff"}, "defaults": {"image": "img:1", "timeout_seconds": 30},
 "concurrency": {"fail_fast": true},
 "checks": [
  {"name": "unit", "run": ["fake", "contains=main.txt=ok"]},
  {"name": "slow", "run": ["fake", "sleep=5000"], "inputs": ["other.txt"]},
  {"name": "diag", "run": ["fake", "sleep=400"], "complete_on_failure": true, "required": false}
 ]}`

// Once a required check fails, unfinished checks are cancelled (never
// passed); a complete_on_failure check still finishes; the gate fails.
func TestFailFastCancelsUnfinishedChecks(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(failFastConfig, "bad")
	os.WriteFile(filepath.Join(ws, "other.txt"), []byte("x"), 0o644)
	s := h.session(ws, "a")
	r := h.submit(s, SubmitInput{})
	if st := status(r, "unit"); st != "failed" {
		t.Fatalf("unit %s", st)
	}
	slow := cs(r, "slow")
	if slow.Status != string(evidence.Cancelled) || !strings.Contains(slow.Reason, "fail-fast: required check unit failed") {
		t.Fatalf("slow: %s %q", slow.Status, slow.Reason)
	}
	if st := status(r, "diag"); st != "passed" {
		t.Fatalf("complete_on_failure check: %s", st)
	}
	if r.Result != ResultFailed {
		t.Fatalf("result %s", r.Result)
	}
	h.gate(s, gate.Failed)
}

// An execution another request also consumes keeps running for it: only
// the failed request detaches.
func TestFailFastNeverCancelsAnotherRequestsExecution(t *testing.T) {
	h := newHarness(t, nil)
	bad := h.workspace(failFastConfig, "bad")
	good := h.workspace(failFastConfig, "ok")
	for _, ws := range []string{bad, good} {
		os.WriteFile(filepath.Join(ws, "other.txt"), []byte("same"), 0o644) // slow's identity is the same in both
	}
	sb, sg := h.session(bad, "b"), h.session(good, "g")
	rg, err := h.e.Submit(t.Context(), SubmitInput{Session: sg.ID})
	if err != nil {
		t.Fatal(err)
	}
	rb := h.submit(sb, SubmitInput{})
	if cs(rb, "slow").Status != string(evidence.Cancelled) {
		t.Fatalf("failed request's slow: %s", cs(rb, "slow").Status)
	}
	rg = h.done(rg)
	if cs(rb, "slow").AttemptID == "" || cs(rb, "slow").AttemptID != cs(rg, "slow").AttemptID {
		t.Fatalf("slow was not one shared execution: %q vs %q", cs(rb, "slow").AttemptID, cs(rg, "slow").AttemptID)
	}
	if st := status(rg, "slow"); st != "passed" || rg.Result != ResultPassed {
		t.Fatalf("the other request's shared execution: %s %s", st, rg.Result)
	}
	h.gate(sg, gate.Passed)
	h.gate(sb, gate.Failed)
}
