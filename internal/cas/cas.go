// Package cas is Aheadloop's local content-addressed object store.
//
// Objects are immutable files named by the SHA-256 digest of their content
// (objects/sha256/<2 hex>/<64 hex>). It is deliberately small: it stores
// blobs for one daemon home, it is not a distributed or general-purpose
// filesystem.
//
// Guarantees:
//   - Atomic publication: content is written completely to tmp/, made
//     read-only and hard-linked into place. Link never replaces an existing
//     object, so a published object is never rewritten, and a process that
//     dies mid-write leaves only a temporary file (removed on Open and by
//     GC). Objects are not fsynced one by one (on macOS that costs ~8 ms per
//     file): after a power loss an object may be truncated
//     or empty; that is caught by the verified read below, quarantined, and
//     the content is stored again by the next capture. It is never used.
//     Durable (daemon --durable-objects) fsyncs every new object instead.
//   - Integrity: every read is verified against the digest while it
//     streams, and Close verifies the rest of an object the caller did not
//     read to its end. A mismatch quarantines the object and fails the read
//     (or Close); a corrupted object is never used. Storing content whose
//     object exists with another size (truncated by a power loss) replaces
//     the damaged object.
//   - Confinement: all paths are derived from validated digests and opened
//     through os.Root, which refuses to leave the store directory (no path
//     traversal, no symlink escape); objects must be regular files.
//   - Concurrency: any number of writers and readers run concurrently;
//     garbage collection takes an exclusive lease, so it never deletes an
//     object a running capture or materialisation is about to reference.
//     Objects younger than the grace period are never collected. A
//     collection never makes new leases wait: it acquires the exclusive
//     lease only when no lease is held, polls for a bounded time
//     (GCWait) and otherwise skips the cycle with ErrBusy. One stalled
//     lease holder therefore delays collection, never other writers.
//
// The store trusts the operating-system user that owns it (see
// docs/security.md): digests detect corruption, they are
// not signatures.
package cas

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"sync"
	"time"
)

// Errors.
var (
	ErrInvalidDigest = errors.New("cas: invalid digest")
	ErrNotFound      = errors.New("cas: object not found")
	ErrCorrupt       = errors.New("cas: object content does not match its digest")
	ErrMismatch      = errors.New("cas: content does not match the expected digest")
	// ErrCapacity: storing the content would exceed the hard limit.
	ErrCapacity = errors.New("object store capacity reached")
	// ErrBusy: a collection was skipped because leases stayed held for
	// longer than GCWait (nothing was removed; a later collection retries).
	ErrBusy = errors.New("cas: collection skipped: the store stayed leased")
)

const (
	objectsDir    = "objects/sha256"
	tmpDir        = "tmp"
	quarantineDir = "quarantine"
	// TempGrace is how old a temporary file must be before it is treated as
	// an interrupted write and removed.
	TempGrace = time.Hour
	// GCWait bounds how long a collection waits for the leases held when it
	// starts (it never blocks new leases while it waits).
	GCWait = 15 * time.Second
)

// Store is a local content-addressed store.
type Store struct {
	dir  string
	root *os.Root
	gc   sync.RWMutex // shared: writers and readers; exclusive: GC (TryLock only)
	qmu  sync.Mutex   // serializes quarantining
	// gcWait overrides GCWait (tests).
	gcWait time.Duration

	mu       sync.Mutex
	objects  int64
	bytes    int64
	corrupt  int64
	reserved int64
	hard     int64 // admission limit (0: none)
	soft     int64 // collection threshold (0: none)
	now      func() time.Time

	// Durable fsyncs every new object and its directory before Put returns
	// (off by default, see the package documentation).
	Durable bool
}

// Stats is the store's accounting.
type Stats struct {
	Dir         string `json:"dir"`
	Objects     int64  `json:"objects"`
	Bytes       int64  `json:"bytes"`
	Quarantined int64  `json:"quarantined"` // corrupted objects detected since open
	Reserved    int64  `json:"reserved"`    // admitted, not yet stored
	HardLimit   int64  `json:"hard_limit"`
	SoftLimit   int64  `json:"soft_limit"`
	Durable     bool   `json:"durable"`
}

// SetLimits sets the hard admission limit and the soft collection
// threshold in bytes (0: none).
func (s *Store) SetLimits(hard, soft int64) {
	s.mu.Lock()
	s.hard, s.soft = hard, soft
	s.mu.Unlock()
}

