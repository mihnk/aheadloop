package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/policy"
	"github.com/mihnk/aheadloop/internal/storage"
)

// approvedLocked returns the project's approved revision (loop only).
func (e *Engine) approvedLocked(projectID string) (*policy.Revision, *config.Config, error) {
	p := e.projects[projectID]
	if p == nil || p.Approved == "" {
		return nil, nil, fmt.Errorf("%w for project %q: a developer must review and approve aheadloop.json first (run: aheadloop policy approve)", ErrPolicy, projectID)
	}
	rev := e.policies[p.Approved]
	if rev == nil {
		return nil, nil, fmt.Errorf("%w: approved revision %s of project %q is missing; approve the policy again", ErrPolicy, p.Approved, projectID)
	}
	c, err := rev.Config()
	if err != nil {
		return nil, nil, fmt.Errorf("%w: approved revision %s is damaged (%v); approve the policy again", ErrPolicy, rev.ID, err)
	}
	return rev, c, nil
}

// approved returns the project's approved revision. Revisions are
// immutable and their configuration is parsed when loaded, so the returned
// values are safe to use outside the loop.
func (e *Engine) approved(projectID string) (*policy.Revision, *config.Config, error) {
	var rev *policy.Revision
	var c *config.Config
	var err error
	if derr := e.do(func() { rev, c, err = e.approvedLocked(projectID) }); derr != nil {
		return nil, nil, derr
	}
	return rev, c, err
}

// PolicyStatus describes the approved and observed policy of a workspace.
type PolicyStatus struct {
	ProjectID string `json:"project_id"`
	Workspace string `json:"workspace"`
	// Approved is the current approved revision ("" if none).
	Approved       string `json:"approved,omitempty"`
	ApprovedDigest string `json:"approved_digest,omitempty"`
	// Observed is the revision the workspace aheadloop.json would become.
	Observed       string            `json:"observed,omitempty"`
	ObservedDigest string            `json:"observed_digest,omitempty"`
	ObservedError  string            `json:"observed_error,omitempty"`
	Matches        bool              `json:"matches"`
	Diff           *policy.Diff      `json:"diff,omitempty"`
	History        []policy.Approval `json:"history,omitempty"`
	ApprovedRaw    string            `json:"approved_raw,omitempty"`
}

// PolicyInput selects a workspace (and, for status, a project).
type PolicyInput struct {
	Workspace string `json:"workspace"`
	// Config (remote mode): the workspace's aheadloop.json as the
	// client read it; the server cannot read the workspace. Project names
	// the project when the configuration is invalid.
	Config  []byte `json:"config,omitempty"`
	Project string `json:"project,omitempty"`
}

