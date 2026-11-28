package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mihnk/aheadloop/internal/artifact"
	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// Storage bounds in normal operation (CACHE_ARCHITECTURE.md §limits).
//
// Object store (snapshot content and artifacts): a hard admission limit
// (--objects-max-mb) and a soft threshold at 80 %. Every capture and every
// artifact publication reserves the bytes it will add before it stores
// them; a reservation that would exceed the hard limit first triggers a
// collection (unreferenced objects, then the oldest unreferenced
// snapshots) and fails with a clear capacity error if that is not enough.
// Crossing the soft threshold starts a background collection.
//
// Dependency caches cannot be bounded while a tool writes into them; after
// every execution that used one, a background pass (at most every 30 s)
// removes idle instances, least recently used first, until the caches are
// below 90 % of --cache-max-mb and no instance exceeds its max_mb. If they
// remain above the hard limit because every instance is in use, new
// executions run with empty caches (recorded per check) until they are not.

const cacheEnforceEvery = 30 * time.Second

// captureHeld captures a workspace, collecting once when the object store
// is full (outside the loop).
func (e *Engine) captureHeld(ctx context.Context, ws string, o snapshot.Options) (snapshot.Info, func(), error) {
	info, release, err := e.o.Snapshots.CaptureHeld(ctx, ws, o)
	if errors.Is(err, cas.ErrCapacity) {
		e.collectObjects()
		info, release, err = e.o.Snapshots.CaptureHeld(ctx, ws, o)
	}
	switch {
	case errors.Is(err, cas.ErrCapacity):
		e.emit(events.Event{Type: events.StorageLimit, Data: map[string]any{"store": "objects", "error": err.Error()}})
		return info, nil, fmt.Errorf("%w: %v", ErrLimit, err)
	case err != nil:
		return info, nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return info, release, nil
}

// storagePressure starts background enforcement after an execution (loop).
func (e *Engine) storagePressure(a *Attempt) {
	if e.o.Snapshots.Objects().Pressure() && !e.objectsGC {
		e.objectsGC = true
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.collectObjects()
			e.post(func() { e.objectsGC = false })
		}()
	}
	usesProject := false
	for _, u := range a.Mounts {
		usesProject = usesProject || (u.Scope == config.ScopeProject && u.Instance != "")
	}
	if usesProject && !e.cacheEnforcing && time.Since(e.cacheEnforced) > cacheEnforceEvery {
		e.cacheEnforcing = true
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			rep, err := e.PruneCaches(context.Background(), PruneInput{Automatic: true})
			e.post(func() {
				e.cacheEnforcing, e.cacheEnforced = false, time.Now()
				if err == nil {
					over := rep.Total > e.o.CacheMaxBytes
					if over != e.cacheOverLimit {
						e.emit(events.Event{Type: events.StorageLimit, Data: map[string]any{"store": "dependency_caches", "over_hard_limit": over, "bytes": rep.Total}})
					}
					e.cacheOverLimit = over
				}
			})
		}()
	}
}

// runProfile is the executor's run profile, if it reports one.
func runProfile(ex executor.Executor) string {
	if p, ok := ex.(interface{ RunProfile() string }); ok {
		return p.RunProfile()
	}
	return ""
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// trash renames a directory into home/trash and removes it: an interrupted
// removal never leaves a half-deleted cache under its name; trash is
// emptied on start.
func (e *Engine) trash(dir string) error {
	t := filepath.Join(e.o.Home, "trash")
	if err := os.MkdirAll(t, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(t, "rm-")
	if err != nil {
		return err
	}
	if err := os.Rename(dir, filepath.Join(tmp, "x")); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	return os.RemoveAll(tmp)
}

func (e *Engine) emptyTrash() {
	t := filepath.Join(e.o.Home, "trash")
	ents, _ := os.ReadDir(t)
	for _, en := range ents {
		os.RemoveAll(filepath.Join(t, en.Name()))
	}
}

// markArtifacts marks every object of retained artifacts (outside the
// loop, from refs copied on it).
func (e *Engine) markArtifacts(refs [][2]string) func(mark func(string)) {
	return func(mark func(string)) {
		for _, r := range refs {
			if r[1] == "" {
				mark(r[0]) // a single object (provenance)
				continue
			}
			artifact.Objects(e.o.Snapshots.Objects(), r[0], r[1], mark)
		}
	}
}

// storeProvenance stores a build's provenance attestation as an object;
// "" when there is none or it cannot be stored (the
// build result does not depend on it).
func (e *Engine) storeProvenance(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	objs := e.o.Snapshots.Objects()
	release, err := objs.Reserve(int64(len(b)))
	if err != nil {
		return ""
	}
	defer release()
	d, _, _, err := objs.Put(bytes.NewReader(b), "")
	if err != nil {
		return ""
	}
	return d
}
