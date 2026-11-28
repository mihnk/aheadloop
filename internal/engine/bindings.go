package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/storage"
)

// Workspace bindings: the project a workspace belongs to.
//
// A gate uses the approved policy of the session's project, and the project
// is named in the workspace's own aheadloop.json, a file the agent (or a pull
// request) can edit. Without a binding, editing project.id to another project
// with an approved, more lenient policy would silently substitute that
// policy. So a workspace is bound to its project by an approval made in it,
// or else by its first session; a later session whose aheadloop.json names
// another project is refused, and only an approval in the workspace that
// explicitly allows it (--allow-weakening) moves the workspace to another
// project.
//
// The key is the resolved workspace path (standalone) or the authenticated
// client identity and its workspace label (central server). A workspace never
// seen before is bound on first use: whoever controls its aheadloop.json
// before its first session chooses its project, and the session, request and
// gate always name that project and its policy revision.

// Binding records which project a workspace belongs to.
type Binding struct {
	ID      string    `json:"id"`
	Key     string    `json:"key"`
	Project string    `json:"project"`
	At      time.Time `json:"at"`
	Source  string    `json:"source"` // approval | first-session
	Actor   string    `json:"actor,omitempty"`
}

// maxBindings bounds the stored bindings; the oldest is evicted first (that
// workspace is bound again on its next use).
const maxBindings = 20000

func bindingKey(client, ws string) string {
	if client == "" {
		return ws
	}
	return client + "\n" + ws
}

func bindingID(key string) string {
	s := sha256.Sum256([]byte(key))
	return "wsb_" + hex.EncodeToString(s[:12])
}

// errBinding is the refusal of a workspace that belongs to another project.
func errBinding(ws string, b *Binding, project string) error {
	return fmt.Errorf("%w: workspace %s belongs to project %q (bound by %s at %s), but its aheadloop.json names project %q; "+
		"a workspace moves to another project only by an approval in it that allows it: aheadloop policy approve --allow-weakening",
		ErrPolicy, ws, b.Project, b.Source, b.At.Format(time.RFC3339), project)
}

// bind records that the workspace belongs to project (loop).
func (e *Engine) bind(key, project, source, actor string) {
	if b := e.bindings[key]; b != nil && b.Project == project {
		return
	}
	b := &Binding{ID: bindingID(key), Key: key, Project: project, At: time.Now().UTC(), Source: source, Actor: actor}
	e.bindings[key] = b
	e.persist(storage.Bindings, b.ID, b)
	e.emit(events.Event{Type: events.WorkspaceBound, Project: project, Data: map[string]any{"binding": b.ID, "source": source}})
	if len(e.bindings) <= maxBindings {
		return
	}
	var oldest *Binding
	for _, x := range e.bindings {
		if x != b && (oldest == nil || x.At.Before(oldest.At)) {
			oldest = x
		}
	}
	delete(e.bindings, oldest.Key)
	e.persistDelete(storage.Bindings, oldest.ID)
}
