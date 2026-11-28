package engine

// Resource governance. The central server supplies a Governance
// built from its organization state; standalone mode has none and nothing
// here applies. Every check runs on the engine loop, so concurrent
// admissions and dispatches cannot overshoot a limit (no check-then-act
// race). Usage is counted from live state, never persisted, so it is
// correct after a restart by construction.
//
// Scopes, from widest to narrowest: org, team/<t>, project/<p>,
// developer/<identity>. A developer is an authenticated identity; all of
// its agent sessions count against it together.
//
// Shared execution: a physical execution (attempt) is charged once, to the
// scopes of its owner (the session whose request created it). Requests that
// join it are admitted under their own limits (sessions, pending requests,
// rate) but do not reserve execution resources again.

import (
	"fmt"
	"sort"
	"strings"
)

// Quota holds the hard limits of a scope; zero means no limit.
type Quota struct {
	Sessions        int     `json:"sessions,omitempty"`         // concurrent active agent sessions
	PendingRequests int     `json:"pending_requests,omitempty"` // active verification requests
	Slots           int     `json:"slots,omitempty"`            // concurrent executions
	CPUs            float64 `json:"cpus,omitempty"`             // reserved CPUs of running executions
	MemoryMB        int     `json:"memory_mb,omitempty"`        // reserved memory of running executions
	RatePerMinute   int     `json:"rate_per_minute,omitempty"`  // request admissions per minute
	// Storage (org, team and project scopes): StorageMB bounds the
	// logical bytes of content the scope's projects own (snapshot and
	// artifact objects; shared content counts for every owner); Results
	// bounds the stored reusable results (oldest evicted beyond it).
	StorageMB int `json:"storage_mb,omitempty"`
	Results   int `json:"results,omitempty"`
}

// Governance is the server's organization view.
type Governance interface {
	// TeamOf returns the server-owned team of a project and its weight.
	TeamOf(project string) (team string, weight float64)
	// LimitsOf returns the hard limits of a scope key.
	LimitsOf(scope string) Quota
	// AllowRate takes one admission token from every scope (all or
	// nothing) or reports the scope that is over its rate.
	AllowRate(scopes []string) error
}

// Usage of running executions in a scope.
type ScopeUsage struct {
	Slots    int     `json:"slots"`
	CPUs     float64 `json:"cpus"`
	MemoryMB int     `json:"memory_mb"`
}

func scopesOf(s *Session) []string {
	if s == nil {
		return nil
	}
	return []string{"org", "team/" + s.Team, "project/" + s.ProjectID, "developer/" + s.Developer}
}

func (e *Engine) governed() bool { return e.o.Governance != nil }

// reject counts a governance refusal (scope and reason) for analytics.
func (e *Engine) reject(kind, scope string) {
	if e.rejections == nil {
		e.rejections = map[string]int64{}
	}
	e.rejections[kind+" "+scope]++
	e.m.rejected.Add(kind+","+scopeKind(scope), 1)
}

// RecordRejection counts a refusal decided outside the engine (the
// server's storage admission) with the engine's other refusals.
func (e *Engine) RecordRejection(kind, scope string) {
	e.post(func() { e.reject(kind, scope) })
}

// admitSession (loop): active sessions per scope stay within limits.
func (e *Engine) admitSession(s *Session) error {
	if !e.governed() {
		return nil
	}
	count := map[string]int{}
	for _, x := range e.sessions {
		if x.State == SessionActive {
			for _, k := range scopesOf(x) {
				count[k]++
			}
		}
	}
	for _, k := range scopesOf(s) {
		if l := e.o.Governance.LimitsOf(k); l.Sessions > 0 && count[k] >= l.Sessions {
			e.reject("sessions", k)
			return fmt.Errorf("%w: %s has %d active sessions (limit %d)", ErrLimit, k, count[k], l.Sessions)
		}
	}
	return nil
}

// admitRequest (loop): pending requests per scope (counting what remains
// active after supersession) and the admission rate.
func (e *Engine) admitRequest(s *Session, superseded map[string]bool) error {
	if !e.governed() {
		return nil
	}
	count := map[string]int{}
	for _, x := range e.requests {
		if x.State != RequestActive || superseded[x.ID] {
			continue
		}
		for _, k := range scopesOf(e.sessions[x.SessionID]) {
			count[k]++
		}
	}
	for _, k := range scopesOf(s) {
		if l := e.o.Governance.LimitsOf(k); l.PendingRequests > 0 && count[k] >= l.PendingRequests {
			e.reject("pending_requests", k)
			return fmt.Errorf("%w: %s has %d pending verification requests (limit %d)", ErrLimit, k, count[k], l.PendingRequests)
		}
	}
	if err := e.o.Governance.AllowRate(scopesOf(s)); err != nil {
		e.reject("rate", strings.TrimSpace(strings.SplitN(err.Error(), ":", 2)[0]))
		return fmt.Errorf("%w: %v", ErrLimit, err)
	}
	return nil
}

