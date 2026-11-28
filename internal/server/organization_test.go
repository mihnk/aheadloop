package server

// organization, teams, authorization, quotas, hierarchical fairness,
// worker pools, shared execution accounting and audit. In-process server,
// engine, worker protocol and real mTLS; the fake executor stands in for
// Docker (real Docker: test/e2e and the demos).

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/remote"
)

// orgEnv: teams backend (project pa) and frontend (project pb); alice and
// dave are backend members, bob a frontend member, carol the backend team
// administrator; root is the organization administrator.
type orgEnv struct {
	c                             *cluster
	root, alice, bob, carol, dave *remote.Client
	wsA, wsB                      string
}

func checksCfg(project, checks string) string {
	return `{"version": 2, "project": {"id": "` + project + `"}, "defaults": {"image": "img:1", "timeout_seconds": 60, "cpus": 1, "memory_mb": 256}, "checks": [` + checks + `]}`
}

func newOrgEnv(t *testing.T, checksA, checksB string, workers int) *orgEnv {
	t.Helper()
	c := newCluster(t)
	for i := 1; i <= workers; i++ {
		c.addWorker(fmt.Sprintf("w%d", i), "fake 1.0 linux/arm64", 8)
	}
	o := &orgEnv{c: c, root: c.client(c.issue(pki.RoleAdmin, "root"))}
	o.alice = c.client(c.issue(pki.RoleDeveloper, "alice"))
	o.bob = c.client(c.issue(pki.RoleDeveloper, "bob"))
	o.carol = c.client(c.issue(pki.RoleDeveloper, "carol"))
	o.dave = c.client(c.issue(pki.RoleDeveloper, "dave"))
	o.must(t, o.root, "POST", "/v1/org/teams", TeamInput{Name: "backend"})
	o.must(t, o.root, "POST", "/v1/org/teams", TeamInput{Name: "frontend"})
	o.must(t, o.root, "POST", "/v1/org/projects/pa/team", ProjectTeamInput{Team: "backend"})
	o.must(t, o.root, "POST", "/v1/org/projects/pb/team", ProjectTeamInput{Team: "frontend"})
	o.must(t, o.root, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "carol", Role: RoleTeamAdmin})
	o.must(t, o.carol, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "alice"})
	o.must(t, o.carol, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "dave"})
	o.must(t, o.root, "POST", "/v1/org/teams/frontend/members", MemberInput{Identity: "bob"})
	o.wsA = c.workspace(checksCfg("pa", checksA), map[string]string{"a.txt": "a"})
	o.wsB = c.workspace(checksCfg("pb", checksB), map[string]string{"b.txt": "b"})
	c.approve(o.root, o.wsA)
	c.approve(o.root, o.wsB)
	return o
}

func (o *orgEnv) must(t *testing.T, cl *remote.Client, method, path string, in any) {
	t.Helper()
	if err := cl.Do(bg, method, path, in, nil); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
}

func forbidden(t *testing.T, err error, what string) {
	t.Helper()
	if apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("%s: want forbidden, got %v", what, err)
	}
}

func (o *orgEnv) audit(t *testing.T) []AuditRecord {
	var p AuditPage
	if err := o.root.Do(bg, "GET", "/v1/audit?limit=1000&verify=1", nil, &p); err != nil {
		t.Fatal(err)
	}
	if p.Verified == nil || !*p.Verified {
		t.Fatalf("audit chain: %s", p.Problem)
	}
	return p.Records
}

func hasAudit(rs []AuditRecord, action, actor, outcome string) bool {
	for _, r := range rs {
		if r.Action == action && r.Actor == actor && r.Outcome == outcome {
			return true
		}
	}
	return false
}

const passCheck = `{"name": "t", "inputs": ["a.txt"], "run": ["fake", "pass"], "reuse": "none"}`
const passCheckB = `{"name": "t", "inputs": ["b.txt"], "run": ["fake", "pass"], "reuse": "none"}`