// Reserve admits n more bytes of new content, or fails with ErrCapacity
// when the stored, reserved and requested bytes would exceed the hard
// limit. Concurrent writers reserve before they store, so together they
// never exceed it. release returns the reservation (call it once the
// content is stored or abandoned).
func (s *Store) Reserve(n int64) (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hard > 0 && s.bytes+s.reserved+n > s.hard {
		return nil, fmt.Errorf("%w: %d bytes stored, %d reserved, %d more needed, limit %d (aheadloop cache prune, or raise --objects-max-mb)",
			ErrCapacity, s.bytes, s.reserved, n, s.hard)
	}
	s.reserved += n
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			s.reserved -= n
			s.mu.Unlock()
		})
	}, nil
}

// Pressure reports whether stored plus reserved bytes exceed the soft
// threshold (collection should run).
func (s *Store) Pressure() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.soft > 0 && s.bytes+s.reserved > s.soft
}

// ValidDigest reports whether d is a lower-case hex SHA-256 digest.
func ValidDigest(d string) bool {
	if len(d) != 64 {
		return false
	}
	for i := 0; i < len(d); i++ {
		c := d[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func objectPath(d string) string { return objectsDir + "/" + d[:2] + "/" + d }

// Open opens (creating) a store in dir, removes interrupted writes older
// than TempGrace and computes the accounting.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{objectsDir, tmpDir, quarantineDir} {
		if err := root.MkdirAll(d, 0o700); err != nil {
			root.Close()
			return nil, err
		}
	}
	s := &Store{dir: dir, root: root, now: time.Now}
	s.cleanTemp(TempGrace)
	if err := s.account(); err != nil {
		root.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the store.
func (s *Store) Close() error { return s.root.Close() }

// Dir returns the store directory.
func (s *Store) Dir() string { return s.dir }

// Lease takes a shared lease that keeps GC from running until release is
// called. Hold it from the first Put of a capture until its manifest is
// published, and while materialising. A Lease never waits for a pending
// collection (GC acquires the exclusive lease only by TryLock), so leases
// may also nest; it waits only while a collection is actually running.
func (s *Store) Lease() (release func()) {
	s.gc.RLock()
	return s.gc.RUnlock
}

func (s *Store) account() error {
	var n, b int64
	err := fs.WalkDir(s.root.FS(), objectsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && ValidDigest(d.Name()) {
			if fi, err := d.Info(); err == nil {
				n++
				b += fi.Size()
			}
		}
		return nil
	})
	s.mu.Lock()
	s.objects, s.bytes = n, b
	s.mu.Unlock()
	return err
}

// Stats returns the current accounting.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Dir: s.dir, Objects: s.objects, Bytes: s.bytes, Quarantined: s.corrupt, Reserved: s.reserved, HardLimit: s.hard, SoftLimit: s.soft, Durable: s.Durable}
}

// Has reports whether a regular object file exists for d (its content is
// verified when it is read).
func (s *Store) Has(d string) bool {
	if !ValidDigest(d) {
		return false
	}
	fi, err := s.root.Lstat(objectPath(d))
	return err == nil && fi.Mode().IsRegular()
}

func randName() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return hex.EncodeToString(b)
}

// Put stores the content of r. If want is not empty and the content's
// digest differs, nothing is stored and ErrMismatch is returned (for
// example, a workspace file changed between hashing and storing). created
// reports whether a new object was published.
func (s *Store) Put(r io.Reader, want string) (digest string, size int64, created bool, err error) {
	if want != "" && !ValidDigest(want) {
		return "", 0, false, ErrInvalidDigest
	}
	tmp := tmpDir + "/" + randName()
	f, err := s.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", 0, false, err
	}
	defer s.root.Remove(tmp) // after Link (or on failure) the temporary name goes
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(f, h), r)
	if err == nil && s.Durable {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, false, err
	}
	digest = hex.EncodeToString(h.Sum(nil))
	if want != "" && digest != want {
		return digest, size, false, ErrMismatch
	}
	if err := s.root.Chmod(tmp, 0o444); err != nil {
		return "", 0, false, err
	}
	obj := objectPath(digest)
	if err := s.root.MkdirAll(path.Dir(obj), 0o700); err != nil {
		return "", 0, false, err
	}
	err = s.root.Link(tmp, obj)
	if errors.Is(err, fs.ErrExist) {
		// Content with this digest is already stored (written concurrently
		// or earlier). An object of another size (or not a regular file)
		// is damaged, for example truncated by a power loss: it is
		// quarantined and replaced by the content just verified. An object
		// of the right size is verified whenever it is read.
		if fi, lerr := s.root.Lstat(obj); lerr == nil && (!fi.Mode().IsRegular() || fi.Size() != size) {
			s.quarantine(digest, fi)
			err = s.root.Link(tmp, obj)
		}
	}
	switch {
	case err == nil:
		created = true
		if s.Durable {
			if d, err := s.root.Open(path.Dir(obj)); err == nil {
				d.Sync()
				d.Close()
			}
		}
		s.mu.Lock()
		s.objects++
		s.bytes += size
		s.mu.Unlock()
	case errors.Is(err, fs.ErrExist):
		// Identical content stored concurrently.
	default:
		return "", 0, false, err
	}
	return digest, size, created, nil
}

