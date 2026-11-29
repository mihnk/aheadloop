package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// Dependency caches (docs/architecture/CACHE_ARCHITECTURE.md).
//
// A project-scoped cache instance is a directory under
// home/caches/v2/<project>/<cache>/<instance>, selected by the project, the
// cache declaration, the image, the platform and the content of the cache's
// key files. Its metadata lives next to it (<instance>.json), outside the
// mounted directory, so a check cannot rewrite it. Instances are mutable,
// never identified and never verification evidence.

func hasProjectCache(def config.Resolved) bool {
	for _, c := range def.Caches {
		if c.Scope == config.ScopeProject {
			return true
		}
	}
	return false
}

// cacheFree reports whether an attempt may start now as far as its cache
// instances are concerned (loop): an exclusive instance admits one writer,
// or any number of read-only users, and no instance being pruned is used.
func (e *Engine) cacheFree(a *Attempt) bool {
	for _, u := range a.Mounts {
		if u.Instance == "" {
			continue
		}
		if e.pruning[u.Instance] {
			return false
		}
		l := e.cacheBusy[u.Instance]
		if u.Writers != config.WritersExclusive || l == nil {
			continue
		}
		if l.writers > 0 || (!u.ReadOnly && l.readers > 0) {
			return false
		}
	}
	return true
}

func (e *Engine) lockCaches(a *Attempt, delta int) {
	for _, u := range a.Mounts {
		if u.Instance == "" {
			continue
		}
		l := e.cacheBusy[u.Instance]
		if l == nil {
			l = &cacheLock{}
			e.cacheBusy[u.Instance] = l
		}
		if u.ReadOnly {
			l.readers += delta
		} else {
			l.writers += delta
		}
		if l.readers <= 0 && l.writers <= 0 {
			delete(e.cacheBusy, u.Instance)
		}
	}
}

