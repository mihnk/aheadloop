package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/cas"
)

var ctx = context.Background()

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func paths(m Manifest) map[string]bool {
	out := map[string]bool{}
	for _, e := range m.Entries {
		out[e.Path] = true
	}
	return out
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func TestGitSelectionIncludesUntrackedRespectsIgnoreAndSecrets(t *testing.T) {
	ws := t.TempDir()
	git(t, ws, "init", "-q")
	write(t, ws, "main.go", "package main")
	write(t, ws, ".gitignore", "build/\n*.tmp\n")
	write(t, ws, "deleted.go", "package main")
	git(t, ws, "add", "-A")
	git(t, ws, "commit", "-qm", "init")
	os.Remove(filepath.Join(ws, "deleted.go"))
	write(t, ws, "new.go", "package main // untracked")
	write(t, ws, "build/out.bin", "ignored")
	write(t, ws, "x.tmp", "ignored")
	write(t, ws, ".env", "SECRET=1")
	write(t, ws, "certs/server.key", "secret")
	write(t, ws, ".aheadloop/session", "sess")
	_, m, err := Hash(ctx, ws, Options{})
	if err != nil {
		t.Fatal(err)
	}
	p := paths(m)
	for _, want := range []string{"main.go", ".gitignore", "new.go"} {
		if !p[want] {
			t.Errorf("missing %s", want)
		}
	}
	for _, not := range []string{"deleted.go", "build/out.bin", "x.tmp", ".env", "certs/server.key", ".aheadloop/session"} {
		if p[not] {
			t.Errorf("must not include %s", not)
		}
	}
}

func TestProjectExcludePatterns(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a/node_modules/x.js", "1")
	write(t, ws, "logs/today.log", "1")
	write(t, ws, "docs/gen/out.md", "1")
	write(t, ws, "docs/keep.md", "1")
	_, m, err := Hash(ctx, ws, Options{NoGit: true, Exclude: []string{"node_modules/", "*.log", "docs/gen/"}})
	if err != nil {
		t.Fatal(err)
	}
	p := paths(m)
	if p["a/node_modules/x.js"] || p["logs/today.log"] || p["docs/gen/out.md"] || !p["docs/keep.md"] {
		t.Fatal(p)
	}
}

func TestIdentityCoversContentModeAndNewFiles(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "run.sh", "echo")
	h1, _, _ := Hash(ctx, ws, Options{NoGit: true})
	os.Chmod(filepath.Join(ws, "run.sh"), 0o755)
	h2, _, _ := Hash(ctx, ws, Options{NoGit: true})
	write(t, ws, "new", "x")
	h3, _, _ := Hash(ctx, ws, Options{NoGit: true})
	if h1 == h2 || h2 == h3 {
		t.Fatal("identity misses mode or new files")
	}
}

func TestSymlinkSafety(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a/real.txt", "x")
	os.Symlink("real.txt", filepath.Join(ws, "a/inside"))
	if _, _, err := Hash(ctx, ws, Options{NoGit: true}); err != nil {
		t.Fatalf("inside symlink rejected: %v", err)
	}
	os.Symlink("../../etc/passwd", filepath.Join(ws, "a/escape"))
	_, _, err := Hash(ctx, ws, Options{NoGit: true})
	var le *LimitError
	if !errors.As(err, &le) {
		t.Fatalf("escaping symlink accepted: %v", err)
	}
	os.Remove(filepath.Join(ws, "a/escape"))
	os.Symlink("/etc/passwd", filepath.Join(ws, "abs"))
	if _, _, err := Hash(ctx, ws, Options{NoGit: true}); !errors.As(err, &le) {
		t.Fatal("absolute symlink accepted")
	}
}

func TestLimits(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "big", string(make([]byte, 2048)))
	var le *LimitError
	if _, _, err := Hash(ctx, ws, Options{NoGit: true, MaxFile: 1024}); !errors.As(err, &le) {
		t.Fatal("file limit not enforced")
	}
	write(t, ws, "b", "1")
	if _, _, err := Hash(ctx, ws, Options{NoGit: true, MaxFiles: 1}); !errors.As(err, &le) {
		t.Fatal("file count limit not enforced")
	}
	if _, _, err := Hash(ctx, ws, Options{NoGit: true, MaxTotal: 1000}); !errors.As(err, &le) {
		t.Fatal("total limit not enforced")
	}
}