// Brief §16 items 1-4: organization, team and project access come from
// server-owned memberships; client-provided labels are ignored.
func TestOrgScopedAccessAndForgedLabels(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	// 3. bob (frontend) cannot start a session in a backend project.
	var s engine.Session
	err := o.bob.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: o.wsA, Agent: "a"}, &s)
	forbidden(t, err, "frontend member in backend project")
	// 4. A forged team label is ignored: the server derives the team.
	if err := o.alice.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: o.wsA, Agent: "a", Team: "frontend", Developer: "root"}, &s); err != nil {
		t.Fatal(err)
	}
	if s.Team != "backend" || s.Developer != "alice" {
		t.Fatalf("labels taken from the client: team %q developer %q", s.Team, s.Developer)
	}
	// 1. Organization view: members see only their teams; workers nothing.
	var v OrgView
	o.bob.Do(bg, "GET", "/v1/org", nil, &v)
	for _, tm := range v.Teams {
		if tm.Name != "frontend" {
			t.Fatalf("bob sees team %s", tm.Name)
		}
	}
	for _, p := range v.Projects {
		if p.ID == "pa" {
			t.Fatal("bob sees backend's project")
		}
	}
	if v.Scope != "member" || v.OrgAdmin {
		t.Fatalf("bob's view: %+v", v)
	}
	// 2. Team-scoped analytics of another team: forbidden.
	forbidden(t, o.bob.Do(bg, "GET", "/v1/analytics?team=backend", nil, nil), "analytics of another team")
	// Identities: only an org admin lists everyone.
	var ids []IdentityView
	o.alice.Do(bg, "GET", "/v1/org/identities", nil, &ids)
	if len(ids) != 1 || ids[0].Name != "alice" {
		t.Fatalf("alice lists identities: %+v", ids)
	}
	// Team administrators cannot make team administrators or touch other teams.
	forbidden(t, o.carol.Do(bg, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "bob", Role: RoleTeamAdmin}, nil), "team admin grants admin")
	forbidden(t, o.carol.Do(bg, "POST", "/v1/org/teams/frontend/members", MemberInput{Identity: "alice"}, nil), "team admin of another team")
	forbidden(t, o.alice.Do(bg, "POST", "/v1/org/teams", TeamInput{Name: "mine"}, nil), "developer creates a team")
}

// Items 5, 6 and 19: agents cannot approve policies or change quotas;
// denials and changes are audited; audit reading is scoped.
func TestAgentCannotApproveOrRaiseQuotaAndAuditIsScoped(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	err := o.alice.Do(bg, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: o.wsA, AllowWeakening: true}, nil)
	forbidden(t, err, "agent approves policy")
	err = o.alice.Do(bg, "PUT", "/v1/org/quotas", QuotaInput{Scope: "developer/alice", Quota: engine.Quota{Slots: 100}}, nil)
	forbidden(t, err, "agent raises its quota")
	forbidden(t, o.carol.Do(bg, "PUT", "/v1/org/quotas", QuotaInput{Scope: "team/backend", Quota: engine.Quota{Slots: 100}}, nil), "team admin raises quota")
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "team/backend", Quota: engine.Quota{Slots: 2}})
	rs := o.audit(t)
	for _, want := range [][3]string{{"policy.approve", "alice", "denied"}, {"quota.set", "alice", "denied"}, {"quota.set", "carol", "denied"},
		{"quota.set", "root", "allowed"}, {"member.add", "carol", "allowed"}, {"team.create", "root", "allowed"}, {"policy.approve", "root", "allowed"}} {
		if !hasAudit(rs, want[0], want[1], want[2]) {
			t.Fatalf("audit lacks %v", want)
		}
	}
	for _, r := range rs {
		if strings.Contains(r.Detail, "BEGIN") || strings.Contains(r.Detail, "PRIVATE") {
			t.Fatal("audit stores key material")
		}
	}
	// Developers cannot read audit; a team administrator reads only its team.
	forbidden(t, o.alice.Do(bg, "GET", "/v1/audit", nil, nil), "developer reads audit")
	var p AuditPage
	if err := o.carol.Do(bg, "GET", "/v1/audit?limit=1000", nil, &p); err != nil {
		t.Fatal(err)
	}
	for _, r := range p.Records {
		if r.Scope != "team/backend" {
			t.Fatalf("team admin sees %s record %s", r.Scope, r.Action)
		}
	}
	// Tampering inside the retained chain is detected.
	o.c.srv.org.mu.Lock()
	o.c.srv.org.audit[1].Detail = "edited"
	o.c.srv.org.mu.Unlock()
	var bad AuditPage
	o.root.Do(bg, "GET", "/v1/audit?verify=1", nil, &bad)
	if bad.Verified == nil || *bad.Verified {
		t.Fatal("edited audit record not detected")
	}
}

