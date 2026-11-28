package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/feedback"
	"github.com/mihnk/aheadloop/internal/integrations"
	"github.com/mihnk/aheadloop/internal/protocol"
)

// Input validation: identifiers are checked before they reach the daemon.
var (
	recordID  = regexp.MustCompile(`^[a-z]{2,5}_[0-9a-f]{8,64}$`)
	projectID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	checkName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	stateName = regexp.MustCompile(`^[a-z_]{0,32}$`)
	typeName  = regexp.MustCompile(`^[a-z_.]{0,64}$`)
)

const (
	maxPage        = 200
	defaultPage    = 50
	maxEvents      = 500
	logTailBytes   = 64 << 10
	detailRequests = 50
	detailEvents   = 200
)

func (s *Server) routes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/system", s.system)
	m.HandleFunc("GET /api/v1/projects", s.projects)
	m.HandleFunc("GET /api/v1/projects/{id}", s.project)
	m.HandleFunc("GET /api/v1/sessions", s.sessions)
	m.HandleFunc("GET /api/v1/sessions/{id}", s.session)
	m.HandleFunc("GET /api/v1/requests", s.requests)
	m.HandleFunc("GET /api/v1/requests/{id}", s.request)
	m.HandleFunc("GET /api/v1/requests/{id}/log", s.requestLog)
	m.HandleFunc("GET /api/v1/scheduler", s.scheduler)
	m.HandleFunc("GET /api/v1/analytics", s.analytics)
	m.HandleFunc("GET /api/v1/events", s.events)
	m.HandleFunc("GET /api/v1/integrations", s.integrations)
	m.HandleFunc("GET /api/v1/cache", s.cacheView)
	m.HandleFunc("GET /api/v1/artifacts", s.artifactsList)
	m.HandleFunc("GET /api/v1/artifacts/{id}", s.artifactDetail)
	m.HandleFunc("GET /api/v1/workers", s.workers)
	m.HandleFunc("GET /api/v1/assignments", s.assignments)
	m.HandleFunc("GET /api/v1/org", s.orgPassthrough("/v1/org"))
	m.HandleFunc("GET /api/v1/org/identities", s.orgPassthrough("/v1/org/identities"))
	m.HandleFunc("GET /api/v1/org/quotas", s.orgQuotas)
	m.HandleFunc("GET /api/v1/audit", s.audit)
	m.HandleFunc("GET /api/v1/stream", s.stream)
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		apiError(w, http.StatusNotFound, "not_found", "no such endpoint (the browser API is an explicit allowlist)")
	})
}

func (s *Server) up(r *http.Request, method, p string, in, out any) error {
	ctx, cancel := context.WithTimeout(r.Context(), upstreamWait)
	defer cancel()
	return s.o.Upstream.Do(ctx, method, p, in, out)
}

// upShared is for results shared through the TTL cache: they must not
// depend on (or be cancelled with) the browser request that computed them.
func (s *Server) upShared(method, p string, in, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), upstreamWait)
	defer cancel()
	return s.o.Upstream.Do(ctx, method, p, in, out)
}

// pageParams parses limit and offset (bounded).
func pageParams(q url.Values, def int) (limit, offset int, ok bool) {
	limit, offset = def, 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPage {
			return 0, 0, false
		}
		limit = n
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 1_000_000 {
			return 0, 0, false
		}
		offset = n
	}
	return limit, offset, true
}

