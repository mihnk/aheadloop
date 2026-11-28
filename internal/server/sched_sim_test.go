package server

// Scheduler placement simulation. Not real execution: it
// measures only the cost of deciding which queued jobs can be placed, the
// naive way (every queued job scans every worker) against the indexed one (workers
// indexed by environment, feasibility evaluated once per placement key per
// round). Run with AL_SIM=1 go test ./internal/server -run SchedulerSim -v.

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/remote"
)

func simPool(workers, pools int) *Pool {
	p := newPool(poolConfig{Heartbeat: time.Hour, Lease: time.Hour, DefaultPlatform: "linux/arm64"}, nil, nil, "sim")
	now := time.Now()
	for i := 0; i < workers; i++ {
		rt := fmt.Sprintf("docker 29.%d linux/arm64", i%pools)
		w := &worker{ID: fmt.Sprintf("w%03d", i), Protocol: protocol.WorkerV1, online: true, LastSeen: now, active: map[string]*assignment{}, wake: make(chan struct{}, 1),
			Caps: protocol.Capabilities{Backends: []string{"docker"}, Platforms: []string{"linux/arm64"}, Slots: 4, CPUs: 8, MemoryMB: 16384, RunLimits: true, Healthy: true,
				Environment: evidence.Environment{Executor: "docker", Runtime: rt, Profile: "docker/v2;pids=1024"}}}
		w.usedSlots = 4 // a saturated fleet: the expensive case (nothing placeable, everything scanned)
		p.workers[w.ID] = w
		p.reindex(w)
	}
	return p
}

func simJobs(n, pools int) []*engine.Job {
	var js []*engine.Job
	for i := 0; i < n; i++ {
		js = append(js, &engine.Job{Attempt: fmt.Sprintf("att%d", i), Check: config.Resolved{Name: "c", CPUs: float64(1 + i%2), MemoryMB: 512 * (1 + i%3)},
			Env: evidence.Environment{Executor: "docker", Runtime: fmt.Sprintf("docker 29.%d linux/arm64", i%pools), Profile: "docker/v2;pids=1024", Platform: "linux/arm64"}})
	}
	return js
}

// oldFits is naive placement feasibility: scan every worker.
func (p *Pool) oldFits(j *engine.Job) bool {
	for _, w := range p.sortedWorkers() {
		if ok, _ := compatible(w, j); ok && w.healthy(time.Now(), p.cfg.Heartbeat) && p.hasCapacity(w, j) {
			return true
		}
	}
	return false
}

func TestSchedulerSimulation(t *testing.T) {
	if os.Getenv("AL_SIM") == "" {
		t.Skip("set AL_SIM=1")
	}
	fmt.Printf("%-8s %-8s %-6s %-18s %-18s %s\n", "queued", "workers", "pools", "naive round", "indexed round", "speedup")
	for _, q := range []int{100, 500, 1000} {
		for _, wp := range [][2]int{{8, 2}, {32, 4}, {64, 4}} {
			p := simPool(wp[0], wp[1])
			js := simJobs(q, wp[1])
			const reps = 20
			t0 := time.Now()
			for r := 0; r < reps; r++ {
				for _, j := range js {
					p.oldFits(j)
				}
			}
			old := time.Since(t0) / reps
			t1 := time.Now()
			for r := 0; r < reps; r++ {
				memo := map[string]engine.Placement{}
				for _, j := range js {
					k := fmt.Sprintf("%s|%s|%g|%d", j.Env.Runtime, j.Env.Profile, j.Check.CPUs, j.Check.MemoryMB)
					if _, ok := memo[k]; !ok {
						memo[k] = p.place(j, "")
					}
				}
			}
			cur := time.Since(t1) / reps
			fmt.Printf("%-8d %-8d %-6d %-18s %-18s %.1fx\n", q, wp[0], wp[1], old, cur, float64(old)/float64(cur))
		}
	}
}

