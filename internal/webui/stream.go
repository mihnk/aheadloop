package webui

// Live updates with Server-Sent Events. One poller per UI process reads new
// daemon events with the event cursor (GET /v1/events?after=N) and fans
// them out to connected browsers. SSE needs no extra dependency, reconnects
// by itself and resumes with Last-Event-ID; WebSockets would add a protocol
// and a library for no requirement the adapter has (the browser API is read-only).
//
// Bounds: a ring of the last ringSize events for resumption, at most
// maxClients streams, a bounded buffer per client (a client that falls
// behind is disconnected and resumes from its last id), and a maximum
// stream lifetime.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/events"
)

const (
	ringSize       = 1000
	maxClients     = 8
	clientBuffer   = 256
	streamLifetime = 10 * time.Minute
	heartbeat      = 15 * time.Second
	pollBatch      = 500
)

// message is one SSE message.
type message struct {
	id    int64 // 0: no id
	event string
	data  []byte
}

type hub struct {
	up   Upstream
	poll time.Duration
	log  *log.Logger

	mu      sync.Mutex
	ring    []events.Event
	cursor  int64
	daemon  string // up | down
	clients map[chan message]bool
	closed  bool
	primed  bool
}

func newHub(up Upstream, poll time.Duration, l *log.Logger) *hub {
	return &hub{up: up, poll: poll, log: l, daemon: "unknown", clients: map[chan message]bool{}}
}

func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for c := range h.clients {
		close(c)
		delete(h.clients, c)
	}
}

// broadcast sends to every client; a full client is dropped (mu held).
func (h *hub) broadcast(m message) {
	for c := range h.clients {
		select {
		case c <- m:
		default:
			close(c)
			delete(h.clients, c)
		}
	}
}

func (h *hub) setDaemon(state string) {
	if h.daemon == state {
		return
	}
	h.daemon = state
	b, _ := json.Marshal(map[string]any{"state": state, "cursor": h.cursor})
	h.broadcast(message{event: "daemon", data: b})
}

func (h *hub) run(ctx context.Context) {
	t := time.NewTicker(h.poll)
	defer t.Stop()
	for {
		h.step(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// step polls once.
func (h *hub) step(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	h.mu.Lock()
	primed, cursor := h.primed, h.cursor
	h.mu.Unlock()
	if !primed {
		// Start at the newest event: live updates, not a replay.
		var recent []events.Event
		err := h.up.Do(cctx, "GET", "/v1/events?limit=1", nil, &recent)
		h.mu.Lock()
		defer h.mu.Unlock()
		if err != nil {
			h.setDaemon(downState(err))
			return
		}
		if len(recent) > 0 {
			h.cursor = recent[0].Seq
		}
		h.primed = true
		h.setDaemon("up")
		return
	}
	var p events.Page
	err := h.up.Do(cctx, "GET", "/v1/events?after="+strconv.FormatInt(cursor, 10)+"&limit="+strconv.Itoa(pollBatch), nil, &p)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		h.setDaemon(downState(err))
		return
	}
	wasDown := h.daemon != "up"
	h.setDaemon("up")
	if p.Gap || (len(p.Events) == 0 && p.Next < cursor) {
		// Events were evicted, or the daemon's log restarted lower (another
		// home): clients must reload instead of trusting increments.
		h.ring, h.cursor = nil, p.Next
		b, _ := json.Marshal(map[string]any{"reason": "gap", "cursor": p.Next})
		h.broadcast(message{event: "reset", data: b})
	}
	if wasDown && !p.Gap {
		// State may have changed while the daemon was away (recovery marks
		// unfinished work interrupted); ask clients to refetch.
		b, _ := json.Marshal(map[string]any{"reason": "daemon_restarted", "cursor": h.cursor})
		h.broadcast(message{event: "reset", data: b})
	}
	for _, ev := range p.Events {
		if ev.Seq <= h.cursor {
			continue // never deliver an event twice
		}
		h.cursor = ev.Seq
		h.ring = append(h.ring, ev)
		b, _ := json.Marshal(ev)
		h.broadcast(message{id: ev.Seq, event: "aheadloop", data: b})
	}
	if p.Next > h.cursor {
		h.cursor = p.Next
	}
	if len(h.ring) > ringSize {
		h.ring = append([]events.Event(nil), h.ring[len(h.ring)-ringSize:]...)
	}
}

func downState(err error) string {
	if errors.Is(err, api.ErrUnavailable) {
		return "down"
	}
	return "unreachable"
}

// subscribe registers a client and returns the backlog after last (or a
// reset when last is older than the ring).
func (h *hub) subscribe(last int64, resume bool) (chan message, []message, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, errors.New("closed")
	}
	if len(h.clients) >= maxClients {
		return nil, nil, errors.New("too many live connections")
	}
	c := make(chan message, clientBuffer)
	h.clients[c] = true
	hello, _ := json.Marshal(map[string]any{"daemon": h.daemon, "cursor": h.cursor})
	backlog := []message{{event: "hello", data: hello}}
	if resume && last < h.cursor {
		if len(h.ring) == 0 || h.ring[0].Seq > last+1 {
			b, _ := json.Marshal(map[string]any{"reason": "resume_gap", "cursor": h.cursor})
			backlog = append(backlog, message{event: "reset", data: b})
		} else {
			for _, ev := range h.ring {
				if ev.Seq > last {
					b, _ := json.Marshal(ev)
					backlog = append(backlog, message{id: ev.Seq, event: "aheadloop", data: b})
				}
			}
		}
	}
	return c, backlog, nil
}

func (h *hub) unsubscribe(c chan message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c] {
		delete(h.clients, c)
		close(c)
	}
}

func writeMessage(w http.ResponseWriter, m message) error {
	if m.id > 0 {
		if _, err := fmt.Fprintf(w, "id: %d\n", m.id); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.event, m.data) // data is single-line JSON
	return err
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		apiError(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}
	var last int64
	resume := false
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			apiError(w, http.StatusBadRequest, "bad_request", "invalid Last-Event-ID")
			return
		}
		last, resume = n, true
	}
	c, backlog, err := s.hub.subscribe(last, resume)
	if err != nil {
		apiError(w, http.StatusServiceUnavailable, "busy", err.Error())
		return
	}
	defer s.hub.unsubscribe(c)
	// The server's ReadTimeout does not apply to an established stream,
	// but a write deadline would; extend it per message.
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	rc.SetWriteDeadline(time.Now().Add(10 * time.Second)) // the backlog, too
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 2000\n\n")
	for _, m := range backlog {
		if writeMessage(w, m) != nil {
			return
		}
	}
	fl.Flush()
	life := time.NewTimer(streamLifetime)
	defer life.Stop()
	beat := time.NewTicker(heartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-life.C:
			return // the browser reconnects with Last-Event-ID
		case <-beat.C:
			rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			fl.Flush()
		case m, ok := <-c:
			if !ok {
				return // dropped (slow) or shutting down
			}
			rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if writeMessage(w, m) != nil {
				return
			}
			fl.Flush()
		}
	}
}