// Item 7: removing a member during active work ends their sessions in the
// team's projects and cancels pending work; they can no longer submit.
func TestMembershipRevocationDuringActiveWork(t *testing.T) {
	o := newOrgEnv(t, `{"name": "t", "inputs": ["a.txt"], "run": ["fake", "block"], "reuse": "none"}`, passCheckB, 1)
	s := session(t, o.alice, o.wsA, "a")
	var r engine.Request
	if err := o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, &r); err != nil {
		t.Fatal(err)
	}
	o.c.waitFor("running", func() bool { return o.c.fakes["w1"].count("t") == 1 })
	o.must(t, o.carol, "DELETE", "/v1/org/teams/backend/members/alice", nil)
	got := wait(t, o.root, r.ID)
	if got.State == engine.RequestActive || got.Result == engine.ResultPassed {
		t.Fatalf("request after revocation: %s %s", got.State, got.Result)
	}
	var ss engine.Session
	o.root.Do(bg, "GET", "/v1/sessions/"+s.ID, nil, &ss)
	if ss.State != engine.SessionEnded {
		t.Fatalf("session after revocation: %s", ss.State)
	}
	forbidden(t, o.alice.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: o.wsA, Agent: "b"}, nil), "removed member starts a session")
	if !hasAudit(o.audit(t), "session.end", "server", "allowed") {
		t.Fatal("ended session not audited")
	}
	close(o.c.fakes["w1"].block)
}

// Items 8 and the pool requirements: restricted pools run only their teams'
// work; a project pinned to a pool never falls back silently; workers cannot
// place themselves; only administrators assign.
func TestWorkerPoolAuthorization(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 0)
	o.c.addWorker("wb", "fake 1.0 linux/arm64", 4)
	o.c.addWorker("wf", "fake 1.0 linux/arm64", 4)
	o.must(t, o.root, "POST", "/v1/org/pools", PoolInput{Name: "bpool", Teams: []string{"backend"}})
	o.must(t, o.root, "POST", "/v1/org/pools", PoolInput{Name: "fpool", Teams: []string{"frontend"}})
	o.must(t, o.root, "POST", "/v1/org/pools/bpool/workers", PoolWorkerInput{Worker: "wb"})
	o.must(t, o.root, "POST", "/v1/org/pools/fpool/workers", PoolWorkerInput{Worker: "wf"})
	forbidden(t, o.alice.Do(bg, "POST", "/v1/org/pools/bpool/workers", PoolWorkerInput{Worker: "wf"}, nil), "developer assigns a worker")
	for i := 0; i < 4; i++ {
		ra := verify(t, o.alice, session(t, o.alice, o.wsA, fmt.Sprint("a", i)), engine.SubmitInput{})
		rb := verify(t, o.bob, session(t, o.bob, o.wsB, fmt.Sprint("b", i)), engine.SubmitInput{})
		if check(ra, "t").Worker != "wb" || check(rb, "t").Worker != "wf" {
			t.Fatalf("placement across pools: backend on %s, frontend on %s", check(ra, "t").Worker, check(rb, "t").Worker)
		}
	}
	// Pinned to an empty pool, no fallback: refused (fail closed), never run
	// on another pool.
	o.must(t, o.root, "POST", "/v1/org/pools", PoolInput{Name: "gpu", Projects: []string{"pa"}})
	o.must(t, o.root, "POST", "/v1/org/projects/pa/pool", ProjectPoolInput{Pool: "gpu"})
	before := o.c.fakes["wb"].count("t") + o.c.fakes["wf"].count("t")
	sp := session(t, o.alice, o.wsA, "pinned")
	err := o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sp.ID}, nil)
	if err == nil || !strings.Contains(err.Error(), "no registered worker") {
		t.Fatalf("pinned project without pool workers: %v", err)
	}
	if o.c.fakes["wb"].count("t")+o.c.fakes["wf"].count("t") != before {
		t.Fatal("pinned project ran in another pool")
	}
	// A worker's own credential cannot change pools.
	wcl := o.c.client(o.c.dir + "/cred-wb")
	if err := wcl.Do(bg, "POST", "/v1/org/pools/gpu/workers", PoolWorkerInput{Worker: "wb"}, nil); err == nil {
		t.Fatal("a worker assigned itself to a pool")
	}
	// Explicit shared fallback is allowed only to unrestricted pools: both
	// workers here are restricted, so it still does not run.
	o.must(t, o.root, "POST", "/v1/org/projects/pa/pool", ProjectPoolInput{Pool: "gpu", Fallback: "shared"})
	if err := o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: session(t, o.alice, o.wsA, "pinned2").ID}, nil); err == nil {
		t.Fatal("fallback used a restricted pool")
	}
	// Moving the worker into the pinned pool makes the project runnable.
	o.must(t, o.root, "POST", "/v1/org/pools/gpu/workers", PoolWorkerInput{Worker: "wb"})
	if r := verify(t, o.alice, session(t, o.alice, o.wsA, "pinned3"), engine.SubmitInput{}); r.Result != engine.ResultPassed || check(r, "t").Worker != "wb" {
		t.Fatalf("pinned pool: %s", mustJSON(r.Checks))
	}
}