// inputConfig reads the configuration a policy operation is about: the
// workspace file (standalone) or the bytes a remote client sent.
func (e *Engine) inputConfig(ws string, raw []byte) (*config.Config, []byte, string, error) {
	if !e.remote() {
		return loadWorkspaceConfig(ws)
	}
	label, err := remoteWorkspace(ws)
	if err != nil {
		return nil, nil, "", err
	}
	if len(raw) == 0 {
		return nil, nil, label, fmt.Errorf("%w: the client must send the workspace aheadloop.json", ErrInvalid)
	}
	c, err := config.Parse(raw)
	if err != nil {
		return nil, raw, label, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return c, raw, label, nil
}

// Policy reports the approved policy of the workspace's project and how
// the workspace configuration differs from it.
func (e *Engine) Policy(in PolicyInput) (*PolicyStatus, error) {
	c, raw, ws, err := e.inputConfig(in.Workspace, in.Config)
	if ws == "" {
		return nil, err
	}
	st := &PolicyStatus{Workspace: ws}
	if err != nil {
		st.ObservedError = err.Error()
		if e.remote() {
			st.ProjectID = in.Project
		}
	} else {
		st.ProjectID = c.Project.ID
		st.ObservedDigest = config.Digest(raw)
		st.Observed = policy.RevisionID(c.Project.ID, st.ObservedDigest)
	}
	if st.ProjectID == "" {
		return st, nil
	}
	derr := e.do(func() {
		p := e.projects[st.ProjectID]
		if p == nil {
			return
		}
		st.Approved = p.Approved
		st.History = append([]policy.Approval(nil), p.History...)
		if rev := e.policies[p.Approved]; rev != nil {
			st.ApprovedDigest, st.ApprovedRaw = rev.Digest, rev.Raw
			if ac, err := rev.Config(); err == nil {
				d := policy.Compare(ac, c)
				st.Diff = &d
			}
		}
	})
	if derr != nil {
		return nil, derr
	}
	st.Matches = st.Approved != "" && st.Approved == st.Observed
	return st, nil
}

// ApproveInput approves the workspace's aheadloop.json as the project's
// policy.
type ApproveInput struct {
	Workspace string `json:"workspace"`
	// Config (remote mode): the reviewed aheadloop.json bytes.
	Config []byte `json:"config,omitempty"`
	// ExpectDigest, if set, must equal the digest of the configuration being
	// approved: the reviewer approves exactly what they were shown.
	ExpectDigest string `json:"expect_digest,omitempty"`
	// AllowWeakening must be set to approve a change flagged as weakening
	// verification (for example removing a required check).
	AllowWeakening bool   `json:"allow_weakening,omitempty"`
	Actor          string `json:"actor,omitempty"`
	Source         string `json:"source,omitempty"` // cli | init
	Note           string `json:"note,omitempty"`
	// OnlyIfUnset approves only when the project has no approved policy yet
	// (used by aheadloop init); otherwise nothing changes.
	OnlyIfUnset bool `json:"only_if_unset,omitempty"`
}

// ApproveResult reports an approval.
type ApproveResult struct {
	ProjectID string       `json:"project_id"`
	Revision  string       `json:"revision"`
	Previous  string       `json:"previous,omitempty"`
	Changed   bool         `json:"changed"`
	Diff      *policy.Diff `json:"diff,omitempty"`
}

// ApprovePolicy records an approval. There is deliberately no code path
// that approves a policy implicitly: agent integrations never call it, and
// it is not reachable from hook commands. A process running as the same OS
// user can still call it; see docs/architecture/POLICY_REVISIONS.md.
func (e *Engine) ApprovePolicy(in ApproveInput) (*ApproveResult, error) {
	c, raw, ws, err := e.inputConfig(in.Workspace, in.Config)
	if err != nil {
		return nil, err
	}
	// The approval also binds the workspace to the project (bindings.go). On
	// a central server the workspace is the approving identity's label (the
	// server sets Actor to the authenticated name).
	client := ""
	if e.remote() {
		client = in.Actor
	}
	key := bindingKey(client, ws)
	rev, err := policy.NewRevision(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if in.ExpectDigest != "" && in.ExpectDigest != rev.Digest {
		return nil, fmt.Errorf("%w: aheadloop.json changed after it was reviewed (expected %s, found %s); review it again", ErrInvalid, short(in.ExpectDigest), short(rev.Digest))
	}
	source := cleanLabel(in.Source, "cli")
	if strings.HasPrefix(source, "hook") || strings.HasPrefix(source, "integration") {
		return nil, fmt.Errorf("%w: agent integrations cannot approve policies", ErrInvalid)
	}
	var out *ApproveResult
	derr := e.do(func() {
		p := e.projects[c.Project.ID]
		if p == nil {
			p = &policy.Project{ID: policy.ProjectRecordID(c.Project.ID), ProjectID: c.Project.ID}
		}
		out = &ApproveResult{ProjectID: c.Project.ID, Revision: rev.ID, Previous: p.Approved}
		var moved string
		if b := e.bindings[key]; b != nil && b.Project != c.Project.ID {
			moved = fmt.Sprintf("the workspace moves from project %q to %q: its gates then use the policy of %q", b.Project, c.Project.ID, c.Project.ID)
			if !in.AllowWeakening {
				err = fmt.Errorf("%w: %s; this needs --allow-weakening", ErrInvalid, moved)
				return
			}
		}
		if p.Approved != "" && in.OnlyIfUnset {
			out.Revision = p.Approved
			e.bind(key, c.Project.ID, "approval", cleanLabel(in.Actor, "local"))
			return
		}
		if p.Approved == rev.ID && moved == "" {
			e.bind(key, c.Project.ID, "approval", cleanLabel(in.Actor, "local"))
			return
		}
		var weak []string
		if old := e.policies[p.Approved]; old != nil {
			if oc, err := old.Config(); err == nil {
				d := policy.Compare(oc, c)
				out.Diff = &d
				weak = d.Weakening
			}
		}
		if moved != "" {
			weak = append(weak, moved)
			if out.Diff == nil {
				out.Diff = &policy.Diff{}
			}
			out.Diff.Weakening = weak
		}
		if len(weak) > 0 && !in.AllowWeakening {
			err = fmt.Errorf("%w: the change weakens verification and needs --allow-weakening:\n  %s", ErrInvalid, strings.Join(weak, "\n  "))
			return
		}
		if e.policies[rev.ID] == nil {
			e.policies[rev.ID] = rev
			e.persist(storage.Policies, rev.ID, rev)
		}
		p.Record(policy.Approval{Revision: rev.ID, At: time.Now().UTC(), Actor: cleanLabel(in.Actor, "local"), Source: source, Note: cleanLabel(in.Note, ""), Weakening: weak})
		e.projects[c.Project.ID] = p
		e.persist(storage.Projects, p.ID, p)
		e.bind(key, c.Project.ID, "approval", cleanLabel(in.Actor, "local"))
		out.Changed = true
		e.emit(events.Event{Type: events.PolicyApproved, Project: c.Project.ID, Data: map[string]any{"revision": rev.ID, "previous": out.Previous,
			"actor": cleanLabel(in.Actor, "local"), "source": source, "weakening": len(weak)}})
		e.checkGates()
	})
	if derr != nil {
		return nil, derr
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// migratePinned handles legacy session-pinned configurations (sessions of
// versions before approved policies): the newest pinned configuration of a
// project without a policy is stored as a revision, never approved. An
// earlier version ran it, but nothing shows a developer reviewed it (the
// workspace file may have been edited by an agent), so the project stays
// unapproved until a developer runs `aheadloop policy approve`; a
// policy.migration_pending event names the revision. Runs during recovery,
// before the loop starts.
func (e *Engine) migratePinned() int {
	latest := map[string]*Session{}
	for _, s := range e.sessions {
		if len(s.ConfigRaw) == 0 || e.projects[s.ProjectID] != nil {
			continue
		}
		if cur := latest[s.ProjectID]; cur == nil || s.CreatedAt.After(cur.CreatedAt) {
			latest[s.ProjectID] = s
		}
	}
	n := 0
	for pid, s := range latest {
		rev, err := policy.NewRevision(s.ConfigRaw)
		if err != nil || rev.ProjectID != pid {
			continue
		}
		if e.policies[rev.ID] == nil {
			e.policies[rev.ID] = rev
			e.persist(storage.Policies, rev.ID, rev)
		}
		e.emit(events.Event{Type: "policy.migration_pending", Project: pid, Data: map[string]any{"revision": rev.ID, "session": s.ID,
			"note": "an earlier version pinned this configuration; it is not approved: review it and run aheadloop policy approve"}})
		n++
	}
	return n
}
