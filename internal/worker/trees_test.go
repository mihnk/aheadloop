package worker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

func key(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func store(t *testing.T, files map[string]string) (*cas.Store, []snapshot.Entry) {
	t.Helper()
	objs, err := cas.Open(filepath.Join(t.TempDir(), "objects"))
	if err != nil {
		t.Fatal(err)
	}
	var es []snapshot.Entry
	for p, c := range files {
		d, n, _, err := objs.Put(bytes.NewReader([]byte(c)), "")
		if err != nil {
			t.Fatal(err)
		}
		es = append(es, snapshot.Entry{Path: p, Type: "file", Size: n, Digest: d})
	}
	m := snapshot.Manifest{Entries: es}
	sortEntries(m.Entries)
	return objs, m.Entries
}

func sortEntries(es []snapshot.Entry) {
	for i := 1; i < len(es); i++ {
		for j := i; j > 0 && es[j].Path < es[j-1].Path; j-- {
			es[j], es[j-1] = es[j-1], es[j]
		}
	}
}

func unlock(dir string) {
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o700)
		}
		return nil
	})
}

func TestTreesReuseVerifyEvictAndRecover(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trees")
	t.Cleanup(func() { unlock(dir) })
	objs, es := store(t, map[string]string{"a.txt": "alpha", "d/b.txt": strings.Repeat("b", 4000)})
	tr, err := openTrees(dir, 1) // tiny bound: every unleased tree is evictable
	if err != nil {
		t.Fatal(err)
	}
	k1 := key("one")
	p1, reused, rel1, err := tr.acquire(objs, k1, es)
	if err != nil || reused {
		t.Fatalf("first acquire: %v reused=%v", err, reused)
	}
	// A leased tree survives eviction caused by building another tree.
	_, _, rel2, err := tr.acquire(objs, key("two"), es[:1])
	if err != nil {
		t.Fatal(err)
	}
	rel2()
	if _, err := os.Stat(filepath.Join(p1, "a.txt")); err != nil {
		t.Fatal("a leased tree was evicted")
	}
	// The tree is read-only; a private copy is writable and writes never
	// reach the tree (no hardlinks).
	if err := os.WriteFile(filepath.Join(p1, "a.txt"), []byte("x"), 0o644); err == nil {
		t.Fatal("tree file is writable")
	}
	ws := filepath.Join(t.TempDir(), "ws")
	mode, err := copyTree(p1, ws)
	if err != nil || (mode != "copy" && mode != "reflink") {
		t.Fatalf("copy: %v %s", err, mode)
	}
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(p1, "a.txt")); string(b) != "alpha" {
		t.Fatalf("an execution write reached the shared tree: %q", b)
	}
	rel1()
	// Reuse is verified: same entries and intact files.
	_, reused, rel, _ := tr.acquire(objs, k1, es)
	rel()
	if !reused {
		t.Fatal("intact tree not reused")
	}
	// Tampering (as the worker's own user) is detected and the tree rebuilt.
	f := filepath.Join(p1, "d", "b.txt")
	os.Chmod(filepath.Dir(f), 0o700)
	os.Chmod(f, 0o600)
	os.WriteFile(f, []byte("tampered"), 0o444)
	_, reused, rel, err = tr.acquire(objs, k1, es)
	rel()
	if err != nil || reused {
		t.Fatalf("tampered tree reused: %v", err)
	}
	if b, _ := os.ReadFile(f); string(b) != strings.Repeat("b", 4000) {
		t.Fatal("tree not rebuilt from verified objects")
	}
	// Different entries under the same key: rebuilt, never served.
	_, reused, rel, _ = tr.acquire(objs, k1, es[:1])
	rel()
	if reused {
		t.Fatal("a tree with other entries was reused")
	}
	// Interrupted build: temporary directories are removed at open.
	os.MkdirAll(filepath.Join(dir, ".tmp-crash", "x"), 0o755)
	if _, err := openTrees(dir, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".tmp-crash")); err == nil {
		t.Fatal("interrupted build left behind")
	}
	// Corrupted object store content never becomes a tree.
	objs2, es2 := store(t, map[string]string{"c.txt": "gamma"})
	op := filepath.Join(objs2.Dir(), "objects", "sha256", es2[0].Digest[:2], es2[0].Digest)
	os.Chmod(op, 0o644)
	os.WriteFile(op, []byte("GAMMA"), 0o444)
	if _, _, _, err := tr.acquire(objs2, key("three"), es2); err == nil {
		t.Fatal("tree built from a corrupted object")
	}
	if _, _, _, err := tr.acquire(objs, "../escape", es); err == nil {
		t.Fatal("unsafe tree key accepted")
	}
}

// metadata equality is not proof of content equality. A
// same-size change with the original mode and timestamps restored passes the
// stat check, but is detected by re-hashing; the tree is rebuilt from
// verified objects and never served. Extra files are refused too.
func TestTreeSameSizeCorruptionWithPreservedTimestamps(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trees")
	t.Cleanup(func() { unlock(dir) })
	objs, es := store(t, map[string]string{"a.txt": "alpha-content", "d/b.txt": strings.Repeat("b", 4000)})
	tr, err := openTrees(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	k := key("same-size")
	p, _, rel, err := tr.acquire(objs, k, es)
	if err != nil {
		t.Fatal(err)
	}
	rel()
	f := filepath.Join(p, "d", "b.txt")
	fi, _ := os.Stat(f)
	os.Chmod(filepath.Dir(f), 0o700)
	os.Chmod(f, 0o600)
	os.WriteFile(f, []byte(strings.Repeat("X", 4000)), 0o600) // same size
	os.Chmod(f, fi.Mode().Perm())
	os.Chmod(filepath.Dir(f), 0o555)
	os.Chtimes(f, fi.ModTime(), fi.ModTime()) // timestamps restored
	if g, _ := os.Stat(f); g.Size() != fi.Size() || !g.ModTime().Equal(fi.ModTime()) || g.Mode() != fi.Mode() {
		t.Fatal("test setup: metadata not preserved")
	}
	meta, _ := tr.load(k)
	if !tr.intact(k, meta) {
		t.Fatal("test setup: the stat check should not notice this change")
	}
	p2, reused, rel, err := tr.acquire(objs, k, es)
	if err != nil {
		t.Fatal(err)
	}
	rel()
	if reused {
		t.Fatal("tree with same-size, timestamp-preserving corruption was reused")
	}
	if b, _ := os.ReadFile(filepath.Join(p2, "d", "b.txt")); string(b) != strings.Repeat("b", 4000) {
		t.Fatal("rebuilt tree still corrupt")
	}
	// An extra file is refused (rebuilt).
	os.Chmod(p2, 0o700)
	os.WriteFile(filepath.Join(p2, "planted.sh"), []byte("x"), 0o444)
	os.Chmod(p2, 0o555)
	if verifyContent(p2, es) == nil {
		t.Fatal("extra file accepted")
	}
}
