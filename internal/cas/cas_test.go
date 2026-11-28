package cas

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func digest(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestPutIsContentAddressedImmutableAndAccounted(t *testing.T) {
	s := open(t)
	d, n, created, err := s.Put(strings.NewReader("hello"), "")
	if err != nil || d != digest([]byte("hello")) || n != 5 || !created {
		t.Fatalf("%s %d %v %v", d, n, created, err)
	}
	if _, _, created, _ := s.Put(strings.NewReader("hello"), d); created {
		t.Fatal("identical content published twice")
	}
	if st := s.Stats(); st.Objects != 1 || st.Bytes != 5 {
		t.Fatalf("%+v", st)
	}
	fi, _ := os.Stat(filepath.Join(s.Dir(), objectPath(d)))
	if fi.Mode().Perm()&0o222 != 0 {
		t.Fatalf("object is writable: %v", fi.Mode())
	}
	if _, _, _, err := s.Put(strings.NewReader("other"), d); !errors.Is(err, ErrMismatch) {
		t.Fatalf("mismatched content accepted: %v", err)
	}
	// Accounting survives reopening.
	s2, _ := Open(s.Dir())
	if st := s2.Stats(); st.Objects != 1 || st.Bytes != 5 {
		t.Fatalf("reopened %+v", st)
	}
}

func TestConcurrentWritersOfTheSameContent(t *testing.T) {
	s := open(t)
	body := bytes.Repeat([]byte("x"), 1<<20)
	var wg sync.WaitGroup
	created := make(chan bool, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, c, err := s.Put(bytes.NewReader(body), digest(body))
			if err != nil {
				t.Error(err)
			}
			created <- c
		}()
	}
	wg.Wait()
	close(created)
	n := 0
	for c := range created {
		if c {
			n++
		}
	}
	if n != 1 || s.Stats().Objects != 1 {
		t.Fatalf("%d writers published, %d objects", n, s.Stats().Objects)
	}
	if err := s.Verify(digest(body)); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(filepath.Join(s.Dir(), tmpDir)); len(ents) != 0 {
		t.Fatalf("temporary files left: %d", len(ents))
	}
}

func TestCorruptedObjectIsQuarantinedNeverServed(t *testing.T) {
	s := open(t)
	d, _, _, _ := s.Put(strings.NewReader("good content"), "")
	p := filepath.Join(s.Dir(), objectPath(d))
	os.Chmod(p, 0o644)
	os.WriteFile(p, []byte("evil content"), 0o644)
	r, _, err := s.Open(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(r); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corrupted content served: %v", err)
	}
	r.Close()
	if s.Has(d) || s.Stats().Quarantined != 1 {
		t.Fatal("corrupted object still served")
	}
	// The same content can be stored again.
	if _, _, created, err := s.Put(strings.NewReader("good content"), d); err != nil || !created {
		t.Fatalf("re-store: %v %v", created, err)
	}
}

func TestTraversalAndSymlinkObjectsRejected(t *testing.T) {
	s := open(t)
	for _, bad := range []string{"../../etc/passwd", "", strings.Repeat("A", 64), strings.Repeat("a", 63) + "/"} {
		if _, _, err := s.Open(bad); !errors.Is(err, ErrInvalidDigest) {
			t.Errorf("%q: %v", bad, err)
		}
		if s.Has(bad) {
			t.Errorf("%q reported present", bad)
		}
	}
	// An object replaced by a symlink to a file outside the store.
	outside := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(outside, []byte("secret"), 0o600)
	d := digest([]byte("secret"))
	p := filepath.Join(s.Dir(), objectPath(d))
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.Symlink(outside, p)
	if s.Has(d) {
		t.Fatal("symlink reported as an object")
	}
	if _, _, err := s.Open(d); err == nil {
		t.Fatal("symlinked object opened")
	}
	// The object directory itself replaced by a symlink: os.Root refuses.
	d2 := digest([]byte("other"))
	dir := filepath.Join(s.Dir(), objectsDir, d2[:2])
	os.Symlink(t.TempDir(), dir)
	if _, _, _, err := s.Put(strings.NewReader("other"), d2); err == nil {
		t.Fatal("write followed a symlink out of the store")
	}
}

func TestGCRespectsLiveSetGraceAndLease(t *testing.T) {
	s := open(t)
	keep, _, _, _ := s.Put(strings.NewReader("keep"), "")
	drop, _, _, _ := s.Put(strings.NewReader("drop"), "")
	young, _, _, _ := s.Put(strings.NewReader("young"), "")
	old := time.Now().Add(-time.Hour)
	for _, d := range []string{keep, drop} {
		os.Chtimes(filepath.Join(s.Dir(), objectPath(d)), old, old)
	}
	live := func(mark func(string)) { mark(keep) }
	res, _ := s.GC(live, 10*time.Minute, true)
	if res.Removed != 1 || !s.Has(drop) {
		t.Fatalf("dry run: %+v", res)
	}
	// A lease (capture in progress) blocks collection until released.
	release := s.Lease()
	done := make(chan GCResult)
	go func() { r, _ := s.GC(live, 10*time.Minute, false); done <- r }()
	select {
	case <-done:
		t.Fatal("GC ran during a lease")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	res = <-done
	if res.Removed != 1 || s.Has(drop) || !s.Has(keep) || !s.Has(young) || res.Young != 1 {
		t.Fatalf("%+v", res)
	}
	if st := s.Stats(); st.Objects != 2 {
		t.Fatalf("%+v", st)
	}
}

func TestInterruptedWritesAreCleanedOnOpen(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	s.Close()
	stale := filepath.Join(dir, tmpDir, "interrupted")
	fresh := filepath.Join(dir, tmpDir, "in-progress")
	os.WriteFile(stale, []byte("partial"), 0o600)
	os.WriteFile(fresh, []byte("partial"), 0o600)
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(stale, old, old)
	s2, _ := Open(dir)
	defer s2.Close()
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("stale temporary file kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a possibly active temporary file was removed")
	}
	if s2.Stats().Objects != 0 {
		t.Fatal("a partial write became an object")
	}
}