// CacheInstance describes one project-scoped cache instance.
type CacheInstance struct {
	Project   string    `json:"project"`
	Cache     string    `json:"cache"`
	Instance  string    `json:"instance"`
	Path      string    `json:"path"` // mount path inside the container
	Writers   string    `json:"writers"`
	MaxMB     int       `json:"max_mb,omitempty"`
	ImageRef  string    `json:"image_ref,omitempty"`
	ImageID   string    `json:"image_id,omitempty"`
	Platform  string    `json:"platform,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	LastUsed  time.Time `json:"last_used"`
	Uses      int       `json:"uses"`
	// Measured (not stored).
	Bytes  int64  `json:"bytes"`
	Files  int    `json:"files"`
	InUse  bool   `json:"in_use"`
	Legacy bool   `json:"legacy,omitempty"` // a legacy-layout cache directory (unused)
	Dir    string `json:"dir"`
}

func (e *Engine) cacheRoot() string { return filepath.Join(e.o.Home, "caches") }

// touchCaches records the use of project cache instances (worker
// goroutine; metadata writes are atomic and per instance).
func (e *Engine) touchCaches(a *Attempt, uses []CacheUse) {
	now := time.Now().UTC()
	for _, u := range uses {
		dir := e.cacheDir(a.ProjectID, u)
		meta := dir + ".json"
		var ci CacheInstance
		if b, err := os.ReadFile(meta); err == nil {
			json.Unmarshal(b, &ci)
		}
		if ci.Instance != u.Instance {
			ci = CacheInstance{Project: a.ProjectID, Cache: u.Name, Instance: u.Instance, Path: u.Path, Writers: u.Writers, MaxMB: u.MaxMB,
				ImageRef: a.Environment.ImageRef, ImageID: a.Environment.ImageID, Platform: a.Environment.Platform, CreatedAt: now}
		}
		ci.LastUsed, ci.MaxMB = now, u.MaxMB
		ci.Uses++
		os.MkdirAll(filepath.Dir(dir), 0o700)
		b, _ := json.Marshal(ci)
		tmp := meta + ".tmp-" + a.ID
		if os.WriteFile(tmp, b, 0o600) == nil {
			os.Rename(tmp, meta)
		}
	}
}

// dirSize walks a directory without following symlinks (bounded).
func dirSize(ctx context.Context, dir string) (bytes int64, files int) {
	const maxEntries = 2_000_000
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil || files > maxEntries {
			return filepath.SkipAll
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				bytes += fi.Size()
				files++
			}
		}
		return nil
	})
	return
}

// scanCaches lists cache instances and legacy cache directories with
// measured sizes (outside the loop; busy is the loop's in-use set).
func (e *Engine) scanCaches(ctx context.Context, busy map[string]bool) []CacheInstance {
	var out []CacheInstance
	root := e.cacheRoot()
	ents, _ := os.ReadDir(root)
	for _, p := range ents {
		if !p.IsDir() || p.Name() == cacheLayout {
			continue
		}
		// Legacy layout: caches/<project>/<cache>.
		caches, _ := os.ReadDir(filepath.Join(root, p.Name()))
		for _, c := range caches {
			if !c.IsDir() {
				continue
			}
			dir := filepath.Join(root, p.Name(), c.Name())
			ci := CacheInstance{Project: p.Name(), Cache: c.Name(), Legacy: true, Dir: dir}
			if fi, err := os.Stat(dir); err == nil {
				ci.LastUsed = fi.ModTime().UTC()
			}
			ci.Bytes, ci.Files = dirSize(ctx, dir)
			out = append(out, ci)
		}
	}
	projects, _ := os.ReadDir(filepath.Join(root, cacheLayout))
	for _, p := range projects {
		caches, _ := os.ReadDir(filepath.Join(root, cacheLayout, p.Name()))
		for _, c := range caches {
			insts, _ := os.ReadDir(filepath.Join(root, cacheLayout, p.Name(), c.Name()))
			for _, in := range insts {
				if !in.IsDir() {
					continue
				}
				dir := filepath.Join(root, cacheLayout, p.Name(), c.Name(), in.Name())
				ci := CacheInstance{Project: p.Name(), Cache: c.Name(), Instance: in.Name(), Dir: dir}
				if b, err := os.ReadFile(dir + ".json"); err == nil {
					var m CacheInstance
					if json.Unmarshal(b, &m) == nil && m.Instance == in.Name() {
						m.Dir = dir
						ci = m
					}
				}
				if ci.LastUsed.IsZero() {
					if fi, err := os.Stat(dir); err == nil {
						ci.LastUsed = fi.ModTime().UTC()
					}
				}
				ci.InUse = busy[in.Name()]
				ci.Bytes, ci.Files = dirSize(ctx, dir)
				out = append(out, ci)
			}
		}
	}
	// An executor that keeps caches outside the directories (Docker
	// volumes) reports their sizes, added to the directory's own content
	// (written before volumes were used, or by another executor), so
	// neither escapes the size bound.
	if cs, ok := e.o.Executor.(cacheStore); ok {
		dirs := make([]string, len(out))
		for i, ci := range out {
			dirs[i] = ci.Dir
		}
		if sizes, ok := cs.CacheSizes(ctx, dirs); ok {
			for i := range out {
				out[i].Bytes += sizes[out[i].Dir]
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastUsed.After(out[j].LastUsed) })
	return out
}

// cacheStore is an executor that keeps dependency caches outside their
// host directories (the Docker executor's cache volumes).
type cacheStore interface {
	CacheSizes(ctx context.Context, dirs []string) (map[string]int64, bool)
	RemoveCache(dir string) error
}

// CacheStorage is the measured storage of all cache layers.
type CacheStorage struct {
	MeasuredAt time.Time `json:"measured_at"`
	Objects    cas.Stats `json:"objects"`   // snapshot content objects (immutable, shared by all projects' snapshots)
	Snapshots  int       `json:"snapshots"` // stored snapshot manifests
	Legacy     int       `json:"legacy_snapshots"`
	Results    int       `json:"results"` // completed-result entries
	Artifacts  int       `json:"artifacts"`
	// ArtifactBytes is the logical size of retained artifacts (their content
	// is part of Objects, deduplicated).
	ArtifactBytes int64           `json:"artifact_bytes"`
	ResultHits    int             `json:"result_hits"`
	DepBytes      int64           `json:"dependency_bytes"`
	DepCount      int             `json:"dependency_instances"`
	Instances     []CacheInstance `json:"instances"`
	Limits        CacheLimits     `json:"limits"`
}

// CacheLimits are the configured bounds.
type CacheLimits struct {
	DependencyMaxBytes int64         `json:"dependency_max_bytes"`
	DependencyTTL      time.Duration `json:"dependency_ttl_ns"`
	ObjectsMaxBytes    int64         `json:"objects_max_bytes"`
	MaxResults         int           `json:"max_results"`
	ResultTTL          time.Duration `json:"result_ttl_ns"`
	MaxSnapshots       int           `json:"max_snapshots"`
}

func (e *Engine) limits() CacheLimits {
	return CacheLimits{DependencyMaxBytes: e.o.CacheMaxBytes, DependencyTTL: e.o.CacheTTL, ObjectsMaxBytes: e.o.ObjectsMaxBytes,
		MaxResults: e.o.Limits.MaxResults, ResultTTL: e.o.ResultTTL, MaxSnapshots: e.o.Limits.MaxSnapshots}
}

// CacheStatus measures every cache layer now (walks cache directories).
func (e *Engine) CacheStatus(ctx context.Context) (*CacheStorage, error) {
	busy := map[string]bool{}
	st := &CacheStorage{Limits: e.limits()}
	if err := e.do(func() {
		for k := range e.cacheBusy {
			busy[k] = true
		}
		st.Results = len(e.results)
		st.Artifacts, st.ArtifactBytes = e.artifactStorage()
		for _, r := range e.results {
			st.ResultHits += r.Hits
		}
	}); err != nil {
		return nil, err
	}
	ss := e.o.Snapshots.Stats()
	st.Objects, st.Snapshots, st.Legacy = ss.Objects, ss.Snapshots, ss.Legacy
	st.Instances = e.scanCaches(ctx, busy)
	for _, c := range st.Instances {
		st.DepBytes += c.Bytes
		st.DepCount++
	}
	st.MeasuredAt = time.Now().UTC()
	cp := *st
	cp.Instances = nil
	e.do(func() { e.cacheStat = &cp })
	return st, nil
}

// CacheResults lists completed-result entries (newest first).
func (e *Engine) CacheResults(project string, limit int) []ResultEntry {
	var out []ResultEntry
	e.do(func() {
		for _, r := range e.results {
			if project == "" || r.ProjectID == project {
				out = append(out, *r)
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return page(out, 0, limit)
}

// PruneInput selects what to remove. Without flags, prune applies the
// configured bounds only: expired result entries, cache instances that are
// unused for CacheTTL or above their size bound, legacy cache directories,
// the oldest dependency instances while above CacheMaxBytes, and object
// content no stored snapshot references. Active objects are never removed.
type PruneInput struct {
	DryRun bool `json:"dry_run,omitempty"`
	// AllResults removes every completed-result entry (evidence is kept).
	AllResults bool `json:"all_results,omitempty"`
	// AllDependencies removes every dependency cache instance not in use.
	AllDependencies bool `json:"all_dependencies,omitempty"`
	// Automatic is the daemon's own enforcement: dependency caches
	// only, down to the soft target (90 % of --cache-max-mb); legacy
	// directories and result entries are left to an explicit prune.
	Automatic bool `json:"-"`
}

// PruneItem is one removal (or, in a dry run, a removal that would happen).
type PruneItem struct {
	Kind   string `json:"kind"` // result | dependency | objects
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes,omitempty"`
	Reason string `json:"reason"`
}