type pageMeta struct {
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func window[T any](xs []T, limit, offset int) []T {
	if offset >= len(xs) {
		return []T{}
	}
	xs = xs[offset:]
	if len(xs) > limit {
		xs = xs[:limit]
	}
	return xs
}

// ---------- sanitising untrusted text ----------

func safe(s string) string { t, _ := feedback.Safe(s); return t }

// requestView strips or sanitises check output. Output is untrusted: it is
// redacted and stripped of control sequences; the UI renders it as text.
func requestView(r *engine.Request, tails bool) *engine.Request {
	for _, c := range r.Checks {
		c.Reason = safe(c.Reason)
		if tails {
			c.Tail = safe(c.Tail)
		} else {
			c.Tail = ""
		}
	}
	return r
}

// ---------- system ----------

type systemView struct {
	UI struct {
		Version   string    `json:"version"`
		API       int       `json:"api"`
		StartedAt time.Time `json:"started_at"`
		Mode      string    `json:"mode"` // live (the browser API only serves engine data)
	} `json:"ui"`
	Daemon struct {
		State  string         `json:"state"` // running | not_running | unreachable
		Error  string         `json:"error,omitempty"`
		Status *engine.Status `json:"status,omitempty"`
	} `json:"daemon"`
	Docker struct {
		State   string `json:"state"` // available | unavailable
		Version string `json:"version,omitempty"`
		Error   string `json:"error,omitempty"`
	} `json:"docker"`
	Host struct {
		OS   string `json:"os"`
		Arch string `json:"arch"`
	} `json:"host"`
	Binary string `json:"binary"`
	// Remote: connection to the central server in remote mode.
	Remote *remoteView `json:"remote,omitempty"`
}

type remoteView struct {
	Server   string           `json:"server"`
	State    string           `json:"state"` // connected | unreachable | refused
	Error    string           `json:"error,omitempty"`
	Identity *protocol.WhoAmI `json:"identity,omitempty"`
}

func (s *Server) system(w http.ResponseWriter, r *http.Request) {
	var v systemView
	v.UI.Version, v.UI.API, v.UI.StartedAt, v.UI.Mode = s.o.Version, APIVersion, s.started, "live"
	v.Host.OS, v.Host.Arch, v.Binary = runtime.GOOS, runtime.GOARCH, s.o.Binary
	if s.o.Remote != "" {
		rv := &remoteView{Server: s.o.Remote}
		var who protocol.WhoAmI
		switch err := s.up(r, "GET", "/v1/whoami", nil, &who); {
		case err == nil:
			rv.State, rv.Identity = "connected", &who
		case errors.Is(err, api.ErrUnavailable):
			rv.State, rv.Error = "unreachable", err.Error()
		default:
			rv.State, rv.Error = "refused", err.Error()
		}
		v.Remote = rv
	}
	var st engine.Status
	switch err := s.up(r, "GET", "/v1/status", nil, &st); {
	case err == nil:
		v.Daemon.State, v.Daemon.Status = "running", &st
	case errors.Is(err, api.ErrUnavailable):
		v.Daemon.State, v.Daemon.Error = "not_running", "start it with: aheadloop daemon start"
	default:
		v.Daemon.State, v.Daemon.Error = "unreachable", err.Error()
	}
	ver, err := cached(s.cache, "docker", 30*time.Second, func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		return s.o.Docker(ctx)
	})
	if err != nil {
		v.Docker.State, v.Docker.Error = "unavailable", err.Error()
	} else {
		v.Docker.State, v.Docker.Version = "available", ver
	}
	s.reply(w, v, nil)
}

func dockerVersion(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").Output()
	if err != nil {
		return "", errString("docker is not available (install or start Docker Desktop / Docker Engine)")
	}
	return strings.TrimSpace(string(out)), nil
}

type errString string

func (e errString) Error() string { return string(e) }

// ---------- projects and policies ----------

func (s *Server) projects(w http.ResponseWriter, r *http.Request) {
	var ps []engine.ProjectView
	if err := s.up(r, "GET", "/v1/projects", nil, &ps); err != nil {
		upstreamError(w, err)
		return
	}
	if ps == nil {
		ps = []engine.ProjectView{}
	}
	s.reply(w, ps, pageMeta{Total: len(ps), Limit: len(ps)})
}

type projectView struct {
	Project *engine.ProjectDetail `json:"project"`
	// Workspace is the most recently used workspace of the project; Pending
	// compares its aheadloop.json with the approved revision.
	Workspace    string               `json:"workspace,omitempty"`
	Pending      *engine.PolicyStatus `json:"pending,omitempty"`
	PendingError string               `json:"pending_error,omitempty"`
}

