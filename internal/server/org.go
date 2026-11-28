package server

// Organization, teams, memberships, quotas, worker pools and audit.
//
// One trusted organization per server. Its state is a single document owned
// by the server (never derived from client labels) and every change to it
// is committed in the same journal transaction as its audit record. Access
// is evaluated on every request from the current document, so membership
// changes apply immediately.
//
// Identities are the mTLS credentials of the registry. A member is an
// identity with a kind (human or service) and team memberships (member or
// admin). A coding agent is never a member: it is a session of the
// identity whose credential it uses, and everything it does counts against
// that identity.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/ids"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/storage"
)

const (
	orgRecord     = "org_000000000000000000000001" // the single organization document
	sharedPool    = "shared"                       // workers in no pool
	unassigned    = "unassigned"                   // team of projects not assigned to one
	auditKeep     = 10000                          // audit records retained
	KindHuman     = "human"
	KindService   = "service"
	RoleMember    = "member"
	RoleTeamAdmin = "admin"
)

var orgNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Org is the organization document.
type Org struct {
	Name      string                  `json:"name"`
	Revision  int64                   `json:"revision"`
	Teams     map[string]*Team        `json:"teams"`
	Projects  map[string]*ProjectInfo `json:"projects"` // project ID -> placement and ownership
	Members   map[string]*Member      `json:"members"`  // identity name -> member
	Pools     map[string]*WorkerPool  `json:"pools"`
	Quotas    map[string]engine.Quota `json:"quotas"` // scope -> hard limits
	UpdatedAt time.Time               `json:"updated_at"`
}

type Team struct {
	Name      string    `json:"name"`
	Weight    float64   `json:"weight"` // fair-share weight (default 1)
	CreatedAt time.Time `json:"created_at"`
}

type ProjectInfo struct {
	Team string `json:"team,omitempty"`
	// Pool pins the project's executions to a worker pool; Fallback
	// "shared" also allows the shared pool. Empty: any pool the project may
	// use.
	Pool     string `json:"pool,omitempty"`
	Fallback string `json:"fallback,omitempty"`
}

type Member struct {
	Kind  string            `json:"kind"`  // human | service
	Teams map[string]string `json:"teams"` // team -> member | admin
}

// WorkerPool groups workers. A pool with no team or project restriction is
// shared; a restricted pool runs only the listed teams' and projects' jobs.
// Workers in no pool are in the shared pool.
type WorkerPool struct {
	Name     string   `json:"name"`
	Workers  []string `json:"workers"`
	Teams    []string `json:"teams,omitempty"`
	Projects []string `json:"projects,omitempty"`
}

func (p *WorkerPool) restricted() bool { return len(p.Teams) > 0 || len(p.Projects) > 0 }

// AuditRecord is one administrative event. Records form a hash chain: each
// names the hash of its predecessor, so an edit or removal inside the
// retained window is detectable by verification. Anyone who can write the
// server's state directory can rewrite the whole chain: this is tamper
// evidence for accidental or naive changes, not an immutable log.
type AuditRecord struct {
	ID          string    `json:"id"`
	Seq         int64     `json:"seq"`
	Time        time.Time `json:"time"`
	Actor       string    `json:"actor"`
	ActorRole   string    `json:"actor_role"`
	Action      string    `json:"action"`
	Target      string    `json:"target"`
	Scope       string    `json:"scope"` // org | team/<t> | project/<p> | worker/<w>
	Outcome     string    `json:"outcome"`
	Detail      string    `json:"detail,omitempty"`
	Correlation string    `json:"correlation"`
	Prev        string    `json:"prev"`
	Hash        string    `json:"hash"`
}