// quotaHeld (loop): the reason an attempt cannot start now because a scope
// of its owner would exceed its slot, CPU or memory limit ("" if it can).
func (e *Engine) quotaHeld(a *Attempt) string {
	if !e.governed() {
		return ""
	}
	sc, ok := e.roundScopes[a.Owner]
	if !ok {
		sc = scopesOf(e.sessions[a.Owner])
		e.roundScopes[a.Owner] = sc
	}
	for _, k := range sc {
		l, ok := e.roundLimits[k]
		if !ok {
			l = e.o.Governance.LimitsOf(k)
			e.roundLimits[k] = l
		}
		u := e.scopeUse[k]
		switch {
		case l.Slots > 0 && u.Slots+1 > l.Slots:
			return fmt.Sprintf("quota: %s runs %d/%d executions", k, u.Slots, l.Slots)
		case l.CPUs > 0 && u.CPUs+a.Check.CPUs > l.CPUs+1e-9:
			return fmt.Sprintf("quota: %s reserves %g/%g CPUs (this check needs %g)", k, u.CPUs, l.CPUs, a.Check.CPUs)
		case l.MemoryMB > 0 && u.MemoryMB+a.Check.MemoryMB > l.MemoryMB:
			return fmt.Sprintf("quota: %s reserves %d/%d MB (this check needs %d)", k, u.MemoryMB, l.MemoryMB, a.Check.MemoryMB)
		}
	}
	return ""
}

// newRound resets the per-round caches of scopes and limits (one scheduling
// round sees one consistent view of the limits).
func (e *Engine) newRound() {
	e.roundScopes, e.roundLimits = map[string][]string{}, map[string]Quota{}
}

// charge (loop) reserves (+1) or releases (-1) an attempt's resources in
// its owner's scopes. The scopes are remembered on the attempt so the
// release matches the reservation even if labels change meanwhile.
func (e *Engine) charge(a *Attempt, sign int) {
	if !e.governed() {
		return
	}
	if sign > 0 {
		a.chargedTo = scopesOf(e.sessions[a.Owner])
	}
	if e.scopeUse == nil {
		e.scopeUse = map[string]ScopeUsage{}
	}
	for _, k := range a.chargedTo {
		u := e.scopeUse[k]
		u.Slots += sign
		u.CPUs += float64(sign) * a.Check.CPUs
		u.MemoryMB += sign * a.Check.MemoryMB
		if u.Slots <= 0 {
			delete(e.scopeUse, k)
			continue
		}
		e.scopeUse[k] = u
	}
	if sign < 0 {
		a.chargedTo = nil
	}
}

// GovernanceView is the engine's measured governance state.
type GovernanceView struct {
	Running    map[string]ScopeUsage `json:"running"`    // reservations of running executions per scope
	Sessions   map[string]int        `json:"sessions"`   // active sessions per scope
	Pending    map[string]int        `json:"pending"`    // active requests per scope
	Queued     map[string]int        `json:"queued"`     // queued executions per owner scope
	Rejections map[string]int64      `json:"rejections"` // "<kind> <scope>" -> count since start
}

// Governance returns the counts for scopes allow accepts.
func (e *Engine) GovernanceView(allow func(scope string) bool) GovernanceView {
	v := GovernanceView{Running: map[string]ScopeUsage{}, Sessions: map[string]int{}, Pending: map[string]int{}, Queued: map[string]int{}, Rejections: map[string]int64{}}
	e.do(func() {
		for k, u := range e.scopeUse {
			if allow(k) {
				v.Running[k] = u
			}
		}
		for _, s := range e.sessions {
			if s.State == SessionActive {
				for _, k := range scopesOf(s) {
					if allow(k) {
						v.Sessions[k]++
					}
				}
			}
		}
		for _, r := range e.requests {
			if r.State == RequestActive {
				for _, k := range scopesOf(e.sessions[r.SessionID]) {
					if allow(k) {
						v.Pending[k]++
					}
				}
			}
		}
		for _, a := range e.queue {
			for _, k := range scopesOf(e.sessions[a.Owner]) {
				if allow(k) {
					v.Queued[k]++
				}
			}
		}
		for k, n := range e.rejections {
			if _, scope, _ := strings.Cut(k, " "); allow(scope) {
				v.Rejections[k] = n
			}
		}
	})
	return v
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
