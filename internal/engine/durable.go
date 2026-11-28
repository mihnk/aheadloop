package engine

import (
	"errors"
	"fmt"
	"sync"

	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/storage"
)

// Durable publication. The loop changes state in memory
// and commits each step's changes as one journal transaction without
// waiting for the disk. Nothing derived from a step may leave the process
// before that transaction is durable:
//
//   - events emitted by the step (clients, console, agent hooks);
//   - replies to waiters, gate and watch callers;
//   - the start of an execution (a worker or container acting on an
//     attempt that a crash could forget);
//   - the acknowledgment of a worker's result (the worker forgets a result
//     once it is acknowledged).
//
// The publisher runs them, in commit order, once the step's ticket
// completes. If the commit failed they never run (fns receive the error),
// and the engine stops (failStop): it never continues on state the disk
// does not have.
type publisher struct {
	mu    sync.Mutex
	queue []pubItem
	wake  chan struct{}
	done  chan struct{}
	stop  bool
}

type pubItem struct {
	t      *storage.Ticket
	events []events.Event
	fns    []func(error)
}

func newPublisher() *publisher {
	return &publisher{wake: make(chan struct{}, 1), done: make(chan struct{})}
}

func (p *publisher) push(it pubItem) {
	p.mu.Lock()
	p.queue = append(p.queue, it)
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// run delivers items in order; it ends after close once the queue is empty.
func (p *publisher) run(emit func(events.Event)) {
	defer close(p.done)
	for {
		p.mu.Lock()
		q := p.queue
		p.queue = nil
		stop := p.stop
		p.mu.Unlock()
		for _, it := range q {
			var err error
			if it.t != nil {
				err = it.t.Wait()
			}
			if err == nil {
				for _, ev := range it.events {
					emit(ev)
				}
			}
			for _, f := range it.fns {
				f(err)
			}
		}
		if len(q) == 0 {
			if stop {
				return
			}
			<-p.wake
		}
	}
}

func (p *publisher) close() {
	p.mu.Lock()
	p.stop = true
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
	<-p.done
}

// emit records an event. During a loop step it is held until the step's
// transaction is durable; outside the loop (background maintenance that
// changes no engine state) it is emitted at once.
func (e *Engine) emit(ev events.Event) {
	if e.o.Events == nil {
		return
	}
	e.evMu.Lock()
	if e.inStep {
		e.evBuf = append(e.evBuf, ev)
		e.evMu.Unlock()
		return
	}
	e.evMu.Unlock()
	e.o.Events.Emit(ev)
}

// afterCommit runs f (off the loop) once every change made so far,
// including the current step's, is durable; with the commit's error if it
// failed. Loop only.
func (e *Engine) afterCommit(f func(err error)) { e.afterFns = append(e.afterFns, f) }

// durably returns a channel that receives the current step's commit result
// (loop only): an execution started from this step waits for it.
func (e *Engine) durably() <-chan error {
	ch := make(chan error, 1)
	e.afterCommit(func(err error) { ch <- err })
	return ch
}

// beginStep and endStep bracket one loop step (loop only).
func (e *Engine) beginStep() {
	e.evMu.Lock()
	e.inStep = true
	e.evMu.Unlock()
}

func (e *Engine) endStep(t *storage.Ticket) {
	e.evMu.Lock()
	evs := e.evBuf
	e.evBuf, e.inStep = nil, false
	e.evMu.Unlock()
	fns := e.afterFns
	e.afterFns = nil
	if len(evs) > 0 || len(fns) > 0 {
		e.pub.push(pubItem{t: t, events: evs, fns: fns})
	}
}

// ErrFailStopped: the engine stopped after a storage failure.
var ErrFailStopped = errors.New("the server stopped accepting changes after a storage failure; restart it to recover from the durable state")

// watchStorage stops the engine when the store fails (fail-stop): the
// in-memory state may then contain changes the disk does not have, so the
// engine dispatches nothing more, answers every call with ErrStorage and
// tells the process (Options.OnFatal), which exits so that a restart
// recovers from the durable state.
func (e *Engine) watchStorage() {
	if e.o.Store == nil {
		return
	}
	select {
	case <-e.o.Store.Failed():
	case <-e.stopped:
		return
	}
	err := fmt.Errorf("%w: %v", ErrFailStopped, e.o.Store.Err())
	e.failed.Store(&err)
	e.post(func() {
		for _, a := range e.attempts {
			if a.State == AttemptRunning && a.cancel != nil {
				a.reason = "storage failure"
				a.cancel()
			}
		}
	})
	if e.o.OnFatal != nil {
		e.o.OnFatal(err)
	}
}

// failure returns the fail-stop error, or nil.
func (e *Engine) failure() error {
	if p := e.failed.Load(); p != nil {
		return *p
	}
	if e.o.Store != nil { // set before any failed ticket completes: no window
		if err := e.o.Store.Err(); err != nil {
			return fmt.Errorf("%w: %v", ErrFailStopped, err)
		}
	}
	return nil
}
