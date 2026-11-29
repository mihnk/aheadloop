package engine

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/storage"
)

// ResultEntry is one completed-result cache entry: the passed,
// reuse-eligible evidence for one verification identity. Entries are an
// index over immutable evidence; deleting an entry never deletes evidence.
type ResultEntry struct {
	ID        string    `json:"id"`
	Identity  string    `json:"identity"`
	ProjectID string    `json:"project_id"`
	Check     string    `json:"check"`
	Evidence  string    `json:"evidence"`
	Attempt   string    `json:"attempt"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Hits      int       `json:"hits"`
	LastHit   time.Time `json:"last_hit,omitzero"`
}

func resultID(identity string) string { return "res_" + identity[:24] }

// recordResult indexes a passed execution of a reuse-eligible check (loop).
func (e *Engine) recordResult(a *Attempt, ev *evidence.Evidence) {
	// A newer execution of the same identity that failed overrides an older
	// pass: the stored result is dropped, so it is never reused again (a
	// check that does not live up to its determinism declaration fails
	// closed instead of flipping back to passed).
	if ev.Outcome == evidence.Failed && len(ev.Identity) == 64 {
		if old := e.results[ev.Identity]; old != nil {
			e.dropResult(old)
			e.emit(events.Event{Type: events.CacheRejected, Project: ev.ProjectID, Check: ev.Check,
				Data: map[string]any{"reason": "a newer execution of the same identity failed", "evidence": ev.ID, "dropped": old.Evidence}})
		}
		return
	}
	if !ev.Reusable || ev.NonCacheable || ev.Outcome != evidence.Passed || ev.Inputs == nil || len(ev.Identity) != 64 {
		return
	}
	now := time.Now().UTC()
	ent := &ResultEntry{ID: resultID(ev.Identity), Identity: ev.Identity, ProjectID: ev.ProjectID, Check: ev.Check, Evidence: ev.ID,
		Attempt: a.ID, CreatedAt: now, ExpiresAt: now.Add(e.o.ResultTTL)}
	if old := e.results[ev.Identity]; old != nil {
		ent.Hits, ent.LastHit = old.Hits, old.LastHit
	}
	e.results[ev.Identity] = ent
	e.lastResult[ev.ProjectID+"/"+ev.Check] = ev.Identity
	delete(e.dirtyResults, ev.Identity)
	e.persist(storage.Results, ent.ID, ent)
	e.boundResults()
	e.boundScopeResults(ev.ProjectID)
}

// boundScopeResults keeps a project's and its team's stored results
// within their Results quota, evicting the least recently used of that
// scope. Eviction only means a later identical check executes again.
func (e *Engine) boundScopeResults(project string) {
	if !e.governed() {
		return
	}
	team, _ := e.o.Governance.TeamOf(project)
	for _, sc := range []struct {
		key string
		in  func(*ResultEntry) bool
	}{
		{"project/" + project, func(r *ResultEntry) bool { return r.ProjectID == project }},
		{"team/" + team, func(r *ResultEntry) bool { t, _ := e.o.Governance.TeamOf(r.ProjectID); return t == team }},
	} {
		limit := e.o.Governance.LimitsOf(sc.key).Results
		if limit <= 0 {
			continue
		}
		var in []*ResultEntry
		for _, r := range e.results {
			if sc.in(r) {
				in = append(in, r)
			}
		}
		if len(in) <= limit {
			continue
		}
		sort.Slice(in, func(i, j int) bool { return resultUsed(in[i]).Before(resultUsed(in[j])) })
		for _, r := range in[:len(in)-limit] {
			e.dropResult(r)
			e.reject("results-evicted", sc.key)
		}
	}
}

func resultUsed(r *ResultEntry) time.Time {
	if r.LastHit.After(r.CreatedAt) {
		return r.LastHit
	}
	return r.CreatedAt
}

// dropResult removes an entry (loop).
func (e *Engine) dropResult(ent *ResultEntry) {
	delete(e.results, ent.Identity)
	delete(e.dirtyResults, ent.Identity)
	e.persistDelete(storage.Results, ent.ID)
}

// dropDamaged discards the stored results that published an artifact whose
// content failed verification when a consumer materialized it (loop): the
// next request executes the producer again, and its publication stores the
// damaged objects anew (artifact.PublishWith). Until then consumers fail
// with an error, never with the damaged content.
func (e *Engine) dropDamaged(a *Attempt, digest string) {
	for _, ent := range e.results {
		ev := e.evidence[ent.Evidence]
		if ev == nil || ev.ProjectID != a.ProjectID {
			continue
		}
		for _, o := range ev.Outputs {
			if o.Digest == digest {
				e.dropResult(ent)
				e.emit(events.Event{Type: events.CacheRejected, Project: a.ProjectID, Check: ent.Check,
					Data: map[string]any{"entry": ent.ID, "evidence": ent.Evidence, "reason": "artifact " + o.Name + " content failed verification when consumed by " + a.Check.Name}})
				break
			}
		}
	}
}

// flushResults persists hit statistics of entries used since the last
// flush (loop).
func (e *Engine) flushResults() {
	for id := range e.dirtyResults {
		if ent := e.results[id]; ent != nil {
			e.persist(storage.Results, ent.ID, ent)
		}
		delete(e.dirtyResults, id)
	}
}

// boundResults keeps at most MaxResults entries, evicting the least
// recently used.
func (e *Engine) boundResults() {
	excess := len(e.results) - e.o.Limits.MaxResults
	if excess <= 0 {
		return
	}
	all := make([]*ResultEntry, 0, len(e.results))
	for _, r := range e.results {
		all = append(all, r)
	}
	used := func(r *ResultEntry) time.Time {
		if r.LastHit.After(r.CreatedAt) {
			return r.LastHit
		}
		return r.CreatedAt
	}
	sort.Slice(all, func(i, j int) bool { return used(all[i]).Before(used(all[j])) })
	for _, r := range all[:excess] {
		e.dropResult(r)
	}
}

// validResult re-validates a stored result before it is reused. Any doubt
// rejects it: the check then executes.
func (e *Engine) validResult(ent *ResultEntry, r *Request, cs *CheckState) string {
	ev := e.evidence[ent.Evidence]
	switch {
	case ev == nil:
		return "the originating evidence is no longer stored"
	case !ev.Intact():
		return "the originating evidence record does not match its digest"
	case ent.Identity != cs.Identity || ev.Identity != cs.Identity:
		return "identity mismatch between the entry, its evidence and the request"
	case ev.Inputs == nil || ev.Inputs.Identity() != ev.Identity:
		return "the evidence's identity components do not reproduce its identity"
	case ev.Outcome != evidence.Passed:
		return "the originating execution did not pass"
	case !ev.Reusable || ev.NonCacheable:
		return "the originating execution was not eligible for reuse"
	case ev.ProjectID != r.ProjectID || ent.ProjectID != r.ProjectID:
		return "the result belongs to another project"
	case !time.Now().Before(ent.ExpiresAt):
		return "the entry expired"
	}
	for _, o := range ev.Outputs {
		a := e.artifacts[o.Artifact]
		switch {
		case a == nil || a.Digest != o.Digest:
			return "artifact " + o.Name + " of the stored result is no longer stored"
		case a.ManifestObject != "" && !e.o.Snapshots.Objects().Has(a.ManifestObject):
			return "artifact " + o.Name + " of the stored result has missing content"
		}
	}
	return ""
}

// lookupResult decides whether a check's completed result can be reused
// for request r (loop). It returns the evidence to reuse (nil: execute).
func (e *Engine) lookupResult(r *Request, cs *CheckState, def config.Resolved) (*evidence.Evidence, *CacheLookup) {
	t0 := time.Now()
	cl := &CacheLookup{}
	defer func() { cl.LookupNs = time.Since(t0).Nanoseconds() }()
	switch {
	case def.Reuse == config.ReuseNone:
		cl.Status, cl.Reason = CacheNotApplicable, "reuse \"none\": the check executes for every request (request-scoped result)"
		return nil, cl
	case def.Reuse != config.ReuseResult:
		cl.Status, cl.Reason = CacheIneligible, "reuse \""+def.Reuse+"\": completed results are not reused"
		return nil, cl
	}
	if p := def.ReuseProblems(); len(p) > 0 {
		cl.Status, cl.Reason = CacheIneligible, strings.Join(p, "; ")
		return nil, cl
	}
	if r.NoReuse {
		cl.Status, cl.Reason = CacheBypassed, "fresh execution requested (--no-reuse)"
		return nil, cl
	}
	ent := e.results[cs.Identity]
	if ent == nil {
		cl.Status, cl.Reason = CacheMiss, "no stored passed result for this identity"
		if last := e.byIdent[cs.Identity]; last != nil && last.Outcome != evidence.Passed {
			cl.Reason = fmt.Sprintf("no reusable result: the last execution of this identity ended %s (only passed results are stored)", last.Outcome)
		} else if prev := e.results[e.lastResult[r.ProjectID+"/"+cs.Check]]; prev != nil {
			if pev := e.evidence[prev.Evidence]; pev != nil && pev.Inputs != nil {
				cl.Changed = evidence.Changes(pev.Inputs, cs.Inputs)
				if len(cl.Changed) > 0 {
					cl.Reason = "invalidated: " + strings.Join(cl.Changed, ", ") + " changed since the last stored result"
				}
			}
		}
		return nil, cl
	}
	if why := e.validResult(ent, r, cs); why != "" {
		cl.Status, cl.Reason = CacheRejected, "stored result rejected: "+why
		e.dropResult(ent)
		e.emit(events.Event{Type: events.CacheRejected, Project: r.ProjectID, Session: r.SessionID, Request: r.ID, Check: cs.Check,
			Data: map[string]any{"entry": ent.ID, "evidence": ent.Evidence, "reason": why}})
		return nil, cl
	}
	ev := e.evidence[ent.Evidence]
	// Hit statistics are written lazily (retention run, shutdown): no
	// synchronous disk write on the loop for a lookup. A crash can lose
	// recent hit counts, never an entry or its validity.
	ent.Hits++
	ent.LastHit = time.Now().UTC()
	e.dirtyResults[ent.Identity] = true
	cl.Status = CacheHit
	o := &Origin{Evidence: ev.ID, Attempt: ev.AttemptID, Session: ev.Session, FinishedAt: ev.FinishedAt,
		DurationMs: ev.FinishedAt.Sub(ev.StartedAt).Milliseconds()}
	if len(ev.RequestIDs) > 0 {
		o.Request = ev.RequestIDs[0]
	}
	cl.Origin = o
	return ev, cl
}

// loadResults restores result entries, keeping only those whose evidence
// still validates (recovery).
func (e *Engine) loadResults() {
	e.o.Store.List(storage.Results, func(id string, raw []byte) error {
		var ent ResultEntry
		if json.Unmarshal(raw, &ent) != nil || len(ent.Identity) != 64 || resultID(ent.Identity) != id {
			e.persistDelete(storage.Results, id)
			return nil
		}
		ev := e.evidence[ent.Evidence]
		if ev == nil || !ev.Intact() || ev.Identity != ent.Identity || ev.Outcome != evidence.Passed || !ev.Reusable ||
			ev.Inputs == nil || ev.Inputs.Identity() != ev.Identity || ev.ProjectID != ent.ProjectID {
			e.persistDelete(storage.Results, id)
			return nil
		}
		e.results[ent.Identity] = &ent
		k := ent.ProjectID + "/" + ent.Check
		if cur := e.results[e.lastResult[k]]; cur == nil || cur.CreatedAt.Before(ent.CreatedAt) {
			e.lastResult[k] = ent.Identity
		}
		return nil
	}, nil)
}

// pruneResults removes expired entries and applies the count bound (loop).
func (e *Engine) pruneResults(all bool) (removed int) {
	now := time.Now()
	for _, ent := range e.results {
		if all || !now.Before(ent.ExpiresAt) || e.evidence[ent.Evidence] == nil {
			e.dropResult(ent)
			removed++
		}
	}
	before := len(e.results)
	e.boundResults()
	return removed + before - len(e.results)
}

// StoredResults counts a project's stored reusable results (diagnostics,
// tests).
func (e *Engine) StoredResults(project string) int {
	n := 0
	e.do(func() {
		for _, r := range e.results {
			if r.ProjectID == project {
				n++
			}
		}
	})
	return n
}