func (a AuditRecord) digest() string {
	a.Hash = ""
	b, _ := json.Marshal(a)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type bucket struct {
	tokens float64
	at     time.Time
}

type orgState struct {
	// auditFailures counts audit records that could not be committed
	// (reported in /metrics; the server also logs and emits an event).
	auditFailures atomic.Int64

	mu      sync.RWMutex
	store   *storage.Store
	doc     Org
	audit   []AuditRecord // retained, oldest first
	buckets map[string]*bucket
	now     func() time.Time
}

func openOrg(st *storage.Store) (*orgState, error) {
	o := &orgState{store: st, buckets: map[string]*bucket{}, now: time.Now}
	o.doc = Org{Name: "default", Teams: map[string]*Team{}, Projects: map[string]*ProjectInfo{}, Members: map[string]*Member{},
		Pools: map[string]*WorkerPool{}, Quotas: map[string]engine.Quota{}}
	if err := st.Get(storage.Org, orgRecord, &o.doc); err != nil && !isNotExist(err) {
		return nil, fmt.Errorf("organization state: %w", err)
	}
	for _, m := range []any{&o.doc.Teams, &o.doc.Projects, &o.doc.Members, &o.doc.Pools, &o.doc.Quotas} {
		switch v := m.(type) {
		case *map[string]*Team:
			if *v == nil {
				*v = map[string]*Team{}
			}
		case *map[string]*ProjectInfo:
			if *v == nil {
				*v = map[string]*ProjectInfo{}
			}
		case *map[string]*Member:
			if *v == nil {
				*v = map[string]*Member{}
			}
		case *map[string]*WorkerPool:
			if *v == nil {
				*v = map[string]*WorkerPool{}
			}
		case *map[string]engine.Quota:
			if *v == nil {
				*v = map[string]engine.Quota{}
			}
		}
	}
	err := st.List(storage.Audit, func(id string, raw []byte) error {
		var a AuditRecord
		if json.Unmarshal(raw, &a) == nil {
			o.audit = append(o.audit, a)
		}
		return nil
	}, nil)
	sort.Slice(o.audit, func(i, j int) bool { return o.audit[i].Seq < o.audit[j].Seq })
	return o, err
}

func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }

// ---------- access (server-side membership evaluation) ----------

// effective returns the identity with the projects its team memberships
// grant added to the ones its credential names. Worker and CI credentials
// are never widened: a CI credential acts for exactly the project it was
// issued for.
func (o *orgState) effective(id pki.Identity) pki.Identity {
	o.mu.RLock()
	defer o.mu.RUnlock()
	m := o.doc.Members[id.Name]
	if m == nil || id.Role == pki.RoleWorker || id.Role == pki.RoleCI || id.All() {
		return id
	}
	ps := slices.Clone(id.Projects)
	for p, info := range o.doc.Projects {
		if _, ok := m.Teams[info.Team]; ok && info.Team != "" && !slices.Contains(ps, p) {
			ps = append(ps, p)
		}
	}
	sort.Strings(ps)
	id.Projects = ps
	return id
}

func orgAdmin(id pki.Identity) bool { return id.Role == pki.RoleAdmin }

// teamAdmin: an organization administrator, or a developer credential
// whose identity administers the team (a CI, observer or worker
// credential never exercises a team-administrator right).
func (o *orgState) teamAdmin(id pki.Identity, team string) bool {
	if orgAdmin(id) {
		return true
	}
	if id.Role != pki.RoleDeveloper {
		return false
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	m := o.doc.Members[id.Name]
	return m != nil && m.Teams[team] == RoleTeamAdmin
}

// visibleTeams: the teams an identity may see (all for org admins).
func (o *orgState) visibleTeams(id pki.Identity) map[string]bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	out := map[string]bool{}
	if orgAdmin(id) || id.All() {
		for t := range o.doc.Teams {
			out[t] = true
		}
		return out
	}
	if m := o.doc.Members[id.Name]; m != nil {
		for t := range m.Teams {
			out[t] = true
		}
	}
	return out
}

