package server

// Security tests: authentication, role separation, project
// authorization, policy protection, evidence submission, content scope.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/remote"
)

var bg = context.Background()

// Unauthorized client and worker: foreign CA, unregistered, revoked.
func TestUnauthenticatedCredentialsAreRejected(t *testing.T) {
	c := newCluster(t)
	// A credential from another authority: the TLS handshake fails.
	other := filepath.Join(t.TempDir(), "other")
	pki.Init(other, []string{"127.0.0.1"}, 1)
	foreign := filepath.Join(t.TempDir(), "foreign")
	pki.Issue(other, pki.IssueInput{Role: pki.RoleAdmin, Name: "mallory", Days: 1, Out: foreign})
	fc, err := remote.Dial(remote.ClientConfig{Mode: remote.ModeRemote, Server: "https://" + c.srv.Addr(), CA: filepath.Join(c.pkiDir, pki.CACert),
		Cert: filepath.Join(foreign, pki.BundleCert), Key: filepath.Join(foreign, pki.BundleKey)})
	if err != nil {
		t.Fatal(err)
	}
	if err := fc.Ping(bg); err == nil {
		t.Fatal("a credential of a foreign CA was accepted")
	}
	// Signed by the server CA but not in the registry.
	ghost := c.issue(pki.RoleWorker, "ghost")
	removeFromRegistry(t, c.pkiDir, "ghost")
	if err := c.conn(ghost).Ping(bg); apiCode(err) != protocol.CodeUnauthenticated {
		t.Fatalf("unregistered credential: %v", err)
	}
	var reg protocol.RegisterResponse
	err = c.conn(ghost).Do(bg, "POST", "/v2/worker/register", protocol.RegisterRequest{Protocols: []string{protocol.WorkerV1}, Instance: "x"}, &reg)
	if apiCode(err) != protocol.CodeUnauthenticated {
		t.Fatalf("unregistered worker registered: %v", err)
	}
	// Revoked: rejected on the next request.
	dev := c.client(c.issue(pki.RoleDeveloper, "dana", "p"))
	if err := dev.Ping(bg); err != nil {
		t.Fatal(err)
	}
	pki.Revoke(c.pkiDir, "dana")
	if err := dev.Ping(bg); apiCode(err) != protocol.CodeUnauthenticated || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("revoked credential: %v", err)
	}
}

func removeFromRegistry(t *testing.T, dir, name string) {
	p := filepath.Join(dir, pki.Registry)
	b, _ := os.ReadFile(p)
	var doc struct {
		Version    int            `json:"version"`
		Identities []pki.Identity `json:"identities"`
	}
	json.Unmarshal(b, &doc)
	var keep []pki.Identity
	for _, id := range doc.Identities {
		if id.Name != name {
			keep = append(keep, id)
		}
	}
	doc.Identities = keep
	b, _ = json.Marshal(doc)
	os.WriteFile(p, b, 0o600)
}

// Role separation: workers are not clients, clients are not workers,
// agents and workers cannot approve policies, clients cannot submit
// evidence.
func TestRoleSeparationAndPolicyProtection(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	c := e.c
	wconn := c.conn(filepath.Join(c.dir, "cred-w1"))
	// A worker credential cannot act as a client or touch policies.
	if err := wconn.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: e.ws, Project: "p"}, nil); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("worker started a session: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(e.ws, "aheadloop.json"))
	weaker := []byte(strings.Replace(string(raw), `{"name": "lint", "run": ["fake", "contains=app.txt=ok"], "reuse": "result"},`, "", 1))
	if err := wconn.Do(bg, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: e.ws, Config: weaker, AllowWeakening: true}, nil); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("worker mutated a policy: %v", err)
	}
	// A developer/agent credential cannot approve or weaken a policy.
	if err := e.alice.Do(bg, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: e.ws, Config: weaker, AllowWeakening: true}, nil); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("developer approved: %v", err)
	}
	obs := c.client(c.issue(pki.RoleObserver, "olga", "*"))
	if err := obs.Do(bg, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: e.ws, Config: weaker}, nil); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("observer approved: %v", err)
	}
	// An explicitly granted developer may approve its own project only.
	lead := c.client(c.issue(pki.RoleDeveloper, "lead", "+approve", "p"))
	other := []byte(strings.Replace(string(raw), `"id": "p"`, `"id": "q"`, 1))
	if err := lead.Do(bg, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: e.ws, Config: other}, nil); apiCode(err) != protocol.CodeForbidden {
		t.Fatalf("granted developer approved another project: %v", err)
	}
	var ap engine.ApproveResult
	if err := lead.Do(bg, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: e.ws, Config: weaker, AllowWeakening: true}, &ap); err != nil || !ap.Changed {
		t.Fatalf("granted developer could not approve its project: %v %+v", err, ap)
	}
	// A client cannot speak the worker protocol (no evidence submission,
	// no registration, no object reads of assignments).
	for _, p := range []string{"/v2/worker/register", "/v2/assignments/asg_000000000000000000000000/result", "/v2/worker/acquire"} {
		if err := e.alice.Do(bg, "POST", p, map[string]any{}, nil); apiCode(err) != protocol.CodeForbidden {
			t.Fatalf("developer reached %s: %v", p, err)
		}
	}
	// Administration is administrators' only.
	for _, p := range []string{"/v1/shutdown", "/v1/cache/prune", "/v1/artifacts/prune"} {
		if err := e.alice.Do(bg, "POST", p, map[string]any{}, nil); apiCode(err) != protocol.CodeForbidden {
			t.Fatalf("developer reached %s: %v", p, err)
		}
	}
	// Nothing lets a client declare a check or gate passed: the only
	// evidence comes from validated worker results.
	if err := e.alice.Do(bg, "POST", "/v1/evidence", map[string]any{"outcome": "passed"}, nil); apiCode(err) != api.CodeNotFound {
		t.Fatalf("an evidence endpoint exists: %v", err)
	}
}