// Items 9-11 and 14: organization CPU/memory, team slots and developer
// limits are enforced across concurrent work and many agent sessions;
// reservations never exceed limits.
func TestHierarchicalQuotasAndConcurrentReservations(t *testing.T) {
	o := newOrgEnv(t, `{"name": "t", "inputs": ["a.txt"], "run": ["fake", "sleep=300"], "reuse": "none", "cpus": 1, "memory_mb": 512}`,
		`{"name": "t", "inputs": ["b.txt"], "run": ["fake", "sleep=300"], "reuse": "none", "cpus": 1, "memory_mb": 512}`, 2)
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "org", Quota: engine.Quota{CPUs: 3, MemoryMB: 1536}})
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "team/backend", Quota: engine.Quota{Slots: 2}})
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "developer/alice", Quota: engine.Quota{Sessions: 3, PendingRequests: 3}})
	var mu sync.Mutex
	peak := map[string]engine.ScopeUsage{}
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			g := o.c.srv.eng.GovernanceView(func(string) bool { return true })
			mu.Lock()
			for k, u := range g.Running {
				p := peak[k]
				p.Slots, p.CPUs, p.MemoryMB = max(p.Slots, u.Slots), max(p.CPUs, u.CPUs), max(p.MemoryMB, u.MemoryMB)
				peak[k] = p
			}
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
		}
	}()
	// alice: 3 agent sessions allowed, the fourth is refused (developer limit
	// across agents).
	var sessA []*engine.Session
	for i := 0; i < 3; i++ {
		sessA = append(sessA, session(t, o.alice, o.wsA, fmt.Sprint("agent", i)))
	}
	err := o.alice.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: o.wsA, Agent: "agent3"}, nil)
	if apiCode(err) != "limit" {
		t.Fatalf("fourth agent session of alice: %v", err)
	}
	sessD := session(t, o.dave, o.wsA, "d")
	var sessB []*engine.Session
	for i := 0; i < 3; i++ {
		sessB = append(sessB, session(t, o.bob, o.wsB, fmt.Sprint("b", i)))
	}
	var ids []string
	submit := func(cl *remote.Client, s *engine.Session) {
		var r engine.Request
		if err := cl.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, &r); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		ids = append(ids, r.ID)
		mu.Unlock()
	}
	var wg sync.WaitGroup
	for _, s := range sessA {
		wg.Add(1)
		go func() { defer wg.Done(); submit(o.alice, s) }()
	}
	for _, s := range sessB {
		wg.Add(1)
		go func() { defer wg.Done(); submit(o.bob, s) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); submit(o.dave, sessD) }()
	wg.Wait()
	for _, id := range ids {
		if r := wait(t, o.root, id); r.Result != engine.ResultPassed {
			t.Fatalf("request %s: %s", id, mustJSON(r.Checks))
		}
	}
	close(stop)
	mu.Lock()
	defer mu.Unlock()
	if p := peak["org"]; p.CPUs > 3+1e-9 || p.MemoryMB > 1536 || p.Slots == 0 {
		t.Fatalf("organization peak %+v exceeds 3 CPUs / 1536 MB", p)
	}
	if p := peak["team/backend"]; p.Slots > 2 || p.Slots == 0 {
		t.Fatalf("team backend peak %d slots (limit 2)", p.Slots)
	}
	// Everything was released.
	if g := o.c.srv.eng.GovernanceView(func(string) bool { return true }); len(g.Running) != 0 {
		t.Fatalf("reservations left: %+v", g.Running)
	}
	// Pending-request limit: a verification storm beyond 3 is refused.
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "developer/bob", Quota: engine.Quota{PendingRequests: 1}})
	sb := session(t, o.bob, o.wsB, "storm")
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "team/frontend", Quota: engine.Quota{Slots: 0}})
	o.c.fakes["w1"].block = make(chan struct{})
	o.c.fakes["w2"].block = o.c.fakes["w1"].block
	var r1 engine.Request
	if err := o.bob.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sb.ID, IdempotencyKey: "storm-0001"}, &r1); err != nil {
		t.Fatal(err)
	}
	sb2 := session(t, o.bob, o.wsB, "storm2")
	err = o.bob.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sb2.ID}, nil)
	if apiCode(err) != "limit" {
		t.Fatalf("pending-request limit: %v", err)
	}
	close(o.c.fakes["w1"].block)
}

