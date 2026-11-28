package server

// Organization administration API. Reads are filtered to what the
// caller may see; changes are authorized server-side, committed together
// with their audit record, and denied attempts are audited.

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/storage"
)

// CorrelationHeader carries a caller-chosen correlation identity into audit
// records (one is generated when absent and returned).
const CorrelationHeader = "Aheadloop-Correlation"

// ---------- views ----------

type MemberView struct {
	Identity string `json:"identity"`
	Kind     string `json:"kind"`
	Role     string `json:"role"` // member | admin
}

type TeamView struct {
	Name     string       `json:"name"`
	Weight   float64      `json:"weight"`
	Members  []MemberView `json:"members"`
	Projects []string     `json:"projects"`
}

type ProjectView struct {
	ID       string `json:"id"`
	Team     string `json:"team"`
	Pool     string `json:"pool,omitempty"`
	Fallback string `json:"fallback,omitempty"`
}

type PoolCapacity struct {
	Workers    int      `json:"workers"`
	Healthy    int      `json:"healthy"`
	Slots      int      `json:"slots"`
	UsedSlots  int      `json:"used_slots"`
	CPUs       float64  `json:"cpus"`
	UsedCPUs   float64  `json:"used_cpus"`
	MemoryMB   int      `json:"memory_mb"`
	UsedMemory int      `json:"used_memory_mb"`
	Platforms  []string `json:"platforms"`
	Builders   int      `json:"builders"`
}

type PoolView struct {
	Name       string       `json:"name"`
	Restricted bool         `json:"restricted"`
	Workers    []string     `json:"workers"`
	Teams      []string     `json:"teams,omitempty"`
	Projects   []string     `json:"projects,omitempty"`
	Capacity   PoolCapacity `json:"capacity"`
}

type IdentityView struct {
	Name     string            `json:"name"`
	Role     string            `json:"role"`
	Kind     string            `json:"kind"` // human | service | worker
	Teams    map[string]string `json:"teams,omitempty"`
	Projects []string          `json:"projects,omitempty"` // effective (credential and teams)
	Active   bool              `json:"active"`
	NotAfter time.Time         `json:"not_after"`
}

type OrgView struct {
	Name     string        `json:"name"`
	Revision int64         `json:"revision"`
	Teams    []TeamView    `json:"teams"`
	Projects []ProjectView `json:"projects"`
	Pools    []PoolView    `json:"pools"`
	You      IdentityView  `json:"you"`
	OrgAdmin bool          `json:"org_admin"`
	// Scope: "all" for organization administrators, "member" otherwise
	// (only the caller's teams, projects and the pools they may use).
	Scope string `json:"scope"`
}

type QuotaView struct {
	Scope      string            `json:"scope"`
	Limits     engine.Quota      `json:"limits"`  // hard limits (0: none)
	Running    engine.ScopeUsage `json:"running"` // reservations of running executions (measured)
	Sessions   int               `json:"sessions"`
	Pending    int               `json:"pending_requests"`
	Queued     int               `json:"queued_executions"`
	Rejections map[string]int64  `json:"rejections,omitempty"` // since server start
	// Storage: logical bytes owned by the scope's projects (org,
	// team and project scopes; measured now).
	Storage *StorageUse `json:"storage,omitempty"`
}

type AuditPage struct {
	Records  []AuditRecord `json:"records"`
	Verified *bool         `json:"chain_verified,omitempty"`
	Problem  string        `json:"chain_problem,omitempty"`
	Retained int           `json:"retained"`
	Note     string        `json:"note"`
}

// Request bodies.
type TeamInput struct {
	Name   string  `json:"name"`
	Weight float64 `json:"weight,omitempty"`
}
type MemberInput struct {
	Identity string `json:"identity"`
	Role     string `json:"role,omitempty"`
}
type ProjectTeamInput struct {
	Team string `json:"team"`
}
type ProjectPoolInput struct {
	Pool     string `json:"pool"`
	Fallback string `json:"fallback,omitempty"`
}
type IdentityKindInput struct {
	Kind string `json:"kind"`
}
type QuotaInput struct {
	Scope string       `json:"scope"`
	Quota engine.Quota `json:"quota"`
}
type PoolInput struct {
	Name     string   `json:"name"`
	Teams    []string `json:"teams,omitempty"`
	Projects []string `json:"projects,omitempty"`
}
type PoolWorkerInput struct {
	Worker string `json:"worker"`
	Remove bool   `json:"remove,omitempty"`
}

// ---------- routes ----------

