package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/gate"
)

// A newer failed execution of an identity overrides its older stored pass:
// the pass is never reused afterwards.
func TestNewerFailureOfSameIdentityDropsStoredPass(t *testing.T) {
	h := newHarness(t, nil)
	ext := filepath.Join(t.TempDir(), "state")
	os.WriteFile(ext, []byte("ok"), 0o644)
	cfg := `{"version": 2, "project": {"id": "flaky"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "test", "run": ["fake", "external=` + ext + `"], "reuse": "result"}]}`
	s := h.session(h.workspace(cfg, "ok"), "a")
	r1 := h.submit(s, SubmitInput{})
	if status(r1, "test") != "passed" {
		t.Fatalf("r1 %s", status(r1, "test"))
	}
	os.WriteFile(ext, []byte("bad"), 0o644)
	r2 := h.submit(s, SubmitInput{NoReuse: true})
	if status(r2, "test") != "failed" || cs(r1, "test").Identity != cs(r2, "test").Identity {
		t.Fatalf("r2 %s (same identity: %v)", status(r2, "test"), cs(r1, "test").Identity == cs(r2, "test").Identity)
	}
	r3 := h.submit(s, SubmitInput{})
	if disp(r3, "test") == "reused" {
		t.Fatal("the older pass was reused after a newer failure of the same identity")
	}
	h.gate(s, gate.Failed)
}

// A gate waiting while a new revision is approved never answers passed
// under the superseded revision.
func TestWaitingGateFollowsNewApproval(t *testing.T) {
	h := newHarness(t, nil)
	v1 := `{"version": 2, "project": {"id": "w"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "slow", "run": ["fake", "sleep=800"]}]}`
	ws := h.workspace(v1, "ok")
	s := h.session(ws, "a")
	r, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID})
	if err != nil {
		t.Fatal(err)
	}
	res := make(chan GateResult, 1)
	go func() {
		g, _ := h.e.Gate(context.Background(), GateInput{Session: s.ID, Request: r.ID, Wait: true})
		res <- g
	}()
	time.Sleep(150 * time.Millisecond)
	v2 := strings.Replace(v1, `"checks": [`, `"checks": [{"name": "strict", "run": ["fake", "fail"]}, `, 1)
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(v2), 0o644)
	ap, err := h.e.ApprovePolicy(ApproveInput{Workspace: ws, Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	g := <-res
	if g.State == gate.Passed && g.PolicyRevision != ap.Revision {
		t.Fatalf("waiting gate passed under superseded revision %s after %s was approved", g.PolicyRevision, ap.Revision)
	}
}

// Results executed where node equivalence is not established (a Kubernetes
// executor without the operator's equivalent_nodes statement) are never
// reused; with the statement they are.
func TestUnverifiedNodesAreNeverReused(t *testing.T) {
	for _, tc := range []struct {
		profile string
		reused  bool
	}{{"kubernetes/v3;uid=65532;nodes=unverified", false}, {"kubernetes/v3;uid=65532;nodes=asserted-equivalent", true}} {
		h := newHarness(t, nil)
		h.f.profile = tc.profile
		s := h.session(h.workspace(reuseConfig, "ok"), "a")
		h.submit(s, SubmitInput{})
		r2 := h.submit(s, SubmitInput{})
		if got := disp(r2, "build") == "reused"; got != tc.reused {
			t.Fatalf("%s: build reused=%v, want %v (%+v)", tc.profile, got, tc.reused, cs(r2, "build").Cache)
		}
		h.gate(s, gate.Passed)
	}
}
