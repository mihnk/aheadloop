// Package events records structured lifecycle events as JSON lines with
// size-based rotation, and keeps a bounded in-memory window for queries.
// Events carry identifiers and outcomes only; never environment values,
// command output or file contents.
package events

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Event types.
const (
	SessionStarted         = "session.started"
	SessionCompleted       = "session.completed"
	SnapshotCreated        = "snapshot.created"
	SourceRejected         = "source.rejected" // a CI snapshot is not exactly the claimed commit
	VerificationRequested  = "verification.requested"
	VerificationQueued     = "verification.queued"
	VerificationStarted    = "verification.started"
	VerificationCompleted  = "verification.completed"
	VerificationFailed     = "verification.failed"
	VerificationCancelled  = "verification.cancelled"
	VerificationSuperseded = "verification.superseded"
	VerificationShared     = "verification.shared"
	VerificationReused     = "verification.reused" // a completed result was reused (no execution)
	CacheRejected          = "cache.rejected"      // a stored result failed validation and was discarded
	CachePruned            = "cache.pruned"
	ArtifactPublished      = "artifact.published" // an execution's output stored as an artifact
	StorageLimit           = "storage.limit"      // a storage bound was enforced
	AgentWaitStarted       = "agent.wait.started"
	AgentWaitEnded         = "agent.wait.ended"
	GateEvaluated          = "gate.evaluated"
	SessionResumed         = "session.resumed"
	PolicyApproved         = "policy.approved"
	WorkspaceBound         = "workspace.bound"
	PolicyMismatch         = "policy.mismatch"
	ChangeObserved         = "workspace.change_observed"
	ChangeCoalesced        = "workspace.change_coalesced"
	AgentChildStarted      = "agent.child.started"
	AgentChildEnded        = "agent.child.ended"
	AgentBoundary          = "agent.boundary.evaluated"
	FeedbackDelivered      = "agent.feedback.delivered"
	DaemonStarted          = "daemon.started"
	DaemonStopped          = "daemon.stopped"
	DaemonRecovered        = "daemon.recovered"
	// Distributed operation
	ServerStarted        = "server.started"
	WorkerRegistered     = "worker.registered"
	WorkerRejected       = "worker.rejected"
	WorkerHealth         = "worker.health"
	AssignmentAssigned   = "assignment.assigned"
	AssignmentAccepted   = "assignment.accepted"
	AssignmentRunning    = "assignment.running"
	AssignmentCompleted  = "assignment.completed"
	AssignmentLost       = "assignment.lost"
	AssignmentReassigned = "assignment.reassigned"
	AssignmentCancelled  = "assignment.cancelled"
	AssignmentStale      = "assignment.stale_result"
	TransferRejected     = "transfer.rejected"
	AccessDenied         = "access.denied"
)