// Item 12: weighted fair share between teams; item 13: a team held by its
// own quota never blocks other teams (no head-of-line blocking), and the
// aging guard still serves old work.
func TestHierarchicalFairnessBetweenTeams(t *testing.T) {
	o := newOrgEnv(t, `{"name": "t", "inputs": ["a.txt"], "run": ["fake", "sleep=20"], "reuse": "none"}`,
		`{"name": "t", "inputs": ["b.txt"], "run": ["fake", "sleep=20"], "reuse": "none"}`, 0)
	o.c.addWorker("w1", "fake 1.0 linux/arm64", 1) // one slot: dispatch order is the fairness decision
	o.must(t, o.root, "PATCH", "/v1/org/teams/frontend", TeamInput{Weight: 3})
	// Queue 12 executions per team while the only worker takes nothing.
	o.c.srv.Pool().SetAdmin("w1", stateDraining, "test: queue first")
	var ids []string
	for i := 0; i < 12; i++ {
		for _, x := range []struct {
			cl *remote.Client
			ws string
		}{{o.alice, o.wsA}, {o.bob, o.wsB}} {
			s := session(t, x.cl, x.ws, fmt.Sprintf("q%d-%p", i, x.cl))
			var r engine.Request
			if err := x.cl.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, &r); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, r.ID)
		}
	}
	o.c.srv.Pool().SetAdmin("w1", "", "test")
	o.c.srv.eng.Kick()
	for _, id := range ids {
		wait(t, o.root, id)
	}
	var evs []map[string]any
	o.root.Do(bg, "GET", "/v1/events?type=verification.started&limit=200", nil, &evs)
	var order []string
	for _, e := range evs {
		if p, _ := e["project"].(string); p == "pa" || p == "pb" {
			order = append(order, p)
		}
	}
	// Among the first 12 dispatches, frontend (weight 3) gets about three
	// times backend's share (equal expected durations); backend is never
	// starved: it gets the rest.
	first := order[:min(len(order), 12)]
	nb := strings.Count(strings.Join(first, ","), "pb")
	if nb < 8 || nb > 10 {
		t.Fatalf("frontend got %d of the first %d dispatches (weight 3:1 expects ~9): %v", nb, len(first), order)
	}
	if strings.Count(strings.Join(order, ","), "pa") != 12 {
		t.Fatalf("backend starved: %v", order)
	}
}