func (s *Server) project(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !projectID.MatchString(id) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid project id")
		return
	}
	var v projectView
	if err := s.up(r, "GET", "/v1/projects/"+url.PathEscape(id), nil, &v.Project); err != nil {
		upstreamError(w, err)
		return
	}
	if len(v.Project.Workspaces) > 0 {
		v.Workspace = v.Project.Workspaces[0]
		var st engine.PolicyStatus
		if err := s.up(r, "POST", "/v1/policy", engine.PolicyInput{Workspace: v.Workspace}, &st); err != nil {
			v.PendingError = "the workspace could not be read: " + err.Error()
		} else if st.ProjectID != id {
			v.PendingError = "the workspace's aheadloop.json now names another project (" + st.ProjectID + ")"
		} else {
			st.History = nil // already in project
			v.Pending = &st
		}
	}
	s.reply(w, v, nil)
}

// ---------- sessions ----------

// sessionItem is a session with its current activity (engine.SessionItem:
// built by the daemon in one pass).
type sessionItem = engine.SessionItem

// sessionItems fetches one page of session items in a single daemon call.
func (s *Server) sessionItems(r *http.Request, f engine.SessionFilter, project string) (engine.SessionPage, error) {
	var pg engine.SessionPage
	err := s.up(r, "GET", "/v1/session-items"+api.Query("id", f.ID, "state", f.State, "provider", f.Provider, "project", project,
		"limit", strconv.Itoa(f.Limit), "offset", strconv.Itoa(f.Offset)), nil, &pg)
	for _, it := range pg.Items {
		if it.LastRequest != nil {
			requestView(it.LastRequest, false)
		}
	}
	return pg, err
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, ok := pageParams(q, defaultPage)
	state, provider, project := q.Get("state"), q.Get("provider"), q.Get("project")
	if !ok || !stateName.MatchString(state) || !stateName.MatchString(strings.ReplaceAll(provider, "-", "_")) || (project != "" && !projectID.MatchString(project)) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid query")
		return
	}
	pg, err := s.sessionItems(r, engine.SessionFilter{State: state, Provider: provider, Limit: limit, Offset: offset}, project)
	if err != nil {
		upstreamError(w, err)
		return
	}
	if pg.Items == nil {
		pg.Items = []sessionItem{}
	}
	s.reply(w, pg.Items, pageMeta{Total: pg.Total, Limit: limit, Offset: offset})
}

type sessionDetail struct {
	sessionItem
	Requests      []*engine.Request  `json:"requests"`
	RequestsTotal int                `json:"requests_total"`
	GateNow       *engine.GateResult `json:"gate_now,omitempty"`
	GateNowError  string             `json:"gate_now_error,omitempty"`
	Events        []events.Event     `json:"events"`
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !recordID.MatchString(id) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid session id")
		return
	}
	pg, err := s.sessionItems(r, engine.SessionFilter{ID: id, Limit: 1}, "")
	if err != nil {
		upstreamError(w, err)
		return
	}
	if len(pg.Items) == 0 {
		apiError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	d := sessionDetail{sessionItem: pg.Items[0]}
	x := pg.Items[0].Session
	var reqs []*engine.Request
	if err := s.up(r, "GET", "/v1/requests"+api.Query("session", id), nil, &reqs); err != nil {
		upstreamError(w, err)
		return
	}
	d.RequestsTotal = len(reqs)
	for _, q := range window(reqs, detailRequests, 0) {
		d.Requests = append(d.Requests, requestView(q, false))
	}
	if d.Requests == nil {
		d.Requests = []*engine.Request{}
	}
	if x.State == engine.SessionActive {
		// The gate for the workspace as it is now, from a stat-validated
		// observation: files whose size, mode and modification time
		// are unchanged are not re-read on every refresh. It is labelled as
		// an observation (mode "observed"), never as the authoritative gate,
		// and is quiet: looking at it never emits an event.
		g, err := cached(s.cache, "gate/"+id, 2*time.Second, func() (*engine.GateResult, error) {
			var g engine.GateResult
			err := s.upShared("POST", "/v1/gate", api.GateBody{Session: id, Quiet: true, Observe: true}, &g)
			return &g, err
		})
		if err != nil {
			d.GateNowError = gateError(err)
		} else {
			d.GateNow = g
		}
	}
	var evs []events.Event
	if err := s.up(r, "GET", "/v1/events"+api.Query("session", id, "limit", strconv.Itoa(detailEvents)), nil, &evs); err == nil {
		d.Events = evs
	}
	if d.Events == nil {
		d.Events = []events.Event{}
	}
	s.reply(w, d, nil)
}

