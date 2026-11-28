package worker

// Verified input trees. A worker materializes the snapshot scope
// of a job once per tree key (the identity's source digest) into
// home/trees/<key>, from objects verified against their digests, and makes
// it read-only. Later executions with the same inputs reuse it:
//
//   - "workspace": "readonly" checks mount the tree itself read-only: no
//     copy at all;
//   - other checks get a private writable copy of the tree: reflink
//     (copy-on-write, Linux FICLONE) where the filesystem supports it, else
//     an in-kernel copy (copy_file_range through io.Copy). Never a hardlink:
//     execution writes can never reach the shared tree.
//
// Before reuse every file of the tree is checked against its recorded size,
// mode and modification time (stat), and the tree is rebuilt on any
// difference; trees are only written by the worker and only mounted
// read-only, so content changes would need the worker's own user (see
// docs/architecture/DISTRIBUTED_ARCHITECTURE.md). Leases protect trees in use
// from eviction; eviction keeps the total under trees_max_mb; interrupted
// builds leave only temporary directories, removed at start.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

var treeKeyRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

type treeMeta struct {
	Key     string           `json:"key"`
	Entries []snapshot.Entry `json:"entries"`
	Stats   map[string]fstat `json:"stats"`
	Bytes   int64            `json:"bytes"`
	Built   time.Time        `json:"built"`
	Used    time.Time        `json:"used"`
}

type fstat struct {
	Size  int64       `json:"size"`
	Mode  fs.FileMode `json:"mode"`
	MTime int64       `json:"mtime"`
}

type trees struct {
	dir   string
	max   int64
	mu    sync.Mutex
	lease map[string]int
	build map[string]*sync.Mutex
}

func openTrees(dir string, maxBytes int64) (*trees, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	t := &trees{dir: dir, max: maxBytes, lease: map[string]int{}, build: map[string]*sync.Mutex{}}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		n := e.Name()
		if len(n) > 4 && n[:5] == ".tmp-" || (e.IsDir() && !exists(filepath.Join(dir, n+".json"))) {
			t.removeAll(filepath.Join(dir, n)) // interrupted build
		}
	}
	return t, nil
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// removeAll deletes a tree (its directories are read-only).
func (t *trees) removeAll(p string) {
	filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(q, 0o700)
		}
		return nil
	})
	os.RemoveAll(p)
}

func (t *trees) path(key string) string { return filepath.Join(t.dir, key) }

// acquire returns a verified read-only tree for key with entries, building
// it from the object store when missing or damaged. release must be called.
func (t *trees) acquire(objs *cas.Store, key string, entries []snapshot.Entry) (string, bool, func(), error) {
	if !treeKeyRE.MatchString(key) {
		return "", false, nil, errors.New("invalid tree key")
	}
	t.mu.Lock()
	bl := t.build[key]
	if bl == nil {
		bl = &sync.Mutex{}
		t.build[key] = bl
	}
	t.lease[key]++
	t.mu.Unlock()
	release := func() {
		t.mu.Lock()
		t.lease[key]--
		if t.lease[key] <= 0 {
			delete(t.lease, key)
		}
		t.mu.Unlock()
	}
	bl.Lock()
	defer bl.Unlock()
	// metadata equality is not proof of content equality.
	// A reused tree is re-hashed against the manifest before every use; the
	// stat check only rejects obvious changes cheaply first.
	if meta, ok := t.load(key); ok && sameEntries(meta.Entries, entries) && t.intact(key, meta) && verifyContent(t.path(key), entries) == nil {
		meta.Used = time.Now().UTC()
		t.saveMeta(meta)
		return t.path(key), true, release, nil
	}
	t.removeAll(t.path(key))
	os.Remove(t.path(key) + ".json")
	if err := t.buildTree(objs, key, entries); err != nil {
		release()
		return "", false, nil, err
	}
	return t.path(key), false, release, nil
}

func sameEntries(a, b []snapshot.Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (t *trees) load(key string) (treeMeta, bool) {
	var m treeMeta
	b, err := os.ReadFile(t.path(key) + ".json")
	if err != nil || json.Unmarshal(b, &m) != nil || m.Key != key {
		return m, false
	}
	return m, true
}

func (t *trees) saveMeta(m treeMeta) error {
	b, _ := json.Marshal(m)
	tmp := t.path(m.Key) + ".json.tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, t.path(m.Key)+".json")
}

// intact checks every file against the stat recorded when the tree was
// built from verified objects.
func (t *trees) intact(key string, m treeMeta) bool {
	root := t.path(key)
	n := 0
	ok := true
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			ok = false
			return filepath.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		fi, err := os.Lstat(p)
		st, known := m.Stats[filepath.ToSlash(rel)]
		if err != nil || !known || fi.Size() != st.Size || fi.Mode() != st.Mode || fi.ModTime().UnixNano() != st.MTime {
			ok = false
			return filepath.SkipAll
		}
		n++
		return nil
	})
	return ok && n == len(m.Stats)
}

