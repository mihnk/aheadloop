package scheduler

import (
	"fmt"
	"math"
	"sort"
	"testing"
	"time"
)

// A discrete-event model of the engine's dispatch: S
// slots, every team continuously backlogged; at dispatch a team is charged
// the item's expected duration and, at completion, corrected with the
// measured one (engine.onDone). Shares are measured as execution time
// (slot-seconds), the resource the weights divide.
type simTeam struct {
	name     string
	weight   float64
	duration time.Duration // measured duration of its items
	expected time.Duration // estimate charged at dispatch
}

func simulate(t *testing.T, kind Kind, teams []simTeam, slots int, horizon time.Duration, correct bool, maxAge time.Duration) map[string]float64 {
	t.Helper()
	cfg := Config{Kind: kind, Slack: 0.25, MaxQueueAge: maxAge}
	u := NewUsage()
	now := time.Unix(0, 0)
	var seq int64
	var queue []Item
	push := func(tm simTeam) {
		seq++
		queue = append(queue, Item{ID: seq, Seq: seq, Enqueued: now, Team: tm.name, Developer: tm.name + "-dev", TeamWeight: tm.weight, ExpectedMs: tm.expected.Milliseconds()})
	}
	byName := map[string]simTeam{}
	for _, tm := range teams {
		byName[tm.name] = tm
		for i := 0; i < 4*slots; i++ {
			push(tm)
		}
	}
	type running struct {
		it  Item
		end time.Time
	}
	var run []running
	service := map[string]float64{}
	for now.Before(time.Unix(0, 0).Add(horizon)) {
		for len(run) < slots && len(queue) > 0 {
			i, basis := PickReason(cfg, queue, u, now)
			it := queue[i]
			queue = append(queue[:i], queue[i+1:]...)
			u.Charge(it, float64(it.ExpectedMs))
			if basis == BasisAged {
				u.NoteAged(it.Team, now)
			}
			run = append(run, running{it, now.Add(byName[it.Team].duration)})
			push(byName[it.Team]) // backlogged: the team always has more work
		}
		sort.Slice(run, func(a, b int) bool { return run[a].end.Before(run[b].end) })
		r := run[0]
		run = run[1:]
		now = r.end
		d := byName[r.it.Team].duration
		service[r.it.Team] += d.Seconds()
		if correct {
			u.Charge(r.it, float64(d.Milliseconds())-float64(r.it.ExpectedMs))
		}
	}
	total := 0.0
	for _, s := range service {
		total += s
	}
	for k := range service {
		service[k] /= total
	}
	return service
}

func near(got, want, tol float64) bool { return math.Abs(got-want) <= tol }

// Three teams with weights 1, 2 and 3 under sustained contention receive
// 1/6, 2/6 and 3/6 of the execution time: with equal durations, and with
// durations that differ per team and from the estimates (the measured
// correction makes estimates irrelevant).
func TestWeightedSharesUnderSustainedContention(t *testing.T) {
	for _, kind := range []Kind{Fair, AgentAware} {
		for name, teams := range map[string][]simTeam{
			"equal durations": {{"a", 1, 10 * time.Second, 10 * time.Second}, {"b", 2, 10 * time.Second, 10 * time.Second}, {"c", 3, 10 * time.Second, 10 * time.Second}},
			"unequal, wrong estimates": {{"a", 1, 30 * time.Second, 10 * time.Second}, {"b", 2, 4 * time.Second, 10 * time.Second},
				{"c", 3, 12 * time.Second, 10 * time.Second}},
		} {
			t.Run(fmt.Sprintf("%s/%s", kind, name), func(t *testing.T) {
				s := simulate(t, kind, teams, 6, 6*time.Hour, true, 0)
				t.Logf("shares a=%.1f%% b=%.1f%% c=%.1f%%", 100*s["a"], 100*s["b"], 100*s["c"])
				if !near(s["a"], 1.0/6, 0.02) || !near(s["b"], 2.0/6, 0.02) || !near(s["c"], 3.0/6, 0.02) {
					t.Fatalf("shares %.3f/%.3f/%.3f, want 0.167/0.333/0.500", s["a"], s["b"], s["c"])
				}
			})
		}
	}
}

