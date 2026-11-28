package server

// Worker protocol endpoints (aheadloop.worker/v1). Every call is
// authenticated (worker role) and every assignment call is fenced: it must
// name the assignment's current generation and come from the worker
// instance that holds it, else it is rejected as stale (409) and nothing
// changes. Results are idempotent: resubmitting the accepted result is
// acknowledged as a duplicate; a different one is a conflict.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
)

var (
	errStale   = errors.New("assignment generation is not current (stale, lost, reassigned or finished)")
	errUnknown = errors.New("unknown assignment")
)

func (s *Server) workerRoutes(m *http.ServeMux) {
	w := func(pattern string, f func(http.ResponseWriter, *http.Request, pki.Identity)) {
		m.HandleFunc(pattern, s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
			if id.Role != pki.RoleWorker {
				s.deny(rw, r, id, "only worker credentials may use the worker protocol")
				return
			}
			f(rw, r, id)
		}))
	}
	w("POST /v2/worker/register", s.register)
	w("POST /v2/worker/heartbeat", s.heartbeat)
	w("POST /v2/worker/leave", s.leave)
	w("POST /v2/worker/acquire", s.acquire)
	w("POST /v2/assignments/{id}/accept", s.accept)
	w("GET /v2/assignments/{id}/inputs", s.inputs)
	w("POST /v2/assignments/{id}/status", s.status)
	w("POST /v2/assignments/{id}/log", s.log)
	w("POST /v2/assignments/{id}/result", s.result)
	w("POST /v2/assignments/{id}/missing", s.workerMissing)
	w("GET /v2/assignments/{id}/objects/{digest}", s.workerDownload)
	w("PUT /v2/assignments/{id}/objects/{digest}", s.workerUpload)
	w("POST /v2/resolve/{id}", s.resolved)
}

func (s *Server) register(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.RegisterRequest
	if !decodeJSON(rw, r, &in) {
		return
	}
	if !contains(in.Protocols, protocol.WorkerV1) {
		s.pool.emit(events.WorkerRejected, nil, map[string]any{"worker": id.Name, "protocols": in.Protocols, "version": in.Version})
		writeError(rw, http.StatusUpgradeRequired, protocol.CodeUnsupported,
			fmt.Sprintf("no common worker protocol: server supports %s, worker offers %v (upgrade the worker)", protocol.WorkerV1, in.Protocols))
		return
	}
	if in.Instance == "" || len(in.Instance) > 64 {
		writeError(rw, 400, "invalid", "instance is required")
		return
	}
	if err := checkCaps(in.Capabilities); err != nil {
		writeError(rw, 400, "invalid", err.Error())
		return
	}
	p := s.pool
	p.mu.Lock()
	w := p.workers[id.Name]
	now := time.Now().UTC()
	if w == nil {
		w = &worker{ID: id.Name, RegisteredAt: now, active: map[string]*assignment{}, wake: make(chan struct{}, 1)}
		p.workers[id.Name] = w
	}
	if w.Instance != in.Instance {
		// A new process (restart): whatever the previous instance held is
		// lost now, not after the lease.
		for _, a := range w.active {
			if !protocol.Terminal(a.info.State) {
				p.finish(a, protocol.StateLost, "worker "+id.Name+" restarted (new instance)", nil)
			}
		}
		for _, rj := range w.resolves {
			delete(p.resolves, rj.id)
		}
		w.resolves = nil
	}
	w.Instance, w.Version, w.Protocol, w.Caps, w.LastSeen, w.online = in.Instance, in.Version, protocol.WorkerV1, in.Capabilities, now, true
	w.locVersion, w.trees, w.arts, w.images = 0, nil, nil, nil // registration replaces the locality hints
	w.setLocality(in.Locality)
	p.reindex(w)
	p.persistWorker(w)
	p.notifyLocked()
	p.mu.Unlock()
	p.emit(events.WorkerRegistered, nil, map[string]any{"worker": id.Name, "instance": in.Instance, "version": in.Version, "slots": in.Capabilities.Slots,
		"platforms": in.Capabilities.Platforms, "runtime": in.Capabilities.Environment.Runtime, "builder": in.Capabilities.Build.Profile})
	writeJSON(rw, 200, protocol.RegisterResponse{Worker: id.Name, Protocol: protocol.WorkerV1, ServerVersion: s.version, Epoch: p.epoch,
		HeartbeatSeconds: int(p.cfg.Heartbeat / time.Second), LeaseSeconds: int(p.cfg.Lease / time.Second), PollSeconds: 20})
}

