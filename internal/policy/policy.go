// Package policy separates the configuration a workspace *contains*
// (aheadloop.json, which any process with write access, including a coding
// agent, can edit) from the policy a developer has *approved* for a project.
//
// A revision is an immutable, content-addressed copy of one configuration.
// A project record names the approved revision and keeps the approval
// history. Verification requests and gates always use the approved revision;
// a differing workspace configuration is reported, diffed and ignored until
// someone approves it.
package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
)

// Revision is one immutable configuration. Its ID is derived from the
// project and the configuration bytes, so the same content always has the
// same ID and a stored revision can never change.
type Revision struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	Digest    string    `json:"digest"` // SHA-256 of Raw
	Raw       string    `json:"raw"`
	CreatedAt time.Time `json:"created_at"`

	cfg *config.Config
}

// RevisionID returns the content-addressed revision ID.
func RevisionID(projectID, digest string) string {
	s := sha256.Sum256([]byte("aheadloop/policy/v1\x00" + projectID + "\x00" + digest))
	return "pol_" + hex.EncodeToString(s[:12])
}

// ProjectRecordID returns the storage ID of a project record.
func ProjectRecordID(projectID string) string {
	s := sha256.Sum256([]byte("aheadloop/project/v1\x00" + projectID))
	return "prj_" + hex.EncodeToString(s[:12])
}

// NewRevision validates raw configuration bytes and returns a revision.
func NewRevision(raw []byte) (*Revision, error) {
	c, err := config.Parse(raw)
	if err != nil {
		return nil, err
	}
	d := config.Digest(raw)
	return &Revision{ID: RevisionID(c.Project.ID, d), ProjectID: c.Project.ID, Digest: d, Raw: string(raw), CreatedAt: time.Now().UTC(), cfg: c}, nil
}

// Config returns the parsed configuration (cached). A revision whose bytes
// no longer parse, or whose ID does not match its content, returns an error:
// stored revisions are verified before use.
func (r *Revision) Config() (*config.Config, error) {
	if r.cfg != nil {
		return r.cfg, nil
	}
	d := config.Digest([]byte(r.Raw))
	if d != r.Digest || RevisionID(r.ProjectID, d) != r.ID {
		return nil, fmt.Errorf("policy revision %s does not match its content", r.ID)
	}
	c, err := config.Parse([]byte(r.Raw))
	if err != nil {
		return nil, err
	}
	if c.Project.ID != r.ProjectID {
		return nil, fmt.Errorf("policy revision %s belongs to project %q, not %q", r.ID, c.Project.ID, r.ProjectID)
	}
	r.cfg = c
	return c, nil
}

// Approval is one entry in a project's approval history.
type Approval struct {
	Revision  string    `json:"revision"`
	Previous  string    `json:"previous,omitempty"`
	At        time.Time `json:"at"`
	Actor     string    `json:"actor"`  // self-declared (no authentication)
	Source    string    `json:"source"` // cli | init | migration:m1.0
	Note      string    `json:"note,omitempty"`
	Weakening []string  `json:"weakening,omitempty"` // acknowledged weakening changes
}

// Project is the per-project policy record.
type Project struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"project_id"`
	Approved  string     `json:"approved"`
	History   []Approval `json:"history"`
}

// MaxHistory bounds the stored approval history per project.
const MaxHistory = 200

// Record appends an approval and makes it current.
func (p *Project) Record(a Approval) {
	a.Previous = p.Approved
	p.Approved = a.Revision
	p.History = append(p.History, a)
	if len(p.History) > MaxHistory {
		p.History = slices.Clone(p.History[len(p.History)-MaxHistory:])
	}
}

// Change is one difference between two configurations.
type Change struct {
	Kind      string `json:"kind"` // check_added check_removed check_changed setting_changed project_changed
	Check     string `json:"check,omitempty"`
	Field     string `json:"field,omitempty"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Weakening bool   `json:"weakening,omitempty"`
	Note      string `json:"note,omitempty"`
}

