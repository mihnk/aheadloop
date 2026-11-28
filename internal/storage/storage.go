// Package storage is Aheadloop's minimal durable local state: one JSON
// document per record, written atomically (temp file, fsync, rename, directory
// fsync). It is deliberately not a database; it holds at most a few thousand
// small records per kind under bounded retention.
package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mihnk/aheadloop/internal/metrics"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Kinds of records.
const (
	Sessions  = "sessions"
	Requests  = "requests"
	Attempts  = "attempts"
	Evidence  = "evidence"
	Policies  = "policies"  // immutable policy revisions
	Projects  = "projects"  // per-project approved revision and history
	Results   = "results"   // completed-result cache entries
	Artifacts = "artifacts" // published artifacts
	Bindings  = "bindings"  // which project each workspace belongs to
	// Central server
	Workers     = "workers"     // registered workers (identity, last capabilities)
	Assignments = "assignments" // remote execution assignments and their transitions
	// Organization
	Org   = "org"   // the organization document (teams, projects, members, pools, quotas)
	Audit = "audit" // administrative audit records
)

var kinds = map[string]bool{Sessions: true, Requests: true, Attempts: true, Evidence: true, Policies: true, Projects: true, Results: true, Artifacts: true, Bindings: true,
	Workers: true, Assignments: true, Org: true, Audit: true}

var idRE = regexp.MustCompile(`^[a-z]{2,8}_[0-9a-f]{24}$`)

// Store persists records under Dir/<kind>/<id>.json with owner-only
// permissions. every change goes through a write-ahead journal
// with group commit (journal.go); the record files are its checkpoint.
type Store struct {
	Dir  string
	j    *journal
	lock *os.File
}

// ErrLocked: another process holds the state directory (single
// writer).
var ErrLocked = errors.New("storage: the state directory is in use by another process")

// Open creates the directory layout and recovers the journal: changes a
// crash left in it are written into the record files before Open returns.
func Open(dir string) (*Store, error) {
	for k := range kinds {
		if err := os.MkdirAll(filepath.Join(dir, k), 0o700); err != nil {
			return nil, err
		}
	}
	lock, err := lockDir(dir)
	if err != nil {
		return nil, err
	}
	s := &Store{Dir: dir, lock: lock}
	j, err := openJournal(s)
	if err != nil {
		lock.Close()
		return nil, err
	}
	s.j = j
	return s, nil
}

// Failed is closed when the store refuses further changes (a journal write
// or fsync failed, a segment could not be started, checkpoints kept
// failing, or an invalid transaction was committed). Err returns that
// failure.
func (s *Store) Failed() <-chan struct{} { return s.j.failCh }

// CommitLatency is the journal's batch write and fsync latency.
func (s *Store) CommitLatency() *metrics.Histogram { return s.j.commitLat }

// Err returns the failure that stopped the store, or nil.
func (s *Store) Err() error {
	s.j.mu.Lock()
	defer s.j.mu.Unlock()
	return s.j.failed
}

func (s *Store) path(kind, id string) (string, error) {
	if !kinds[kind] {
		return "", fmt.Errorf("storage: unknown kind %q", kind)
	}
	if !idRE.MatchString(id) {
		return "", fmt.Errorf("storage: invalid id %q", id)
	}
	return filepath.Join(s.Dir, kind, id+".json"), nil
}

// Commit queues a transaction: its ops become durable together, and the
// ticket completes after they are. It blocks only while the commit queue
// is full (backpressure). A transaction that fails validation (unknown
// kind, invalid id or JSON, more than 16 MiB encoded) fails the store: the
// caller has already applied it in memory.
func (s *Store) Commit(ops ...Op) *Ticket {
	if len(ops) == 0 {
		return doneTicket(nil)
	}
	return s.j.commit(ops, true)
}

// Put writes a record durably (group-committed with concurrent writers).
func (s *Store) Put(kind, id string, v any) error {
	o, err := PutOp(kind, id, v)
	if err != nil {
		return err
	}
	return s.j.commit([]Op{o}, false).Wait() // invalid input is the caller's error, not a store failure
}