func TestCaptureImmutableVerifiedAndConcurrent(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a.go", "package a")
	write(t, ws, "sub/b.go", "package sub")
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	hashes := make([]string, 8)
	for i := range hashes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := st.Capture(ctx, ws, Options{NoGit: true})
			if err != nil {
				t.Error(err)
				return
			}
			hashes[i] = info.Hash
		}()
	}
	wg.Wait()
	for _, h := range hashes {
		if h != hashes[0] {
			t.Fatal("concurrent captures disagree")
		}
	}
	h := hashes[0]
	if err := st.Verify(ctx, h); err != nil {
		t.Fatal(err)
	}
	write(t, ws, "a.go", "package changed")
	if err := st.Verify(ctx, h); err != nil {
		t.Fatal("stored snapshot changed with the workspace")
	}
	dst := t.TempDir()
	if err := st.Materialize(h, filepath.Join(dst, "w"), nil); err != nil {
		t.Fatal(err)
	}
	got, _, _ := Hash(ctx, filepath.Join(dst, "w"), Options{NoGit: true})
	if got != h {
		t.Fatal("materialized workspace differs")
	}
	// Writes in the materialized copy never reach the store.
	write(t, filepath.Join(dst, "w"), "a.go", "mutated")
	if err := st.Verify(ctx, h); err != nil {
		t.Fatal(err)
	}
}

func TestPrune(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a", "1")
	st, _ := NewStore(t.TempDir())
	info, _ := st.Capture(ctx, ws, Options{NoGit: true})
	if n, _ := st.Prune(0, func(h string) bool { return h == info.Hash }); n != 0 || !st.Exists(info.Hash) {
		t.Fatal("protected snapshot pruned")
	}
	if n, _ := st.Prune(0, func(string) bool { return false }); n != 1 || st.Exists(info.Hash) {
		t.Fatal("unprotected snapshot kept")
	}
}

func FuzzMatcherNeverPanics(f *testing.F) {
	f.Add("a/b/c.log", "*.log")
	f.Fuzz(func(t *testing.T, rel, pat string) {
		NewMatcher([]string{pat}).Excluded(rel)
	})
}

func TestInputSetMatching(t *testing.T) {
	s := NewInputSet([]string{"go.mod", "services/billing/", "libs/*/", "*.md", "tools"})
	for rel, want := range map[string]bool{
		"go.mod": true, "go.sum": false, "services/billing/a.go": true, "services/billing": false,
		"services/billingx/a.go": false, "libs/money/m.go": true, "libs/x": false, "README.md": true,
		"docs/README.md": false, "tools/gen.go": true, "tools": true,
	} {
		if got := s.Match(rel); got != want {
			t.Errorf("%s: got %v want %v", rel, got, want)
		}
	}
}

func TestInputDigestTracksOnlyDeclaredInputs(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "svc/a/x.go", "1")
	write(t, ws, "other/y.go", "1")
	set := NewInputSet([]string{"svc/a/"})
	digest := func() string {
		_, m, err := Hash(ctx, ws, Options{NoGit: true})
		if err != nil {
			t.Fatal(err)
		}
		d, _ := set.Digest(m)
		return d
	}
	d0 := digest()
	write(t, ws, "other/y.go", "2")
	if digest() != d0 {
		t.Fatal("an undeclared change changed the input identity")
	}
	steps := []func(){
		func() { write(t, ws, "svc/a/x.go", "2") },                                                     // modify
		func() { write(t, ws, "svc/a/new.go", "1") },                                                   // add
		func() { os.Rename(filepath.Join(ws, "svc/a/new.go"), filepath.Join(ws, "svc/a/renamed.go")) }, // rename
		func() { os.Remove(filepath.Join(ws, "svc/a/renamed.go")) },                                    // delete
		func() { os.Chmod(filepath.Join(ws, "svc/a/x.go"), 0o755) },                                    // mode
	}
	seen := map[string]bool{d0: true}
	for i, f := range steps {
		f()
		d := digest()
		if i != 3 && seen[d] {
			t.Fatalf("step %d did not change the input identity", i)
		}
		seen[d] = true
	}
}