func checkCaps(c protocol.Capabilities) error {
	switch {
	case c.Slots < 0 || c.Slots > 256:
		return errors.New("slots must be 0..256")
	case c.CPUs < 0 || c.CPUs > 1024 || c.MemoryMB < 0 || c.MemoryMB > 16<<20:
		return errors.New("invalid capacity")
	case len(c.Platforms) > 16 || len(c.Backends) > 8:
		return errors.New("too many platforms or backends")
	}
	return nil
}

// workerFor returns the registered, current instance of a worker.
func (p *Pool) workerFor(id pki.Identity, instance string) (*worker, bool) {
	w := p.workers[id.Name]
	if w == nil || !w.online || (instance != "" && w.Instance != instance) {
		return nil, false
	}
	return w, true
}

func (s *Server) heartbeat(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.Heartbeat
	if !decodeJSON(rw, r, &in) {
		return
	}
	p := s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	out := protocol.HeartbeatResponse{Epoch: p.epoch}
	w, ok := p.workerFor(id, in.Instance)
	if !ok {
		out.Reregister = true
		for _, h := range in.Held {
			out.Release = append(out.Release, h)
		}
		writeJSON(rw, 200, out)
		return
	}
	w.setLocality(in.Locality)
	if checkCaps(in.Capabilities) == nil {
		wasHealthy := w.Caps.Healthy
		w.Caps = in.Capabilities
		p.reindex(w)
		if wasHealthy != w.Caps.Healthy {
			p.emit(events.WorkerHealth, nil, map[string]any{"worker": w.ID, "healthy": w.Caps.Healthy, "reason": w.Caps.HealthReason})
		}
	}
	wasStale := time.Since(w.LastSeen) > 3*p.cfg.Heartbeat+time.Second
	w.LastSeen = time.Now().UTC()
	if wasStale {
		p.notifyLocked() // healthy again: capacity may be usable
	}
	for _, h := range in.Held {
		a := p.asg[h.Assignment]
		if a == nil || a.worker != w || a.info.Generation != h.Generation || protocol.Terminal(a.info.State) {
			out.Release = append(out.Release, h)
			continue
		}
		p.renew(a)
		if a.cancelReq != "" {
			out.Cancel = append(out.Cancel, h)
		}
	}
	writeJSON(rw, 200, out)
}

func (s *Server) acquire(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.Fence
	if !decodeJSON(rw, r, &in) {
		return
	}
	p := s.pool
	deadline := time.After(20 * time.Second)
	for {
		p.mu.Lock()
		w, ok := p.workerFor(id, in.Instance)
		if !ok {
			p.mu.Unlock()
			writeError(rw, http.StatusConflict, protocol.CodeStale, "register first (unknown or replaced worker instance)")
			return
		}
		var out protocol.AcquireResponse
		out.Epoch = p.epoch
		for _, a := range w.active {
			// Duplicate delivery is safe: an assigned (not yet accepted)
			// generation is offered again until accepted or lost.
			if a.info.State == protocol.StateAssigned {
				out.Assignments = append(out.Assignments, a.msg)
			}
		}
		for _, rj := range w.resolves {
			out.Assignments = append(out.Assignments, protocol.AssignmentMsg{ID: rj.id, Generation: 1, Job: protocol.Job{Kind: protocol.KindResolve, Ref: rj.ref}})
			rj.sent = true
		}
		w.resolves = nil
		wake := w.wake
		p.mu.Unlock()
		if len(out.Assignments) > 0 {
			writeJSON(rw, 200, out)
			return
		}
		select {
		case <-wake:
		case <-deadline:
			writeJSON(rw, 200, out)
			return
		case <-r.Context().Done():
			return
		case <-s.stopping:
			writeJSON(rw, 200, out)
			return
		}
	}
}