// scopeVisible: whether an identity may see a governance scope key.
func (o *orgState) scopeVisible(id pki.Identity, scope string) bool {
	if orgAdmin(id) || id.All() {
		return true
	}
	kind, name, _ := strings.Cut(scope, "/")
	switch kind {
	case "team":
		return o.visibleTeams(id)[name]
	case "project":
		return id.Can(name)
	case "developer":
		return name == id.Name
	}
	return false // org-wide totals: administrators and all-projects identities only
}

// ---------- engine.Governance ----------

func (o *orgState) TeamOf(project string) (string, float64) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	info := o.doc.Projects[project]
	if info == nil || info.Team == "" {
		return unassigned, 1
	}
	if t := o.doc.Teams[info.Team]; t != nil && t.Weight > 0 {
		return info.Team, t.Weight
	}
	return info.Team, 1
}

func (o *orgState) LimitsOf(scope string) engine.Quota {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.doc.Quotas[scope]
}

// AllowRate takes one admission token from each scope's bucket (capacity
// and refill per minute = the scope's rate), all or nothing.
func (o *orgState) AllowRate(scopes []string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := o.now()
	type take struct {
		b *bucket
	}
	var takes []take
	for _, k := range scopes {
		rate := o.doc.Quotas[k].RatePerMinute
		if rate <= 0 {
			continue
		}
		b := o.buckets[k]
		if b == nil {
			b = &bucket{tokens: float64(rate), at: now}
			o.buckets[k] = b
		}
		b.tokens = math.Min(float64(rate), b.tokens+now.Sub(b.at).Minutes()*float64(rate))
		b.at = now
		if b.tokens < 1 {
			return fmt.Errorf("%s: admission rate limit of %d per minute reached", k, rate)
		}
		takes = append(takes, take{b})
	}
	for _, t := range takes {
		t.b.tokens--
	}
	return nil
}

// ---------- worker pools ----------

// poolOf returns the pool a worker belongs to (the shared pool if none).
func (o *orgState) poolOf(worker string) *WorkerPool {
	for _, p := range o.doc.Pools {
		if slices.Contains(p.Workers, worker) {
			return p
		}
	}
	return &WorkerPool{Name: sharedPool}
}

// eligible: whether a worker may run a project's jobs (server-authorized
// pool membership; workers cannot place themselves in a pool).
func (o *orgState) eligible(worker, project string) (bool, string) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	wp := o.poolOf(worker)
	info := o.doc.Projects[project]
	team := ""
	if info != nil {
		team = info.Team
	}
	if info != nil && info.Pool != "" {
		if wp.Name == info.Pool {
			return true, ""
		}
		if info.Fallback == sharedPool && !wp.restricted() {
			return true, ""
		}
		return false, fmt.Sprintf("project %s runs only in pool %s (worker is in pool %s)", project, info.Pool, wp.Name)
	}
	if wp.restricted() && !slices.Contains(wp.Projects, project) && (team == "" || !slices.Contains(wp.Teams, team)) {
		return false, fmt.Sprintf("pool %s is restricted to other teams and projects", wp.Name)
	}
	return true, ""
}

// ---------- changes (committed with their audit record) ----------

// change applies f to a copy of the document and commits the new document
// and its audit record in one durable transaction. Nothing changes in
// memory unless the commit succeeded.
func (o *orgState) change(actor pki.Identity, action, target, scope, detail, corr string, f func(d *Org) error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	b, _ := json.Marshal(o.doc)
	var d Org
	json.Unmarshal(b, &d)
	if err := f(&d); err != nil {
		return err
	}
	d.Revision++
	d.UpdatedAt = o.now().UTC()
	rec := o.newAudit(actor, action, target, scope, "allowed", detail, corr)
	docOp, err := storage.PutOp(storage.Org, orgRecord, d)
	if err != nil {
		return err
	}
	ops := append([]storage.Op{docOp}, o.auditOps(rec)...)
	if err := o.store.Commit(ops...).Wait(); err != nil {
		return fmt.Errorf("%w: %v", engine.ErrStorage, err)
	}
	o.doc = d
	o.appendAudit(rec)
	return nil
}