// Delete removes a record durably (missing records are not an error).
func (s *Store) Delete(kind, id string) error {
	return s.j.commit([]Op{DeleteOp(kind, id)}, false).Wait()
}

// Overloaded reports whether the commit backlog is above its bound:
// admission should refuse new work instead of queueing it.
func (s *Store) Overloaded() bool { return s.j.overloaded() }

// Checkpoint writes every committed change into the record files now
// (normally done in the background) and returns its failure, if any.
func (s *Store) Checkpoint() error { return s.j.checkpointOnce() }

// CheckpointErr returns the error of the last checkpoint while checkpoints
// are failing (nil once one succeeds). Its journal segments are kept and
// its changes stay readable; Stats counts the failures. After 20
// consecutive failures, or once more than the backlog limit is committed
// while they fail, the store fails (Failed, Err).
func (s *Store) CheckpointErr() error { return s.j.checkpointErr() }

// Recovery reports what Open found in the journal, including damage at its
// end that was accepted as a torn final batch (the segment is kept under
// wal/discarded).
func (s *Store) Recovery() Recovery { return s.j.recovery }

// Freeze pauses checkpoints until the returned function is called. The
// state directory then changes only by appends to the journal, so a copy
// taken meanwhile is a consistent crash image (backups, tests).
func (s *Store) Freeze() (unfreeze func()) {
	s.j.ckMu.Lock()
	return s.j.ckMu.Unlock
}

// SetBacklogLimit bounds the bytes committed but not yet checkpointed
// above which Overloaded reports true (default 512 MiB).
func (s *Store) SetBacklogLimit(bytes int64) {
	s.j.mu.Lock()
	s.j.maxPending = bytes
	s.j.mu.Unlock()
}

// Stats returns the journal counters.
func (s *Store) Stats() JournalStats { return s.j.statsNow() }

// Close commits what is queued, checkpoints everything into the record
// files and removes the journal (a clean shutdown). If the store failed or
// the final checkpoint fails, the journal is kept (replayed on the next
// start) and the error is returned.
func (s *Store) Close() error {
	err := s.j.close()
	if s.lock != nil {
		s.lock.Close() // releases the lock
		s.lock = nil
	}
	return err
}

// Get reads the newest committed version of a record.
func (s *Store) Get(kind, id string, v any) error {
	p, err := s.path(kind, id)
	if err != nil {
		return err
	}
	if e, ok := s.j.lookup(key(kind, id)); ok {
		if e.del {
			return fs.ErrNotExist
		}
		return json.Unmarshal(e.data, v)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// List calls fn for every record of a kind (newest committed versions).
// Corrupt records are reported through bad and skipped; they never abort
// recovery.
func (s *Store) List(kind string, fn func(id string, raw []byte) error, bad func(id string, err error)) error {
	if !kinds[kind] {
		return fmt.Errorf("storage: unknown kind %q", kind)
	}
	over := s.j.overlay(kind)
	ents, err := os.ReadDir(filepath.Join(s.Dir, kind))
	if err != nil {
		return err
	}
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, ".tmp-") {
			os.Remove(filepath.Join(s.Dir, kind, name)) // interrupted write
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !idRE.MatchString(id) {
			continue
		}
		if _, ok := over[id]; ok {
			continue // the journal holds a newer version (below)
		}
		b, err := os.ReadFile(filepath.Join(s.Dir, kind, name))
		if err == nil && !json.Valid(b) {
			err = errors.New("invalid JSON")
		}
		if err != nil {
			if bad != nil {
				bad(id, err)
			}
			continue
		}
		if err := fn(id, b); err != nil {
			return err
		}
	}
	ids := make([]string, 0, len(over))
	for id := range over {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if e := over[id]; !e.del {
			if err := fn(id, e.data); err != nil {
				return err
			}
		}
	}
	return nil
}