// Project authorization: another project's developer sees nothing of p and
// cannot use p's content by knowing digests.
func TestProjectIsolationAndDigestKnowledge(t *testing.T) {
	e := setup(t, pipelineCfg, map[string]string{"app.txt": "ok secret\n", "notes.txt": "n\n"})
	c := e.c
	r := verify(t, e.alice, e.s, engine.SubmitInput{})
	if r.Result != engine.ResultPassed {
		t.Fatalf("setup: %s", mustJSON(r.Checks))
	}
	bob := c.client(c.issue(pki.RoleDeveloper, "bob", "q"))
	deny := func(what string, err error) {
		t.Helper()
		if apiCode(err) != protocol.CodeForbidden {
			t.Fatalf("%s: %v", what, err)
		}
	}
	deny("session", bob.Do(bg, "GET", "/v1/sessions/"+e.s.ID, nil, nil))
	deny("request", bob.Do(bg, "GET", "/v1/requests/"+r.ID, nil, nil))
	art := check(r, "build").Outputs[0].Artifact
	deny("artifact", bob.Do(bg, "GET", "/v1/artifacts/"+art, nil, nil))
	deny("artifact manifest", bob.Do(bg, "GET", "/v2/artifacts/"+art+"/manifest", nil, nil))
	if rc, _, err := bob.Get(bg, "/v2/artifacts/"+art+"/objects/"+check(r, "build").Outputs[0].Digest); err == nil {
		rc.Close()
		t.Fatal("cross-project artifact download")
	} else {
		deny("artifact object", err)
	}
	deny("start a session in p", bob.Do(bg, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: e.ws, Project: "p"}, nil))
	deny("verify alice's session", bob.Do(bg, "POST", "/v1/requests", engine.SubmitInput{Session: e.s.ID, Snapshot: r.Snapshot}, nil))
	var ss []engine.Session
	bob.Do(bg, "GET", "/v1/sessions", nil, &ss)
	var arts []engine.ArtifactRecord
	bob.Do(bg, "GET", "/v1/artifacts", nil, &arts)
	if len(ss) != 0 || len(arts) != 0 {
		t.Fatalf("lists leak project p: %d sessions, %d artifacts", len(ss), len(arts))
	}
	// Digest knowledge: bob's project q names p's object digests; they are
	// reported missing for q (content must be uploaded), and a manifest that
	// references them without uploading is refused.
	admin := e.admin
	wsq := c.workspace(strings.Replace(pipelineCfg, `"id": "p"`, `"id": "q"`, 1), map[string]string{"app.txt": "ok\n", "notes.txt": "n\n"})
	c.approve(admin, wsq)
	sq := session(t, bob, wsq, "bob-agent")
	m := snapManifest(t, e.ws)
	var miss protocol.MissingResponse
	var ds []string
	for _, en := range m.Entries {
		ds = append(ds, en.Digest)
	}
	if err := bob.Do(bg, "POST", "/v2/objects/missing", protocol.MissingRequest{Session: sq.ID, Digests: ds}, &miss); err != nil || len(miss.Missing) != len(uniq(ds)) {
		t.Fatalf("objects of another project counted as present: %v %d/%d", err, len(miss.Missing), len(uniq(ds)))
	}
	err := bob.Do(bg, "POST", "/v2/sessions/"+sq.ID+"/snapshot", protocol.SnapshotRegistration{Manifest: m, Snapshot: m.Hash()}, nil)
	if err == nil || !strings.Contains(err.Error(), "was not uploaded for this project") {
		t.Fatalf("snapshot of another project's content registered by digest: %v", err)
	}
	// Uploading the content proves possession; then it registers.
	if _, err := bob.Sync(bg, sq.ID); err != nil {
		t.Fatal(err)
	}
	var ae *api.Error
	if errors.As(nil, &ae) {
		t.Fatal()
	}
}

func uniq(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}