func gateError(err error) string {
	if ae, ok := err.(*api.Error); ok {
		return ae.Message
	}
	return err.Error()
}

// ---------- requests ----------

func (s *Server) requests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, ok := pageParams(q, defaultPage)
	session, state := q.Get("session"), q.Get("state")
	if !ok || (session != "" && !recordID.MatchString(session)) || !stateName.MatchString(state) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid query")
		return
	}
	var all []*engine.Request
	if err := s.up(r, "GET", "/v1/requests"+api.Query("session", session, "state", state), nil, &all); err != nil {
		upstreamError(w, err)
		return
	}
	page := window(all, limit, offset)
	for _, x := range page {
		requestView(x, false)
	}
	s.reply(w, page, pageMeta{Total: len(all), Limit: limit, Offset: offset})
}

type requestDetail struct {
	Request   *engine.Request    `json:"request"`
	Gate      *engine.GateResult `json:"gate,omitempty"` // the gate for this request (mode "request")
	GateError string             `json:"gate_error,omitempty"`
	Events    []events.Event     `json:"events"`
}

func (s *Server) request(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !recordID.MatchString(id) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid request id")
		return
	}
	var d requestDetail
	if err := s.up(r, "GET", "/v1/requests/"+id, nil, &d.Request); err != nil {
		upstreamError(w, err)
		return
	}
	requestView(d.Request, true)
	var g engine.GateResult
	if err := s.up(r, "POST", "/v1/gate", api.GateBody{Request: id, Quiet: true}, &g); err != nil {
		d.GateError = gateError(err)
	} else {
		d.Gate = &g
	}
	s.up(r, "GET", "/v1/events"+api.Query("request", id, "limit", strconv.Itoa(detailEvents)), nil, &d.Events)
	if d.Events == nil {
		d.Events = []events.Event{}
	}
	s.reply(w, d, nil)
}

type logView struct {
	Request    string `json:"request"`
	Check      string `json:"check"`
	Text       string `json:"text"` // untrusted, redacted; render as text
	Truncated  bool   `json:"truncated"`
	Redactions int    `json:"redactions"`
}

func (s *Server) requestLog(w http.ResponseWriter, r *http.Request) {
	id, check := r.PathValue("id"), r.URL.Query().Get("check")
	if !recordID.MatchString(id) || !checkName.MatchString(check) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid request id or check")
		return
	}
	var raw string
	if err := s.up(r, "GET", "/v1/requests/"+id+"/logs"+api.Query("check", check, "tail_bytes", strconv.Itoa(logTailBytes+1)), nil, &raw); err != nil {
		upstreamError(w, err)
		return
	}
	v := logView{Request: id, Check: check}
	if len(raw) > logTailBytes {
		raw, v.Truncated = raw[len(raw)-logTailBytes:], true
		if i := strings.IndexByte(raw, '\n'); i >= 0 && i < 1024 {
			raw = raw[i+1:] // start at a line boundary
		}
	}
	v.Text, v.Redactions = feedback.Safe(raw)
	s.reply(w, v, nil)
}

// ---------- scheduler, analytics, events ----------

func (s *Server) scheduler(w http.ResponseWriter, r *http.Request) {
	var v engine.SchedulerView
	if err := s.up(r, "GET", "/v1/scheduler", nil, &v); err != nil {
		upstreamError(w, err)
		return
	}
	s.reply(w, v, nil)
}

