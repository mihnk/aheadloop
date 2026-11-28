package server

// The client API: the local API's /v1 endpoints (the same JSON, so the
// CLI, agent hooks and the console adapter work unchanged), each with an
// explicit authorization rule. Distributed operation does not inherit the
// standalone same-user trust: every call is authenticated, project access
// is checked, sessions are owned by the identity that created them, and
// policy approval needs an administrator (or an explicitly granted
// developer). Workers cannot use any of these endpoints.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
)

func (s *Server) routes() http.Handler {
	m := http.NewServeMux()
	s.clientRoutes(m)
	s.orgRoutes(m)
	s.transferRoutes(m)
	s.workerRoutes(m)
	m.HandleFunc("/", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		writeError(rw, 404, api.CodeNotFound, "no such endpoint")
	}))
	return http.MaxBytesHandler(m, 8<<30) // uploads are bounded per endpoint; this is a backstop
}

// ownsSession: the identity created the session (administrators may act
// on any session).
func (s *Server) ownsSession(id pki.Identity, sess *engine.Session) bool {
	if id.Role == pki.RoleAdmin {
		return true
	}
	if id.Role == pki.RoleCI {
		// CI credentials act only on the CI sessions they started.
		return sess.Remote && sess.Kind == engine.KindCI && sess.Client == id.Name && id.Can(sess.ProjectID)
	}
	// A developer never acts on a CI session (it cannot present its work as
	// CI), whatever the session's client name.
	return id.Role == pki.RoleDeveloper && sess.Remote && sess.Kind != engine.KindCI && sess.Client == id.Name && id.Can(sess.ProjectID)
}

func readers(id pki.Identity) bool {
	return id.Role == pki.RoleAdmin || id.Role == pki.RoleDeveloper || id.Role == pki.RoleObserver || id.Role == pki.RoleCI
}