// TestSessionScaleSimulation drives N concurrent sessions through the real
// server, engine, scheduler, mTLS API and worker protocol, with in-process
// workers whose executor is the fake backend (each check sleeps 200 ms; no
// Docker). It measures end-to-end completion and queue-to-start latency and
// checks that nothing leaks. In-process measurement: it is not production
// load and says nothing about real execution cost. Run with AL_SIM=1.
func TestSessionScaleSimulation(t *testing.T) {
	if os.Getenv("AL_SIM") == "" {
		t.Skip("set AL_SIM=1")
	}
	const workers, slots, runMs = 16, 8, 200
	fmt.Printf("in-process: %d workers x %d slots, fake executor (%d ms per check), real server, engine, mTLS and worker protocol\n", workers, slots, runMs)
	fmt.Printf("%-9s %-11s %-11s %-11s %-13s %-10s %-10s %-10s %-11s %s\n", "sessions", "submit", "drain", "wall", "ideal(comp.)", "start p50", "start p95", "start max", "heap after", "goroutines before/after")
	for _, n := range []int{100, 500, 1000} {
		func() {
			c := newClusterWith(t, func(cfg *Config) {
				cfg.MaxSessions, cfg.MaxRequests, cfg.MaxQueue, cfg.MaxParallel = n+16, n+16, 2*n, workers*slots
			})
			defer c.stop()
			for i := 0; i < workers; i++ {
				c.addWorker(fmt.Sprintf("w%02d", i), "fake 1.0 linux/arm64", slots)
			}
			admin := c.client(c.issue("admin", "root"))
			dev := c.client(c.issue("developer", "dev", "p"))
			ws := c.workspace(fmt.Sprintf(`{"version": 2, "project": {"id": "p"}, "defaults": {"image": "img:1", "timeout_seconds": 120},
 "checks": [{"name": "t", "inputs": ["a.txt"], "run": ["fake", "sleep=%d"], "reuse": "none"}]}`, runMs), map[string]string{"a.txt": "a"})
			c.approve(admin, ws)
			ss := make([]*engine.Session, n)
			for i := range ss {
				ss[i] = session(t, dev, ws, fmt.Sprintf("agent-%04d", i))
			}
			runtime.GC()
			g0 := runtime.NumGoroutine()
			t0 := time.Now()
			ids := make([]string, n)
			var wg sync.WaitGroup
			sem := make(chan struct{}, 64)
			for i := range ss {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					var r engine.Request
					if err := dev.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: ss[i].ID}, &r); err != nil {
						t.Error(err)
						return
					}
					ids[i] = r.ID
				}(i)
			}
			wg.Wait()
			submitted := time.Since(t0)
			var lat []time.Duration
			for _, id := range ids {
				var r engine.Request
				for {
					if err := dev.Do(bg, "GET", "/v1/requests/"+id, nil, &r); err != nil {
						t.Fatal(err)
					}
					if r.State != engine.RequestActive {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				cs := check(&r, "t")
				if r.Result != engine.ResultPassed {
					t.Fatalf("request %s: %s %s", id, r.Result, mustJSON(r.Checks))
				}
				lat = append(lat, cs.StartedAt.Sub(r.CreatedAt))
			}
			wall := time.Since(t0)
			runs := 0
			for _, f := range c.fakes {
				runs += f.count("t")
			}
			if runs != n {
				t.Fatalf("%d executions for %d sessions", runs, n)
			}
			sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
			ideal := time.Duration((n+workers*slots-1)/(workers*slots)) * runMs * time.Millisecond
			time.Sleep(500 * time.Millisecond)
			runtime.GC()
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			var last time.Time
			for _, id := range ids {
				var r engine.Request
				dev.Do(bg, "GET", "/v1/requests/"+id, nil, &r)
				if r.CompletedAt.After(last) {
					last = r.CompletedAt
				}
			}
			drain := last.Sub(t0.Add(submitted)) // last submission accepted -> last request completed
			fmt.Printf("%-9d %-11s %-11s %-11s %-13s %-10s %-10s %-10s %-11s %d/%d\n", n, submitted.Round(time.Millisecond), drain.Round(time.Millisecond), wall.Round(time.Millisecond), ideal, lat[len(lat)/2].Round(time.Millisecond),
				lat[len(lat)*95/100].Round(time.Millisecond), lat[len(lat)-1].Round(time.Millisecond), fmt.Sprintf("%.0f MiB", float64(ms.HeapAlloc)/(1<<20)), g0, runtime.NumGoroutine())
		}()
	}
}