func TestCaptureDeduplicatesContentAndMaterializesSelection(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a/x", "same")
	write(t, ws, "b/y", "same")
	write(t, ws, "c/z", "other")
	st, _ := NewStore(t.TempDir())
	i1, err := st.Capture(ctx, ws, Options{NoGit: true})
	if err != nil || i1.NewObjects != 2 {
		t.Fatalf("%+v %v (identical content must be stored once)", i1, err)
	}
	write(t, ws, "c/z", "changed")
	i2, _ := st.Capture(ctx, ws, Options{NoGit: true})
	if i2.NewObjects != 1 || i2.Reused {
		t.Fatalf("only the changed file should be stored: %+v", i2)
	}
	i3, _ := st.Capture(ctx, ws, Options{NoGit: true})
	if !i3.Reused || i3.NewObjects != 0 {
		t.Fatalf("unchanged workspace: %+v", i3)
	}
	dst := filepath.Join(t.TempDir(), "w")
	set := NewInputSet([]string{"a/"})
	if err := st.Materialize(i2.Hash, dst, set.Match); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a/x")); err != nil {
		t.Fatal("declared input missing")
	}
	if _, err := os.Stat(filepath.Join(dst, "b")); err == nil {
		t.Fatal("undeclared directory materialized")
	}
	// Collecting objects keeps everything a stored snapshot references.
	if res, _ := st.CollectObjects(0, false); res.Removed != 0 || res.Live != 3 {
		t.Fatalf("collect with both snapshots stored: %+v", res)
	}
	st.Prune(0, func(h string) bool { return h == i2.Hash })
	if res, _ := st.CollectObjects(0, false); res.Removed != 1 || res.Live != 2 {
		t.Fatalf("collect: %+v (only the replaced c/z content is unreferenced)", res)
	}
	if err := st.Verify(ctx, i2.Hash); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyTreeSnapshotsAreStillRead(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a.txt", "1")
	h, m, _ := Hash(ctx, ws, Options{NoGit: true})
	root := t.TempDir()
	st, _ := NewStore(root)
	// The legacy full-copy layout: <hash>/{tree,manifest.json,info.json}.
	write(t, filepath.Join(root, h, "tree"), "a.txt", "1")
	mb, _ := json.Marshal(m)
	os.WriteFile(filepath.Join(root, h, "manifest.json"), mb, 0o600)
	os.WriteFile(filepath.Join(root, h, "info.json"), []byte(`{"hash":"`+h+`","files":1}`), 0o600)
	if err := st.Verify(ctx, h); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "w")
	if err := st.Materialize(h, dst, nil); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := Hash(ctx, dst, Options{NoGit: true}); got != h {
		t.Fatal("legacy snapshot materialized differently")
	}
	if s := st.Stats(); s.Legacy != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestObserverReusesStatValidatedDigestsButNotRacyOnes(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a.txt", "1")
	write(t, ws, "b.txt", "1")
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(ws, "a.txt"), old, old)
	os.Chtimes(filepath.Join(ws, "b.txt"), old, old)
	ob := NewObserver(4)
	o1, _ := ob.Observe(ctx, ws, Options{NoGit: true})
	o2, _ := ob.Observe(ctx, ws, Options{NoGit: true})
	if o1.Basis != "full" || o2.Basis != "stat-validated" || o2.Rehashed != 0 || o1.Hash != o2.Hash {
		t.Fatalf("%+v %+v", o1, o2)
	}
	write(t, ws, "a.txt", "2") // new mtime: re-read
	o3, _ := ob.Observe(ctx, ws, Options{NoGit: true})
	full, _, _ := Hash(ctx, ws, Options{NoGit: true})
	if o3.Rehashed != 1 || o3.Hash != full {
		t.Fatalf("%+v", o3)
	}
	// a.txt was modified just now: it stays racy and is re-read again.
	o4, _ := ob.Observe(ctx, ws, Options{NoGit: true})
	if o4.Rehashed != 1 {
		t.Fatalf("racy file trusted: %+v", o4)
	}
}

func TestTamperedManifestRejected(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a.txt", "1")
	st, _ := NewStore(t.TempDir())
	info, _ := st.Capture(ctx, ws, Options{NoGit: true})
	p := filepath.Join(st.Root, info.Hash, "manifest.json")
	b, _ := os.ReadFile(p)
	os.WriteFile(p, bytes.Replace(b, []byte(`"a.txt"`), []byte(`"../a.txt"`), 1), 0o600)
	if err := st.Materialize(info.Hash, t.TempDir(), nil); err == nil {
		t.Fatal("tampered manifest materialized")
	}
}

