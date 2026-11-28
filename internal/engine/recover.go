package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/policy"
	"github.com/mihnk/aheadloop/internal/storage"
)

// recover loads persisted state. Anything that was not terminal when the
// previous daemon stopped is marked interrupted: results that were never
// observed are never restored as passed.
func (e *Engine) recover() error {
	st := e.o.Store
	bad := func(kind string) func(string, error) {
		return func(id string, err error) {
			e.emit(events.Event{Type: "storage.corrupt", Data: map[string]any{"kind": kind, "id": id, "error": err.Error()}})
		}
	}
	// Damage at the end of the journal that recovery accepted as a torn,
	// never-acknowledged final batch: kept on disk and reported.
	for _, d := range st.Recovery().Discarded {
		e.emit(events.Event{Type: "storage.corrupt", Data: map[string]any{"kind": "wal", "segment": d.Segment, "kept": d.Kept,
			"offset": d.Offset, "bytes": d.Bytes, "error": d.Reason}})
	}
	if err := st.List(storage.Policies, func(id string, raw []byte) error {
		var r policy.Revision
		if json.Unmarshal(raw, &r) == nil && r.ID == id {
			if _, err := r.Config(); err == nil { // verifies content against the ID
				e.policies[id] = &r
				return nil
			}
		}
		bad(storage.Policies)(id, errInvalidRecord)
		return nil
	}, bad(storage.Policies)); err != nil {
		return err
	}
	if err := st.List(storage.Projects, func(id string, raw []byte) error {
		var p policy.Project
		if json.Unmarshal(raw, &p) == nil && p.ID == policy.ProjectRecordID(p.ProjectID) && p.ID == id {
			e.projects[p.ProjectID] = &p
		}
		return nil
	}, bad(storage.Projects)); err != nil {
		return err
	}
	if err := st.List(storage.Bindings, func(id string, raw []byte) error {
		var b Binding
		if json.Unmarshal(raw, &b) == nil && b.ID == id && b.ID == bindingID(b.Key) && config.ValidProjectID(b.Project) {
			e.bindings[b.Key] = &b
			return nil
		}
		bad(storage.Bindings)(id, errInvalidRecord)
		return nil
	}, bad(storage.Bindings)); err != nil {
		return err
	}
	if err := st.List(storage.Sessions, func(id string, raw []byte) error {
		var s Session
		if json.Unmarshal(raw, &s) == nil {
			if s.Instrumentation == "" {
				s.Instrumentation = InstrDeclared
			}
			if s.BlockedDeclaredMs == 0 && s.BlockedIntegrationMs == 0 {
				s.BlockedDeclaredMs = s.BlockedMs // early versions recorded declared waits only
			}
			e.sessions[id] = &s
			if s.Provider != "" {
				e.providers[providerKey(s.Provider, s.ProviderSession, s.providerScope())] = s.ID
			}
		}
		return nil
	}, bad(storage.Sessions)); err != nil {
		return err
	}
	migrated := e.migratePinned()
	if err := st.List(storage.Evidence, func(id string, raw []byte) error {
		var ev evidence.Evidence
		if json.Unmarshal(raw, &ev) == nil && ev.Intact() {
			e.addEvidence(&ev)
		}
		return nil
	}, bad(storage.Evidence)); err != nil {
		return err
	}
	e.loadResults()
	e.loadArtifacts()
	e.emptyTrash()
	interrupted := 0
	if err := st.List(storage.Attempts, func(id string, raw []byte) error {
		var a Attempt
		if json.Unmarshal(raw, &a) != nil {
			return nil
		}
		if a.State == AttemptQueued || a.State == AttemptRunning {
			a.State, a.FinishedAt, a.reason = AttemptInterrupted, time.Now().UTC(), "daemon restarted"
			e.persist(storage.Attempts, a.ID, &a)
			interrupted++
		}
		e.attempts[id] = &a
		return nil
	}, bad(storage.Attempts)); err != nil {
		return err
	}
	if err := st.List(storage.Requests, func(id string, raw []byte) error {
		var r Request
		if json.Unmarshal(raw, &r) != nil {
			return nil
		}
		if r.State == RequestActive {
			now := time.Now().UTC()
			for _, cs := range r.Checks {
				if !cs.Terminal() {
					cs.Status, cs.Reason, cs.FinishedAt = string(evidence.Interrupted), "daemon restarted before a result was recorded", now
				}
			}
			r.State, r.CompletedAt, r.Result = RequestInterrupted, now, ResultIncomplete
			e.persist(storage.Requests, r.ID, &r)
		}
		e.requests[id] = &r
		if r.IdempotencyKey != "" {
			e.idem[r.SessionID+"/"+r.IdempotencyKey] = id
		}
		return nil
	}, bad(storage.Requests)); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var removed int
	var cerr error
	if e.o.Executor != nil {
		removed, cerr = e.o.Executor.Cleanup(ctx)
	}
	// Remove leftover execution copies but keep the work directory itself:
	// recreating a directory that Docker Desktop has shared can leave its
	// file-sharing layer with a stale view for a while (found in
	// recovery workflow), making bind mounts below it fail.
	work := filepath.Join(e.o.Home, "work")
	os.MkdirAll(work, 0o700)
	if ents, err := os.ReadDir(work); err == nil {
		for _, ent := range ents {
			os.RemoveAll(filepath.Join(work, ent.Name()))
		}
	}
	// Snapshot ownership of remote sessions: registered snapshots
	// and the snapshots of their requests.
	for _, s := range e.sessions {
		if s.Remote && s.Reported != "" {
			e.ownSnapshot(s.Reported, s.ProjectID)
		}
	}
	for _, r := range e.requests {
		if s := e.sessions[r.SessionID]; s != nil && s.Remote {
			e.ownSnapshot(r.Snapshot, r.ProjectID)
		}
	}
	data := map[string]any{"sessions": len(e.sessions), "requests": len(e.requests), "evidence": len(e.evidence), "policies": len(e.policies), "results": len(e.results), "artifacts": len(e.artifacts),
		"interrupted_attempts": interrupted, "containers_removed": removed, "migrated_policies": migrated}
	if cerr != nil {
		data["cleanup_error"] = cerr.Error()
	}
	if e.o.Events != nil && e.o.Events.Skipped() > 0 {
		data["events_skipped"] = e.o.Events.Skipped()
	}
	e.emit(events.Event{Type: events.DaemonRecovered, Data: data})
	e.pruneLocked()
	return nil
}