// TestOrgScaleSimulation (brief §18): 10 teams (weights 1-3), 100
// developer identities, 500 and 1,000 agent sessions submitting through the
// real server, engine, durable journal, scheduler, mTLS API and worker
// protocol; in-process workers with the fake executor (each check sleeps
// 100 ms; no Docker). Team execution quotas and developer pending limits
// are set. Measures admission latency percentiles and throughput,
// scheduler decision time, the queue peak, server heap, reservation
// accuracy against the quotas, per-team service against weights while
// contended, and recovery time after a restart under load. In-process
// measurement: not production load. Run with AL_SIM=1.
func TestOrgScaleSimulation(t *testing.T) {
	if os.Getenv("AL_SIM") == "" {
		t.Skip("set AL_SIM=1")
	}
	const workers, slots, runMs, teams, devs = 4, 8, 200, 10, 100 // 32 slots: capacity is contended
	fmt.Printf("in-process: %d teams, %d developers, %d workers x %d slots, fake executor (%d ms per check); real server, engine, journal, scheduler, mTLS\n",
		teams, devs, workers, slots, runMs)
	for _, n := range []int{500, 1000} {
		func() {
			c := newClusterWith(t, func(cfg *Config) {
				cfg.MaxSessions, cfg.MaxRequests, cfg.MaxQueue, cfg.MaxParallel = 2*n+16, 2*n, 4*n, workers*slots
			})
			defer c.stop()
			for i := 0; i < workers; i++ {
				c.addWorker(fmt.Sprintf("w%02d", i), "fake 1.0 linux/arm64", slots)
			}
			admin := c.client(c.issue("admin", "root"))
			do := func(method, path string, in any) {
				if err := admin.Do(bg, method, path, in, nil); err != nil {
					t.Fatal(err)
				}
			}
			ws := map[int]string{}
			for tm := 0; tm < teams; tm++ {
				name := fmt.Sprintf("team%02d", tm)
				do("POST", "/v1/org/teams", TeamInput{Name: name, Weight: float64(1 + tm%3)})
				p := fmt.Sprintf("p%02d", tm)
				do("POST", "/v1/org/projects/"+p+"/team", ProjectTeamInput{Team: name})
				do("PUT", "/v1/org/quotas", QuotaInput{Scope: "team/" + name, Quota: engine.Quota{Slots: 6}})
				ws[tm] = c.workspace(fmt.Sprintf(`{"version": 2, "project": {"id": "%s"}, "defaults": {"image": "img:1", "timeout_seconds": 300, "cpus": 1, "memory_mb": 256},
 "checks": [{"name": "t", "inputs": ["a.txt"], "run": ["fake", "sleep=%d"], "reuse": "none"}]}`, p, runMs), map[string]string{"a.txt": "a"})
				c.approve(admin, ws[tm])
			}
			clients := make([]*remote.Client, devs)
			for d := 0; d < devs; d++ {
				name := fmt.Sprintf("dev%03d", d)
				clients[d] = c.client(c.issue("developer", name))
				do("POST", "/v1/org/teams/"+fmt.Sprintf("team%02d", d%teams)+"/members", MemberInput{Identity: name})
				do("PUT", "/v1/org/quotas", QuotaInput{Scope: "developer/" + name, Quota: engine.Quota{PendingRequests: 20}})
			}
			ss := make([]*engine.Session, n)
			owner := make([]int, n)
			for i := range ss {
				d := i % devs
				owner[i] = d
				ss[i] = session(t, clients[d], ws[d%teams], fmt.Sprintf("agent-%04d", i))
			}
			// Sample reservations, queue size and quota accuracy while running.
			var mu sync.Mutex
			peakQueue, overQuota, samples := 0, 0, 0
			stop := make(chan struct{})
			go func() {
				for {
					select {
					case <-stop:
						return
					case <-time.After(20 * time.Millisecond):
					}
					g := c.srv.eng.GovernanceView(func(string) bool { return true })
					q := 0
					for k, v := range g.Queued {
						if strings.HasPrefix(k, "team/") {
							q += v
						}
					}
					mu.Lock()
					samples++
					peakQueue = max(peakQueue, q)
					for k, u := range g.Running {
						if strings.HasPrefix(k, "team/") && u.Slots > 6 {
							overQuota++
						}
					}
					mu.Unlock()
				}
			}()
			runtime.GC()
			t0 := time.Now()
			lat := make([]time.Duration, n)
			ids := make([]string, n)
			var wg sync.WaitGroup
			sem := make(chan struct{}, 64)
			for i := range ss {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					var r engine.Request
					s0 := time.Now()
					if err := clients[owner[i]].Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: ss[i].ID}, &r); err != nil {
						t.Error(err)
						return
					}
					lat[i], ids[i] = time.Since(s0), r.ID
				}(i)
			}
			wg.Wait()
			admitted := time.Since(t0)
			// Recovery: restart the server while the work is queued and
			// running; every admitted request must exist afterwards.
			r0 := time.Now()
			c.srv.Stop()
			c.start()
			recovery := time.Since(r0)
			c.waitFor("workers re-registered", func() bool {
				n := 0
				for _, w := range c.srv.Pool().Workers() {
					if w.State == "healthy" {
						n++
					}
				}
				return n == workers
			})
			for _, id := range ids {
				if _, err := c.srv.eng.Request(id); err != nil {
					t.Fatalf("admitted request %s lost across the restart", id)
				}
			}
			close(stop)
			// Fairness under contention: resubmit all and measure per-team
			// service over the first half of the dispatches.
			mu.Lock()
			pq, oq, ns := peakQueue, overQuota, samples
			mu.Unlock()
			// The second wave queues completely (workers drained) and is then
			// released: its dispatch order is purely the scheduler's.
			for _, w := range c.srv.Pool().Workers() {
				c.srv.Pool().SetAdmin(w.ID, stateDraining, "sim: queue the wave")
			}
			var ids2 []string
			for i := range ss {
				var r engine.Request
				s := session(t, clients[owner[i]], ws[owner[i]%teams], fmt.Sprintf("again-%04d", i))
				if err := clients[owner[i]].Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, &r); err != nil {
					t.Fatal(err)
				}
				ids2 = append(ids2, r.ID)
			}
			released := time.Now()
			for _, w := range c.srv.Pool().Workers() {
				c.srv.Pool().SetAdmin(w.ID, "", "sim")
			}
			c.srv.eng.Kick()
			for _, id := range ids2 {
				for {
					rq, _ := c.srv.eng.Request(id)
					if rq != nil && rq.State != engine.RequestActive {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
			// Fairness while contended: the share of each weight class among
			// the first half of the released wave's dispatches (every team
			// still has queued work then).
			var evs []map[string]any
			admin.Do(bg, "GET", "/v1/events?type=verification.started&limit=5000", nil, &evs)
			cut := 0
			for k, e := range evs { // the second wave starts after the restart
				if d, _ := e["data"].(map[string]any); d != nil {
					_ = d
				}
				if ts, _ := e["time"].(string); ts != "" {
					if tt, err := time.Parse(time.RFC3339Nano, ts); err == nil && tt.After(released) {
						cut = k
						break
					}
				}
			}
			wave := evs[cut:]
			wave = wave[:len(wave)/2]
			byWeight, expect := map[int]int{}, map[int]float64{}
			for _, e := range wave {
				p, _ := e["project"].(string)
				var tm int
				fmt.Sscanf(p, "p%02d", &tm)
				byWeight[1+tm%3]++
			}
			wsum := 0.0
			for tm := 0; tm < teams; tm++ {
				wsum += float64(1 + tm%3)
			}
			for tm := 0; tm < teams; tm++ {
				expect[1+tm%3] += float64(1+tm%3) / wsum
			}
			fair := ""
			for _, w := range []int{1, 2, 3} {
				fair += fmt.Sprintf(" weight %d: %.0f%% (weighted share %.0f%%);", w, 100*float64(byWeight[w])/float64(max(1, len(wave))), 100*expect[w])
			}
			sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
			pct := func(p float64) time.Duration {
				return lat[min(len(lat)-1, int(float64(len(lat))*p))].Round(time.Millisecond)
			}
			st := c.srv.eng.Status()
			var ms runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&ms)
			fmt.Printf("sessions %d: admission %s (%.0f/s) latency p50 %s p95 %s p99 %s; scheduler %.1f µs/decision; queue peak %d; samples over a team quota %d/%d; restart and recovery %s; heap %.0f MiB\n  fairness, first half of the second wave (%d dispatches):%s\n",
				n, admitted.Round(time.Millisecond), float64(n)/admitted.Seconds(), pct(0.5), pct(0.95), pct(0.99), st.SchedulerNsAvg/1000, pq, oq, ns, recovery.Round(time.Millisecond), float64(ms.HeapAlloc)/(1<<20), len(wave), fair)
			if oq > 0 {
				t.Errorf("team quota exceeded in %d samples", oq)
			}
		}()
	}
}
