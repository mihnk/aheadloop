package server

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/protocol"
)

// Scoped storage governance.
//
// Logical ownership: a project owns the snapshot and artifact objects its
// clients uploaded or its executions produced (the ACL). Logical usage of a
// project is the size of the distinct present objects it owns; of a team,
// the sum over its projects; of the organization, the sum over all
// projects. Shared content counts once per owning project: deduplication
// saves physical space but never lets a project exceed its logical quota.
//
// Physical accounting is the object store itself (objects_max_mb, with
// admission reservations ); the two are reported separately.
//
// Hard limits (Quota.StorageMB) are enforced where the server controls
// writes: before a client upload (a reservation for the declared length,
// released when the upload ends) and before a passed execution's outputs
// become owned (a refused publication makes the check an error, never a
// pass). Object collection forgets ownership of removed objects (compact).

// ErrStorageQuota: a logical storage quota would be exceeded.
var ErrStorageQuota = errors.New("storage quota exceeded")

type storageGov struct {
	mu sync.Mutex // check-and-reserve is atomic across concurrent admissions
}

// storageScopes are the scopes whose StorageMB applies to a project.
func (s *Server) storageScopes(project string) []string {
	team, _ := s.org.TeamOf(project)
	return []string{"project/" + project, "team/" + team, "org"}
}

// scopeBytes is the logical usage (owned + reserved) of a scope.
func (s *Server) scopeBytes(scope string) int64 {
	var total int64
	s.acl.mu.Lock()
	defer s.acl.mu.Unlock()
	for p, n := range s.acl.bytes {
		if scope == "org" || scope == "project/"+p {
			total += n + s.acl.reserved[p]
			continue
		}
		if len(scope) > 5 && scope[:5] == "team/" {
			if t, _ := s.org.TeamOf(p); "team/"+t == scope {
				total += n + s.acl.reserved[p]
			}
		}
	}
	// Reservations of projects that own nothing yet.
	for p, r := range s.acl.reserved {
		if _, counted := s.acl.bytes[p]; counted {
			continue
		}
		if scope == "org" || scope == "project/"+p {
			total += r
		} else if t, _ := s.org.TeamOf(p); "team/"+t == scope {
			total += r
		}
	}
	return total
}

// admitStorage reserves n logical bytes for project if every applicable
// quota allows it; release returns the reservation (call it after the
// bytes are owned, or on failure).
func (s *Server) admitStorage(project string, n int64) (release func(), err error) {
	s.storageGov.mu.Lock()
	defer s.storageGov.mu.Unlock()
	for _, sc := range s.storageScopes(project) {
		limit := int64(s.org.LimitsOf(sc).StorageMB) << 20
		if limit <= 0 {
			continue
		}
		if used := s.scopeBytes(sc); used+n > limit {
			s.eng.RecordRejection("storage", sc)
			return nil, fmt.Errorf("%w: %s would use %d of %d MiB (logical bytes its projects own)", ErrStorageQuota, sc, (used+n+(1<<20)-1)>>20, limit>>20)
		}
	}
	s.acl.mu.Lock()
	s.acl.reserved[project] += n
	s.acl.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.acl.mu.Lock()
			s.acl.reserved[project] -= n
			if s.acl.reserved[project] <= 0 {
				delete(s.acl.reserved, project)
			}
			s.acl.mu.Unlock()
		})
	}, nil
}

// own makes digests owned by project under its storage quotas: the new
// logical bytes are admitted and recorded atomically.
func (s *Server) own(project string, digests []string) error {
	objs := s.snaps.Objects()
	sizes := map[string]int64{}
	for _, d := range digests {
		if n, err := objs.Size(d); err == nil {
			sizes[d] = n
		}
	}
	release, err := s.admitStorage(project, s.acl.newBytes(project, sizes))
	if err != nil {
		return err
	}
	defer release()
	return s.acl.add(project, digests...)
}

func storageError(rw http.ResponseWriter, err error) {
	writeError(rw, http.StatusInsufficientStorage, protocol.CodeCapacity, err.Error())
}

// compactOwnership runs after object collections and periodically.
func (s *Server) compactOwnership() {
	objs := s.snaps.Objects()
	if n := s.acl.compact(objs.Has); n > 0 {
		s.logger.Printf("storage: forgot ownership of %d collected objects", n)
	}
}

// StorageUse is a scope's logical storage (quota views, analytics).
type StorageUse struct {
	OwnedBytes    int64 `json:"owned_bytes"`
	ReservedBytes int64 `json:"reserved_bytes,omitempty"`
}

func (s *Server) storageUse(scope string) StorageUse {
	var u StorageUse
	s.acl.mu.Lock()
	defer s.acl.mu.Unlock()
	match := func(p string) bool {
		if scope == "org" || scope == "project/"+p {
			return true
		}
		t, _ := s.org.TeamOf(p)
		return scope == "team/"+t
	}
	for p, n := range s.acl.bytes {
		if match(p) {
			u.OwnedBytes += n
		}
	}
	for p, r := range s.acl.reserved {
		if match(p) {
			u.ReservedBytes += r
		}
	}
	return u
}

// ---------- bounded transfer admission ----------

// transferGate bounds concurrent object transfers (uploads and downloads)
// per identity and in total: a caller waits for a slot (bounded), then is
// told to retry. Backpressure, not a per-scope byte budget.
type transferGate struct {
	total chan struct{}
	mu    sync.Mutex
	per   map[string]int
	max   int
}

func newTransferGate(total, perIdentity int) *transferGate {
	return &transferGate{total: make(chan struct{}, total), per: map[string]int{}, max: perIdentity}
}

func (g *transferGate) acquire(r *http.Request, who string) (func(), bool) {
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		g.mu.Lock()
		if g.per[who] < g.max {
			g.per[who]++
			g.mu.Unlock()
			break
		}
		g.mu.Unlock()
		select {
		case <-r.Context().Done():
			return nil, false
		case <-deadline.C:
			return nil, false
		case <-time.After(20 * time.Millisecond):
		}
	}
	select {
	case g.total <- struct{}{}:
	case <-r.Context().Done():
		g.done(who)
		return nil, false
	case <-deadline.C:
		g.done(who)
		return nil, false
	}
	return func() { <-g.total; g.done(who) }, true
}

func (g *transferGate) done(who string) {
	g.mu.Lock()
	g.per[who]--
	if g.per[who] <= 0 {
		delete(g.per, who)
	}
	g.mu.Unlock()
}
