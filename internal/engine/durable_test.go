package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/storage"
)

// nothing derived from a loop step leaves the engine
// before the step's journal transaction is durable, and a failed commit
// stops the engine instead of letting it continue on state the disk does
// not have.

// blockSync holds every journal fsync until release is called.
func blockSync(t *testing.T) (release func()) {
	gate := make(chan struct{})
	restore := storage.SetFaultHook(func(p string) error {
		if p == "sync" {
			<-gate
		}
		return nil
	})
	var once atomic.Bool
	rel := func() {
		if once.CompareAndSwap(false, true) {
			close(gate)
			restore()
		}
	}
	t.Cleanup(rel)
	return rel
}

func TestEventsAndCallersWaitForDurability(t *testing.T) {
	h := newHarness(t, nil)
	ws := h.workspace(baseConfig, "ok")
	release := blockSync(t)
	done := make(chan *Session, 1)
	go func() {
		s, err := h.e.StartSession(StartSessionInput{Workspace: ws, Agent: "durable"})
		if err != nil {
			t.Error(err)
		}
		done <- s
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("the caller was answered before its change was durable")
	default:
	}
	for _, ev := range h.opts.Events.Recent(0, nil) {
		if ev.Type == events.SessionStarted && ev.Data["agent"] == "durable" || ev.Agent == "durable" {
			t.Fatalf("event %s published before the change was durable", ev.Type)
		}
	}
	release()
	select {
	case s := <-done:
		found := false
		for _, ev := range h.opts.Events.Recent(0, nil) {
			if ev.Session == s.ID {
				found = true
			}
		}
		if !found {
			t.Fatal("the caller returned before the step's events were published")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("not answered after the commit")
	}
}

func TestExecutionStartsOnlyAfterTheAttemptIsDurable(t *testing.T) {
	h := newHarness(t, nil)
	s := h.session(h.workspace(baseConfig, "ok"), "a")
	release := blockSync(t)
	go h.e.Submit(context.Background(), SubmitInput{Session: s.ID})
	time.Sleep(400 * time.Millisecond)
	h.f.mu.Lock()
	n := len(h.f.runs)
	h.f.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d executions started while their attempts were not durable", n)
	}
	release()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		h.f.mu.Lock()
		n = len(h.f.runs)
		h.f.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("nothing started after the commit")
}

func TestStorageFailureFailStopsAndRecovers(t *testing.T) {
	var fatal atomic.Pointer[error]
	h := newHarness(t, func(o *Options) {
		o.OnFatal = func(err error) { fatal.Store(&err) }
	})
	s := h.session(h.workspace(baseConfig, "ok"), "a")
	restore := storage.SetFaultHook(func(p string) error {
		if p == "write" {
			return syscall.ENOSPC
		}
		return nil
	})
	if _, err := h.e.Submit(context.Background(), SubmitInput{Session: s.ID}); !errors.Is(err, ErrStorage) {
		t.Fatalf("submit on a full disk: %v", err)
	}
	restore()
	// Every later call fails, reads included: the in-memory state may hold
	// changes the disk does not have.
	if _, err := h.e.Session(s.ID); !errors.Is(err, ErrStorage) {
		t.Fatalf("a read after the failure: %v", err)
	}
	if _, err := h.e.StartSession(StartSessionInput{Workspace: h.workspace(baseConfig, "ok"), Agent: "b"}); !errors.Is(err, ErrStorage) {
		t.Fatalf("a write after the failure: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for fatal.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if fatal.Load() == nil {
		t.Fatal("OnFatal was not called")
	}
	h.f.mu.Lock()
	n := len(h.f.runs)
	h.f.mu.Unlock()
	if n != 0 {
		t.Fatal("an execution started after the storage failure")
	}
	// Restart from the durable state: the session (acknowledged) exists,
	// the failed submission does not.
	h.e.Shutdown()
	h.e = h.open(nil)
	got, err := h.e.Session(s.ID)
	if err != nil || got.ID != s.ID {
		t.Fatalf("acknowledged session lost: %v", err)
	}
	if reqs := h.e.Requests(RequestFilter{Session: s.ID}); len(reqs) != 0 {
		t.Fatalf("an unacknowledged request survived: %d", len(reqs))
	}
}