// held returns the assignment a fenced worker call acts on (lock held).
// The fence is complete or the call is stale: the generation and a
// non-empty instance that is the worker's current one.
func (p *Pool) held(id pki.Identity, asgID string, f protocol.Fence) (*assignment, error) {
	a := p.asg[asgID]
	if a == nil {
		return nil, errUnknown
	}
	w, ok := p.workerFor(id, f.Instance)
	if !ok || f.Instance == "" || a.worker != w || a.info.Generation != f.Generation || protocol.Terminal(a.info.State) {
		if w != nil && a.worker == w {
			w.Stale++
		}
		p.emit(events.AssignmentStale, a, map[string]any{"caller": id.Name, "caller_generation": f.Generation, "state": a.info.State})
		return a, errStale
	}
	return a, nil
}

func fenceErr(rw http.ResponseWriter, err error) {
	if errors.Is(err, errUnknown) {
		writeError(rw, 404, "not_found", err.Error())
		return
	}
	writeError(rw, http.StatusConflict, protocol.CodeStale, err.Error())
}

func (s *Server) accept(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.StatusUpdate
	if !decodeJSON(rw, r, &in) {
		return
	}
	p := s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.held(id, r.PathValue("id"), in.Fence)
	if err != nil {
		fenceErr(rw, err)
		return
	}
	if a.info.State == protocol.StateAssigned {
		p.transition(a, protocol.StateAccepted, "accepted by "+id.Name)
		a.info.DispatchMs = float64(time.Since(a.startedAt).Microseconds()) / 1000
		p.emit(events.AssignmentAccepted, a, map[string]any{"dispatch_ms": a.info.DispatchMs})
	}
	p.renew(a)
	writeJSON(rw, 200, protocol.StatusResponse{Cancel: a.cancelReq != "", Reason: a.cancelReq})
}

func (s *Server) inputs(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	g, _ := strconv.Atoi(r.URL.Query().Get("generation"))
	p := s.pool
	p.mu.Lock()
	a, err := p.held(id, r.PathValue("id"), protocol.Fence{Generation: g, Instance: r.URL.Query().Get("instance")})
	if err != nil {
		p.mu.Unlock()
		fenceErr(rw, err)
		return
	}
	in := a.inputs
	p.renew(a)
	p.mu.Unlock()
	writeJSON(rw, 200, in)
}

func (s *Server) status(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.StatusUpdate
	if !decodeJSON(rw, r, &in) {
		return
	}
	p := s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.held(id, r.PathValue("id"), in.Fence)
	if err != nil {
		fenceErr(rw, err)
		return
	}
	if in.State == protocol.StateRunning && a.info.State == protocol.StateAccepted {
		p.transition(a, protocol.StateRunning, "running on "+id.Name)
		p.emit(events.AssignmentRunning, a, nil)
	}
	p.renew(a)
	writeJSON(rw, 200, protocol.StatusResponse{Cancel: a.cancelReq != "", Reason: a.cancelReq})
}

