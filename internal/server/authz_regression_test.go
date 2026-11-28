package server

// Regression tests for distributed authorization and resource defects
// (worker output ownership, pool eligibility of image resolution, CI and
// approval scope, cross-role names, offline credential audit, fencing,
// team-administrator limits, scoped events and status, stalled uploads).
// In-process server, engine, worker protocol and real mTLS.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/snapshot"
	"github.com/mihnk/aheadloop/internal/storage"
)

// A worker's output manifest that names another project's object (never
// uploaded by the assignment, not one of its inputs, not owned by its
// project) is refused: the result is errored, nothing is published and
// the project never gains ownership. Content the generation uploaded
// itself is accepted.
func TestWorkerOutputCannotClaimAnotherProjectsObject(t *testing.T) {
	secret := "ok TOPSECRET-of-project-p\n"
	e := setup(t, pipelineCfg, map[string]string{"app.txt": secret, "notes.txt": "n\n"})
	c := e.c
	if r := verify(t, e.alice, e.s, engine.SubmitInput{}); r.Result != engine.ResultPassed {
		t.Fatalf("setup: %s", mustJSON(r.Checks))
	}
	secretDigest := sha(secret)
	if !c.srv.snaps.Objects().Has(secretDigest) || !c.srv.acl.has("p", secretDigest) {
		t.Fatal("setup: p's object not stored")
	}
	c.stopWorker("w1")
	c.stopWorker("w2")
	evil, err := c.rawWorker("evil", []string{protocol.WorkerV1})
	if err != nil {
		t.Fatal(err)
	}
	c.waitFor("w1,w2 unhealthy", func() bool {
		for _, wi := range c.srv.Pool().Workers() {
			if (wi.ID == "w1" || wi.ID == "w2") && wi.State == "healthy" {
				return false
			}
		}
		return true
	})
	qcfg := `{"version": 2, "project": {"id": "q"}, "defaults": {"image": "img:1", "timeout_seconds": 20, "cpus": 1, "memory_mb": 256},
 "checks": [{"name": "b", "inputs": ["x.txt"], "run": ["fake", "pass"], "outputs": [{"name": "bin", "path": "out/app"}], "reuse": "none"}]}`
	wsq := c.workspace(qcfg, map[string]string{"x.txt": "x\n"})
	c.approve(e.admin, wsq)
	bob := c.client(c.issue(pki.RoleDeveloper, "bob", "q"))
	sq := session(t, bob, wsq, "bob-agent")

	// run submits a request whose output manifest names content; upload
	// lists what the worker uploads for this generation first.
	seen := map[string]bool{}
	run := func(content string, upload ...[]byte) *engine.Request {
		t.Helper()
		var req engine.Request
		if err := bob.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: sq.ID}, &req); err != nil {
			t.Fatal(err)
		}
		a := evil.next()
		for seen[a.ID] { // an assigned generation may be offered twice
			a = evil.next()
		}
		seen[a.ID] = true
		evil.start(a)
		q := fmt.Sprintf("?generation=%d&instance=%s", a.Generation, evil.inst)
		m := snapshot.Manifest{Entries: []snapshot.Entry{{Path: "app", Type: "file", Size: int64(len(content)), Digest: sha(content)}}, Bytes: int64(len(content))}
		mb, _ := json.Marshal(m)
		for _, b := range append(upload, mb) {
			if err := evil.conn.Put(bg, "/v2/assignments/"+a.ID+"/objects/"+sha(string(b))+q, bytes.NewReader(b), int64(len(b))); err != nil {
				t.Fatalf("upload: %v", err)
			}
		}
		now := time.Now().UTC()
		sub := protocol.ResultSubmission{Fence: evil.fence(a), Result: executor.Result{Outcome: evidence.Passed, StartedAt: now, FinishedAt: now}, Observed: a.Job.Environment,
			Outputs: []protocol.Output{{Name: "bin", Kind: evidence.ArtifactFile, Digest: m.Hash(), ManifestObject: sha(string(mb))}}}
		if err := evil.call("/v2/assignments/"+a.ID+"/result", sub); err != nil {
			t.Fatalf("result: %v", err)
		}
		return wait(t, bob, req.ID)
	}

	rq := run(secret) // names p's object, uploads only the manifest
	cs := check(rq, "b")
	if rq.Result == engine.ResultPassed || cs.Status != string(evidence.Errored) || len(cs.Outputs) != 0 || !strings.Contains(cs.Reason, "output validation failed") {
		t.Fatalf("a forged output was accepted: result %s, %s", rq.Result, mustJSON(cs))
	}
	if c.srv.acl.has("q", secretDigest) {
		t.Fatal("project q gained ownership of project p's object")
	}
	var miss protocol.MissingResponse
	bob.Do(bg, "POST", "/v2/objects/missing", protocol.MissingRequest{Session: sq.ID, Digests: []string{secretDigest}}, &miss)
	if len(miss.Missing) != 1 {
		t.Fatal("project q may read project p's object")
	}

	// Content the generation uploads itself is accepted and owned.
	own := "q's own output\n"
	rq = run(own, []byte(own))
	if cs := check(rq, "b"); rq.Result != engine.ResultPassed || len(cs.Outputs) != 1 {
		t.Fatalf("an uploaded output was refused: %s", mustJSON(rq.Checks))
	}
	if !c.srv.acl.has("q", sha(own)) {
		t.Fatal("uploaded output content not owned by its project")
	}
}