func (s *Server) orgRoutes(m *http.ServeMux) {
	o := s.org
	corr := func(rw http.ResponseWriter, r *http.Request) string {
		c := r.Header.Get(CorrelationHeader)
		if c == "" || len(c) > 64 {
			c = ""
		}
		if c == "" {
			c = "cor-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		}
		rw.Header().Set(CorrelationHeader, c)
		return c
	}
	clients := func(id pki.Identity) bool { return id.Role != pki.RoleWorker }
	// deny refuses and audits an administrative attempt.
	deny := func(rw http.ResponseWriter, r *http.Request, id pki.Identity, action, target, scope, why string) {
		o.recordDenied(id, action, target, scope, why, corr(rw, r))
		s.deny(rw, r, id, why)
	}
	fail := func(rw http.ResponseWriter, err error) {
		switch {
		case errors.Is(err, errOrgConflict):
			writeError(rw, 409, "conflict", err.Error())
		case errors.Is(err, engine.ErrStorage):
			writeError(rw, 503, api.CodeStorage, err.Error())
		case err != nil:
			writeError(rw, 400, api.CodeInvalid, err.Error())
		}
	}
	// after a change that can remove access: end the sessions that lost it.
	enforce := func(c string) { s.enforceAccess(c) }

	m.HandleFunc("GET /v1/org", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if !clients(id) {
			s.deny(rw, r, id, "workers cannot read the organization")
			return
		}
		writeJSON(rw, 200, s.orgView(id))
	}))
	m.HandleFunc("POST /v1/org/teams", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in TeamInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if !orgAdmin(id) {
			deny(rw, r, id, "team.create", in.Name, "org", "creating teams needs an organization administrator")
			return
		}
		err := o.change(id, "team.create", in.Name, "team/"+in.Name, fmt.Sprintf("weight %g", in.Weight), corr(rw, r), func(d *Org) error {
			if !orgNameRE.MatchString(in.Name) || in.Name == unassigned {
				return fmt.Errorf("invalid team name %q", in.Name)
			}
			if d.Teams[in.Name] != nil {
				return fmt.Errorf("%w: team %s exists", errOrgConflict, in.Name)
			}
			w := in.Weight
			if w <= 0 {
				w = 1
			}
			d.Teams[in.Name] = &Team{Name: in.Name, Weight: w, CreatedAt: time.Now().UTC()}
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		writeJSON(rw, 201, s.orgView(id))
	}))
	m.HandleFunc("PATCH /v1/org/teams/{team}", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		t := r.PathValue("team")
		var in TeamInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if !orgAdmin(id) { // a weight is a resource share: organization administrators only
			deny(rw, r, id, "team.weight", t, "team/"+t, "changing a team's weight needs an organization administrator")
			return
		}
		err := o.change(id, "team.weight", t, "team/"+t, fmt.Sprintf("weight %g", in.Weight), corr(rw, r), func(d *Org) error {
			tm := d.Teams[t]
			if tm == nil {
				return fmt.Errorf("no team %s", t)
			}
			if in.Weight <= 0 || in.Weight > 1000 {
				return errors.New("weight must be in (0, 1000]")
			}
			tm.Weight = in.Weight
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		writeJSON(rw, 200, s.orgView(id))
	}))
	m.HandleFunc("DELETE /v1/org/teams/{team}", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		t := r.PathValue("team")
		if !orgAdmin(id) {
			deny(rw, r, id, "team.delete", t, "team/"+t, "deleting teams needs an organization administrator")
			return
		}
		if r.URL.Query().Get("confirm") != t {
			writeError(rw, 400, api.CodeInvalid, "confirm the deletion with ?confirm="+t)
			return
		}
		c := corr(rw, r)
		err := o.change(id, "team.delete", t, "team/"+t, "memberships removed; verification history is kept", c, func(d *Org) error {
			if d.Teams[t] == nil {
				return fmt.Errorf("no team %s", t)
			}
			for p, info := range d.Projects {
				if info.Team == t {
					return fmt.Errorf("%w: team %s still owns project %s (assign it to another team first)", errOrgConflict, t, p)
				}
			}
			delete(d.Teams, t)
			for _, mem := range d.Members {
				delete(mem.Teams, t)
			}
			delete(d.Quotas, "team/"+t)
			for _, p := range d.Pools {
				p.Teams = slices.DeleteFunc(p.Teams, func(x string) bool { return x == t })
			}
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		enforce(c)
		writeJSON(rw, 200, s.orgView(id))
	}))
	m.HandleFunc("POST /v1/org/teams/{team}/members", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		t := r.PathValue("team")
		var in MemberInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if in.Role == "" {
			in.Role = RoleMember
		}
		// Team administrators add members; only organization
		// administrators make team administrators.
		if !o.teamAdmin(id, t) || (in.Role == RoleTeamAdmin && !orgAdmin(id)) {
			deny(rw, r, id, "member.add", in.Identity, "team/"+t, "adding this member needs a team administrator (team administrators: an organization administrator)")
			return
		}
		// Re-adding changes the role: only organization administrators
		// change (demote) a team administrator, as they alone remove one.
		if mem := o.snapshot().Members[in.Identity]; mem != nil && mem.Teams[t] == RoleTeamAdmin && in.Role != RoleTeamAdmin && !orgAdmin(id) {
			deny(rw, r, id, "member.add", in.Identity, "team/"+t, "only organization administrators change a team administrator's role")
			return
		}
		known := s.identityKind(in.Identity)
		if known == pki.RoleCI {
			// Team projects never widen a CI credential: it acts only for the
			// one project it was issued for.
			deny(rw, r, id, "member.add", in.Identity, "team/"+t, "CI credentials cannot be team members (a CI credential acts only for the project it was issued for)")
			return
		}
		err := o.change(id, "member.add", in.Identity, "team/"+t, "role "+in.Role, corr(rw, r), func(d *Org) error {
			if d.Teams[t] == nil {
				return fmt.Errorf("no team %s", t)
			}
			if in.Role != RoleMember && in.Role != RoleTeamAdmin {
				return fmt.Errorf("role must be %s or %s", RoleMember, RoleTeamAdmin)
			}
			if known == "" {
				return fmt.Errorf("no client credential named %s is registered", in.Identity)
			}
			mem := d.Members[in.Identity]
			if mem == nil {
				mem = &Member{Kind: KindHuman, Teams: map[string]string{}}
				d.Members[in.Identity] = mem
			}
			if mem.Teams[t] == RoleTeamAdmin && in.Role != RoleTeamAdmin && !orgAdmin(id) {
				return errors.New("only organization administrators change a team administrator's role")
			}
			mem.Teams[t] = in.Role
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		writeJSON(rw, 200, s.orgView(id))
	}))
	m.HandleFunc("DELETE /v1/org/teams/{team}/members/{identity}", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		t, who := r.PathValue("team"), r.PathValue("identity")
		if !o.teamAdmin(id, t) {
			deny(rw, r, id, "member.remove", who, "team/"+t, "removing members needs a team administrator")
			return
		}
		c := corr(rw, r)
		err := o.change(id, "member.remove", who, "team/"+t, "verification history is kept", c, func(d *Org) error {
			mem := d.Members[who]
			if mem == nil || mem.Teams[t] == "" {
				return fmt.Errorf("%s is not a member of %s", who, t)
			}
			if mem.Teams[t] == RoleTeamAdmin && !orgAdmin(id) {
				return errors.New("only organization administrators remove team administrators")
			}
			delete(mem.Teams, t)
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		enforce(c)
		writeJSON(rw, 200, s.orgView(id))
	}))
	m.HandleFunc("POST /v1/org/projects/{project}/team", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		p := r.PathValue("project")
		var in ProjectTeamInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if !orgAdmin(id) {
			deny(rw, r, id, "project.assign_team", p, "project/"+p, "assigning projects needs an organization administrator")
			return
		}
		c := corr(rw, r)
		err := o.change(id, "project.assign_team", p, "project/"+p, "team "+in.Team, c, func(d *Org) error {
			if !config.ValidProjectID(p) {
				return fmt.Errorf("invalid project %q", p)
			}
			if d.Teams[in.Team] == nil {
				return fmt.Errorf("no team %s", in.Team)
			}
			info := d.Projects[p]
			if info == nil {
				info = &ProjectInfo{}
				d.Projects[p] = info
			}
			info.Team = in.Team
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		enforce(c)
		writeJSON(rw, 200, s.orgView(id))
	}))
	m.HandleFunc("POST /v1/org/projects/{project}/pool", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		p := r.PathValue("project")
		var in ProjectPoolInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if !orgAdmin(id) {
			deny(rw, r, id, "project.pool", p, "project/"+p, "pinning projects to pools needs an organization administrator")
			return
		}
		err := o.change(id, "project.pool", p, "project/"+p, fmt.Sprintf("pool %q fallback %q", in.Pool, in.Fallback), corr(rw, r), func(d *Org) error {
			if !config.ValidProjectID(p) {
				return fmt.Errorf("invalid project %q", p)
			}
			if in.Pool != "" && in.Pool != sharedPool && d.Pools[in.Pool] == nil {
				return fmt.Errorf("no pool %s", in.Pool)
			}
			if in.Fallback != "" && in.Fallback != sharedPool {
				return errors.New(`fallback must be "" (none) or "shared"`)
			}
			info := d.Projects[p]
			if info == nil {
				info = &ProjectInfo{}
				d.Projects[p] = info
			}
			info.Pool, info.Fallback = in.Pool, in.Fallback
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		s.pool.notifyPlacement()
		writeJSON(rw, 200, s.orgView(id))
	}))
	m.HandleFunc("GET /v1/org/identities", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if !clients(id) {
			s.deny(rw, r, id, "workers cannot list identities")
			return
		}
		writeJSON(rw, 200, s.identities(id))
	}))
	m.HandleFunc("PUT /v1/org/identities/{name}", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		name := r.PathValue("name")
		var in IdentityKindInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if !orgAdmin(id) {
			deny(rw, r, id, "identity.kind", name, "org", "changing identity kinds needs an organization administrator")
			return
		}
		known := s.identityKind(name)
		err := o.change(id, "identity.kind", name, "org", "kind "+in.Kind, corr(rw, r), func(d *Org) error {
			if in.Kind != KindHuman && in.Kind != KindService {
				return fmt.Errorf("kind must be %s or %s", KindHuman, KindService)
			}
			if known == "" {
				return fmt.Errorf("no client credential named %s is registered", name)
			}
			mem := d.Members[name]
			if mem == nil {
				mem = &Member{Teams: map[string]string{}}
				d.Members[name] = mem
			}
			mem.Kind = in.Kind
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		writeJSON(rw, 200, s.identities(id))
	}))
	m.HandleFunc("GET /v1/org/quotas", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if !clients(id) {
			s.deny(rw, r, id, "workers cannot read quotas")
			return
		}
		writeJSON(rw, 200, s.quotas(id, r.URL.Query().Get("scope")))
	}))
	m.HandleFunc("PUT /v1/org/quotas", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in QuotaInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		// Quotas are resource governance: organization administrators only
		// (agents and team administrators cannot raise their own limits).
		if !orgAdmin(id) {
			deny(rw, r, id, "quota.set", in.Scope, in.Scope, "changing quotas needs an organization administrator")
			return
		}
		err := o.change(id, "quota.set", in.Scope, in.Scope, quotaText(in.Quota), corr(rw, r), func(d *Org) error {
			if err := validScope(d, in.Scope); err != nil {
				return err
			}
			q := in.Quota
			if q.Sessions < 0 || q.PendingRequests < 0 || q.Slots < 0 || q.CPUs < 0 || q.MemoryMB < 0 || q.RatePerMinute < 0 || q.StorageMB < 0 || q.Results < 0 {
				return errors.New("limits must not be negative (0: no limit)")
			}
			if q == (engine.Quota{}) {
				delete(d.Quotas, in.Scope)
			} else {
				d.Quotas[in.Scope] = q
			}
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		s.eng.Kick() // raised limits may admit queued work
		writeJSON(rw, 200, s.quotas(id, in.Scope))
	}))
	m.HandleFunc("GET /v1/org/pools", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		if !clients(id) {
			s.deny(rw, r, id, "workers cannot read pools")
			return
		}
		writeJSON(rw, 200, s.orgView(id).Pools)
	}))
	m.HandleFunc("POST /v1/org/pools", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		var in PoolInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if !orgAdmin(id) {
			deny(rw, r, id, "pool.set", in.Name, "org", "managing worker pools needs an organization administrator")
			return
		}
		err := o.change(id, "pool.set", in.Name, "org", fmt.Sprintf("teams %v projects %v", in.Teams, in.Projects), corr(rw, r), func(d *Org) error {
			if !orgNameRE.MatchString(in.Name) || in.Name == sharedPool {
				return fmt.Errorf("invalid pool name %q", in.Name)
			}
			for _, t := range in.Teams {
				if d.Teams[t] == nil {
					return fmt.Errorf("no team %s", t)
				}
			}
			for _, p := range in.Projects {
				if !config.ValidProjectID(p) {
					return fmt.Errorf("invalid project %q", p)
				}
			}
			p := d.Pools[in.Name]
			if p == nil {
				p = &WorkerPool{Name: in.Name}
				d.Pools[in.Name] = p
			}
			p.Teams, p.Projects = in.Teams, in.Projects
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		s.pool.notifyPlacement()
		writeJSON(rw, 200, s.orgView(id).Pools)
	}))
	m.HandleFunc("POST /v1/org/pools/{pool}/workers", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		name := r.PathValue("pool")
		var in PoolWorkerInput
		if !decodeJSON(rw, r, &in) {
			return
		}
		if !orgAdmin(id) {
			deny(rw, r, id, "pool.worker", in.Worker, "worker/"+in.Worker, "assigning workers to pools needs an organization administrator")
			return
		}
		action := "pool.worker_add"
		if in.Remove {
			action = "pool.worker_remove"
		}
		isWorker := s.auth.Active(in.Worker, pki.RoleWorker)
		err := o.change(id, action, in.Worker, "worker/"+in.Worker, "pool "+name, corr(rw, r), func(d *Org) error {
			p := d.Pools[name]
			if p == nil {
				return fmt.Errorf("no pool %s", name)
			}
			if in.Remove {
				p.Workers = slices.DeleteFunc(p.Workers, func(w string) bool { return w == in.Worker })
				return nil
			}
			if !isWorker {
				return fmt.Errorf("no active worker credential named %s", in.Worker)
			}
			for _, other := range d.Pools {
				other.Workers = slices.DeleteFunc(other.Workers, func(w string) bool { return w == in.Worker })
			}
			p.Workers = append(p.Workers, in.Worker)
			sort.Strings(p.Workers)
			return nil
		})
		if err != nil {
			fail(rw, err)
			return
		}
		s.pool.notifyPlacement()
		writeJSON(rw, 200, s.orgView(id).Pools)
	}))
	m.HandleFunc("GET /v1/audit", s.authed(func(rw http.ResponseWriter, r *http.Request, id pki.Identity) {
		q := r.URL.Query()
		if !orgAdmin(id) && len(o.visibleAdminTeams(id)) == 0 {
			deny(rw, r, id, "audit.read", "audit", "org", "reading audit history needs an organization or team administrator")
			return
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 || limit > 5000 {
			limit = 200
		}
		recs := o.auditFor(id, limit, q.Get("scope"))
		page := AuditPage{Records: recs, Note: "hash-chained (tamper-evident within the retained window; not immutable: anyone who can write the server's state can rewrite it)"}
		o.mu.RLock()
		page.Retained = len(o.audit)
		all := slices.Clone(o.audit)
		o.mu.RUnlock()
		if q.Get("verify") == "1" && orgAdmin(id) {
			err := verifyAudit(all)
			ok := err == nil
			page.Verified = &ok
			if err != nil {
				page.Problem = err.Error()
			}
		}
		writeJSON(rw, 200, page)
	}))
}