// log appends a chunk at offset (idempotent: a chunk already stored is
// acknowledged; a gap is refused with the expected offset).
func (s *Server) log(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	q := r.URL.Query()
	g, _ := strconv.Atoi(q.Get("generation"))
	off, err := strconv.ParseInt(q.Get("offset"), 10, 64)
	if err != nil || off < 0 {
		writeError(rw, 400, "invalid", "offset required")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, protocol.MaxLogChunk+1))
	if err != nil || len(body) > protocol.MaxLogChunk {
		writeError(rw, http.StatusRequestEntityTooLarge, "invalid", "log chunk too large")
		return
	}
	p := s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	a, err := p.held(id, r.PathValue("id"), protocol.Fence{Generation: g, Instance: q.Get("instance")})
	if err != nil {
		fenceErr(rw, err)
		return
	}
	p.renew(a)
	ack := protocol.LogAck{Cancel: a.cancelReq != ""}
	switch {
	case off+int64(len(body)) <= a.logSize: // duplicate
	case off > a.logSize:
		ack.Size = a.logSize
		writeJSON(rw, http.StatusConflict, ack)
		return
	default:
		data := body[a.logSize-off:]
		limit := a.job.LogLimit
		if limit <= 0 {
			limit = 8 << 20
		}
		if a.logSize+int64(len(data)) > limit {
			data = data[:max(0, limit-a.logSize)]
			a.logTrunc = true
		}
		if len(data) > 0 {
			ensureDir(a.logPath())
			f, err := os.OpenFile(a.logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				writeError(rw, 500, "internal", err.Error())
				return
			}
			n, _ := f.Write(data)
			f.Close()
			a.logSize += int64(n)
		}
		if a.logTrunc {
			a.logSize = off + int64(len(body)) // accept the rest as discarded
		}
	}
	ack.Size, ack.Truncated = a.logSize, a.logTrunc
	writeJSON(rw, 200, ack)
}