// A lease held by a stalled publisher (an upload whose body never arrives)
// and a collection waiting for it never block other leases: GC acquires the
// exclusive lease only when none is held and otherwise gives up after its
// bound, removing nothing.
func TestWaitingCollectionNeverBlocksNewLeases(t *testing.T) {
	s := open(t)
	s.gcWait = 500 * time.Millisecond
	drop, _, _, _ := s.Put(strings.NewReader("drop"), "")
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(s.Dir(), objectPath(drop)), old, old)
	stalled := s.Lease()
	gcErr := make(chan error, 1)
	go func() { _, err := s.GC(func(func(string)) {}, time.Minute, false); gcErr <- err }()
	time.Sleep(50 * time.Millisecond) // GC is now waiting for the stalled lease
	got := make(chan struct{})
	go func() { r := s.Lease(); r(); close(got) }()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		stalled()
		t.Fatal("a new Lease() blocked behind a waiting collection and one stalled lease")
	}
	// Nested leases (a job's lease around a publisher's own lease) cannot
	// deadlock against a waiting collection either.
	inner := s.Lease()
	inner()
	if err := <-gcErr; !errors.Is(err, ErrBusy) {
		t.Fatalf("collection under a held lease: %v (want ErrBusy)", err)
	}
	if !s.Has(drop) {
		t.Fatal("a skipped collection removed an object")
	}
	stalled()
	if res, err := s.GC(func(func(string)) {}, time.Minute, false); err != nil || res.Removed != 1 || s.Has(drop) {
		t.Fatalf("collection after the lease was released: %+v %v", res, err)
	}
}

// A reader that consumes exactly an object's size without reaching EOF
// (tar end-of-archive, io.ReadFull) learns about corruption from Close,
// and the object is quarantined.
func TestCloseVerifiesAnObjectNotReadToEOF(t *testing.T) {
	s := open(t)
	content := []byte(strings.Repeat("good content ", 100))
	d, size, _, err := s.Put(bytes.NewReader(content), "")
	if err != nil {
		t.Fatal(err)
	}
	// An intact object read partially closes without error.
	rc, _, _ := s.Open(d)
	io.ReadFull(rc, make([]byte, 10))
	if err := rc.Close(); err != nil {
		t.Fatalf("partial read of an intact object: %v", err)
	}
	p := filepath.Join(s.Dir(), objectPath(d))
	os.Chmod(p, 0o644)
	os.WriteFile(p, bytes.Replace(content, []byte("good"), []byte("evil"), 1), 0o444) // same length
	rc, _, err = s.Open(d)
	if err != nil {
		t.Fatal(err)
	}
	_, rerr := io.ReadFull(rc, make([]byte, size))
	cerr := rc.Close()
	if rerr != nil || !errors.Is(cerr, ErrCorrupt) {
		t.Fatalf("read %v, close %v: want ErrCorrupt from Close", rerr, cerr)
	}
	if s.Has(d) || s.Stats().Quarantined != 1 {
		t.Fatal("corrupted object not quarantined")
	}
}

// An object left truncated (objects are not fsynced by default) is
// replaced when the same content is stored again.
func TestPutRepairsATruncatedObject(t *testing.T) {
	s := open(t)
	content := []byte(strings.Repeat("x", 4096))
	d, _, _, _ := s.Put(bytes.NewReader(content), "")
	p := filepath.Join(s.Dir(), objectPath(d))
	os.Chmod(p, 0o644)
	os.Truncate(p, 0)       // what a power loss can leave
	s, err := Open(s.Dir()) // the restart after it
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, n, created, err := s.Put(bytes.NewReader(content), d)
	if err != nil || !created || n != int64(len(content)) {
		t.Fatalf("re-store: n=%d created=%v err=%v", n, created, err)
	}
	if size, _ := s.Size(d); size != int64(len(content)) {
		t.Fatalf("stored object still has %d bytes", size)
	}
	if err := s.Verify(d); err != nil {
		t.Fatal(err)
	}
	if st := s.Stats(); st.Objects != 1 || st.Bytes != int64(len(content)) || st.Quarantined != 1 {
		t.Fatalf("accounting: %+v", st)
	}
}

// Two readers that detect the same corruption quarantine it once; a reader
// whose corrupted file was already replaced by good content never moves
// the good copy.
func TestQuarantineMovesOnlyTheCorruptedFile(t *testing.T) {
	s := open(t)
	d, _, _, _ := s.Put(strings.NewReader("good content"), "")
	p := filepath.Join(s.Dir(), objectPath(d))
	os.Chmod(p, 0o644)
	os.WriteFile(p, []byte("evil content"), 0o444)
	r1, _, _ := s.Open(d)
	r2, _, _ := s.Open(d)
	if _, err := io.ReadAll(r1); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("first reader: %v", err)
	}
	r1.Close()
	// The content is stored again before the second reader finishes.
	if _, _, created, err := s.Put(strings.NewReader("good content"), d); err != nil || !created {
		t.Fatalf("re-store: %v %v", created, err)
	}
	if _, err := io.ReadAll(r2); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("second reader: %v", err)
	}
	r2.Close()
	if !s.Has(d) || s.Verify(d) != nil {
		t.Fatal("the second reader quarantined the good copy")
	}
	if st := s.Stats(); st.Objects != 1 || st.Quarantined != 1 || st.Bytes != int64(len("good content")) {
		t.Fatalf("accounting: %+v", st)
	}
}