func (s *Server) clientRoutes(m *http.ServeMux) {
	// Role gates.
	read := func(pattern string, f handler) {
		m.HandleFunc(pattern, s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
			if !readers(id) {
				s.deny(rw, r, id, "this credential cannot read verification state")
				return
			}
			f(rw, r, id)
		}))
	}
	dev := func(pattern string, f handler) {
		m.HandleFunc(pattern, s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
			if id.Role != pki.RoleDeveloper && id.Role != pki.RoleAdmin {
				s.deny(rw, r, id, "only developer credentials may do this")
				return
			}
			f(rw, r, id)
		}))
	}
	// verifier: developers, administrators and CI credentials (sessions,
	// requests, waiting and cancelling; ownership is checked per session).
	verifier := func(pattern string, f handler) {
		m.HandleFunc(pattern, s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
			if id.Role != pki.RoleDeveloper && id.Role != pki.RoleAdmin && id.Role != pki.RoleCI {
				s.deny(rw, r, id, "only developer or CI credentials may do this")
				return
			}
			f(rw, r, id)
		}))
	}
	admin := func(pattern string, f handler) {
		m.HandleFunc(pattern, s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
			if id.Role != pki.RoleAdmin {
				s.org.recordDenied(id, "admin "+pattern, r.URL.Path, "org", "administrator credential required", r.Header.Get(CorrelationHeader))
				s.deny(rw, r, id, "administrator credential required")
				return
			}
			f(rw, r, id)
		}))
	}
	// session resolves a session the identity may act on (owner) or read.
	session := func(rw http.ResponseWriter, r *http.Request, id pki.Identity, sid string, act bool) (*engine.Session, bool) {
		sess, err := s.eng.Session(sid)
		if err != nil {
			writeEngineErr(rw, err)
			return nil, false
		}
		if act && !s.ownsSession(id, sess) || !act && !id.Can(sess.ProjectID) {
			s.deny(rw, r, id, "session "+sid+" is not accessible to "+id.Name)
			return nil, false
		}
		return sess, true
	}
	request := func(rw http.ResponseWriter, r *http.Request, id pki.Identity, rid string, act bool) (*engine.Request, bool) {
		req, err := s.eng.Request(rid)
		if err != nil {
			writeEngineErr(rw, err)
			return nil, false
		}
		if act {
			if _, ok := session(rw, r, id, req.SessionID, true); !ok {
				return nil, false
			}
		} else if !id.Can(req.ProjectID) {
			s.deny(rw, r, id, "request "+rid+" belongs to a project this identity is not authorized for")
			return nil, false
		}
		return req, true
	}
	e := s.eng

	m.HandleFunc("GET /v1/status", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if !readers(id) {
			s.deny(rw, r, id, "this credential cannot read verification state")
			return
		}
		writeJSON(rw, 200, s.statusFor(id))
	}))
	m.HandleFunc("GET /v1/whoami", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		writeJSON(rw, 200, protocol.WhoAmI{Name: id.Name, Role: id.Role, Projects: id.Projects, Permissions: id.Permissions, NotAfter: id.NotAfter,
			ServerVersion: s.version, Protocols: []string{protocol.ClientV1, protocol.WorkerV1}, Epoch: s.pool.epoch})
	}))

	// Sessions
	verifier("POST /v1/sessions", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.StartSessionInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		// A CI credential is issued for exactly one project, and its
		// sessions are that project's: a checkout whose aheadloop.json
		// names another project is refused (never verified under it).
		if id.Role == pki.RoleCI && (len(id.Projects) != 1 || id.All() || in.Project != id.Projects[0]) {
			why := "this CI credential is not issued for exactly one project; issue one CI credential per project"
			if len(id.Projects) == 1 && !id.All() {
				why = fmt.Sprintf("the checkout names project %q, but CI credential %s is issued for project %q", in.Project, id.Name, id.Projects[0])
			}
			s.deny(rw, r, id, why)
			return
		}
		if !id.Can(in.Project) {
			s.deny(rw, r, id, "identity "+id.Name+" is not authorized for project "+in.Project)
			return
		}
		// CI sessions are a CI credential's, and a CI credential starts
		// nothing else: a developer cannot present its work as CI.
		switch {
		case id.Role == pki.RoleCI && in.Kind != engine.KindCI:
			s.deny(rw, r, id, "a CI credential starts CI sessions only (aheadloop ci verify)")
			return
		case id.Role != pki.RoleCI && in.Kind == engine.KindCI:
			s.deny(rw, r, id, "CI sessions need a CI credential (role ci)")
			return
		}
		// The developer label is the authenticated identity (fair
		// scheduling and accountability cannot be claimed by a client).
		in.Client, in.Developer = id.Name, id.Name
		out, err := e.StartSession(in)
		reply(rw, 201, out, err)
	})
	read("GET /v1/sessions", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		q := r.URL.Query()
		all := e.Sessions(engine.SessionFilter{State: q.Get("state"), Provider: q.Get("provider")})
		out := []*engine.Session{}
		for _, x := range all {
			if id.Can(x.ProjectID) {
				out = append(out, x)
			}
		}
		writeJSON(rw, 200, pageOf(out, intQ(r, "offset"), intQ(r, "limit")))
	})
	read("GET /v1/session-items", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		q := r.URL.Query()
		project := q.Get("project")
		if project != "" && !id.Can(project) {
			s.deny(rw, r, id, "not authorized for project "+project)
			return
		}
		pg := e.SessionItems(engine.SessionFilter{ID: q.Get("id"), State: q.Get("state"), Provider: q.Get("provider")}, project)
		items := []engine.SessionItem{}
		for _, it := range pg.Items {
			if it.Session != nil && id.Can(it.Session.ProjectID) {
				items = append(items, it)
			}
		}
		total := len(items)
		writeJSON(rw, 200, engine.SessionPage{Items: pageOf(items, intQ(r, "offset"), intQ(r, "limit")), Total: total})
	})
	read("GET /v1/sessions/{id}", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if sess, ok := session(rw, r, id, r.PathValue("id"), false); ok {
			writeJSON(rw, 200, sess)
		}
	})
	verifier("POST /v1/sessions/{id}/end", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in api.SessionEnd
		if !decodeJSON(rw, r, &in) {
			return
		}
		if _, ok := session(rw, r, id, r.PathValue("id"), true); ok {
			out, err := e.EndSession(r.PathValue("id"), in.CancelPending)
			reply(rw, 200, out, err)
		}
	})

	// Requests
	verifier("POST /v1/requests", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.SubmitInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if _, ok := session(rw, r, id, in.Session, true); !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute)
		defer cancel()
		out, err := e.Submit(ctx, in)
		reply(rw, 201, out, err)
	})
	read("GET /v1/requests", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		q := r.URL.Query()
		if sid := q.Get("session"); sid != "" {
			if _, ok := session(rw, r, id, sid, false); !ok {
				return
			}
		}
		all := e.Requests(engine.RequestFilter{Session: q.Get("session"), State: q.Get("state")})
		out := []*engine.Request{}
		for _, x := range all {
			if id.Can(x.ProjectID) {
				out = append(out, x)
			}
		}
		writeJSON(rw, 200, pageOf(out, intQ(r, "offset"), intQ(r, "limit")))
	})
	read("GET /v1/requests/{id}", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if req, ok := request(rw, r, id, r.PathValue("id"), false); ok {
			writeJSON(rw, 200, req)
		}
	})
	verifier("POST /v1/requests/{id}/wait", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in api.WaitBody
		if !decodeJSON(rw, r, &in) {
			return
		}
		if _, ok := request(rw, r, id, r.PathValue("id"), true); !ok {
			return
		}
		ctx, cancel := timeoutCtx(r, in.TimeoutSeconds)
		defer cancel()
		out, err := e.Wait(ctx, engine.WaitInput{Request: r.PathValue("id"), Checks: in.Checks, All: in.All, Kind: in.Kind, Correlation: in.Correlation})
		reply(rw, 200, out, err)
	})
	verifier("POST /v1/requests/{id}/cancel", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if _, ok := request(rw, r, id, r.PathValue("id"), true); ok {
			out, err := e.Cancel(r.PathValue("id"))
			reply(rw, 200, out, err)
		}
	})
	read("GET /v1/requests/{id}/logs", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if _, ok := request(rw, r, id, r.PathValue("id"), false); !ok {
			return
		}
		p, _, err := e.LogPath(r.PathValue("id"), r.URL.Query().Get("check"))
		if err != nil {
			writeEngineErr(rw, err)
			return
		}
		f, err := os.Open(p)
		if err != nil {
			writeError(rw, 404, api.CodeNotFound, "no log available yet")
			return
		}
		defer f.Close()
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if n, _ := strconv.ParseInt(r.URL.Query().Get("tail_bytes"), 10, 64); n > 0 {
			if fi, err := f.Stat(); err == nil && fi.Size() > n {
				f.Seek(fi.Size()-n, io.SeekStart)
			}
		}
		io.Copy(rw, f)
	})

	// Gates and feedback
	read("POST /v1/gate", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in api.GateBody
		if !decodeJSON(rw, r, &in) {
			return
		}
		sid := in.Session
		if sid == "" && in.Request != "" {
			req, ok := request(rw, r, id, in.Request, false)
			if !ok {
				return
			}
			sid = req.SessionID
		}
		// Readers may observe gates quietly; recorded evaluations (events,
		// completion boundaries) are the session owner's.
		if _, ok := session(rw, r, id, sid, !(in.Quiet || in.Observe)); !ok {
			return
		}
		ctx, cancel := timeoutCtx(r, in.TimeoutSeconds)
		defer cancel()
		out, err := e.Gate(ctx, engine.GateInput{Session: sid, Snapshot: in.Snapshot, Request: in.Request, Wait: in.Wait, Quiet: in.Quiet, Observe: in.Observe})
		reply(rw, 200, out, err)
	})
	dev("POST /v1/feedback", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.FeedbackInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if _, ok := session(rw, r, id, in.Session, true); ok {
			out, err := e.Feedback(r.Context(), in)
			reply(rw, 200, out, err)
		}
	})

	// Policies: reading needs project access; approval needs an
	// administrator or a developer explicitly granted policy:approve.
	read("POST /v1/policy", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.PolicyInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		project := in.Project
		if c, err := config.Parse(in.Config); err == nil {
			project = c.Project.ID
		}
		if !id.Can(project) {
			s.deny(rw, r, id, "not authorized for project "+project)
			return
		}
		out, err := e.Policy(in)
		reply(rw, 200, out, err)
	})
	m.HandleFunc("POST /v1/policy/approve", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.ApproveInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		c, err := config.Parse(in.Config)
		if err != nil {
			writeError(rw, 400, api.CodeInvalid, "invalid aheadloop.json: "+err.Error())
			return
		}
		// policy:approve covers only the projects the credential itself
		// names: team memberships widen project access, never approval.
		own, registered := s.auth.Registered(id.Serial)
		allowed := id.Role == pki.RoleAdmin || (id.Role == pki.RoleDeveloper && registered && own.Name == id.Name && own.Has(pki.PermApprove) && own.Can(c.Project.ID))
		if !allowed {
			why := "policy approval requires an administrator credential (or a developer credential issued with policy:approve); agent and worker credentials cannot approve or weaken policies"
			s.org.recordDenied(id, "policy.approve", c.Project.ID, "project/"+c.Project.ID, why, r.Header.Get(CorrelationHeader))
			s.deny(rw, r, id, why)
			return
		}
		if in.OnlyIfUnset {
			s.deny(rw, r, id, "implicit approval (init) is not available on a central server")
			return
		}
		in.Actor, in.Source = id.Name, "remote:"+id.Role
		out, err := e.ApprovePolicy(in)
		if err == nil && out != nil {
			// The approval is committed by the engine; a failed audit write
			// is logged, counted and emitted (never dropped silently).
			s.audit(id, "policy.approve", c.Project.ID, "project/"+c.Project.ID, "allowed", "revision "+out.Revision, r.Header.Get(CorrelationHeader))
		}
		reply(rw, 200, out, err)
	}))

	// Agent integrations
	dev("POST /v1/integrations/attach", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.AttachInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if !id.Can(in.Project) {
			s.deny(rw, r, id, "identity "+id.Name+" is not authorized for project "+in.Project)
			return
		}
		in.Client, in.Developer = id.Name, id.Name
		out, err := e.Attach(in)
		reply(rw, 200, out, err)
	})
	dev("POST /v1/integrations/find", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in api.FindBody
		if !decodeJSON(rw, r, &in) {
			return
		}
		out, err := e.FindProviderSessionFor(in.Provider, in.ProviderSession, in.Workspace, id.Name)
		reply(rw, 200, out, err)
	})
	dev("POST /v1/integrations/child", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.ChildInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if _, ok := session(rw, r, id, in.Session, true); ok {
			reply(rw, 200, struct{}{}, e.Child(in))
		}
	})
	dev("POST /v1/integrations/change", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.ChangeInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if _, ok := session(rw, r, id, in.Session, true); ok {
			out, err := e.Signal(in)
			reply(rw, 202, out, err)
		}
	})
	dev("POST /v1/integrations/watch", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in api.WatchBody
		if !decodeJSON(rw, r, &in) {
			return
		}
		if _, ok := session(rw, r, id, in.Session, true); !ok {
			return
		}
		ctx, cancel := timeoutCtx(r, in.TimeoutSeconds)
		defer cancel()
		out, err := e.Watch(ctx, engine.WatchInput{Session: in.Session, Token: in.Token})
		reply(rw, 200, out, err)
	})
	dev("POST /v1/integrations/boundary", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.BoundaryInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if _, ok := session(rw, r, id, in.Session, true); ok {
			out, err := e.Boundary(context.WithoutCancel(r.Context()), in)
			reply(rw, 200, out, err)
		}
	})

	// Read models
	read("GET /v1/projects", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		v, err := e.Projects()
		if err != nil {
			writeEngineErr(rw, err)
			return
		}
		out := []engine.ProjectView{}
		for _, p := range v {
			if id.Can(p.ID) {
				out = append(out, p)
			}
		}
		writeJSON(rw, 200, out)
	})
	read("GET /v1/projects/{id}", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if !id.Can(r.PathValue("id")) {
			s.deny(rw, r, id, "not authorized for project "+r.PathValue("id"))
			return
		}
		v, err := e.Project(r.PathValue("id"))
		reply(rw, 200, v, err)
	})
	read("GET /v1/scheduler", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		v, err := e.Scheduler()
		if err != nil {
			writeEngineErr(rw, err)
			return
		}
		if !id.All() {
			v.Queue = slices.DeleteFunc(v.Queue, func(q engine.QueueEntry) bool { return !id.Can(q.Project) })
			v.Active = slices.DeleteFunc(v.Active, func(q engine.RunningEntry) bool { return !id.Can(q.Project) })
			v.Projects = slices.DeleteFunc(v.Projects, func(q engine.ProjectCapacity) bool { return !id.Can(q.Project) })
			v.Decisions = slices.DeleteFunc(v.Decisions, func(q engine.Decision) bool { return !id.Can(q.Project) })
			v.Dependencies, v.Waiters = filterDeps(e, id, v.Dependencies), filterWaiters(e, id, v.Waiters)
		}
		writeJSON(rw, 200, v)
	})
	read("GET /v1/analytics", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		// project-scoped. A project query narrows further; global
		// infrastructure numbers only for all-project identities.
		project, team := r.URL.Query().Get("project"), r.URL.Query().Get("team")
		if project != "" && !id.Can(project) {
			s.deny(rw, r, id, "not authorized for project "+project)
			return
		}
		// a team scope covers the team's projects the caller may see.
		if team != "" && !s.org.visibleTeams(id)[team] {
			s.deny(rw, r, id, "not a member of team "+team)
			return
		}
		allow := id.Can
		switch {
		case project != "":
			allow = func(p string) bool { return p == project }
		case team != "":
			allow = func(p string) bool { t, _ := s.org.TeamOf(p); return t == team && id.Can(p) }
		}
		var filter func(string) bool
		if !id.All() || project != "" || team != "" {
			filter = allow
		}
		v, err := e.AnalyticsFor(filter)
		if err == nil {
			v.Remote = s.pool.AnalyticsFor(allow, filter == nil)
			v.Organization = s.orgAnalytics(id, team, project)
		}
		reply(rw, 200, v, err)
	})
	read("GET /v1/cache", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if !id.All() {
			s.deny(rw, r, id, "storage statistics cover every project; they need an identity authorized for all projects")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		v, err := e.CacheStatus(ctx)
		reply(rw, 200, v, err)
	})
	read("GET /v1/cache/results", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		project := r.URL.Query().Get("project")
		if project == "" && !id.All() || project != "" && !id.Can(project) {
			s.deny(rw, r, id, "name a project this identity is authorized for")
			return
		}
		writeJSON(rw, 200, e.CacheResults(project, intQ(r, "limit")))
	})
	read("GET /v1/artifacts", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		q := r.URL.Query()
		all := e.Artifacts(engine.ArtifactFilter{Project: q.Get("project"), Check: q.Get("check"), Limit: 0})
		out := []engine.ArtifactRecord{}
		for _, a := range all {
			if id.Can(a.ProjectID) {
				out = append(out, a)
			}
		}
		writeJSON(rw, 200, pageOf(out, 0, intQ(r, "limit")))
	})
	read("GET /v1/artifacts/{id}", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		d, err := e.Artifact(r.PathValue("id"))
		if err != nil {
			writeEngineErr(rw, err)
			return
		}
		if !id.Can(d.ProjectID) {
			s.deny(rw, r, id, "artifact belongs to a project this identity is not authorized for")
			return
		}
		writeJSON(rw, 200, d)
	})
	m.HandleFunc("POST /v1/artifacts/{id}/export", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		writeError(rw, 400, api.CodeInvalid, "remote mode: the client downloads and verifies the artifact itself (aheadloop artifacts export works the same)")
	}))
	admin("POST /v1/artifacts/prune", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in api.PruneBody
		if !decodeJSON(rw, r, &in) {
			return
		}
		out, err := e.PruneArtifacts(in.DryRun)
		reply(rw, 200, out, err)
	})
	admin("POST /v1/cache/prune", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in engine.PruneInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		out, err := e.PruneCaches(ctx, in)
		reply(rw, 200, out, err)
	})
	admin("POST /v1/shutdown", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		go s.Stop()
		writeJSON(rw, 202, map[string]any{"status": "stopping"})
	})
	read("GET /v1/events", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		q := r.URL.Query()
		limit := intQ(r, "limit")
		if limit <= 0 || limit > 5000 {
			limit = 200
		}
		sess, req, typ := q.Get("session"), q.Get("request"), q.Get("type")
		match := func(ev events.Event) bool {
			// Events without a project (infrastructure, storage, denials)
			// may name other projects' sessions or records: all-project
			// identities only.
			if ev.Project != "" && !id.Can(ev.Project) || ev.Project == "" && !id.All() {
				return false
			}
			return (sess == "" || ev.Session == sess) && (req == "" || ev.Request == req) && (typ == "" || ev.Type == typ || strings.HasPrefix(ev.Type, typ+"."))
		}
		if q.Has("after") {
			after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
			writeJSON(rw, 200, s.ev.After(after, limit, match))
			return
		}
		writeJSON(rw, 200, s.ev.Recent(limit, match))
	})

	// Distributed infrastructure
	read("GET /v1/workers", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		writeJSON(rw, 200, s.pool.WorkersFor(id.Can))
	})
	// Worker lifecycle: administrators only.
	for _, op := range []struct{ path, state string }{{"drain", stateDraining}, {"disable", stateDisabled}, {"enable", ""}} {
		admin("POST /v1/workers/{id}/"+op.path, func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
			var in struct {
				Reason string `json:"reason"`
			}
			if !decodeJSON(rw, r, &in) {
				return
			}
			reason := in.Reason
			if len(reason) > 200 {
				reason = reason[:200]
			}
			if reason == "" {
				reason = op.path + " by " + id.Name
			}
			out, err := s.pool.SetAdmin(r.PathValue("id"), op.state, reason)
			if err == nil {
				s.audit(id, "worker."+op.path, r.PathValue("id"), "worker/"+r.PathValue("id"), "allowed", reason, r.Header.Get(CorrelationHeader))
			}
			reply(rw, 200, out, err)
		})
	}
	read("GET /v1/workers/{id}", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		for _, w := range s.pool.WorkersFor(id.Can) {
			if w.ID == r.PathValue("id") {
				writeJSON(rw, 200, w)
				return
			}
		}
		writeError(rw, 404, api.CodeNotFound, "no such worker")
	})
	read("GET /v1/assignments", func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		writeJSON(rw, 200, s.pool.Assignments(intQ(r, "limit"), r.URL.Query().Get("state"), id.Can))
	})
}