// PutFile stores a file's content, which must hash to want.
func (s *Store) PutFile(name, want string) (created bool, err error) {
	f, err := os.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, _, created, err = s.Put(f, want)
	return created, err
}

// verifying reads an object and fails with ErrCorrupt at EOF if the
// content does not match the digest. Close verifies what the caller did
// not read (a reader that stops before EOF, such as a tar reader at the
// end-of-archive marker, still learns that the object is corrupted).
type verifying struct {
	s       *Store
	d       string
	f       *os.File
	fi      fs.FileInfo // the opened file (quarantine moves only this file)
	h       hash.Hash
	done    bool
	corrupt bool
}

func (v *verifying) Read(p []byte) (int, error) {
	if v.corrupt {
		return 0, fmt.Errorf("%w: %s", ErrCorrupt, v.d[:12])
	}
	n, err := v.f.Read(p)
	v.h.Write(p[:n])
	if errors.Is(err, io.EOF) && !v.done {
		v.done = true
		if hex.EncodeToString(v.h.Sum(nil)) != v.d {
			v.corrupt = true
			v.s.quarantine(v.d, v.fi)
			return n, fmt.Errorf("%w: %s", ErrCorrupt, v.d[:12])
		}
	}
	return n, err
}

// Close verifies the rest of the object if it was not read to its end and
// fails with ErrCorrupt (quarantining the object) on a mismatch.
func (v *verifying) Close() error {
	var verr error
	switch {
	case v.corrupt:
		verr = fmt.Errorf("%w: %s", ErrCorrupt, v.d[:12])
	case !v.done:
		if _, err := io.Copy(v.h, v.f); err != nil {
			verr = fmt.Errorf("cas: verifying %s: %w", v.d[:12], err)
		} else {
			v.done = true
			if hex.EncodeToString(v.h.Sum(nil)) != v.d {
				v.corrupt = true
				v.s.quarantine(v.d, v.fi)
				verr = fmt.Errorf("%w: %s", ErrCorrupt, v.d[:12])
			}
		}
	}
	if err := v.f.Close(); verr == nil {
		verr = err
	}
	return verr
}

// Open returns a verified reader for an object: the final Read fails with
// ErrCorrupt (and the object is quarantined) if its content does not match.
func (s *Store) Open(d string) (io.ReadCloser, int64, error) {
	if !ValidDigest(d) {
		return nil, 0, ErrInvalidDigest
	}
	fi, err := s.root.Lstat(objectPath(d))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, fmt.Errorf("%w: %s", ErrNotFound, d[:12])
	}
	if err != nil {
		return nil, 0, err
	}
	if !fi.Mode().IsRegular() {
		s.quarantine(d, fi)
		return nil, 0, fmt.Errorf("%w: %s is not a regular file", ErrCorrupt, d[:12])
	}
	f, err := s.root.Open(objectPath(d))
	if err != nil {
		return nil, 0, err
	}
	ofi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return &verifying{s: s, d: d, f: f, fi: ofi, h: sha256.New()}, ofi.Size(), nil
}

// CopyTo writes an object to name inside dst (a root for the destination
// tree, so the write cannot escape it). The object is verified while it is
// copied; on corruption the partial file is removed.
func (s *Store) CopyTo(d string, dst *os.Root, name string, perm fs.FileMode) error {
	r, _, err := s.Open(d)
	if err != nil {
		return err
	}
	defer r.Close()
	out, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		dst.Remove(name)
	}
	return err
}