// Items 16 and 17: identical executions of two developers are shared once
// (one physical execution, charged once, to its owner); cancelling one
// consumer leaves the execution running for the other.
func TestSharedExecutionAccountingAndConsumerCancellation(t *testing.T) {
	o := newOrgEnv(t, `{"name": "t", "inputs": ["a.txt"], "run": ["fake", "block"], "reuse": "in_flight"}`, passCheckB, 1)
	block := o.c.fakes["w1"].block
	sa := session(t, o.alice, o.wsA, "a")
	sd := session(t, o.dave, o.wsA, "d")
	var ra, rd engine.Request
	o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sa.ID}, &ra)
	o.c.waitFor("running", func() bool { return o.c.fakes["w1"].count("t") == 1 })
	o.dave.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sd.ID}, &rd)
	g := o.c.srv.eng.GovernanceView(func(string) bool { return true })
	if g.Running["developer/alice"].Slots != 1 || g.Running["developer/dave"].Slots != 0 || g.Running["team/backend"].Slots != 1 {
		t.Fatalf("shared execution charged: %+v", g.Running)
	}
	if g.Pending["developer/dave"] != 1 {
		t.Fatalf("joining consumer's request not counted as its pending request: %+v", g.Pending)
	}
	// alice cancels: dave still gets the execution.
	if err := o.alice.Do(bg, "POST", "/v1/requests/"+ra.ID+"/cancel", nil, nil); err != nil {
		t.Fatal(err)
	}
	close(block)
	got := wait(t, o.root, rd.ID)
	if got.Result != engine.ResultPassed || o.c.fakes["w1"].count("t") != 1 {
		t.Fatalf("remaining consumer: %s, executions %d", got.Result, o.c.fakes["w1"].count("t"))
	}
	if c := check(got, "t"); c.AttemptID != check(wait(t, o.root, ra.ID), "t").AttemptID && c.Disposition != engine.DispShared {
		t.Logf("dave's check: %s %s", c.Disposition, c.AttemptID)
	}
}

// Item 15: reservations are released after a lost worker and after a
// server restart (usage is derived from live state, never persisted).
func TestReservationRecoveryAfterInterruption(t *testing.T) {
	o := newOrgEnv(t, `{"name": "t", "inputs": ["a.txt"], "run": ["fake", "block"], "reuse": "none", "retry": "lost"}`, passCheckB, 1)
	s := session(t, o.alice, o.wsA, "a")
	var r engine.Request
	o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, &r)
	o.c.waitFor("running", func() bool { return o.c.fakes["w1"].count("t") == 1 })
	o.c.stopWorker("w1") // crash: lease expires, then the attempt waits (no worker)
	o.c.srv.Stop()
	o.c.start()
	if g := o.c.srv.eng.GovernanceView(func(string) bool { return true }); len(g.Running) != 0 {
		t.Fatalf("reservations survived a restart: %+v", g.Running)
	}
	if got := wait(t, o.root, r.ID); got.State == engine.RequestActive {
		t.Fatal("request still active after restart")
	}
}

// Item 18: analytics are scoped; aggregates and labels of other teams do
// not leak.
func TestOrgAnalyticsScoping(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "team/frontend", Quota: engine.Quota{Slots: 5}})
	verify(t, o.bob, session(t, o.bob, o.wsB, "b"), engine.SubmitInput{})
	verify(t, o.alice, session(t, o.alice, o.wsA, "a"), engine.SubmitInput{})
	var a engine.Analytics
	if err := o.alice.Do(bg, "GET", "/v1/analytics", nil, &a); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(a)
	if strings.Contains(string(b), "frontend") || strings.Contains(string(b), `"pb"`) {
		t.Fatalf("alice's analytics mention another team's data: %s", b)
	}
	var at engine.Analytics
	if err := o.alice.Do(bg, "GET", "/v1/analytics?team=backend", nil, &at); err != nil {
		t.Fatal(err)
	}
	var ra engine.Analytics
	if err := o.root.Do(bg, "GET", "/v1/analytics", nil, &ra); err != nil {
		t.Fatal(err)
	}
	rb, _ := json.Marshal(ra.Organization)
	if !strings.Contains(string(rb), "team/frontend") {
		t.Fatalf("org administrator's analytics lack team quotas: %s", rb)
	}
	// Quotas of another team are invisible to a member.
	var qs []QuotaView
	o.alice.Do(bg, "GET", "/v1/org/quotas", nil, &qs)
	for _, q := range qs {
		if q.Scope == "team/frontend" || q.Scope == "org" || q.Scope == "developer/bob" {
			t.Fatalf("alice sees quota %s", q.Scope)
		}
	}
}

