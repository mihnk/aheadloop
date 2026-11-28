package scheduler

import (
	"math/rand"
	"testing"
	"time"
)

var t0 = time.Unix(0, 0)

func TestFIFO(t *testing.T) {
	items := []Item{{ID: 1, Seq: 3}, {ID: 2, Seq: 1}, {ID: 3, Seq: 2}}
	if i := Pick(Config{Kind: FIFO}, items, NewUsage(), t0); items[i].ID != 2 {
		t.Fatal(items[i])
	}
}

func TestFairPrefersLeastServedTeam(t *testing.T) {
	u := NewUsage()
	u.Team["a"] = 10000
	items := []Item{{ID: 1, Seq: 1, Team: "a"}, {ID: 2, Seq: 2, Team: "b"}}
	if i := Pick(Config{Kind: Fair}, items, u, t0); items[i].ID != 2 {
		t.Fatal(items[i])
	}
}

func TestAgentAwarePrefersBlockedWithinFairShare(t *testing.T) {
	u := NewUsage()
	items := []Item{{ID: 1, Seq: 1, Team: "a"}, {ID: 2, Seq: 2, Team: "a", Blocked: true, WaitRemainingMs: 500}}
	if i := Pick(Config{Kind: AgentAware, Slack: 0.25}, items, u, t0); items[i].ID != 2 {
		t.Fatal(items[i])
	}
}

func TestAgentAwareDoesNotLetBlockedTeamExceedShare(t *testing.T) {
	u := NewUsage()
	u.Team["noisy"] = 100000
	items := []Item{{ID: 1, Seq: 1, Team: "quiet"}, {ID: 2, Seq: 2, Team: "noisy", Blocked: true, WaitRemainingMs: 100}}
	if i := Pick(Config{Kind: AgentAware, Slack: 0.25}, items, u, t0); items[i].ID != 1 {
		t.Fatal("over-served team's blocked work must not jump ahead", items[i])
	}
}

func TestShortestRemainingWaitFirst(t *testing.T) {
	items := []Item{{ID: 1, Seq: 1, Team: "a", Blocked: true, WaitRemainingMs: 9000}, {ID: 2, Seq: 2, Team: "a", Blocked: true, WaitRemainingMs: 1000}}
	if i := Pick(Config{Kind: AgentAware}, items, NewUsage(), t0); items[i].ID != 2 {
		t.Fatal(items[i])
	}
}

func TestStarvationGuard(t *testing.T) {
	items := []Item{{ID: 1, Seq: 1, Team: "a", Enqueued: t0}, {ID: 2, Seq: 2, Team: "a", Blocked: true, WaitRemainingMs: 1, Enqueued: t0.Add(50 * time.Second)}}
	if i := Pick(Config{Kind: AgentAware, MaxQueueAge: 30 * time.Second}, items, NewUsage(), t0.Add(60*time.Second)); items[i].ID != 1 {
		t.Fatal(items[i])
	}
}

// Property: with a starvation guard, no item waits more than MaxQueueAge plus
// the time to drain items that were already over-age before it, under a
// randomised stream where blocked work keeps arriving.
func TestPropertyNoStarvation(t *testing.T) {
	for _, kind := range []Kind{FIFO, Fair, AgentAware} {
		rng := rand.New(rand.NewSource(1))
		cfg := Config{Kind: kind, MaxQueueAge: 20 * time.Second, Slack: 0.25}
		u := NewUsage()
		var q []Item
		now := t0
		var seq int64
		maxWait := time.Duration(0)
		for step := 0; step < 20000; step++ {
			for k := 0; k < 1+rng.Intn(2); k++ { // arrivals slightly exceed service
				seq++
				team := []string{"a", "b", "c"}[rng.Intn(3)]
				q = append(q, Item{ID: seq, Seq: seq, Enqueued: now, Team: team, Developer: "d", Blocked: rng.Intn(3) == 0, WaitRemainingMs: int64(rng.Intn(5000)), ExpectedMs: int64(500 + rng.Intn(3000))})
			}
			if len(q) > 200 { // bounded queue: drop newest, as admission control would
				q = q[:200]
			}
			i := Pick(cfg, q, u, now)
			it := q[i]
			if w := now.Sub(it.Enqueued); w > maxWait {
				maxWait = w
			}
			u.Charge(it, float64(it.ExpectedMs))
			q = append(q[:i], q[i+1:]...)
			now = now.Add(time.Second)
		}
		// Queue capacity 200 at 1 item/s bounds the drain time.
		if maxWait > cfg.MaxQueueAge+200*time.Second {
			t.Fatalf("%s: max wait %v", kind, maxWait)
		}
	}
}

// Property: under sustained contention with one team generating 5x demand,
// Fair keeps equal-weight teams within 10% of each other. AgentAware may
// exceed a team's share by at most its configured Slack (design trade-off:
// blocked work is preferred only within that band).
func TestPropertyTeamFairness(t *testing.T) {
	for _, kind := range []Kind{Fair, AgentAware} {
		rng := rand.New(rand.NewSource(3))
		cfg := Config{Kind: kind, Slack: 0.25}
		u := NewUsage()
		var q []Item
		var seq int64
		served := map[string]float64{}
		for step := 0; step < 8000; step++ {
			for k := 0; k < 5; k++ {
				seq++
				q = append(q, Item{ID: seq, Seq: seq, Team: "noisy", Developer: "n", Blocked: rng.Intn(2) == 0, ExpectedMs: 1000})
			}
			seq++
			q = append(q, Item{ID: seq, Seq: seq, Team: "quiet", Developer: "q", ExpectedMs: 1000})
			for k := 0; k < 2; k++ {
				i := Pick(cfg, q, u, t0)
				served[q[i].Team] += 1000
				u.Charge(q[i], 1000)
				q = append(q[:i], q[i+1:]...)
			}
			if len(q) > 5000 {
				q = q[len(q)-5000:]
			}
		}
		ratio := served["noisy"] / served["quiet"]
		bound := 1.10
		if kind == AgentAware {
			bound = 1 + cfg.Slack + 0.05
		}
		if ratio > bound || ratio < 1/bound {
			t.Fatalf("%s: noisy/quiet service ratio %.2f", kind, ratio)
		}
	}
}