func (s *Server) analytics(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project") // project-scoped analytics
	team := r.URL.Query().Get("team")       // team-scoped analytics
	if project != "" && !projectID.MatchString(project) || team != "" && !projectID.MatchString(team) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid project or team")
		return
	}
	var v engine.Analytics
	if err := s.up(r, "GET", "/v1/analytics"+api.Query("project", project, "team", team), nil, &v); err != nil {
		upstreamError(w, err)
		return
	}
	s.reply(w, v, nil)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 100
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxEvents {
			apiError(w, http.StatusBadRequest, "bad_request", "limit must be 1..500")
			return
		}
		limit = n
	}
	session, request, typ, after := q.Get("session"), q.Get("request"), q.Get("type"), q.Get("after")
	if (session != "" && !recordID.MatchString(session)) || (request != "" && !recordID.MatchString(request)) || !typeName.MatchString(typ) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid query")
		return
	}
	if after != "" {
		if n, err := strconv.ParseInt(after, 10, 64); err != nil || n < 0 {
			apiError(w, http.StatusBadRequest, "bad_request", "after must be a sequence number")
			return
		}
		var p events.Page
		if err := s.up(r, "GET", "/v1/events"+api.Query("session", session, "request", request, "type", typ, "after", after, "limit", strconv.Itoa(limit)), nil, &p); err != nil {
			upstreamError(w, err)
			return
		}
		s.reply(w, p.Events, map[string]any{"next": p.Next, "gap": p.Gap})
		return
	}
	var evs []events.Event
	if err := s.up(r, "GET", "/v1/events"+api.Query("session", session, "request", request, "type", typ, "limit", strconv.Itoa(limit)), nil, &evs); err != nil {
		upstreamError(w, err)
		return
	}
	if evs == nil {
		evs = []events.Event{}
	}
	var next int64
	if len(evs) > 0 {
		next = evs[len(evs)-1].Seq
	}
	s.reply(w, evs, map[string]any{"next": next})
}

// ---------- caches (read-only) ----------

type cacheView struct {
	Storage *engine.CacheStorage `json:"storage"`
	Results []engine.ResultEntry `json:"results"`
}

// cacheView reports cache storage and entries. Measuring walks cache
// directories, so it is cached for 30 s; pruning is a CLI action.
func (s *Server) cacheView(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	if project != "" && !projectID.MatchString(project) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid project")
		return
	}
	st, err := cached(s.cache, "cache/storage", 30*time.Second, func() (*engine.CacheStorage, error) {
		var st engine.CacheStorage
		err := s.upShared("GET", "/v1/cache", nil, &st)
		return &st, err
	})
	if err != nil {
		upstreamError(w, err)
		return
	}
	var v cacheView
	v.Storage = st
	if err := s.up(r, "GET", "/v1/cache/results"+api.Query("project", project, "limit", "100"), nil, &v.Results); err != nil {
		upstreamError(w, err)
		return
	}
	if v.Results == nil {
		v.Results = []engine.ResultEntry{}
	}
	s.reply(w, v, nil)
}

// ---------- artifacts (read-only: export and prune are CLI actions) ----------

func (s *Server) artifactsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _, ok := pageParams(q, defaultPage)
	project, check := q.Get("project"), q.Get("check")
	if !ok || (project != "" && !projectID.MatchString(project)) || (check != "" && !checkName.MatchString(check)) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid query")
		return
	}
	var as []engine.ArtifactRecord
	if err := s.up(r, "GET", "/v1/artifacts"+api.Query("project", project, "check", check, "limit", strconv.Itoa(limit)), nil, &as); err != nil {
		upstreamError(w, err)
		return
	}
	if as == nil {
		as = []engine.ArtifactRecord{}
	}
	s.reply(w, as, pageMeta{Total: len(as), Limit: limit})
}

func (s *Server) artifactDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !recordID.MatchString(id) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid artifact id")
		return
	}
	var d engine.ArtifactDetail
	if err := s.up(r, "GET", "/v1/artifacts/"+id, nil, &d); err != nil {
		upstreamError(w, err)
		return
	}
	s.reply(w, d, nil)
}