// Representative gate outcome under governance matches a fresh, independent
// execution (the oracle), and an agent's gate cannot pass work another
// team's identity verified.
func TestGovernedGateMatchesOracle(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "team/backend", Quota: engine.Quota{Slots: 1, RatePerMinute: 100}})
	s := session(t, o.alice, o.wsA, "a")
	verify(t, o.alice, s, engine.SubmitInput{})
	g := gateOf(t, o.alice, s)
	if want := oracle(t, o.wsA); (g.State == gate.Passed) != want {
		t.Fatalf("gate %s, oracle %v", g.State, want)
	}
	forbidden(t, o.bob.Do(bg, "POST", "/v1/gate", map[string]any{"session": s.ID}, nil), "another team's gate")
	_ = context.Background
}

// Admission rate limit (token bucket per scope).
func TestAdmissionRateLimit(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	o.must(t, o.root, "PUT", "/v1/org/quotas", QuotaInput{Scope: "developer/alice", Quota: engine.Quota{RatePerMinute: 2}})
	s := session(t, o.alice, o.wsA, "a")
	n, limited := 0, false
	for i := 0; i < 4; i++ {
		err := o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, nil)
		if err == nil {
			n++
		} else if apiCode(err) == "limit" {
			limited = true
		}
	}
	if n != 2 || !limited {
		t.Fatalf("rate 2/min admitted %d (limited %v)", n, limited)
	}
	var qs []QuotaView
	o.root.Do(bg, "GET", "/v1/org/quotas?scope=developer/alice", nil, &qs)
	if len(qs) != 1 || qs[0].Rejections["rate"] < 1 {
		t.Fatalf("rate refusals not counted: %+v", qs)
	}
}

// Item 20: when the durable commit backlog is over its bound, submissions
// are refused explicitly (429, retry later) and nothing is admitted; once
// the backlog is checkpointed, they are admitted again.
func TestAdmissionRefusedWhenCommitBacklogIsFull(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	s := session(t, o.alice, o.wsA, "a")
	o.c.srv.store.SetBacklogLimit(1 << 20)
	// 2 MiB committed but not yet checkpointed: over the 1 MiB bound.
	o.c.srv.store.Put("workers", "wkr_000000000000000000000abc", map[string]string{"x": strings.Repeat("x", 2<<20)})
	before := len(o.c.srv.eng.Requests(engine.RequestFilter{}))
	err := o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, nil)
	if apiCode(err) != "queue_full" {
		t.Fatalf("overloaded admission: %v", err)
	}
	if len(o.c.srv.eng.Requests(engine.RequestFilter{})) != before {
		t.Fatal("a refused submission created a request")
	}
	o.c.srv.store.Checkpoint()
	if err := o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, nil); err != nil {
		t.Fatalf("after checkpoint: %v", err)
	}
	o.c.srv.store.SetBacklogLimit(512 << 20)
}

// Credentials are issued and revoked offline (the CA never reaches the
// server); the server audits the registry change it observes, and a
// revoked client credential's sessions end.
func TestCredentialChangesAreAudited(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	s := session(t, o.alice, o.wsA, "a")
	o.c.issue(pki.RoleDeveloper, "zed")
	if _, err := pki.Revoke(o.c.pkiDir, "alice"); err != nil {
		t.Fatal(err)
	}
	o.c.waitFor("credential changes audited", func() bool {
		rs := o.audit(t)
		return hasAudit(rs, "credential.issue", "offline-ca", "allowed") && hasAudit(rs, "credential.revoke", "offline-ca", "allowed")
	})
	o.c.waitFor("revoked identity's session ended", func() bool {
		var ss engine.Session
		o.root.Do(bg, "GET", "/v1/sessions/"+s.ID, nil, &ss)
		return ss.State == engine.SessionEnded
	})
}