// Image resolution for a project goes only to workers its pools allow; a
// worker of another team's restricted pool never receives the project's
// image reference, and cached answers are per project.
func TestImageResolutionRespectsWorkerPools(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 0)
	c := o.c
	o.must(t, o.root, "POST", "/v1/org/pools", PoolInput{Name: "fpool", Teams: []string{"frontend"}})
	c.issue(pki.RoleWorker, "wf")
	o.must(t, o.root, "POST", "/v1/org/pools/fpool/workers", PoolWorkerInput{Worker: "wf"})
	wf, err := c.rawWorker("wf", []string{protocol.WorkerV1})
	if err != nil {
		t.Fatal(err)
	}
	wf.heartbeat()
	p := c.srv.pool
	ks := p.Classes("linux/arm64", "pb")
	if len(ks) != 1 {
		t.Fatalf("classes for pb: %+v", ks)
	}
	k := ks[0]
	if len(p.Classes("linux/arm64", "pa")) != 0 {
		t.Fatal("pa may use frontend's restricted pool")
	}
	ctx, cancel := context.WithTimeout(bg, 5*time.Second)
	defer cancel()
	if _, err := p.ResolveFor(ctx, k, "pa", "uniq:7"); err == nil || !strings.Contains(err.Error(), "may run project pa") {
		t.Fatalf("pa's image was resolved without an eligible worker: %v", err)
	}
	p.mu.Lock()
	jobs := len(p.resolves) + len(p.workers["wf"].resolves)
	p.mu.Unlock()
	if jobs != 0 {
		t.Fatal("a resolve job for pa reached a worker of another pool")
	}
	env, err := p.ResolveFor(ctx, k, "pb", "uniq:7")
	if err != nil || env.ImageRef != "uniq:7" {
		t.Fatalf("pb (eligible) resolution: %+v %v", env, err)
	}
	// pb's cached answer is not pa's.
	if _, err := p.ResolveFor(ctx, k, "pa", "uniq:7"); err == nil {
		t.Fatal("pa used pb's cached image identity")
	}
}

