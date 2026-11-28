package server

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/storage"
)

// a worker's result is acknowledged only after the
// engine's record of it (evidence, request state) is durable; the worker
// keeps it until then (and retries, which is a duplicate).
func TestResultAcknowledgedOnlyAfterDurableRecord(t *testing.T) {
	e, rw := rawSetup(t, cfgOf("pass", "in_flight", ""))
	rid := submit(t, e, engine.SubmitInput{})
	a := rw.next()
	rw.start(a)
	gate := make(chan struct{})
	var held atomic.Bool
	restore := storage.SetFaultHook(func(p string) error {
		if p == "sync" && held.Load() {
			<-gate
		}
		return nil
	})
	defer restore()
	held.Store(true)
	done := make(chan error, 1)
	go func() { done <- rw.result(a, a.Generation, evidence.Passed) }()
	select {
	case err := <-done:
		t.Fatalf("the result was acknowledged before it was durable (err %v)", err)
	case <-time.After(700 * time.Millisecond):
	}
	held.Store(false)
	close(gate)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("result after the commit: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("not acknowledged after the commit")
	}
	r := wait(t, e.alice, rid)
	if r.Result != engine.ResultPassed {
		t.Fatalf("request %s", r.Result)
	}
	// A retried submission (the worker did not see the answer) is a
	// duplicate, acknowledged without a second record.
	if err := rw.result(a, a.Generation, evidence.Passed); err != nil {
		t.Fatalf("duplicate: %v", err)
	}
}