// PruneReport lists what prune removed or would remove.
type PruneReport struct {
	DryRun  bool          `json:"dry_run"`
	Items   []PruneItem   `json:"items"`
	Bytes   int64         `json:"bytes"`
	Objects cas.GCResult  `json:"objects"`
	Kept    []PruneItem   `json:"kept,omitempty"` // protected (in use)
	Errors  []string      `json:"errors,omitempty"`
	Before  *CacheStorage `json:"-"`
	// Total is the size of the dependency caches after the prune.
	Total int64 `json:"dependency_bytes_after"`
}

// PruneCaches applies cache retention (see PruneInput). Instances that a
// running execution uses are never removed: they are reserved on the loop
// before deletion, and the scheduler holds executions that need a reserved
// instance until the prune finishes.
func (e *Engine) PruneCaches(ctx context.Context, in PruneInput) (*PruneReport, error) {
	rep := &PruneReport{DryRun: in.DryRun, Items: []PruneItem{}}
	busy := map[string]bool{}
	if err := e.do(func() {
		for k := range e.cacheBusy {
			busy[k] = true
		}
		if in.Automatic {
			return
		}
		now := time.Now()
		for _, ent := range e.results {
			reason := ""
			switch {
			case in.AllResults:
				reason = "all result entries requested"
			case !now.Before(ent.ExpiresAt):
				reason = "expired"
			case e.evidence[ent.Evidence] == nil:
				reason = "evidence no longer stored"
			}
			if reason == "" {
				continue
			}
			rep.Items = append(rep.Items, PruneItem{Kind: "result", Name: ent.Check + " " + ent.Identity[:12], Reason: reason})
			if !in.DryRun {
				e.dropResult(ent)
			}
		}
	}); err != nil {
		return nil, err
	}
	insts := e.scanCaches(ctx, busy)
	var total int64
	for _, c := range insts {
		if !c.Legacy {
			total += c.Bytes
		}
	}
	type removal struct {
		c      CacheInstance
		reason string
	}
	var remove []removal
	has := func(c CacheInstance) bool {
		for _, x := range remove {
			if x.c.Dir == c.Dir {
				return true
			}
		}
		return false
	}
	for _, c := range insts {
		reason := ""
		switch {
		case c.Legacy && in.Automatic:
			continue
		case c.Legacy:
			reason = "cache directory of the legacy layout (no longer used)"
		case in.AllDependencies:
			reason = "all dependency caches requested"
		case time.Since(c.LastUsed) > e.o.CacheTTL:
			reason = "unused for longer than the cache TTL"
		case c.MaxMB > 0 && c.Bytes > int64(c.MaxMB)<<20:
			reason = "above its max_mb bound"
		}
		if reason == "" {
			continue
		}
		if c.InUse {
			rep.Kept = append(rep.Kept, PruneItem{Kind: "dependency", Name: cacheName(c), Bytes: c.Bytes, Reason: "in use by a running execution"})
			continue
		}
		remove = append(remove, removal{c, reason})
		if !c.Legacy {
			total -= c.Bytes
		}
	}
	// Global bound: least recently used idle instances first (automatic
	// enforcement goes down to the soft target).
	target := e.o.CacheMaxBytes
	if in.Automatic {
		target = e.o.CacheMaxBytes / 10 * 9
	}
	for i := len(insts) - 1; i >= 0 && total > target; i-- {
		c := insts[i]
		if c.Legacy || c.InUse || has(c) {
			continue
		}
		remove = append(remove, removal{c, "dependency caches above the global bound (least recently used)"})
		total -= c.Bytes
	}
	if !in.DryRun && len(remove) > 0 {
		// Reserve on the loop, re-checking that nothing started using them.
		e.do(func() {
			kept := remove[:0]
			for _, x := range remove {
				if x.c.Instance != "" && e.cacheBusy[x.c.Instance] != nil {
					rep.Kept = append(rep.Kept, PruneItem{Kind: "dependency", Name: cacheName(x.c), Bytes: x.c.Bytes, Reason: "in use by a running execution"})
					continue
				}
				if x.c.Instance != "" {
					e.pruning[x.c.Instance] = true
				}
				kept = append(kept, x)
			}
			remove = kept
		})
	}
	for _, x := range remove {
		rep.Items = append(rep.Items, PruneItem{Kind: "dependency", Name: cacheName(x.c), Bytes: x.c.Bytes, Reason: x.reason})
		rep.Bytes += x.c.Bytes
		if in.DryRun {
			continue
		}
		if err := e.removeCacheDir(x.c.Dir); err != nil {
			total += x.c.Bytes
			rep.Errors = append(rep.Errors, cacheName(x.c)+": "+err.Error())
		}
		os.Remove(x.c.Dir + ".json")
	}
	if !in.DryRun {
		e.do(func() {
			for _, x := range remove {
				delete(e.pruning, x.c.Instance)
			}
			e.dispatch()
		})
	}
	rep.Total = total
	if in.Automatic {
		if len(rep.Items) > 0 {
			e.emit(events.Event{Type: events.CachePruned, Data: map[string]any{"items": len(rep.Items), "bytes": rep.Bytes, "automatic": true}})
		}
		return rep, nil
	}
	// Snapshot content objects: unreferenced objects beyond the grace period.
	var refs [][2]string
	e.do(func() { refs = e.artifactRefs() })
	gc, err := e.o.Snapshots.CollectObjects(10*time.Minute, in.DryRun, e.markArtifacts(refs))
	if err != nil {
		rep.Errors = append(rep.Errors, "objects: "+err.Error())
	}
	rep.Objects = gc
	if gc.Removed > 0 {
		rep.Items = append(rep.Items, PruneItem{Kind: "objects", Name: "snapshot content", Bytes: gc.RemovedBytes, Reason: "no stored snapshot references them"})
		rep.Bytes += gc.RemovedBytes
	}
	if !in.DryRun {
		e.emit(events.Event{Type: events.CachePruned, Data: map[string]any{"items": len(rep.Items), "bytes": rep.Bytes, "objects_removed": gc.Removed}})
	}
	return rep, nil
}

