package webui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/protocol"
)

// remoteStub stands in for the remote client: it answers the
// distributed read models and refuses what the identity may not read.
type remoteStub struct{ Upstream }

func (r remoteStub) Do(ctx context.Context, method, path string, in, out any) error {
	switch {
	case path == "/v1/workers":
		*(out.(*[]protocol.WorkerInfo)) = []protocol.WorkerInfo{{ID: "w1", State: "healthy", UsedSlots: 1, Capabilities: protocol.Capabilities{Slots: 2}}}
		return nil
	case len(path) >= 15 && path[:15] == "/v1/assignments":
		*(out.(*[]protocol.AssignmentInfo)) = []protocol.AssignmentInfo{{ID: "asg_1", Worker: "w1", State: "running", Generation: 2}}
		return nil
	case path == "/v1/whoami":
		*(out.(*protocol.WhoAmI)) = protocol.WhoAmI{Name: "alice", Role: "developer", Projects: []string{"p"}}
		return nil
	case path == "/v1/analytics":
		return &api.Error{Code: "forbidden", Message: "analytics aggregate every project"}
	case path == "/v1/org":
		*(out.(*json.RawMessage)) = json.RawMessage(`{"name":"acme","teams":[{"name":"backend"}],"scope":"member"}`)
		return nil
	case len(path) >= 9 && path[:9] == "/v1/audit":
		return &api.Error{Code: "forbidden", Message: "reading audit history needs an organization or team administrator"}
	}
	return r.Upstream.Do(ctx, method, path, in, out)
}

func TestWorkersAndAssignmentsReadModels(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	// Standalone: no workers (the daemon executes locally).
	var ws []protocol.WorkerInfo
	if code := e.get("/api/v1/workers", tok, &ws); code != 200 || len(ws) != 0 {
		t.Fatalf("standalone workers: %d %+v", code, ws)
	}
	// Remote mode: the server's data, read-only, and its authorization.
	e.s.o.Remote, e.s.o.Upstream = "https://server:8443", remoteStub{e.up}
	if code := e.get("/api/v1/workers", tok, &ws); code != 200 || len(ws) != 1 || ws[0].ID != "w1" {
		t.Fatalf("remote workers: %d %+v", code, ws)
	}
	var as []protocol.AssignmentInfo
	if code := e.get("/api/v1/assignments?state=active", tok, &as); code != 200 || len(as) != 1 || as[0].Generation != 2 {
		t.Fatalf("assignments: %d %+v", code, as)
	}
	if code := e.get("/api/v1/assignments?state=bogus", tok, nil); code != 400 {
		t.Fatalf("invalid state filter: %d", code)
	}
	if code := e.get("/api/v1/analytics", tok, nil); code != 403 {
		t.Fatalf("unauthorized read model: %d (want 403 from the server's authorization)", code)
	}
	var sys systemView
	if code := e.get("/api/v1/system", tok, &sys); code != 200 || sys.Remote == nil || sys.Remote.State != "connected" || sys.Remote.Identity.Name != "alice" {
		t.Fatalf("system in remote mode: %+v", sys.Remote)
	}
	// No mutating distributed endpoint exists in the browser API.
	for _, p := range []string{"/api/v1/workers", "/api/v1/assignments"} {
		resp := e.do("POST", p, nil, map[string]string{"Authorization": authz(tok), "Sec-Fetch-Site": "same-origin", "Origin": e.base})
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Fatalf("POST %s: %d", p, resp.StatusCode)
		}
	}
}

// organization read models are read-only pass-throughs of the
// server's (already filtered) answers; standalone mode states that it has
// no organization; mutations do not exist in the browser API.
func TestOrganizationReadModels(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	var env struct {
		Data any               `json:"data"`
		Meta map[string]string `json:"meta"`
	}
	resp := e.do("GET", "/api/v1/org", nil, map[string]string{"Authorization": authz(tok)})
	json.NewDecoder(resp.Body).Decode(&env)
	resp.Body.Close()
	if env.Data != nil || env.Meta["mode"] != "standalone" {
		t.Fatalf("standalone organization: %+v", env)
	}
	e.s.o.Remote, e.s.o.Upstream = "https://server:8443", remoteStub{e.up}
	var org map[string]any
	if code := e.get("/api/v1/org", tok, &org); code != 200 || org["name"] != "acme" {
		t.Fatalf("remote organization: %d %+v", code, org)
	}
	if code := e.get("/api/v1/audit", tok, nil); code != 403 {
		t.Fatalf("audit for a developer: %d (want the server's 403)", code)
	}
	if code := e.get("/api/v1/org/quotas?scope=../x", tok, nil); code != 400 {
		t.Fatalf("invalid scope: %d", code)
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, p := range []string{"/api/v1/org", "/api/v1/org/teams", "/api/v1/org/quotas", "/api/v1/org/pools", "/api/v1/audit"} {
			resp := e.do(m, p, strings.NewReader(`{}`), map[string]string{"Authorization": authz(tok), "Origin": e.base, "Content-Type": "application/json"})
			resp.Body.Close()
			if resp.StatusCode < 400 {
				t.Fatalf("%s %s: %d (no organization mutation through the browser)", m, p, resp.StatusCode)
			}
		}
	}
}
