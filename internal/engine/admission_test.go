package engine

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		if b, err := os.ReadFile(p); err == nil {
			os.WriteFile(filepath.Join(dst, rel), b, 0o600)
		}
		return nil
	})
}

// Durable admission (brief §16 items 21-23): a request whose
// submission was acknowledged exists after a crash at any moment; a retry
// with the same idempotency key returns the original (also when the crash
// happened after the commit but before the answer); no key ever produces a
// second request.
func TestAdmissionIsDurableAndIdempotentAcrossCrash(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.MaxQueue = 100000; o.Limits.MaxActiveSessions = 64 })
	ws := h.workspace(baseConfig, "ok")
	var sessions []*Session
	for i := 0; i < 8; i++ {
		sessions = append(sessions, h.session(ws, fmt.Sprint("a", i)))
	}
	type ack struct{ sess, key, id string }
	var mu sync.Mutex
	var acked []ack
	var stop atomic.Bool
	var wg sync.WaitGroup
	for w, s := range sessions {
		wg.Add(1)
		go func(w int, s *Session) {
			defer wg.Done()
			for i := 0; !stop.Load() && i < 400; i++ {
				key := fmt.Sprintf("k-%02d-%05d", w, i)
				r, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, IdempotencyKey: key})
				if err == nil {
					mu.Lock()
					acked = append(acked, ack{s.ID, key, r.ID})
					mu.Unlock()
				}
			}
		}(w, s)
	}
	time.Sleep(400 * time.Millisecond)
	mu.Lock()
	before := append([]ack(nil), acked...)
	mu.Unlock()
	img := filepath.Join(t.TempDir(), "crash")
	unfreeze := h.st.Freeze()
	copyDir(t, h.home, img)
	unfreeze()
	stop.Store(true)
	wg.Wait()
	if len(before) < 20 {
		t.Fatalf("only %d submissions acknowledged before the crash image", len(before))
	}
	// Recover from the crash image.
	h2 := &harness{t: t, home: img, f: newFake()}
	h2.e = h2.open(nil)
	defer h2.shutdown()
	for _, a := range before {
		r, err := h2.e.Request(a.id)
		if err != nil {
			t.Fatalf("acknowledged request %s lost in the crash: %v", a.id, err)
		}
		if r.IdempotencyKey != a.key {
			t.Fatalf("request %s recovered with key %q", a.id, r.IdempotencyKey)
		}
		// The answer was lost: the client retries with the same key.
		rr, err := h2.e.Submit(context.Background(), SubmitInput{Session: a.sess, IdempotencyKey: a.key})
		if err == nil && rr.ID != a.id {
			t.Fatalf("retry of %s created %s", a.id, rr.ID)
		}
		if err != nil && rr != nil {
			t.Fatal(err)
		}
	}
	// No key maps to two requests.
	seen := map[string]string{}
	for _, r := range h2.e.Requests(RequestFilter{}) {
		if r.IdempotencyKey == "" {
			continue
		}
		k := r.SessionID + "/" + r.IdempotencyKey
		if other, dup := seen[k]; dup {
			t.Fatalf("key %s produced %s and %s", k, other, r.ID)
		}
		seen[k] = r.ID
	}
	t.Logf("%d acknowledged before the crash image, all recovered", len(before))
}

// Explicit overload and invalid keys.
func TestAdmissionRejectsInvalidKeys(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(baseConfig, "ok"), "a")
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, IdempotencyKey: "bad key!"}); err == nil {
		t.Fatal("invalid idempotency key accepted")
	}
}

// A retry of an admitted submission returns the original without planning
// it again (here the workspace changed meanwhile).
func TestIdempotentRetryDoesNotDependOnCurrentState(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	s := h.session(ws, "a")
	r, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, IdempotencyKey: "retry-key-0001"})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte("{not json"), 0o644)
	rr, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID, IdempotencyKey: "retry-key-0001"})
	if err != nil || rr.ID != r.ID {
		t.Fatalf("retry after the workspace changed: %v %v", rr, err)
	}
}

// Regression (found by a scale measurement): fair-share usage was
// charged with the expected duration at dispatch (10 s for a check never
// seen) and never corrected, so teams whose checks had history were charged
// less per execution and took most of the capacity. After an execution the
// team's usage equals the measured duration.
func TestFairShareUsageIsCorrectedWithMeasuredDuration(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(baseConfig, "ok"), "a")
	r := h.waitAll(h.verify(s)).Request
	var charged, measured float64
	h.e.do(func() {
		charged = h.e.usage.Team[s.Team]
		for _, cs := range r.Checks {
			if cs.Disposition == DispExecuted {
				measured += float64(cs.FinishedAt.Sub(cs.StartedAt).Milliseconds())
			}
		}
	})
	if charged >= 10000 || charged > measured+50 {
		t.Fatalf("team usage %.0f ms after executions measured at %.0f ms (estimate never corrected)", charged, measured)
	}
}

// Item 27: standalone mode needs no organization. Without a Governance the
// client's labels are kept as before, nothing is limited or refused by
// quota, and the durable journal is used all the same.
func TestStandaloneNeedsNoOrganization(t *testing.T) {
	h := newHarness(t, nil)
	s, err := h.e.StartSession(StartSessionInput{Workspace: h.workspace(baseConfig, "ok"), Agent: "a", Developer: "me", Team: "my-team"})
	if err == nil {
		h.approve(s.Workspace)
	}
	if err != nil || s.Team != "my-team" || s.Developer != "me" {
		t.Fatalf("standalone session: %+v %v", s, err)
	}
	r := h.waitAll(h.verify(s)).Request
	if r.Result != ResultPassed {
		t.Fatalf("standalone verification: %s", r.Result)
	}
	if g := h.e.GovernanceView(func(string) bool { return true }); len(g.Running)+len(g.Rejections) != 0 {
		t.Fatalf("governance state in standalone mode: %+v", g)
	}
	if st := h.st.Stats(); st.Transactions == 0 {
		t.Fatal("standalone changes did not go through the journal")
	}
}