var errOrgConflict = errors.New("conflict")

func quotaText(q engine.Quota) string {
	return fmt.Sprintf("sessions %d, pending %d, slots %d, cpus %g, memory %d MB, rate %d/min", q.Sessions, q.PendingRequests, q.Slots, q.CPUs, q.MemoryMB, q.RatePerMinute)
}

func validScope(d *Org, scope string) error {
	if scope == "org" {
		return nil
	}
	kind, name, ok := strings.Cut(scope, "/")
	switch {
	case !ok:
	case kind == "team" && (d.Teams[name] != nil || name == unassigned):
		return nil
	case kind == "project" && config.ValidProjectID(name):
		return nil
	case kind == "developer" && pki.ValidName(name):
		return nil
	}
	return fmt.Errorf("invalid scope %q (org, team/<name>, project/<id>, developer/<identity>)", scope)
}

// recordDenied audits a refused administrative attempt; an identical denial
// repeated within 10 seconds is not recorded again (bounded flooding).
func (o *orgState) recordDenied(id pki.Identity, action, target, scope, why, corr string) {
	o.mu.RLock()
	dup := false
	if n := len(o.audit); n > 0 {
		l := o.audit[n-1]
		dup = l.Outcome == "denied" && l.Actor == id.Name && l.Action == action && l.Target == target && o.now().Sub(l.Time) < 10*time.Second
	}
	o.mu.RUnlock()
	if !dup {
		o.record(id, action, target, scope, "denied", why, corr)
	}
}