// Team membership never widens a CI credential: a team administrator (or
// an organization administrator) cannot add a CI identity to a team, and a
// CI credential starts sessions only for the one project it was issued
// for, whatever the checkout names.
func TestTeamMembershipNeverWidensCICredential(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	c := o.c
	ci := c.client(c.issue(pki.RoleCI, "ci-a", "pa"))
	o.must(t, o.root, "POST", "/v1/org/teams/frontend/members", MemberInput{Identity: "bob", Role: RoleTeamAdmin})
	forbidden(t, o.bob.Do(bg, "POST", "/v1/org/teams/frontend/members", MemberInput{Identity: "ci-a"}, nil), "team admin adds a CI credential")
	forbidden(t, o.root.Do(bg, "POST", "/v1/org/teams/frontend/members", MemberInput{Identity: "ci-a"}, nil), "org admin adds a CI credential")
	if !hasAudit(o.audit(t), "member.add", "bob", "denied") {
		t.Fatal("the refused membership is not audited")
	}
	var s engine.Session
	err := ci.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: o.wsB, Project: "pb", Kind: engine.KindCI, CIKey: "k2"}, &s)
	forbidden(t, err, "CI session in another project")
	if !strings.Contains(err.Error(), `the checkout names project "pb"`) || !strings.Contains(err.Error(), `issued for project "pa"`) {
		t.Fatalf("denial does not say the checkout names another project: %v", err)
	}
	var who protocol.WhoAmI
	ci.Do(bg, "GET", "/v1/whoami", nil, &who)
	if len(who.Projects) != 1 || who.Projects[0] != "pa" {
		t.Fatalf("CI credential projects: %v", who.Projects)
	}
	if err := ci.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: o.wsA, Project: "pa", Kind: engine.KindCI, CIKey: "k3"}, &s); err != nil {
		t.Fatalf("CI session in its own project: %v", err)
	}
	// Organization state never widens CI, even if a membership exists.
	o.c.srv.org.mu.Lock()
	o.c.srv.org.doc.Members["ci-a"] = &Member{Kind: KindService, Teams: map[string]string{"frontend": RoleMember}}
	o.c.srv.org.mu.Unlock()
	if got := o.c.srv.org.effective(pki.Identity{Name: "ci-a", Role: pki.RoleCI, Projects: []string{"pa"}}); len(got.Projects) != 1 {
		t.Fatalf("effective widened a CI credential: %v", got.Projects)
	}
}

// policy:approve applies only to the projects the credential itself names:
// a team administrator adding an approver to the team does not let it
// approve the team's policies.
func TestTeamMembershipNeverExtendsPolicyApproval(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	c := o.c
	eve := c.client(c.issue(pki.RoleDeveloper, "eve", "+approve", "px"))
	in := engine.ApproveInput{Workspace: o.wsA, AllowWeakening: true, Note: "x"}
	forbidden(t, eve.Do(bg, "POST", "/v1/policy/approve", in, nil), "approver of px approves pa")
	o.must(t, o.carol, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "eve"})
	var pv engine.ProjectView
	if err := eve.Do(bg, "GET", "/v1/projects/pa", nil, &pv); err != nil {
		t.Fatalf("membership grants project access: %v", err)
	}
	forbidden(t, eve.Do(bg, "POST", "/v1/policy/approve", in, nil), "approver of px approves pa after team membership")
	if !hasAudit(o.audit(t), "policy.approve", "eve", "denied") {
		t.Fatal("the refused approval is not audited")
	}
	frank := c.client(c.issue(pki.RoleDeveloper, "frank", "+approve", "pa"))
	if err := frank.Do(bg, "POST", "/v1/policy/approve", in, nil); err != nil {
		t.Fatalf("an approver of pa: %v", err)
	}
}

// A developer never acts on a CI session, and team-administrator rights
// are exercised only by developer (or administrator) credentials.
func TestCISessionsAndTeamAdminRightsAreBoundToRoles(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 0)
	c := o.c
	ci := c.client(c.issue(pki.RoleCI, "build", "pa"))
	if _, err := pki.Issue(c.pkiDir, pki.IssueInput{Role: pki.RoleDeveloper, Name: "build", Projects: []string{"pa"}, Days: 1, Out: filepath.Join(c.dir, "cred-build-dev")}); err == nil {
		t.Fatal("a developer credential was issued with a CI credential's name")
	}
	if _, err := pki.Issue(c.pkiDir, pki.IssueInput{Role: pki.RoleCI, Name: "carol", Projects: []string{"pa"}, Days: 1, Out: filepath.Join(c.dir, "cred-carol-ci")}); err == nil {
		t.Fatal("a CI credential was issued with a developer's name")
	}
	var s engine.Session
	if err := ci.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: o.wsA, Project: "pa", Kind: engine.KindCI, CIKey: "k1"}, &s); err != nil {
		t.Fatal(err)
	}
	sess, err := c.srv.eng.Session(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Registries written by earlier versions may hold such a name.
	dev := pki.Identity{Name: "build", Role: pki.RoleDeveloper, Projects: []string{"pa"}}
	if c.srv.ownsSession(dev, sess) {
		t.Fatal("a developer may act on a CI session")
	}
	if !c.srv.ownsSession(pki.Identity{Name: "build", Role: pki.RoleCI, Projects: []string{"pa"}}, sess) {
		t.Fatal("the CI credential does not own its session")
	}
	for _, role := range []string{pki.RoleCI, pki.RoleObserver, pki.RoleWorker} {
		if c.srv.org.teamAdmin(pki.Identity{Name: "carol", Role: role}, "backend") {
			t.Fatalf("a %s credential named carol has carol's team-administrator right", role)
		}
	}
	if !c.srv.org.teamAdmin(pki.Identity{Name: "carol", Role: pki.RoleDeveloper}, "backend") {
		t.Fatal("carol's developer credential lost its team-administrator right")
	}
}