// Event is one record. Correlation fields are explicit.
type Event struct {
	Seq       int64          `json:"seq"`
	Time      time.Time      `json:"time"`
	Type      string         `json:"type"`
	Project   string         `json:"project,omitempty"`
	Session   string         `json:"session,omitempty"`
	Agent     string         `json:"agent,omitempty"`
	Developer string         `json:"developer,omitempty"`
	Team      string         `json:"team,omitempty"`
	Request   string         `json:"request,omitempty"`
	Attempt   string         `json:"attempt,omitempty"`
	Check     string         `json:"check,omitempty"`
	Snapshot  string         `json:"snapshot,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// Log appends events to Dir/events.jsonl, rotating at MaxBytes and keeping
// Keep rotated files.
type Log struct {
	Dir      string
	MaxBytes int64
	Keep     int
	Window   int

	mu      sync.Mutex
	f       *os.File
	w       *bufio.Writer
	size    int64
	seq     int64
	recent  []Event
	skipped int
}

// Open opens (or creates) the log. The most recent events are reloaded from
// disk (newest file first, then rotated files) so sequence numbers continue
// across restarts and queries survive them. A torn final line left by a crash
// mid-write is truncated; malformed lines are skipped and counted.
func Open(dir string) (*Log, error) {
	l := &Log{Dir: dir, MaxBytes: 10 << 20, Keep: 5, Window: 5000}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l.reload()
	return l, l.open()
}

// Skipped reports how many malformed lines were ignored when reloading.
func (l *Log) Skipped() int { return l.skipped }

func (l *Log) reload() {
	repairTail(l.file())
	var files []string
	for i := l.Keep; i >= 1; i-- {
		files = append(files, fmt.Sprintf("%s.%d", l.file(), i))
	}
	files = append(files, l.file())
	var all []Event
	for _, f := range files {
		evs, bad := readFile(f)
		l.skipped += bad
		all = append(all, evs...)
		if len(all) > 4*l.Window {
			all = all[len(all)-l.Window:]
		}
	}
	if len(all) > l.Window {
		all = all[len(all)-l.Window:]
	}
	for _, e := range all {
		if e.Seq > l.seq {
			l.seq = e.Seq
		}
	}
	l.recent = all
}

// repairTail truncates a final line that lacks its newline (a write torn by
// a crash). Complete lines are never modified.
func repairTail(path string) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return
	}
	const chunk = 64 << 10
	size := fi.Size()
	for off := size; off > 0; {
		n := int64(chunk)
		if off < n {
			n = off
		}
		off -= n
		buf := make([]byte, n)
		if _, err := f.ReadAt(buf, off); err != nil {
			return
		}
		if off+n == size && buf[n-1] == '\n' {
			return // intact
		}
		for i := n - 1; i >= 0; i-- {
			if buf[i] == '\n' {
				f.Truncate(off + i + 1)
				return
			}
		}
		if off == 0 {
			f.Truncate(0)
		}
	}
}

func readFile(path string) ([]Event, int) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0
	}
	defer f.Close()
	var out []Event
	bad := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Seq <= 0 || e.Type == "" {
			bad++
			continue
		}
		out = append(out, e)
	}
	return out, bad
}

func (l *Log) file() string { return filepath.Join(l.Dir, "events.jsonl") }

func (l *Log) open() error {
	f, err := os.OpenFile(l.file(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fi, _ := f.Stat()
	l.f, l.w, l.size = f, bufio.NewWriter(f), fi.Size()
	return nil
}

func (l *Log) rotate() error {
	l.w.Flush()
	l.f.Close()
	for i := l.Keep - 1; i >= 1; i-- {
		os.Rename(fmt.Sprintf("%s.%d", l.file(), i), fmt.Sprintf("%s.%d", l.file(), i+1))
	}
	os.Rename(l.file(), l.file()+".1")
	os.Remove(fmt.Sprintf("%s.%d", l.file(), l.Keep+1))
	return l.open()
}

// Emit stamps and records an event. Errors writing the file are returned
// but the event is still kept in memory.
func (l *Log) Emit(e Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	e.Seq = l.seq
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	l.recent = append(l.recent, e)
	if len(l.recent) > l.Window {
		l.recent = append([]Event(nil), l.recent[len(l.recent)-l.Window:]...)
	}
	if l.w == nil {
		return nil
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if l.size+int64(len(b))+1 > l.MaxBytes {
		if err := l.rotate(); err != nil {
			return err
		}
	}
	n, err := l.w.Write(append(b, '\n'))
	l.size += int64(n)
	if err == nil {
		err = l.w.Flush()
	}
	return err
}

// Recent returns events matching filter, newest last, at most limit.
func (l *Log) Recent(limit int, match func(Event) bool) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Event
	for i := len(l.recent) - 1; i >= 0 && (limit <= 0 || len(out) < limit); i-- {
		if match == nil || match(l.recent[i]) {
			out = append(out, l.recent[i])
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Page is a cursor-paginated slice of events.
type Page struct {
	Events []Event `json:"events"`
	// Next is the cursor for the following page: pass it as "after".
	Next int64 `json:"next"`
	// Gap is true when events after the cursor were already evicted from the
	// retained window (bounded retention); the page starts at the oldest
	// retained event.
	Gap bool `json:"gap,omitempty"`
}

// After returns up to limit matching events with Seq > after, oldest first.
func (l *Log) After(after int64, limit int, match func(Event) bool) Page {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := Page{Next: after, Events: []Event{}}
	if len(l.recent) > 0 && after > 0 && l.recent[0].Seq > after+1 {
		p.Gap = true
	}
	i := sort.Search(len(l.recent), func(i int) bool { return l.recent[i].Seq > after })
	for ; i < len(l.recent) && (limit <= 0 || len(p.Events) < limit); i++ {
		e := l.recent[i]
		p.Next = e.Seq
		if match == nil || match(e) {
			p.Events = append(p.Events, e)
		}
	}
	return p
}

// Close flushes and closes the file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w == nil {
		return nil
	}
	l.w.Flush()
	err := l.f.Close()
	l.w = nil
	return err
}