// statusFor is /v1/status as an identity may see it: identities authorized
// for every project get the server's status; others get the server's
// version and configured bounds, with activity counted only for the
// projects they may read (no server path, no process id, no global
// counts).
func (s *Server) statusFor(id pki.Identity) engine.Status {
	st := s.eng.Status()
	if id.All() {
		return st
	}
	st.Home, st.PID, st.SchedulerNsAvg, st.ExecutorError = "", 0, 0, ""
	st.ActiveSessions, st.ActiveRequests, st.Running, st.Queued = 0, 0, 0, 0
	for _, x := range s.eng.Sessions(engine.SessionFilter{State: engine.SessionActive}) {
		if id.Can(x.ProjectID) {
			st.ActiveSessions++
		}
	}
	for _, x := range s.eng.Requests(engine.RequestFilter{}) {
		if x.State == engine.RequestActive && id.Can(x.ProjectID) {
			st.ActiveRequests++
		}
	}
	if v, err := s.eng.Scheduler(); err == nil {
		for _, q := range v.Queue {
			if id.Can(q.Project) {
				st.Queued++
			}
		}
		for _, a := range v.Active {
			if id.Can(a.Project) {
				st.Running++
			}
		}
	}
	return st
}

func filterDeps(e *engine.Engine, id pki.Identity, ds []engine.DependencyWait) []engine.DependencyWait {
	return slices.DeleteFunc(ds, func(d engine.DependencyWait) bool {
		s, err := e.Session(d.Session)
		return err != nil || !id.Can(s.ProjectID)
	})
}

func filterWaiters(e *engine.Engine, id pki.Identity, ws []engine.Waiter) []engine.Waiter {
	return slices.DeleteFunc(ws, func(w engine.Waiter) bool {
		s, err := e.Session(w.Session)
		return err != nil || !id.Can(s.ProjectID)
	})
}

func reply(rw http.ResponseWriter, code int, v any, err error) {
	if err != nil {
		writeEngineErr(rw, err)
		return
	}
	writeJSON(rw, code, v)
}

func intQ(r *http.Request, k string) int {
	v, _ := strconv.Atoi(r.URL.Query().Get(k))
	return v
}

func timeoutCtx(r *http.Request, seconds int) (context.Context, context.CancelFunc) {
	if seconds <= 0 {
		return context.WithCancel(r.Context())
	}
	return context.WithTimeout(r.Context(), time.Duration(seconds)*time.Second)
}

func pageOf[T any](xs []T, offset, limit int) []T {
	if offset > 0 {
		if offset >= len(xs) {
			return []T{}
		}
		xs = xs[offset:]
	}
	if limit > 0 && len(xs) > limit {
		xs = xs[:limit]
	}
	return xs
}