// Credentials issued or revoked while the server is not running are
// audited when it starts, and nothing is audited twice across restarts.
func TestCredentialChangesWhileServerIsDownAreAudited(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 0)
	c := o.c
	c.waitFor("startup credentials audited", func() bool {
		return hasAuditTarget(o.audit(t), "credential.issue", "dave")
	})
	c.stop()
	c.issue(pki.RoleDeveloper, "mallory", "pa")
	if _, err := pki.Revoke(c.pkiDir, "dave"); err != nil {
		t.Fatal(err)
	}
	c.start()
	o.root = c.client(c.dir + "/cred-root")
	c.waitFor("offline changes audited", func() bool {
		rs := o.audit(t)
		return hasAuditTarget(rs, "credential.issue", "mallory") && hasAuditTarget(rs, "credential.revoke", "dave")
	})
	c.stop()
	c.start()
	o.root = c.client(c.dir + "/cred-root")
	c.issue(pki.RoleDeveloper, "online", "pa")
	c.waitFor("online issuance audited", func() bool { return hasAuditTarget(o.audit(t), "credential.issue", "online") })
	n := 0
	for _, r := range o.audit(t) {
		if r.Action == "credential.issue" && r.Target == "mallory" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("mallory's issuance audited %d times", n)
	}
}

func hasAuditTarget(rs []AuditRecord, action, target string) bool {
	for _, r := range rs {
		if r.Action == action && r.Target == target && r.Outcome == "allowed" {
			return true
		}
	}
	return false
}

// An audit record that cannot be committed is reported (error and
// counter), never dropped silently.
func TestFailedAuditWriteIsReported(t *testing.T) {
	st, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	o, err := openOrg(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.record(pki.Identity{Name: "root", Role: pki.RoleAdmin}, "policy.approve", "p", "project/p", "allowed", "", ""); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := o.record(pki.Identity{Name: "root", Role: pki.RoleAdmin}, "policy.approve", "p", "project/p", "allowed", "", ""); err == nil {
		t.Fatal("a failed audit commit was reported as success")
	}
	if o.auditFailures.Load() != 1 || len(o.audit) != 1 {
		t.Fatalf("failures %d, retained records %d", o.auditFailures.Load(), len(o.audit))
	}
}

// Every fenced worker call names the worker's current instance: an empty
// instance is stale.
func TestFenceWithoutInstanceIsStale(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 0)
	rw, err := o.c.rawWorker("wr", []string{protocol.WorkerV1})
	if err != nil {
		t.Fatal(err)
	}
	s := session(t, o.alice, o.wsA, "a")
	var req engine.Request
	if err := o.alice.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, &req); err != nil {
		t.Fatal(err)
	}
	a := rw.next()
	rw.start(a)
	now := time.Now().UTC()
	sub := protocol.ResultSubmission{Fence: protocol.Fence{Generation: a.Generation, Instance: ""}, Result: executor.Result{Outcome: evidence.Passed, StartedAt: now, FinishedAt: now}, Observed: a.Job.Environment}
	if err := rw.call("/v2/assignments/"+a.ID+"/result", sub); apiCode(err) != protocol.CodeStale {
		t.Fatalf("result without an instance: %v (want stale)", err)
	}
	if err := rw.call("/v2/assignments/"+a.ID+"/status", protocol.StatusUpdate{Fence: protocol.Fence{Generation: a.Generation}, State: protocol.StateRunning}); apiCode(err) != protocol.CodeStale {
		t.Fatalf("status without an instance: %v (want stale)", err)
	}
	if err := rw.result(a, a.Generation, evidence.Passed); err != nil {
		t.Fatalf("fenced result: %v", err)
	}
	if r := wait(t, o.alice, req.ID); r.Result != engine.ResultPassed {
		t.Fatalf("request: %s", r.Result)
	}
}