// ---------- integrations ----------

type providerRuntime struct {
	Sessions int       `json:"sessions"`
	Active   int       `json:"active"`
	LastSeen time.Time `json:"last_seen,omitzero"`
}

type integrationsView struct {
	Report any `json:"report"`
	// Runtime is what the daemon actually observed: sessions created by
	// hooks of each provider (installed configuration alone is not activity).
	Runtime map[string]providerRuntime `json:"runtime"`
}

func (s *Server) integrations(w http.ResponseWriter, r *http.Request) {
	var ps []engine.ProjectView
	if err := s.up(r, "GET", "/v1/projects", nil, &ps); err != nil {
		upstreamError(w, err)
		return
	}
	var ws []string
	for _, p := range ps {
		for i, x := range p.Workspaces {
			if i == 5 || len(ws) >= 20 {
				break
			}
			ws = append(ws, x)
		}
	}
	var ss []*engine.Session
	if err := s.up(r, "GET", "/v1/sessions", nil, &ss); err != nil {
		upstreamError(w, err)
		return
	}
	v := integrationsView{Runtime: map[string]providerRuntime{}}
	for _, p := range []string{integrations.ClaudeCode, integrations.Codex} {
		v.Runtime[p] = providerRuntime{}
	}
	for _, x := range ss {
		if x.Provider == "" {
			continue
		}
		rt := v.Runtime[x.Provider]
		rt.Sessions++
		if x.State == engine.SessionActive {
			rt.Active++
		}
		at := x.CreatedAt
		if x.EndedAt.After(at) {
			at = x.EndedAt
		}
		if at.After(rt.LastSeen) {
			rt.LastSeen = at
		}
		v.Runtime[x.Provider] = rt
	}
	key := "integrations/" + strings.Join(ws, "\x00")
	v.Report, _ = cached(s.cache, key, 15*time.Second, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return s.o.Integrations(ctx, ws), nil
	})
	s.reply(w, v, nil)
}

type integrationReport struct {
	Providers []providerReport `json:"providers"`
}

type providerReport struct {
	Provider   string                 `json:"provider"`
	Detected   integrations.Detected  `json:"detected"`
	Workspaces []workspaceIntegration `json:"workspaces"`
}

type workspaceIntegration struct {
	Workspace string                    `json:"workspace"`
	Status    []integrations.HookStatus `json:"status"`
}

// integrationsReport inspects installed configuration per workspace and
// the provider CLIs on this machine (read-only).
func integrationsReport(_ context.Context, workspaces []string) any {
	var rep integrationReport
	for _, p := range []string{integrations.ClaudeCode, integrations.Codex, integrations.Generic} {
		pr := providerReport{Provider: p, Workspaces: []workspaceIntegration{}}
		if p != integrations.Generic {
			pr.Detected = integrations.Detect(p)
		} else {
			pr.Detected = integrations.Detected{Provider: p}
		}
		for _, ws := range workspaces {
			wi := workspaceIntegration{Workspace: ws}
			scopes := []string{""}
			if p == integrations.ClaudeCode {
				scopes = []string{"local", "project"}
			}
			for _, sc := range scopes {
				wi.Status = append(wi.Status, integrations.Status(p, integrations.InstallOptions{Root: ws, Scope: sc}))
			}
			pr.Workspaces = append(pr.Workspaces, wi)
		}
		rep.Providers = append(rep.Providers, pr)
	}
	return rep
}

// ---------- small TTL cache ----------

type cache struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]cacheEntry
}

type cacheEntry struct {
	v   any
	err error
	exp time.Time
}

func newCache(now func() time.Time) *cache { return &cache{now: now, m: map[string]cacheEntry{}} }

const maxCacheEntries = 256