// what publication guarantees. A missing object (lost
// after a power failure, or deleted) is detected and stored again by the
// next capture; a truncated object is never materialised.
func TestMissingAndTruncatedObjectsHeal(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a.txt", "content a")
	write(t, ws, "b.txt", "content b")
	st, _ := NewStore(t.TempDir())
	i1, _ := st.Capture(ctx, ws, Options{NoGit: true})
	m, _ := st.Manifest(i1.Hash)
	obj := func(d string) string { return filepath.Join(st.Root, ObjectsDir, "objects", "sha256", d[:2], d) }
	// Missing object: the snapshot is not reused as complete; it is re-stored.
	os.Remove(obj(m.Entries[0].Digest))
	i2, err := st.Capture(ctx, ws, Options{NoGit: true})
	if err != nil || i2.Reused || i2.NewObjects != 1 || st.Verify(ctx, i1.Hash) != nil {
		t.Fatalf("missing object not healed: %+v %v", i2, err)
	}
	// Truncated object (a power loss before the content reached the disk):
	// materialisation fails, the object is quarantined, a capture heals it.
	os.Chmod(obj(m.Entries[1].Digest), 0o644)
	os.Truncate(obj(m.Entries[1].Digest), 0)
	if err := st.Materialize(i1.Hash, filepath.Join(t.TempDir(), "w"), nil); err == nil {
		t.Fatal("a truncated object was materialised")
	}
	if _, err := st.Capture(ctx, ws, Options{NoGit: true}); err != nil || st.Verify(ctx, i1.Hash) != nil {
		t.Fatalf("truncated object not healed: %v", err)
	}
}

func TestDurableModeAndCapacity(t *testing.T) {
	ws := t.TempDir()
	write(t, ws, "a.txt", strings.Repeat("x", 4000))
	st, _ := NewStore(t.TempDir())
	st.Objects().Durable = true
	st.Objects().SetLimits(1000, 800)
	if _, err := st.Capture(ctx, ws, Options{NoGit: true}); !errors.Is(err, cas.ErrCapacity) {
		t.Fatalf("capture above the hard limit: %v", err)
	}
	if s := st.Objects().Stats(); s.Bytes != 0 || s.Reserved != 0 {
		t.Fatalf("a refused capture stored or reserved content: %+v", s)
	}
	st.Objects().SetLimits(1<<20, 1<<19)
	if _, err := st.Capture(ctx, ws, Options{NoGit: true}); err != nil || !st.Objects().Stats().Durable {
		t.Fatalf("durable capture: %v", err)
	}
}

// the persistent index reuses digests only for unchanged files; a
// same-size write that restores the modification time, a replaced file
// and a deletion are all detected (they change ctime, inode or the entry
// set), and the result always equals a full hash.
func TestHashIndexedDetectsPreservedTimestampsAndReplacement(t *testing.T) {
	ws := t.TempDir()
	idx := filepath.Join(t.TempDir(), "index.json")
	write(t, ws, "a.txt", "aaaa")
	write(t, ws, "b.txt", "bbbb")
	write(t, ws, "c.txt", "cccc")
	old := time.Now().Add(-time.Hour)
	for _, f := range []string{"a.txt", "b.txt", "c.txt"} {
		os.Chtimes(filepath.Join(ws, f), old, old)
	}
	o := Options{NoGit: true}
	check := func(want int) {
		t.Helper()
		h, _, n, err := HashIndexed(ctx, ws, o, idx)
		full, _, _ := Hash(ctx, ws, o)
		if err != nil || h != full || n != want {
			t.Fatalf("indexed %s (read %d, want %d) vs full %s: %v", h, n, want, full, err)
		}
	}
	check(3) // no index yet
	check(0) // unchanged: nothing read
	// Same size, mtime restored: ctime changes, so it is read again.
	os.WriteFile(filepath.Join(ws, "a.txt"), []byte("AAAA"), 0o644)
	os.Chtimes(filepath.Join(ws, "a.txt"), old, old)
	check(1)
	// Replaced by another file of equal size and times (new inode).
	os.WriteFile(filepath.Join(ws, "b2.tmp"), []byte("BBBB"), 0o644)
	os.Chtimes(filepath.Join(ws, "b2.tmp"), old, old)
	os.Rename(filepath.Join(ws, "b2.tmp"), filepath.Join(ws, "b.txt"))
	check(1)
	// Deleted and renamed files change the entry set.
	os.Remove(filepath.Join(ws, "c.txt"))
	os.Rename(filepath.Join(ws, "a.txt"), filepath.Join(ws, "d.txt"))
	h, _, _, _ := HashIndexed(ctx, ws, o, idx)
	full, _, _ := Hash(ctx, ws, o)
	if h != full {
		t.Fatal("deletion or rename missed")
	}
	// A damaged index is ignored (everything read).
	os.WriteFile(idx, []byte("{garbage"), 0o600)
	h, _, n, _ := HashIndexed(ctx, ws, o, idx)
	if h != full || n != 2 {
		t.Fatalf("damaged index: read %d", n)
	}
}