// A team administrator cannot demote a peer team administrator by adding
// it again as a member; an organization administrator can.
func TestTeamAdminCannotDemotePeerAdmin(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 0)
	o.must(t, o.root, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "dave", Role: RoleTeamAdmin})
	if err := o.carol.Do(bg, "DELETE", "/v1/org/teams/backend/members/dave", nil, nil); err == nil {
		t.Fatal("a team admin removed a peer admin")
	}
	forbidden(t, o.carol.Do(bg, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "dave", Role: RoleMember}, nil), "team admin demotes a peer admin")
	if role := o.c.srv.org.snapshot().Members["dave"].Teams["backend"]; role != RoleTeamAdmin {
		t.Fatalf("dave's role is now %q", role)
	}
	o.must(t, o.carol, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "alice", Role: RoleMember}) // members stay manageable
	o.must(t, o.root, "POST", "/v1/org/teams/backend/members", MemberInput{Identity: "dave", Role: RoleMember})
	if role := o.c.srv.org.snapshot().Members["dave"].Teams["backend"]; role != RoleMember {
		t.Fatalf("organization administrator could not demote: %q", role)
	}
}

// Events without a project and the server's status (home path, global
// counts) are visible to all-project identities only; a rejected snapshot
// registration is attributed to its session's project.
func TestProjectlessEventsAndServerStatusAreScoped(t *testing.T) {
	o := newOrgEnv(t, passCheck, passCheckB, 1)
	sa := session(t, o.alice, o.wsA, "a")
	if r := verify(t, o.alice, sa, engine.SubmitInput{}); r.Result != engine.ResultPassed {
		t.Fatalf("setup: %s", mustJSON(r.Checks))
	}
	m := snapManifest(t, o.wsA)
	err := o.alice.Do(bg, "POST", "/v2/sessions/"+sa.ID+"/snapshot", protocol.SnapshotRegistration{Snapshot: strings.Repeat("0", 64), Manifest: m}, nil)
	if apiCode(err) != "manifest_mismatch" {
		t.Fatalf("mismatched snapshot: %v", err)
	}
	var mine, all []events.Event
	if err := o.bob.Do(bg, "GET", "/v1/events?limit=5000", nil, &mine); err != nil {
		t.Fatal(err)
	}
	for _, ev := range mine {
		if ev.Project == "" || ev.Project != "pb" {
			t.Fatalf("bob sees event %s of project %q", ev.Type, ev.Project)
		}
	}
	if err := o.root.Do(bg, "GET", "/v1/events?limit=5000", nil, &all); err != nil {
		t.Fatal(err)
	}
	projectless, rejected := false, false
	for _, ev := range all {
		projectless = projectless || ev.Project == ""
		if ev.Type == events.TransferRejected && ev.Session == sa.ID {
			rejected = ev.Project == "pa"
		}
	}
	if !projectless || !rejected {
		t.Fatalf("administrator view: project-less events %v, attributed rejection %v", projectless, rejected)
	}
	var st, ast engine.Status
	if err := o.bob.Do(bg, "GET", "/v1/status", nil, &st); err != nil {
		t.Fatal(err)
	}
	if st.Home != "" || st.PID != 0 || st.ActiveSessions != 0 || st.Version == "" {
		t.Fatalf("project-scoped status: %+v", st)
	}
	if err := o.alice.Do(bg, "GET", "/v1/status", nil, &st); err != nil || st.ActiveSessions != 1 {
		t.Fatalf("alice's scoped status: %+v %v", st, err)
	}
	if err := o.root.Do(bg, "GET", "/v1/status", nil, &ast); err != nil || ast.Home == "" {
		t.Fatalf("administrator status: %+v %v", ast, err)
	}
}