// record writes an audit record without a document change (denials,
// lifecycle operations owned elsewhere, policy approvals). A record that
// cannot be committed is counted and returned: callers report it, it is
// never dropped silently.
func (o *orgState) record(actor pki.Identity, action, target, scope, outcome, detail, corr string, extra ...storage.Op) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	rec := o.newAudit(actor, action, target, scope, outcome, detail, corr)
	if err := o.store.Commit(append(o.auditOps(rec), extra...)...).Wait(); err != nil {
		o.auditFailures.Add(1)
		return fmt.Errorf("audit record %s %s: %w", action, target, err)
	}
	o.appendAudit(rec)
	return nil
}

func (o *orgState) newAudit(actor pki.Identity, action, target, scope, outcome, detail, corr string) AuditRecord {
	var prev string
	var seq int64
	if n := len(o.audit); n > 0 {
		prev, seq = o.audit[n-1].Hash, o.audit[n-1].Seq
	}
	if corr == "" {
		corr = ids.New("cor")
	}
	rec := AuditRecord{ID: ids.New("aud"), Seq: seq + 1, Time: o.now().UTC(), Actor: actor.Name, ActorRole: actor.Role, Action: action,
		Target: target, Scope: scope, Outcome: outcome, Detail: detail, Correlation: corr, Prev: prev}
	rec.Hash = rec.digest()
	return rec
}

func (o *orgState) auditOps(rec AuditRecord) []storage.Op {
	op, _ := storage.PutOp(storage.Audit, rec.ID, rec)
	ops := []storage.Op{op}
	if over := len(o.audit) + 1 - auditKeep; over > 0 {
		for _, old := range o.audit[:over] {
			ops = append(ops, storage.DeleteOp(storage.Audit, old.ID))
		}
	}
	return ops
}

func (o *orgState) appendAudit(rec AuditRecord) {
	o.audit = append(o.audit, rec)
	if over := len(o.audit) - auditKeep; over > 0 {
		o.audit = append([]AuditRecord(nil), o.audit[over:]...)
	}
}

// verifyAudit checks the retained chain: every record's hash and its link
// to the previous record (the oldest retained record's predecessor may have
// been removed by retention).
func verifyAudit(rs []AuditRecord) error {
	for i, r := range rs {
		if r.digest() != r.Hash {
			return fmt.Errorf("audit record %s (seq %d) was modified", r.ID, r.Seq)
		}
		if i > 0 && (r.Prev != rs[i-1].Hash || r.Seq != rs[i-1].Seq+1) {
			return fmt.Errorf("audit chain broken before %s (seq %d)", r.ID, r.Seq)
		}
	}
	return nil
}

// snapshot returns a deep copy of the document.
func (o *orgState) snapshot() Org {
	o.mu.RLock()
	defer o.mu.RUnlock()
	b, _ := json.Marshal(o.doc)
	var d Org
	json.Unmarshal(b, &d)
	return d
}

// auditFor returns the newest records an identity may read (org
// administrators: all; team administrators: their teams' scopes).
func (o *orgState) auditFor(id pki.Identity, limit int, scope string) []AuditRecord {
	o.mu.RLock()
	all := slices.Clone(o.audit)
	o.mu.RUnlock()
	var out []AuditRecord
	for i := len(all) - 1; i >= 0 && (limit <= 0 || len(out) < limit); i-- {
		r := all[i]
		if scope != "" && r.Scope != scope {
			continue
		}
		if orgAdmin(id) {
			out = append(out, r)
			continue
		}
		if t, ok := strings.CutPrefix(r.Scope, "team/"); ok && o.teamAdmin(id, t) {
			out = append(out, r)
		}
	}
	return out
}