func (o *orgState) visibleAdminTeams(id pki.Identity) []string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var out []string
	if m := o.doc.Members[id.Name]; m != nil && id.Role == pki.RoleDeveloper {
		for t, role := range m.Teams {
			if role == RoleTeamAdmin {
				out = append(out, t)
			}
		}
	}
	return out
}

// identityKind: "" if no client credential with that name is registered.
func (s *Server) identityKind(name string) string {
	for _, i := range s.auth.Identities() {
		if i.Name == name && i.Role != pki.RoleWorker {
			return i.Role
		}
	}
	return ""
}

func (s *Server) orgView(id pki.Identity) OrgView {
	d := s.org.snapshot()
	vis := s.org.visibleTeams(id)
	all := orgAdmin(id) || id.All()
	v := OrgView{Name: d.Name, Revision: d.Revision, OrgAdmin: orgAdmin(id), Scope: "member"}
	if all {
		v.Scope = "all"
	}
	teamProjects := map[string][]string{}
	for p, info := range d.Projects {
		t := info.Team
		if t == "" {
			t = unassigned
		}
		if all || id.Can(p) {
			v.Projects = append(v.Projects, ProjectView{ID: p, Team: t, Pool: info.Pool, Fallback: info.Fallback})
		}
		teamProjects[t] = append(teamProjects[t], p)
	}
	sort.Slice(v.Projects, func(i, j int) bool { return v.Projects[i].ID < v.Projects[j].ID })
	for _, t := range sortedNames(d.Teams) {
		if !vis[t] {
			continue
		}
		tv := TeamView{Name: t, Weight: d.Teams[t].Weight, Projects: teamProjects[t]}
		sort.Strings(tv.Projects)
		for _, name := range sortedNames(d.Members) {
			mem := d.Members[name]
			if role, ok := mem.Teams[t]; ok {
				tv.Members = append(tv.Members, MemberView{Identity: name, Kind: kindOr(mem.Kind), Role: role})
			}
		}
		v.Teams = append(v.Teams, tv)
	}
	caps := s.pool.capacityByWorker()
	pools := map[string]*WorkerPool{sharedPool: {Name: sharedPool}}
	inPool := map[string]bool{}
	for n, p := range d.Pools {
		pools[n] = p
		for _, w := range p.Workers {
			inPool[w] = true
		}
	}
	for w := range caps {
		if !inPool[w] {
			pools[sharedPool].Workers = append(pools[sharedPool].Workers, w)
		}
	}
	for _, n := range sortedNames(pools) {
		p := pools[n]
		usable := all || !p.restricted() || slices.ContainsFunc(p.Teams, func(t string) bool { return vis[t] }) ||
			slices.ContainsFunc(p.Projects, func(pr string) bool { return id.Can(pr) })
		if !usable {
			continue
		}
		pv := PoolView{Name: n, Restricted: p.restricted(), Workers: slices.Sorted(slices.Values(p.Workers)), Teams: p.Teams, Projects: p.Projects}
		plat := map[string]bool{}
		for _, w := range p.Workers {
			c, ok := caps[w]
			if !ok {
				continue
			}
			pv.Capacity.Workers++
			if c.healthy {
				pv.Capacity.Healthy++
			}
			pv.Capacity.Slots += c.slots
			pv.Capacity.UsedSlots += c.usedSlots
			pv.Capacity.CPUs += c.cpus
			pv.Capacity.UsedCPUs += c.usedCPUs
			pv.Capacity.MemoryMB += c.mem
			pv.Capacity.UsedMemory += c.usedMem
			if c.builder {
				pv.Capacity.Builders++
			}
			for _, pl := range c.platforms {
				plat[pl] = true
			}
		}
		pv.Capacity.Platforms = slices.Sorted(maps(plat))
		if !all { // other projects' names stay private
			pv.Projects = slices.DeleteFunc(slices.Clone(pv.Projects), func(pr string) bool { return !id.Can(pr) })
			pv.Teams = slices.DeleteFunc(slices.Clone(pv.Teams), func(t string) bool { return !vis[t] })
		}
		v.Pools = append(v.Pools, pv)
	}
	v.You = s.identityView(id, d)
	return v
}