// An earlier report's "21/32/47 %" aggregated weight classes of 10 teams
// whose weights were 1+i%3: four teams of weight 1, three of 2 and three of
// 3, so the expected class shares are 4/19, 6/19 and 9/19 — exactly what was
// measured. Reproduced here.
func TestWeightClassSharesOfTenTeams(t *testing.T) {
	var teams []simTeam
	for i := 0; i < 10; i++ {
		teams = append(teams, simTeam{fmt.Sprintf("t%d", i), float64(1 + i%3), 10 * time.Second, 10 * time.Second})
	}
	s := simulate(t, Fair, teams, 8, 6*time.Hour, true, 0)
	class := map[int]float64{}
	for i := 0; i < 10; i++ {
		class[1+i%3] += s[fmt.Sprintf("t%d", i)]
	}
	t.Logf("weight classes 1/2/3: %.1f%% %.1f%% %.1f%% (expected 21.1/31.6/47.4)", 100*class[1], 100*class[2], 100*class[3])
	if !near(class[1], 4.0/19, 0.02) || !near(class[2], 6.0/19, 0.02) || !near(class[3], 9.0/19, 0.02) {
		t.Fatalf("class shares %v", class)
	}
}

// Without the measured correction (charging only the estimate, the earlier
// defect fixed in G2), wrong estimates skew the shares: the teams whose work
// is longer than estimated get more than their weight.
func TestEstimateOnlyChargingSkewsShares(t *testing.T) {
	teams := []simTeam{{"a", 1, 30 * time.Second, 10 * time.Second}, {"b", 2, 4 * time.Second, 10 * time.Second}, {"c", 3, 12 * time.Second, 10 * time.Second}}
	s := simulate(t, Fair, teams, 6, 6*time.Hour, false, 0)
	t.Logf("estimate-only shares a=%.1f%% b=%.1f%% c=%.1f%%", 100*s["a"], 100*s["b"], 100*s["c"])
	if near(s["a"], 1.0/6, 0.05) {
		t.Fatal("expected a skew without the correction (the model would not show the defect)")
	}
}

// Starvation: an item queued longer than MaxQueueAge runs next even when its
// team is far over its share, and no item of a weight-0.01 team waits much
// longer than the guard under sustained contention.
func TestStarvationGuardUnderSustainedContention(t *testing.T) {
	now := time.Unix(1000, 0)
	u := NewUsage()
	u.Team["hog"] = 1e9
	items := []Item{{ID: 1, Seq: 1, Team: "hog", TeamWeight: 0.01, Enqueued: now.Add(-61 * time.Second)},
		{ID: 2, Seq: 2, Team: "fresh", TeamWeight: 10, Enqueued: now}}
	if i, basis := PickReason(Config{Kind: AgentAware, MaxQueueAge: time.Minute}, items, u, now); items[i].ID != 1 || basis != BasisAged {
		t.Fatalf("aged item not served: %d %s", items[i].ID, basis)
	}
	teams := []simTeam{{"tiny", 0.01, 10 * time.Second, 10 * time.Second}, {"big", 100, 10 * time.Second, 10 * time.Second}}
	s := simulate(t, AgentAware, teams, 2, 2*time.Hour, true, time.Minute)
	if s["tiny"] <= 0 {
		t.Fatal("the low-weight team was starved")
	}
	t.Logf("with the starvation guard a weight-0.01 team still receives %.1f%%", 100*s["tiny"])
}

// Deep sustained backlog with the production starvation guard (60 s): the
// weights must still hold once queue waits exceed the guard.
func TestWeightsHoldWhenEveryItemIsOlderThanTheGuard(t *testing.T) {
	teams := []simTeam{{"a", 1, 30 * time.Second, 10 * time.Second}, {"b", 2, 30 * time.Second, 10 * time.Second}, {"c", 3, 30 * time.Second, 10 * time.Second}}
	s := simulate(t, AgentAware, teams, 3, 12*time.Hour, true, time.Minute)
	t.Logf("deep backlog, guard 60 s: a=%.1f%% b=%.1f%% c=%.1f%%", 100*s["a"], 100*s["b"], 100*s["c"])
	if !near(s["a"], 1.0/6, 0.04) || !near(s["b"], 2.0/6, 0.04) || !near(s["c"], 3.0/6, 0.04) {
		t.Fatalf("shares %.3f/%.3f/%.3f collapse under the guard, want 0.167/0.333/0.500", s["a"], s["b"], s["c"])
	}
}