// Verify reads an object completely and checks its digest.
func (s *Store) Verify(d string) error {
	r, _, err := s.Open(d)
	if err != nil {
		return err
	}
	defer r.Close()
	_, err = io.Copy(io.Discard, r)
	return err
}

// quarantine moves a corrupted object out of the object namespace so it is
// never served again (the next capture of that content stores it anew).
// Only the file that was found corrupted (bad) is moved: when two readers
// detect the same corruption, or the content was stored again meanwhile,
// the current object is left alone and nothing is counted twice.
func (s *Store) quarantine(d string, bad fs.FileInfo) {
	s.qmu.Lock()
	defer s.qmu.Unlock()
	obj := objectPath(d)
	fi, err := s.root.Lstat(obj)
	if err != nil || bad == nil || !os.SameFile(fi, bad) {
		return
	}
	if s.root.Rename(obj, quarantineDir+"/"+d+"."+randName()) != nil && s.root.Remove(obj) != nil {
		return
	}
	s.mu.Lock()
	s.objects--
	s.bytes -= fi.Size()
	s.corrupt++
	s.mu.Unlock()
}

// GCResult reports a collection.
type GCResult struct {
	Scanned      int   `json:"scanned"`
	Live         int   `json:"live"`
	Young        int   `json:"young"` // unreferenced but within the grace period
	Removed      int   `json:"removed"`
	RemovedBytes int64 `json:"removed_bytes"`
	DryRun       bool  `json:"dry_run,omitempty"`
}

// GC removes objects that live does not report and that are older than
// grace. It holds the exclusive lease, so no capture or materialisation
// runs concurrently. With dryRun nothing is removed.
//
// The exclusive lease is taken only when no lease is held (TryLock, polled
// for at most GCWait): a waiting collection never blocks new leases, so a
// stalled lease holder (an upload whose body never arrives) cannot stall
// every other writer. If leases stay held, GC removes nothing and returns
// ErrBusy.
func (s *Store) GC(live func(mark func(digest string)), grace time.Duration, dryRun bool) (GCResult, error) {
	if !s.lockGC() {
		return GCResult{DryRun: dryRun}, ErrBusy
	}
	defer s.gc.Unlock()
	marked := map[string]bool{}
	live(func(d string) { marked[d] = true })
	res := GCResult{DryRun: dryRun}
	cutoff := s.now().Add(-grace)
	err := fs.WalkDir(s.root.FS(), objectsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !ValidDigest(d.Name()) {
			return nil
		}
		res.Scanned++
		if marked[d.Name()] {
			res.Live++
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if fi.ModTime().After(cutoff) {
			res.Young++
			return nil
		}
		res.Removed++
		res.RemovedBytes += fi.Size()
		if !dryRun {
			if s.root.Remove(p) == nil {
				s.mu.Lock()
				s.objects--
				s.bytes -= fi.Size()
				s.mu.Unlock()
			}
		}
		return nil
	})
	if !dryRun {
		s.cleanTemp(grace)
		s.cleanQuarantine(7 * 24 * time.Hour)
	}
	return res, err
}

// lockGC acquires the exclusive lease without ever queueing behind (and
// thereby blocking) readers; false after GCWait.
func (s *Store) lockGC() bool {
	wait := s.gcWait
	if wait <= 0 {
		wait = GCWait
	}
	deadline := time.Now().Add(wait)
	pause := time.Millisecond
	for {
		if s.gc.TryLock() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(pause)
		pause = min(2*pause, 50*time.Millisecond)
	}
}

func (s *Store) cleanTemp(older time.Duration) {
	s.removeOld(tmpDir, older)
}

func (s *Store) cleanQuarantine(older time.Duration) {
	s.removeOld(quarantineDir, older)
}

func (s *Store) removeOld(dir string, older time.Duration) {
	ents, err := fs.ReadDir(s.root.FS(), dir)
	if err != nil {
		return
	}
	cutoff := s.now().Add(-older)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.ModTime().Before(cutoff) {
			s.root.RemoveAll(dir + "/" + e.Name())
		}
	}
}

// Size returns a stored object's size (not verified; reads verify).
func (s *Store) Size(d string) (int64, error) {
	if !ValidDigest(d) {
		return 0, ErrInvalidDigest
	}
	fi, err := s.root.Stat(objectPath(d))
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}