// String renders a change on one line.
func (c Change) String() string {
	var b strings.Builder
	switch c.Kind {
	case "check_added":
		fmt.Fprintf(&b, "+ check %s (%s)", c.Check, c.Note)
	case "check_removed":
		fmt.Fprintf(&b, "- check %s (%s)", c.Check, c.Note)
	case "check_changed":
		fmt.Fprintf(&b, "~ check %s: %s %s -> %s", c.Check, c.Field, c.From, c.To)
	case "project_changed":
		fmt.Fprintf(&b, "~ project id %s -> %s", c.From, c.To)
	default:
		fmt.Fprintf(&b, "~ %s: %s -> %s", c.Field, c.From, c.To)
	}
	if c.Weakening {
		b.WriteString("  [WEAKENS VERIFICATION]")
	}
	return b.String()
}

// Diff is the difference from one configuration to another.
type Diff struct {
	Changes   []Change `json:"changes"`
	Weakening []string `json:"weakening,omitempty"` // one line per weakening change
}

// Identical reports whether nothing differs that affects verification.
func (d Diff) Identical() bool { return len(d.Changes) == 0 }

// Summary renders at most n changes.
func (d Diff) Summary(n int) []string {
	var out []string
	for i, c := range d.Changes {
		if i == n {
			out = append(out, fmt.Sprintf("… and %d more", len(d.Changes)-n))
			break
		}
		out = append(out, c.String())
	}
	return out
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func reqLabel(r config.Resolved) string {
	if r.Required {
		return "required"
	}
	return "optional"
}

// Compare lists what changes from old to new. A change is flagged as
// weakening when it can make a gate pass that would otherwise not pass, or
// reduces isolation: removing a required check, making a required check
// optional, a more permissive reuse mode (sharing a non-cacheable check,
// reusing completed results), narrower declared inputs, enabling network
// access, a writable root filesystem, or excluding more files from
// snapshots. A changed command or image is always listed but cannot be
// classified automatically; reviewers must read it.
func Compare(old, new *config.Config) Diff {
	var d Diff
	add := func(c Change) {
		d.Changes = append(d.Changes, c)
		if c.Weakening {
			d.Weakening = append(d.Weakening, c.String())
		}
	}
	if old.Project.ID != new.Project.ID {
		add(Change{Kind: "project_changed", Field: "project.id", From: old.Project.ID, To: new.Project.ID, Weakening: true})
	}
	oldBy := map[string]config.Resolved{}
	for _, r := range old.Resolve() {
		oldBy[r.Name] = r
	}
	newBy := map[string]config.Resolved{}
	for _, r := range new.Resolve() {
		newBy[r.Name] = r
	}
	for _, o := range old.Resolve() {
		n, ok := newBy[o.Name]
		if !ok {
			add(Change{Kind: "check_removed", Check: o.Name, Note: reqLabel(o), Weakening: o.Required})
			continue
		}
		field := func(f string, from, to any, weak bool) {
			a, b := js(from), js(to)
			if a != b {
				add(Change{Kind: "check_changed", Check: o.Name, Field: f, From: a, To: b, Weakening: weak})
			}
		}
		field("required", o.Required, n.Required, o.Required && !n.Required)
		field("reuse", o.Reuse, n.Reuse, reuseRank(n.Reuse) > reuseRank(o.Reuse))
		field("inputs", o.Inputs, n.Inputs, narrowed(o.Inputs, n.Inputs))
		field("run", o.Run, n.Run, false)
		field("image", o.Image, n.Image, false)
		if ch := envChanged(o.Env, n.Env); len(ch) > 0 {
			add(Change{Kind: "check_changed", Check: o.Name, Field: "env", From: "(values not shown)", To: "changed: " + strings.Join(ch, ",")})
		}
		field("depends_on", o.DependsOn, n.DependsOn, false)
		field("timeout_seconds", o.TimeoutSeconds, n.TimeoutSeconds, false)
		field("cpus", o.CPUs, n.CPUs, false)
		field("memory_mb", o.MemoryMB, n.MemoryMB, false)
		field("network", o.Network, n.Network, o.Network == "none" && n.Network != "none")
		field("user", o.User, n.User, false)
		field("read_only_rootfs", o.ReadOnlyRootFS, n.ReadOnlyRootFS, o.ReadOnlyRootFS && !n.ReadOnlyRootFS)
		field("caches", o.Caches, n.Caches, false)
		field("kind", o.Kind, n.Kind, false)
		field("outputs", o.Outputs, n.Outputs, false)
		field("uses", o.Uses, n.Uses, false)
		field("build", o.Build, n.Build, o.Build != nil && n.Build != nil && o.Network == "none" && n.Network != "none")
		field("image_from", o.ImageFrom, n.ImageFrom, false)
		field("platform", o.Platform, n.Platform, false)
		field("retry", o.Retry, n.Retry, false)
		field("workspace", o.Workspace, n.Workspace, false)
	}
	for _, n := range new.Resolve() {
		if _, ok := oldBy[n.Name]; !ok {
			add(Change{Kind: "check_added", Check: n.Name, Note: reqLabel(n)})
		}
	}
	setting := func(f string, from, to any, weak bool) {
		a, b := js(from), js(to)
		if a != b {
			add(Change{Kind: "setting_changed", Field: f, From: a, To: b, Weakening: weak})
		}
	}
	added := false
	for _, x := range new.Snapshot.Exclude {
		if !slices.Contains(old.Snapshot.Exclude, x) {
			added = true
		}
	}
	setting("snapshot.exclude", old.Snapshot.Exclude, new.Snapshot.Exclude, added)
	of, ot, on := old.SnapshotLimits()
	nf, nt, nn := new.SnapshotLimits()
	setting("snapshot.limits", []int64{of, ot, int64(on)}, []int64{nf, nt, int64(nn)}, false)
	setting("concurrency.max_parallel", old.Concurrency.MaxParallel, new.Concurrency.MaxParallel, false)
	// The CI gate: dropping a required or fresh check weakens it.
	ciNames := func(c *config.Config, fresh bool) []string {
		var out []string
		for _, r := range c.Resolve() {
			if req, f := c.CIRequirement(r); (fresh && f) || (!fresh && req) {
				out = append(out, r.Name)
			}
		}
		return out
	}
	dropped := func(a, b []string) bool {
		for _, x := range a {
			if !slices.Contains(b, x) {
				return true
			}
		}
		return false
	}
	if old.CI != nil || new.CI != nil { // without a ci section the CI gate is the checks' own (compared above)
		oreq, nreq, ofr, nfr := ciNames(old, false), ciNames(new, false), ciNames(old, true), ciNames(new, true)
		setting("ci.required", oreq, nreq, dropped(oreq, nreq))
		setting("ci.fresh", ofr, nfr, dropped(ofr, nfr))
		var oal, nal []string
		if old.CI != nil {
			oal = old.CI.AllowExcluded
		}
		if new.CI != nil {
			nal = new.CI.AllowExcluded
		}
		setting("ci.allow_excluded", oal, nal, dropped(nal, oal)) // a new pattern lets committed files go unchecked
	}
	return d
}

// reuseRank orders reuse modes from strictest to most permissive.
func reuseRank(m string) int {
	switch m {
	case config.ReuseNone:
		return 0
	case config.ReuseResult:
		return 2
	}
	return 1
}

// narrowed reports whether a check may now read fewer files: inputs were
// declared where the whole snapshot was used, or a declared pattern was
// removed. Narrower inputs can make a gate pass that would not otherwise.
func narrowed(old, new []string) bool {
	if len(new) == 0 {
		return false
	}
	if len(old) == 0 {
		return true
	}
	for _, p := range old {
		if !slices.Contains(new, p) {
			return true
		}
	}
	return false
}

// envChanged returns the sorted keys whose value was added, removed or
// changed. Values can be sensitive and are never echoed.
func envChanged(a, b map[string]string) []string {
	var out []string
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