func cacheName(c CacheInstance) string {
	if c.Legacy {
		return c.Project + "/" + c.Cache + " (legacy)"
	}
	return c.Project + "/" + c.Cache + "/" + c.Instance
}

// removeCacheDir deletes a cache directory that must lie inside
// home/caches (defence in depth against a corrupted path).
func (e *Engine) removeCacheDir(dir string) error {
	root := e.cacheRoot() + string(filepath.Separator)
	clean := filepath.Clean(dir)
	if !strings.HasPrefix(clean, root) {
		return errors.New("refusing to remove a directory outside the cache root")
	}
	fi, err := os.Lstat(clean)
	if errors.Is(err, fs.ErrNotExist) {
		if cs, ok := e.o.Executor.(cacheStore); ok {
			return cs.RemoveCache(clean) // a volume can outlive its directory
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return os.Remove(clean) // a symlink or file is removed itself, never followed
	}
	if cs, ok := e.o.Executor.(cacheStore); ok {
		if err := cs.RemoveCache(clean); err != nil {
			return err // the directory stays: the volume is retried with it
		}
	}
	return e.trash(clean) // renamed first: an interrupted removal leaves nothing half-deleted
}

// inputChanges compares each planned check with the same check of the
// session's previous request (outside the loop; reads that request's
// snapshot manifest to name changed paths).
func (e *Engine) inputChanges(prevID string, plans map[string]*planned, cur snapshot.Manifest) map[string]*InputChange {
	if prevID == "" {
		return nil
	}
	prev, err := e.Request(prevID)
	if err != nil {
		return nil
	}
	var prevM *snapshot.Manifest
	out := map[string]*InputChange{}
	for name, p := range plans {
		cs := prev.check(name)
		if cs == nil || cs.Inputs == nil {
			continue
		}
		ch := &InputChange{Since: prev.ID}
		if !p.pending && cs.Identity == p.identity {
			ch.Unchanged = true
			out[name] = ch
			continue
		}
		ch.Components = evidence.Changes(cs.Inputs, &p.inputs) // pending checks: finalised in advance
		if cs.Inputs.SourceDigest != p.inputs.SourceDigest {
			if prevM == nil {
				m, err := e.o.Snapshots.Manifest(prev.Snapshot)
				if err != nil {
					out[name] = ch
					continue
				}
				prevM = &m
			}
			var set *snapshot.InputSet
			if len(p.def.Inputs) > 0 {
				s := snapshot.NewInputSet(p.def.Inputs)
				set = &s
			}
			ch.Paths, ch.More = snapshot.Changed(*prevM, cur, set, 10)
		}
		out[name] = ch
	}
	return out
}
