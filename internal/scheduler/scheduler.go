// Package scheduler contains Aheadloop's queue-ordering policies as pure
// functions over a snapshot of the queue. The same code is used by the real
// coordinator and by the virtual-time simulator.
//
// Policies:
//   - FIFO:        global enqueue order (CI default).
//   - Fair:        hierarchical weighted fair share: team, then developer, then FIFO.
//   - AgentAware:  Fair, except that work an agent is explicitly blocked on is
//     preferred when its team is within Slack of its fair share; among
//     blocked work, the wait with the least remaining expected work goes first
//     (shortest-remaining-wait). A starvation guard serves any item older than
//     MaxQueueAge first, regardless of policy.
package scheduler

import (
	"math"
	"time"
)

// Kind names a policy.
type Kind string

const (
	FIFO       Kind = "fifo"
	Fair       Kind = "fair"
	AgentAware Kind = "agent-aware"
)

// Item is the scheduler's view of one queued execution.
type Item struct {
	ID         int64
	Seq        int64
	Enqueued   time.Time
	Team       string
	Developer  string
	Session    string
	TeamWeight float64
	ExpectedMs int64
	// Blocked is true when at least one consumer is explicitly waiting on it.
	Blocked      bool
	BlockedSince time.Time
	// WaitRemainingMs: expected work still queued for the most urgent wait
	// this item belongs to (only meaningful when Blocked).
	WaitRemainingMs int64
}

// Config tunes a policy.
type Config struct {
	Kind        Kind
	MaxQueueAge time.Duration // starvation guard; 0 disables
	Slack       float64       // agent-aware: tolerated excess over fair share
}

// Usage accumulates service (milliseconds of execution) per team and developer.
type Usage struct {
	Team map[string]float64
	Dev  map[string]float64
	// Aged: when the starvation guard last served each team.
	Aged map[string]time.Time
}

// NewUsage returns empty usage.
func NewUsage() *Usage {
	return &Usage{Team: map[string]float64{}, Dev: map[string]float64{}, Aged: map[string]time.Time{}}
}

// NoteAged records that the starvation guard served team at now. The
// caller records it when it dispatches an item picked with BasisAged.
func (u *Usage) NoteAged(team string, now time.Time) {
	if u.Aged == nil {
		u.Aged = map[string]time.Time{}
	}
	u.Aged[team] = now
}

// Charge records ms of service for an item.
func (u *Usage) Charge(it Item, ms float64) {
	u.Team[it.Team] += ms
	u.Dev[it.Team+"/"+it.Developer] += ms
}

func weight(w float64) float64 {
	if w <= 0 {
		return 1
	}
	return w
}

// Decision bases recorded for observability (why an item was picked).
const (
	BasisOnly    = "only_candidate" // nothing else was runnable
	BasisAged    = "aged"           // starvation guard: queued longer than MaxQueueAge
	BasisBlocked = "agent_waiting"  // agent-aware: an agent is blocked on it
	BasisFair    = "fair_share"     // least-served team, then developer, then FIFO
	BasisFIFO    = "fifo"
)

// Pick returns the index of the next item to run, or -1 if items is empty.
func Pick(cfg Config, items []Item, u *Usage, now time.Time) int {
	i, _ := PickReason(cfg, items, u, now)
	return i
}

// PickReason is Pick plus the basis of the decision.
func PickReason(cfg Config, items []Item, u *Usage, now time.Time) (int, string) {
	if len(items) == 0 {
		return -1, ""
	}
	if len(items) == 1 {
		return 0, BasisOnly
	}
	if cfg.MaxQueueAge > 0 {
		// The guard serves the oldest item queued longer than MaxQueueAge,
		// at most once per MaxQueueAge per team: an item still never
		// waits indefinitely, but a deep backlog in which every item is old
		// no longer turns the policy into FIFO (weights would be lost
		// exactly when contention is highest).
		oldest := -1
		for i, it := range items {
			if now.Sub(it.Enqueued) < cfg.MaxQueueAge {
				continue
			}
			if last, ok := u.Aged[it.Team]; ok && now.Sub(last) < cfg.MaxQueueAge {
				continue
			}
			if oldest < 0 || it.Seq < items[oldest].Seq {
				oldest = i
			}
		}
		if oldest >= 0 {
			return oldest, BasisAged
		}
	}
	switch cfg.Kind {
	case Fair:
		return fairPick(items, u, nil), BasisFair
	case AgentAware:
		return agentAwarePick(cfg, items, u)
	default:
		return fifoPick(items, nil), BasisFIFO
	}
}

func fifoPick(items []Item, allow func(Item) bool) int {
	best := -1
	for i, it := range items {
		if allow != nil && !allow(it) {
			continue
		}
		if best < 0 || it.Seq < items[best].Seq {
			best = i
		}
	}
	return best
}

func teamUse(u *Usage, it Item) float64 { return u.Team[it.Team] / weight(it.TeamWeight) }

func fairPick(items []Item, u *Usage, allow func(Item) bool) int {
	// Team with least normalised usage; ties broken by its oldest item.
	bestTeam, bestU, bestSeq := "", math.Inf(1), int64(math.MaxInt64)
	for _, it := range items {
		if allow != nil && !allow(it) {
			continue
		}
		tu := teamUse(u, it)
		if tu < bestU || (tu == bestU && it.Seq < bestSeq) {
			bestTeam, bestU, bestSeq = it.Team, tu, it.Seq
		}
	}
	if bestTeam == "" {
		return -1
	}
	bestDev, bestDU, bestDSeq := "", math.Inf(1), int64(math.MaxInt64)
	for _, it := range items {
		if it.Team != bestTeam || (allow != nil && !allow(it)) {
			continue
		}
		du := u.Dev[it.Team+"/"+it.Developer]
		if du < bestDU || (du == bestDU && it.Seq < bestDSeq) {
			bestDev, bestDU, bestDSeq = it.Developer, du, it.Seq
		}
	}
	return fifoPick(items, func(it Item) bool {
		return it.Team == bestTeam && it.Developer == bestDev && (allow == nil || allow(it))
	})
}

func agentAwarePick(cfg Config, items []Item, u *Usage) (int, string) {
	minU := math.Inf(1)
	for _, it := range items {
		if tu := teamUse(u, it); tu < minU {
			minU = tu
		}
	}
	// A team may receive blocked-first treatment while it is within Slack of
	// the least-served team. The additive term avoids a degenerate band at 0.
	const floorMs = 2000
	limit := minU*(1+cfg.Slack) + floorMs
	best := -1
	for i, it := range items {
		if !it.Blocked || teamUse(u, it) > limit {
			continue
		}
		if best < 0 {
			best = i
			continue
		}
		b := items[best]
		switch {
		case it.WaitRemainingMs != b.WaitRemainingMs:
			if it.WaitRemainingMs < b.WaitRemainingMs {
				best = i
			}
		case !it.BlockedSince.Equal(b.BlockedSince):
			if it.BlockedSince.Before(b.BlockedSince) {
				best = i
			}
		case it.ExpectedMs != b.ExpectedMs:
			if it.ExpectedMs < b.ExpectedMs {
				best = i
			}
		case it.Seq < b.Seq:
			best = i
		}
	}
	if best >= 0 {
		return best, BasisBlocked
	}
	return fairPick(items, u, nil), BasisFair
}