// One client that declares a Content-Length and never sends the body, plus
// a collection waiting for the store, never stalls other uploads.
func TestStalledUploadDoesNotStallOtherUploads(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n"})
	pr, pw := io.Pipe()
	defer pw.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.alice.Put(ctx, "/v2/objects/"+hexsha([]byte("never"))+"?session="+e.s.ID, pr, 5)
	time.Sleep(500 * time.Millisecond) // the handler now holds the lease
	go e.c.srv.collectNow()            // a sweep or a capacity hit
	time.Sleep(200 * time.Millisecond)
	done := make(chan error, 1)
	go func() {
		body := []byte("unrelated content")
		done <- e.alice.Put(context.Background(), "/v2/objects/"+hexsha(body)+"?session="+e.s.ID, bytes.NewReader(body), int64(len(body)))
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second upload: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an unrelated upload blocked behind one stalled upload and a waiting collection")
	}
}

// A body that never arrives ends within the upload bound (408 or a closed
// connection), releasing the transfer.
func TestStalledUploadBodyTimesOut(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n"})
	e.c.srv.uploadBaseNs.Store(int64(time.Second))
	pr, pw := io.Pipe()
	defer pw.Close()
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- e.alice.Put(context.Background(), "/v2/objects/"+hexsha([]byte("never"))+"?session="+e.s.ID, pr, 5)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a stalled upload succeeded")
		}
		if d := time.Since(start); d > 8*time.Second {
			t.Fatalf("stalled upload ended after %s", d)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("a stalled upload was never timed out")
	}
	if e.c.srv.snaps.Objects().Has(hexsha([]byte("never"))) {
		t.Fatal("a stalled upload stored an object")
	}
}

// An owned object damaged since it was stored (truncated; objects are not
// fsynced by default) is reported missing, so the client uploads it again
// and the store replaces it; the project is never wedged on it.
func TestDamagedOwnedObjectIsReportedMissingAndRepaired(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	body := []byte("content that a power loss truncates\n")
	d := hexsha(body)
	if err := e.alice.Put(bg, "/v2/objects/"+d+"?session="+e.s.ID, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
	missing := func() []string {
		var mr protocol.MissingResponse
		if err := e.alice.Do(bg, "POST", "/v2/objects/missing", protocol.MissingRequest{Session: e.s.ID, Digests: []string{d}}, &mr); err != nil {
			t.Fatal(err)
		}
		return mr.Missing
	}
	if len(missing()) != 0 {
		t.Fatal("an intact owned object reported missing")
	}
	p := filepath.Join(e.c.srv.snaps.Objects().Dir(), "objects", "sha256", d[:2], d)
	os.Chmod(p, 0o644)
	if err := os.Truncate(p, 3); err != nil {
		t.Fatal(err)
	}
	if len(missing()) != 1 {
		t.Fatal("a truncated owned object is reported present")
	}
	if err := e.alice.Put(bg, "/v2/objects/"+d+"?session="+e.s.ID, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
	if len(missing()) != 0 || e.c.srv.snaps.Objects().Verify(d) != nil {
		t.Fatal("the re-upload did not repair the object")
	}
}

// Ownership files: an incomplete last line (a torn append) and a malformed
// line are not ownership (fail closed); compaction rewrites durably.
func TestOwnershipIgnoresTornAndMalformedLines(t *testing.T) {
	dir := t.TempDir()
	d1, d2, d3, d4 := sha("1"), sha("2"), sha("3"), sha("4")
	content := d1 + " 5\n" + d3 + " 40" + d4 + " 10\n" + d2 + " 1" // torn "d2 12\n"
	if err := os.WriteFile(filepath.Join(dir, "p.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := openACL(dir, func(string) (int64, error) { return 0, os.ErrNotExist })
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := a.sizeOf("p", d1); !ok || n != 5 {
		t.Fatalf("complete line: %d %v", n, ok)
	}
	for _, d := range []string{d2, d3, d4} {
		if a.has("p", d) {
			t.Fatalf("a torn or malformed line grants ownership of %s", d[:8])
		}
	}
	if a.compact(func(d string) bool { return false }) != 1 {
		t.Fatal("compaction")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "p.txt")); len(b) != 0 {
		t.Fatalf("compacted file: %q", b)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("temporary files left: %d", len(ents))
	}
}