func resultHash(in protocol.ResultSubmission) string {
	b, _ := json.Marshal(struct {
		R protocol.ResultSubmission
	}{in})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (s *Server) result(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.ResultSubmission
	if !decodeJSON(rw, r, &in) {
		return
	}
	h := resultHash(in)
	p := s.pool
	p.mu.Lock()
	a := p.asg[r.PathValue("id")]
	if a != nil && protocol.Terminal(a.info.State) && a.info.Generation == in.Generation && a.info.Worker == id.Name && a.info.ResultHash != "" {
		// Retried submission of an accepted result.
		dup := a.info.ResultHash == h
		st, rec := a.info.State, a.recorded
		p.mu.Unlock()
		if dup {
			if !s.awaitRecorded(rw, r, a, rec) {
				return
			}
			writeJSON(rw, 200, protocol.ResultResponse{Accepted: true, Duplicate: true, State: st})
		} else {
			writeError(rw, http.StatusConflict, protocol.CodeConflict, "a different result was already accepted for this generation")
		}
		return
	}
	a, err := p.held(id, r.PathValue("id"), in.Fence)
	if err != nil {
		p.mu.Unlock()
		fenceErr(rw, err)
		return
	}
	if a.info.State != protocol.StateAccepted && a.info.State != protocol.StateRunning {
		p.mu.Unlock()
		writeError(rw, http.StatusConflict, protocol.CodeStale, "assignment is not running")
		return
	}
	job, logSize, logTrunc := a.job, a.logSize, a.logTrunc
	// What this generation's outputs may reference: its own uploads and
	// its inputs (copied: validation runs outside the lock).
	referable := make(map[string]bool, len(a.uploaded)+len(a.allowed))
	for d := range a.uploaded {
		referable[d] = true
	}
	for d := range a.allowed {
		referable[d] = true
	}
	p.renew(a)
	p.mu.Unlock()

	// Validation reads the object store: outside the lock.
	res, outs, reason := s.validateResult(job, in, logSize, logTrunc, func(d string) bool { return referable[d] })

	p.mu.Lock()
	unlock := sync.OnceFunc(p.mu.Unlock)
	defer unlock()
	if _, err := p.held(id, r.PathValue("id"), in.Fence); err != nil { // lost or cancelled meanwhile
		fenceErr(rw, err)
		return
	}
	to := protocol.StateCompleted
	if !res.Outcome.IsVerdict() {
		to = protocol.StateFailed
	}
	if (res.Outcome == evidence.Interrupted || res.Outcome == evidence.Cancelled) && a.cancelReq == "" {
		// The worker stopped on its own (shutdown, lost contact): the
		// generation is lost, and a retry-safe job is reassigned.
		p.finish(a, protocol.StateLost, "worker "+id.Name+" stopped: "+res.Reason, nil)
		writeJSON(rw, 200, protocol.ResultResponse{Accepted: true, State: protocol.StateLost, Reason: "generation lost; the server may reassign it"})
		return
	}
	if res.Outcome == evidence.Cancelled {
		to = protocol.StateCancelled
		if containsFold(a.cancelReq, "superseded") {
			to = protocol.StateSuperseded
		}
	}
	a.info.ResultHash, a.info.Outcome = h, string(res.Outcome)
	if reason != "" {
		a.info.Reason = reason
	}
	ack := make(chan error, 1)
	rr := &engine.RemoteResult{Result: res, Outputs: outs, Worker: id.Name, Assignment: a.info.ID, Generation: a.info.Generation, Transfer: in.Transfer, Placement: a.info.Placement,
		Ack: ack}
	a.info.Transfer = in.Transfer
	rec := make(chan struct{})
	a.recorded = rec
	go func() { // the engine records the result on its loop; acknowledge after it is durable
		err := <-ack
		p.mu.Lock()
		a.recErr = err
		p.mu.Unlock()
		close(rec)
	}()
	p.finish(a, to, firstNonEmpty(reason, res.Reason), rr)
	unlock()
	if !s.awaitRecorded(rw, r, a, rec) {
		return
	}
	writeJSON(rw, 200, protocol.ResultResponse{Accepted: true, State: to, Reason: reason})
}

// awaitRecorded waits until the engine's record of an accepted result is
// durable. Until then the worker is not acknowledged: it
// keeps the result and retries (a retry with the same content is a
// duplicate and waits here too). A failed commit is reported as a storage
// error; the server then stops (fail-stop) and recovers on restart.
func (s *Server) awaitRecorded(rw http.ResponseWriter, r *http.Request, a *assignment, rec chan struct{}) bool {
	if rec == nil {
		return true
	}
	t := time.NewTimer(30 * time.Second)
	defer t.Stop()
	select {
	case <-rec:
	case <-r.Context().Done():
		return false
	case <-s.stopping:
		// Shutting down: the engine records nothing more; the worker keeps
		// the result (the next server instance releases its generation).
		writeError(rw, http.StatusServiceUnavailable, protocol.CodeNotRecorded, "the server is stopping; the result was not recorded")
		return false
	case <-t.C:
		writeError(rw, http.StatusServiceUnavailable, protocol.CodeNotRecorded, "the result is not recorded yet; retry")
		return false
	}
	s.pool.mu.Lock()
	err := a.recErr
	s.pool.mu.Unlock()
	if err != nil {
		writeError(rw, http.StatusServiceUnavailable, protocol.CodeNotRecorded, "the result could not be recorded: "+err.Error())
		return false
	}
	return true
}

func (s *Server) resolved(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.ResolveResult
	if !decodeJSON(rw, r, &in) {
		return
	}
	p := s.pool
	p.mu.Lock()
	rj := p.resolves[r.PathValue("id")]
	if rj == nil || rj.worker.ID != id.Name || rj.worker.Instance != in.Instance {
		p.mu.Unlock()
		writeError(rw, http.StatusConflict, protocol.CodeStale, "unknown or expired resolve job")
		return
	}
	delete(p.resolves, rj.id)
	p.mu.Unlock()
	rj.reply <- in
	writeJSON(rw, 200, map[string]bool{"accepted": true})
}

// leave: a worker shutting down gracefully. It gets no new work; what it
// held is lost now (retry-safe jobs are reassigned) instead of after the
// lease.
func (s *Server) leave(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
	var in protocol.Fence
	if !decodeJSON(rw, r, &in) {
		return
	}
	p := s.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.workerFor(id, in.Instance)
	if !ok {
		writeJSON(rw, 200, map[string]bool{"left": false})
		return
	}
	w.online = false
	for _, a := range w.active {
		if !protocol.Terminal(a.info.State) {
			p.finish(a, protocol.StateLost, "worker "+id.Name+" shut down", nil)
		}
	}
	p.persistWorker(w)
	p.emit(events.WorkerHealth, nil, map[string]any{"worker": w.ID, "state": "offline", "reason": "shut down"})
	writeJSON(rw, 200, map[string]bool{"left": true})
}