func maps(m map[string]bool) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func kindOr(k string) string {
	if k == "" {
		return KindHuman
	}
	return k
}

func sortedNames[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func (s *Server) identityView(id pki.Identity, d Org) IdentityView {
	v := IdentityView{Name: id.Name, Role: id.Role, Kind: KindHuman, Projects: s.org.effective(id).Projects, Active: true, NotAfter: id.NotAfter}
	if id.Role == pki.RoleWorker {
		v.Kind = "worker"
	}
	if m := d.Members[id.Name]; m != nil {
		v.Kind, v.Teams = kindOr(m.Kind), m.Teams
	}
	return v
}

// identities: organization administrators see every registered credential;
// everyone else sees only themselves.
func (s *Server) identities(id pki.Identity) []IdentityView {
	d := s.org.snapshot()
	if !orgAdmin(id) {
		return []IdentityView{s.identityView(id, d)}
	}
	now := time.Now()
	byName := map[string]IdentityView{}
	for _, i := range s.auth.Identities() {
		v := s.identityView(i, d)
		v.Active = !i.Revoked && now.Before(i.NotAfter)
		if old, ok := byName[i.Name+"/"+i.Role]; ok && old.Active && !v.Active {
			continue // keep the active credential of a rotated name
		}
		byName[i.Name+"/"+i.Role] = v
	}
	var out []IdentityView
	for _, k := range sortedNames(byName) {
		out = append(out, byName[k])
	}
	return out
}

// quotas returns limits and measured usage for the scopes the identity may
// see (one scope if asked).
func (s *Server) quotas(id pki.Identity, only string) []QuotaView {
	d := s.org.snapshot()
	allow := func(k string) bool { return (only == "" || k == only) && s.org.scopeVisible(id, k) }
	g := s.eng.GovernanceView(allow)
	keys := map[string]bool{}
	for k := range d.Quotas {
		if allow(k) {
			keys[k] = true
		}
	}
	for _, m := range []map[string]int{g.Sessions, g.Pending, g.Queued} {
		for k := range m {
			keys[k] = true
		}
	}
	for k := range g.Running {
		keys[k] = true
	}
	var out []QuotaView
	for _, k := range sortedNames(keys) {
		v := QuotaView{Scope: k, Limits: d.Quotas[k], Running: g.Running[k], Sessions: g.Sessions[k], Pending: g.Pending[k], Queued: g.Queued[k]}
		if k == "org" || strings.HasPrefix(k, "team/") || strings.HasPrefix(k, "project/") {
			u := s.storageUse(k)
			v.Storage = &u
		}
		for rk, n := range g.Rejections {
			if _, scope, _ := strings.Cut(rk, " "); scope == k {
				if v.Rejections == nil {
					v.Rejections = map[string]int64{}
				}
				kind, _, _ := strings.Cut(rk, " ")
				v.Rejections[kind] = n
			}
		}
		out = append(out, v)
	}
	return out
}

// enforceAccess ends the active sessions whose identity lost access to the
// session's project (membership removed, project moved to another team):
// their pending requests are cancelled. Fail closed, immediately.
func (s *Server) enforceAccess(corr string) {
	creds := map[string]pki.Identity{}
	now := time.Now()
	for _, i := range s.auth.Identities() {
		if !i.Revoked && now.Before(i.NotAfter) && i.Role != pki.RoleWorker {
			if old, ok := creds[i.Name]; !ok || old.Role != pki.RoleAdmin {
				creds[i.Name] = i
			}
		}
	}
	for _, sess := range s.eng.Sessions(engine.SessionFilter{State: engine.SessionActive}) {
		if !sess.Remote || sess.Client == "" {
			continue
		}
		id, ok := creds[sess.Client]
		if ok && s.org.effective(id).Can(sess.ProjectID) {
			continue
		}
		if _, err := s.eng.EndSession(sess.ID, true); err == nil {
			s.audit(pki.Identity{Name: "server", Role: "system"}, "session.end", sess.ID, "project/"+sess.ProjectID, "allowed",
				sess.Client+" lost access to "+sess.ProjectID+"; pending requests cancelled", corr)
		}
	}
}

var _ = protocol.CodeForbidden

// registryRecord persists the credential registry as the server last
// observed and audited it (serial -> revoked), in the organization
// collection.
const registryRecord = "org_000000000000000000000002"

type observedRegistry struct {
	Credentials map[string]bool `json:"credentials"` // serial -> revoked
}

// watchRegistry audits credential issuance and revocation. Credentials are
// issued and revoked offline on the CA host (the CA key never reaches the
// server), so the actor is recorded as the offline CA; the server observes
// the registry change within a few seconds. The registry as last observed
// is persisted with each audit record (one transaction), so a credential
// issued or revoked while the server was not running is audited when it
// starts. A revoked client credential's sessions end at once.
func (s *Server) watchRegistry() {
	var seen observedRegistry
	if err := s.store.Get(storage.Org, registryRecord, &seen); err != nil && !isNotExist(err) {
		s.auditFailed(fmt.Errorf("observed credential registry: %w", err))
	}
	if seen.Credentials == nil {
		seen.Credentials = map[string]bool{}
	}
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for first := true; ; first = false {
		if !first {
			select {
			case <-s.stopping:
				return
			case <-t.C:
			}
		}
		if s.observeRegistry(&seen) {
			s.enforceAccess("")
		}
	}
}

// observeRegistry audits every credential change since the last
// observation; it reports whether a credential was revoked. A change whose
// audit record (with the new observed state) cannot be committed is not
// marked observed: it is retried on the next pass.
func (s *Server) observeRegistry(seen *observedRegistry) (revoked bool) {
	ca := pki.Identity{Name: "offline-ca", Role: "pki"}
	commit := func(serial string, rev bool, action, name, detail string) bool {
		next := observedRegistry{Credentials: make(map[string]bool, len(seen.Credentials)+1)}
		for k, v := range seen.Credentials {
			next.Credentials[k] = v
		}
		next.Credentials[serial] = rev
		op, err := storage.PutOp(storage.Org, registryRecord, next)
		if err == nil {
			err = s.audit(ca, action, name, "org", "allowed", detail, "", op)
		} else {
			s.auditFailed(err)
		}
		if err != nil {
			return false
		}
		*seen = next
		return true
	}
	for _, i := range s.auth.Identities() {
		was, known := seen.Credentials[i.Serial]
		if !known {
			// Recorded as observed but not revoked yet, so that a revocation
			// in the same pass is audited separately below.
			if !commit(i.Serial, false, "credential.issue", i.Name, fmt.Sprintf("role %s, serial %s, projects %v", i.Role, i.Serial, i.Projects)) {
				continue
			}
		}
		// Also when the credential was issued and revoked between two
		// observations: the revocation is never left unrecorded.
		if i.Revoked && !was {
			if commit(i.Serial, true, "credential.revoke", i.Name, fmt.Sprintf("role %s, serial %s", i.Role, i.Serial)) {
				revoked = true
			}
		}
	}
	return revoked
}

// eventAuditFailed: an audit record could not be committed (server event;
// all-project readers only).
const eventAuditFailed = "audit.failed"

// audit commits an audit record (with extra operations in the same
// transaction); a failure is logged, counted and emitted, never dropped.
func (s *Server) audit(actor pki.Identity, action, target, scope, outcome, detail, corr string, extra ...storage.Op) error {
	err := s.org.record(actor, action, target, scope, outcome, detail, corr, extra...)
	if err != nil {
		s.auditFailed(err)
	}
	return err
}

func (s *Server) auditFailed(err error) {
	s.logger.Printf("audit: %v", err)
	s.ev.Emit(events.Event{Type: eventAuditFailed, Data: map[string]any{"error": err.Error()}})
}

// OrgAnalytics is the organization part of the analytics answer.
type OrgAnalytics struct {
	Scope            string      `json:"scope"`             // org | team/<t> | project/<p> | member
	ActiveDevelopers *int        `json:"active_developers"` // identities with an active session in scope
	ActiveSessions   *int        `json:"active_sessions"`
	Quotas           []QuotaView `json:"quotas"`
	Pools            []PoolView  `json:"pools"`
	Rejections       int64       `json:"resource_rejections"` // governance refusals since server start (visible scopes)
}

func (s *Server) orgAnalytics(id pki.Identity, team, project string) OrgAnalytics {
	scope := "member"
	switch {
	case project != "":
		scope = "project/" + project
	case team != "":
		scope = "team/" + team
	case orgAdmin(id) || id.All():
		scope = "org"
	}
	var qs []QuotaView
	for _, q := range s.quotas(id, "") {
		if scope == "member" || scope == "org" || q.Scope == scope || (team != "" && strings.HasPrefix(q.Scope, "project/") && s.teamOfScope(q.Scope) == team) {
			qs = append(qs, q)
		}
	}
	out := OrgAnalytics{Scope: scope, Quotas: qs, Pools: s.orgView(id).Pools}
	for _, q := range qs {
		for _, n := range q.Rejections {
			out.Rejections += n
		}
	}
	devs, sess := map[string]bool{}, 0
	for _, x := range s.eng.Sessions(engine.SessionFilter{State: engine.SessionActive}) {
		t, _ := s.org.TeamOf(x.ProjectID)
		if !id.Can(x.ProjectID) || (project != "" && x.ProjectID != project) || (team != "" && t != team) {
			continue
		}
		devs[x.Developer] = true
		sess++
	}
	nd := len(devs)
	out.ActiveDevelopers, out.ActiveSessions = &nd, &sess
	return out
}

func (s *Server) teamOfScope(scope string) string {
	p, _ := strings.CutPrefix(scope, "project/")
	t, _ := s.org.TeamOf(p)
	return t
}