// verifyContent re-hashes every file of a tree against its manifest entry
// (digest and size), checks symlink targets, and refuses anything the
// manifest does not name. Files are hashed concurrently.
func verifyContent(root string, entries []snapshot.Entry) error {
	want := make(map[string]snapshot.Entry, len(entries))
	var files []snapshot.Entry
	for _, e := range entries {
		want[e.Path] = e
		if e.Type == "file" {
			files = append(files, e)
		}
	}
	var extra error
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			extra = err
			return filepath.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		e, ok := want[filepath.ToSlash(rel)]
		switch {
		case !ok:
			extra = fmt.Errorf("unexpected file %s", rel)
		case e.Type == "symlink":
			if tgt, err := os.Readlink(p); err != nil || tgt != e.Target {
				extra = fmt.Errorf("symlink %s changed", rel)
			}
		case !d.Type().IsRegular():
			extra = fmt.Errorf("%s is not a regular file", rel)
		}
		if extra != nil {
			return filepath.SkipAll
		}
		return nil
	})
	if extra != nil {
		return extra
	}
	errs := make([]error, len(files))
	snapshot.ParallelEach(len(files), func(i int) {
		e := files[i]
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(e.Path)))
		if err != nil {
			errs[i] = err
			return
		}
		defer f.Close()
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err == nil && (n != e.Size || hex.EncodeToString(h.Sum(nil)) != e.Digest) {
			err = fmt.Errorf("%s does not match its manifest digest", e.Path)
		}
		errs[i] = err
	})
	return errors.Join(errs...)
}

// buildTree materializes entries (verified reads) into a temporary
// directory, makes it read-only and publishes it by rename.
func (t *trees) buildTree(objs *cas.Store, key string, entries []snapshot.Entry) error {
	tmp, err := os.MkdirTemp(t.dir, ".tmp-")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(tmp)
	if err != nil {
		os.RemoveAll(tmp)
		return err
	}
	err = snapshot.MaterializeManifest(objs, snapshot.Manifest{Entries: entries}, root, nil)
	root.Close()
	if err != nil {
		t.removeAll(tmp)
		return err
	}
	m := treeMeta{Key: key, Entries: entries, Stats: map[string]fstat{}, Built: time.Now().UTC(), Used: time.Now().UTC()}
	var dirs []string
	walkErr := filepath.WalkDir(tmp, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if d.Type().IsRegular() {
			fi, _ := os.Lstat(p)
			os.Chmod(p, fi.Mode().Perm()&0o555) // read-only
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(tmp, p)
		m.Stats[filepath.ToSlash(rel)] = fstat{Size: fi.Size(), Mode: fi.Mode(), MTime: fi.ModTime().UnixNano()}
		m.Bytes += fi.Size()
		return nil
	})
	if walkErr != nil {
		t.removeAll(tmp)
		return walkErr
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	for _, d := range dirs {
		os.Chmod(d, 0o555)
	}
	os.Chmod(tmp, 0o755) // the root must stay listable for the container user
	if err := t.saveMeta(m); err != nil {
		t.removeAll(tmp)
		return err
	}
	if err := os.Rename(tmp, t.path(key)); err != nil {
		t.removeAll(tmp)
		os.Remove(t.path(key) + ".json")
		return err
	}
	t.evict()
	return nil
}

// evict removes the least recently used trees without leases while the
// total exceeds the bound.
func (t *trees) evict() {
	if t.max <= 0 {
		return
	}
	ents, _ := os.ReadDir(t.dir)
	var all []treeMeta
	var total int64
	for _, e := range ents {
		if !e.IsDir() || !treeKeyRE.MatchString(e.Name()) {
			continue
		}
		if m, ok := t.load(e.Name()); ok {
			all = append(all, m)
			total += m.Bytes
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Used.Before(all[j].Used) })
	for _, m := range all {
		if total <= t.max {
			return
		}
		t.mu.Lock()
		busy := t.lease[m.Key] > 0
		t.mu.Unlock()
		if busy {
			continue
		}
		t.removeAll(t.path(m.Key))
		os.Remove(t.path(m.Key) + ".json")
		total -= m.Bytes
	}
}

// keys lists the trees present, most recently used first (locality hints).
func (t *trees) keys(max int) []string {
	ents, _ := os.ReadDir(t.dir)
	var all []treeMeta
	for _, e := range ents {
		if e.IsDir() && treeKeyRE.MatchString(e.Name()) {
			if m, ok := t.load(e.Name()); ok {
				all = append(all, m)
			}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Used.After(all[j].Used) })
	var out []string
	for i, m := range all {
		if i >= max {
			break
		}
		out = append(out, m.Key)
	}
	return out
}

// copyTree makes a private writable copy of a tree: directories and
// symlinks recreated (never followed), files cloned (reflink) or copied.
// It reports the method used.
func copyTree(src, dst string) (string, error) {
	mode := ""
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(l, target)
		case d.Type().IsRegular():
			fi, err := d.Info()
			if err != nil {
				return err
			}
			m, err := cloneFile(p, target, fi.Mode().Perm()|0o200)
			if mode == "" || m == "copy" {
				mode = m
			}
			return err
		}
		return fmt.Errorf("unexpected file type in tree: %s", rel)
	})
	if mode == "" {
		mode = "copy"
	}
	return mode, err
}

func plainCopy(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in) // copy_file_range on Linux
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