type recordError string

func (e recordError) Error() string { return string(e) }

const errInvalidRecord = recordError("record does not match its identifier or content")

// Prune applies retention.
func (e *Engine) Prune() { e.do(e.pruneLocked) }

func (e *Engine) pruneLocked() {
	cutoff := time.Now().Add(-e.o.Retention)
	// Count bound on retained requests: the oldest finished ones beyond
	// MaxRequests are removed as if they had expired.
	var finished []*Request
	for _, r := range e.requests {
		if r.State != RequestActive {
			finished = append(finished, r)
		}
	}
	if excess := len(e.requests) - e.o.Limits.MaxRequests; excess > 0 {
		sort.Slice(finished, func(i, j int) bool { return finished[i].CompletedAt.Before(finished[j].CompletedAt) })
		for i := 0; i < excess && i < len(finished); i++ {
			finished[i].CompletedAt = cutoff.Add(-time.Second)
		}
	}
	e.pruneResults(false)
	e.flushResults()
	referenced := map[string]bool{}
	keptAttempts := map[string]bool{}
	keptEvidence := map[string]bool{}
	for id, r := range e.requests {
		if r.State != RequestActive && r.CompletedAt.Before(cutoff) {
			delete(e.requests, id)
			if r.IdempotencyKey != "" {
				delete(e.idem, r.SessionID+"/"+r.IdempotencyKey)
			}
			e.persistDelete(storage.Requests, id)
			continue
		}
		referenced[r.Snapshot] = true
		for _, c := range r.Checks {
			keptAttempts[c.AttemptID] = true
			keptEvidence[c.EvidenceID] = true
		}
	}
	// Evidence (and the execution record and log) behind a stored result
	// stays while the entry exists, so a reused result keeps its provenance.
	for _, ent := range e.results {
		keptEvidence[ent.Evidence] = true
		keptAttempts[ent.Attempt] = true
	}
	for id, a := range e.attempts {
		if (a.State == AttemptFinished || a.State == AttemptCancelled || a.State == AttemptInterrupted) && (a.FinishedAt.Before(cutoff) || !keptAttempts[id]) {
			delete(e.attempts, id)
			e.persistDelete(storage.Attempts, id)
			os.Remove(a.LogPath)
		}
	}
	for id, ev := range e.evidence {
		if ev.FinishedAt.Before(cutoff) && !keptEvidence[id] {
			delete(e.evidence, id)
			if e.byIdent[ev.Identity] == ev {
				delete(e.byIdent, ev.Identity)
			}
			e.persistDelete(storage.Evidence, id)
		}
	}
	e.pruneArtifacts(false) // records whose producing evidence is gone
	for id, s := range e.sessions {
		if s.State == SessionEnded && s.EndedAt.Before(cutoff) {
			delete(e.sessions, id)
			if s.Provider != "" {
				delete(e.providers, providerKey(s.Provider, s.ProviderSession, s.providerScope()))
			}
			e.persistDelete(storage.Sessions, id)
		}
	}
	for _, s := range e.sessions {
		if s.Reported != "" {
			referenced[s.Reported] = true
		}
	}
	keep := func(h string) bool { return referenced[h] }
	e.o.Snapshots.Prune(e.o.Retention, keep)
	e.o.Snapshots.PruneCount(e.o.Limits.MaxSnapshots, keep)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.collectObjects()
	}()
}

// referencedSnapshots are the snapshots retained requests use (loop).
func (e *Engine) referencedSnapshots() map[string]bool {
	ref := map[string]bool{}
	for _, r := range e.requests {
		ref[r.Snapshot] = true
	}
	for _, s := range e.sessions {
		if s.Reported != "" {
			ref[s.Reported] = true // a remote session's current workspace
		}
	}
	return ref
}

// collectObjects reclaims object content no stored snapshot references and
// enforces the object store bound by removing the oldest unreferenced
// snapshots, one at a time (outside the loop: collection takes the store's
// exclusive lease and walks the object directory).
func (e *Engine) collectObjects() {
	for i := 0; i < 200; i++ {
		var refs [][2]string
		if e.do(func() { refs = e.artifactRefs() }) != nil {
			return
		}
		if _, err := e.o.Snapshots.CollectObjects(10*time.Minute, false, e.markArtifacts(refs)); err != nil {
			return
		}
		if e.o.Snapshots.Objects().Stats().Bytes <= e.o.ObjectsMaxBytes {
			return
		}
		removed := false
		if e.do(func() {
			ref := e.referencedSnapshots()
			removed = e.o.Snapshots.PruneOldest(func(h string) bool { return ref[h] })
		}) != nil || !removed {
			return
		}
	}
}