// cached returns a value computed at most once per ttl (errors included,
// so a slow failing probe is not repeated on every request).
func cached[T any](c *cache, key string, ttl time.Duration, f func() (T, error)) (T, error) {
	c.mu.Lock()
	if e, ok := c.m[key]; ok && c.now().Before(e.exp) {
		c.mu.Unlock()
		v, _ := e.v.(T)
		return v, e.err
	}
	c.mu.Unlock()
	v, err := f()
	if errors.Is(err, context.Canceled) {
		return v, err // never cache a cancellation
	}
	c.mu.Lock()
	if len(c.m) >= maxCacheEntries {
		for k, e := range c.m {
			if !c.now().Before(e.exp) {
				delete(c.m, k)
			}
		}
		if len(c.m) >= maxCacheEntries {
			c.m = map[string]cacheEntry{}
		}
	}
	c.m[key] = cacheEntry{v: v, err: err, exp: c.now().Add(ttl)}
	c.mu.Unlock()
	return v, err
}

// ---------- distributed infrastructure ----------

// workers lists the central server's registered workers (remote mode). In
// standalone mode there are none: the daemon executes locally.
func (s *Server) workers(w http.ResponseWriter, r *http.Request) {
	if s.o.Remote == "" {
		s.reply(w, []protocol.WorkerInfo{}, map[string]string{"mode": "standalone"})
		return
	}
	var ws []protocol.WorkerInfo
	if err := s.up(r, "GET", "/v1/workers", nil, &ws); err != nil {
		upstreamError(w, err)
		return
	}
	if ws == nil {
		ws = []protocol.WorkerInfo{}
	}
	s.reply(w, ws, map[string]string{"mode": "remote", "server": s.o.Remote})
}

var assignmentState = regexp.MustCompile(`^(active|queued|assigned|accepted|running|completed|failed|cancelled|superseded|interrupted|lost)?$`)

// assignments lists remote execution assignments the identity may see.
func (s *Server) assignments(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _, ok := pageParams(q, defaultPage)
	if !ok || !assignmentState.MatchString(q.Get("state")) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid query")
		return
	}
	if s.o.Remote == "" {
		s.reply(w, []protocol.AssignmentInfo{}, map[string]string{"mode": "standalone"})
		return
	}
	var as []protocol.AssignmentInfo
	if err := s.up(r, "GET", "/v1/assignments"+api.Query("state", q.Get("state"), "limit", strconv.Itoa(limit)), nil, &as); err != nil {
		upstreamError(w, err)
		return
	}
	if as == nil {
		as = []protocol.AssignmentInfo{}
	}
	s.reply(w, as, map[string]string{"mode": "remote"})
}

// ---------- organization (read-only) ----------

// orgPassthrough serves a read-only organization view of the central
// server (the server filters it to what this identity may see). Standalone
// mode has no organization.
func (s *Server) orgPassthrough(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.o.Remote == "" {
			s.reply(w, nil, map[string]string{"mode": "standalone", "note": "standalone mode has one implicit local owner: organizations, teams, quotas and pools exist on a central server"})
			return
		}
		var raw json.RawMessage
		if err := s.up(r, "GET", path, nil, &raw); err != nil {
			upstreamError(w, err)
			return
		}
		s.reply(w, raw, map[string]string{"mode": "remote", "server": s.o.Remote})
	}
}

var scopeRE = regexp.MustCompile(`^(org|(team|project|developer|worker)/[a-z0-9][a-z0-9._:-]{0,63})?$`)

func (s *Server) orgQuotas(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	if !scopeRE.MatchString(scope) {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid scope")
		return
	}
	s.orgPassthrough("/v1/org/quotas"+api.Query("scope", scope))(w, r)
}

func (s *Server) audit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 200
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			apiError(w, http.StatusBadRequest, "bad_request", "limit must be 1..1000")
			return
		}
		limit = n
	}
	if !scopeRE.MatchString(q.Get("scope")) || (q.Get("verify") != "" && q.Get("verify") != "1") {
		apiError(w, http.StatusBadRequest, "bad_request", "invalid query")
		return
	}
	s.orgPassthrough("/v1/audit"+api.Query("limit", strconv.Itoa(limit), "scope", q.Get("scope"), "verify", q.Get("verify")))(w, r)
}
