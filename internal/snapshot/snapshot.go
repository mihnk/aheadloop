// Package snapshot captures immutable, content-addressed workspace snapshots.
//
// File selection:
//   - In a git work tree, the candidate set is `git ls-files --cached --others
//     --exclude-standard`: tracked files plus untracked files that are not
//     ignored. Ignored files are never included implicitly. Tracked files that
//     were deleted in the work tree are absent from the snapshot.
//   - Outside git, every regular file and symlink under the workspace is a
//     candidate.
//   - Always excluded: `.git/`, `.aheadloop/`, the built-in sensitive-file
//     patterns (DefaultExcludes) and the project's snapshot.exclude patterns.
//
// Identity: SHA-256 over a sorted manifest of (path, type, executable bit,
// content digest or symlink target). Timestamps and ownership are not part of
// identity. The hash identifies source content only; it does not establish
// execution equivalence (image, configuration and environment are separate
// inputs of the verification identity).
//
// Storage: file contents live in a content-addressed object store
// (internal/cas) shared by all snapshots, so capturing a workspace copies
// only content that is not stored yet; a snapshot itself is its manifest.
// Snapshots captured by earlier versions (a full "tree" copy) are still read.
package snapshot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mihnk/aheadloop/internal/cas"
)

// DefaultExcludes are sensitive or machine-local files never captured unless
// the project explicitly removes them from consideration (not supported in
// these exclusions are unconditional).
var DefaultExcludes = []string{
	".git/", ".aheadloop/",
	".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*",
	".netrc", ".npmrc", ".pypirc", ".ssh/", ".aws/", ".gnupg/", ".docker/config.json",
}

// Options control selection and limits.
type Options struct {
	Exclude  []string
	MaxFile  int64
	MaxTotal int64
	MaxFiles int
	NoGit    bool // force filesystem walk (tests)
}

// Entry is one manifest line.
type Entry struct {
	Path   string `json:"path"`
	Type   string `json:"type"` // file | symlink
	Exec   bool   `json:"exec,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Digest string `json:"digest,omitempty"` // file content sha256
	Target string `json:"target,omitempty"` // symlink target
}

// Manifest is sorted by path.
type Manifest struct {
	Entries []Entry  `json:"entries"`
	Bytes   int64    `json:"bytes"`
	Skipped []string `json:"skipped,omitempty"` // special files skipped
}

// Hash returns the tree identity.
func (m Manifest) Hash() string {
	h := sha256.New()
	for _, e := range m.Entries {
		x := "0"
		if e.Exec {
			x = "1"
		}
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s%s\n", e.Path, e.Type, x, e.Digest, e.Target)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LimitError reports a capture rejected by a configured limit or safety rule.
type LimitError struct{ Msg string }

func (e *LimitError) Error() string { return "snapshot: " + e.Msg }

// Matcher decides exclusion. Patterns use path.Match syntax:
//   - "name" or "*.log" (no slash): matches the final path component;
//   - "dir/" (trailing slash, no other slash): matches a directory component at any depth;
//   - "a/b" or "a/b/" (contains a slash): anchored at the workspace root.
type Matcher struct{ pats []string }

// NewMatcher combines DefaultExcludes with project patterns.
func NewMatcher(extra []string) Matcher {
	return Matcher{pats: append(append([]string(nil), DefaultExcludes...), extra...)}
}

// NewMatcherOnly matches only the given patterns (no built-in exclusions).
func NewMatcherOnly(pats []string) Matcher {
	return Matcher{pats: append([]string(nil), pats...)}
}

// Excluded reports whether rel (slash-separated, relative) is excluded.
func (m Matcher) Excluded(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range m.pats {
		dir := strings.HasSuffix(p, "/")
		q := strings.TrimSuffix(p, "/")
		if strings.Contains(q, "/") {
			// anchored
			if dir {
				qs := strings.Split(q, "/")
				if len(parts) > len(qs) && matchParts(qs, parts[:len(qs)]) {
					return true
				}
			} else if ok, _ := path.Match(q, rel); ok {
				return true
			}
			continue
		}
		if dir {
			for _, c := range parts[:len(parts)-1] {
				if ok, _ := path.Match(q, c); ok {
					return true
				}
			}
			continue
		}
		if ok, _ := path.Match(q, parts[len(parts)-1]); ok {
			return true
		}
	}
	return false
}

func matchParts(pats, parts []string) bool {
	for i := range pats {
		if ok, _ := path.Match(pats[i], parts[i]); !ok {
			return false
		}
	}
	return true
}

// candidates lists relative paths to consider.
func candidates(ctx context.Context, ws string, noGit bool) ([]string, bool, error) {
	if !noGit {
		if out, err := exec.CommandContext(ctx, "git", "-C", ws, "rev-parse", "--is-inside-work-tree").Output(); err == nil && strings.TrimSpace(string(out)) == "true" {
			cmd := exec.CommandContext(ctx, "git", "-C", ws, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
			var errb bytes.Buffer
			cmd.Stderr = &errb
			out, err := cmd.Output()
			if err != nil {
				return nil, true, fmt.Errorf("snapshot: git ls-files: %v: %s", err, strings.TrimSpace(errb.String()))
			}
			seen := map[string]bool{}
			var list []string
			for _, p := range bytes.Split(out, []byte{0}) {
				s := string(p)
				if s == "" || seen[s] {
					continue
				}
				seen[s] = true
				list = append(list, s)
			}
			return list, true, nil
		}
	}
	var list []string
	err := filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == ws {
			return nil
		}
		rel, _ := filepath.Rel(ws, p)
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == ".aheadloop" {
				return filepath.SkipDir
			}
			return nil
		}
		list = append(list, filepath.ToSlash(rel))
		return nil
	})
	return list, false, err
}

func safeRel(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\x00") {
		return false
	}
	for _, c := range strings.Split(rel, "/") {
		if c == ".." || c == "" || c == "." {
			return false
		}
	}
	return true
}

// symlinkInside reports whether a relative symlink at rel with target t stays
// inside the workspace.
func symlinkInside(rel, t string) bool {
	if t == "" || filepath.IsAbs(t) {
		return false
	}
	joined := path.Clean(path.Join(path.Dir(rel), filepath.ToSlash(t)))
	return joined != ".." && !strings.HasPrefix(joined, "../")
}

type fileStat struct {
	size  int64
	mtime time.Time
	mode  fs.FileMode
	// change time, inode and device (a same-size write with a
	// restored mtime still changes ctime; a replaced file changes the inode).
	ctime    time.Time
	ino, dev uint64
}

// scan builds the manifest by reading and hashing every candidate file.
// With prior (observer only), a file whose stat data equals the prior
// observation and was not modified close to that observation reuses the
// prior digest instead of being read.
func scan(ctx context.Context, ws string, o Options, prior *observation) (Manifest, map[string]fileStat, int, error) {
	var m Manifest
	stats := map[string]fileStat{}
	rehashed := 0
	list, _, err := candidates(ctx, ws, o.NoGit)
	if err != nil {
		return m, nil, 0, err
	}
	matcher := NewMatcher(o.Exclude)
	sort.Strings(list)
	for _, rel := range list {
		if err := ctx.Err(); err != nil {
			return m, nil, 0, err
		}
		if !safeRel(rel) {
			return m, nil, 0, &LimitError{fmt.Sprintf("unsafe path %q", rel)}
		}
		if matcher.Excluded(rel) {
			continue
		}
		full := filepath.Join(ws, filepath.FromSlash(rel))
		fi, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			continue // tracked but deleted in the work tree
		}
		if err != nil {
			return m, nil, 0, err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			t, err := os.Readlink(full)
			if err != nil {
				return m, nil, 0, err
			}
			if !symlinkInside(rel, t) {
				return m, nil, 0, &LimitError{fmt.Sprintf("symlink %q points outside the workspace (%q); exclude it in snapshot.exclude", rel, t)}
			}
			m.Entries = append(m.Entries, Entry{Path: rel, Type: "symlink", Target: filepath.ToSlash(t)})
		case fi.Mode().IsRegular():
			if o.MaxFile > 0 && fi.Size() > o.MaxFile {
				return m, nil, 0, &LimitError{fmt.Sprintf("file %q is %d MiB, above snapshot.max_file_mb (%d MiB); exclude it or raise the limit", rel, fi.Size()>>20, o.MaxFile>>20)}
			}
			st := fileStat{size: fi.Size(), mtime: fi.ModTime(), mode: fi.Mode()}
			st.ctime, st.ino, st.dev = statExtra(fi)
			d, ok := prior.digest(rel, st)
			if !ok {
				if d, err = hashFile(full); err != nil {
					return m, nil, 0, err
				}
				rehashed++
			}
			m.Entries = append(m.Entries, Entry{Path: rel, Type: "file", Exec: fi.Mode()&0o111 != 0, Size: fi.Size(), Digest: d})
			m.Bytes += fi.Size()
			stats[rel] = st
			if o.MaxTotal > 0 && m.Bytes > o.MaxTotal {
				return m, nil, 0, &LimitError{fmt.Sprintf("workspace exceeds snapshot.max_total_mb (%d MiB)", o.MaxTotal>>20)}
			}
		case fi.IsDir():
			// git lists submodules as directories; their content is not captured.
			m.Skipped = append(m.Skipped, rel+" (directory/submodule)")
		default:
			m.Skipped = append(m.Skipped, rel+" (special file)")
		}
		if o.MaxFiles > 0 && len(m.Entries) > o.MaxFiles {
			return m, nil, 0, &LimitError{fmt.Sprintf("workspace has more than snapshot.max_files (%d) files", o.MaxFiles)}
		}
	}
	return m, stats, rehashed, nil
}

func hashFile(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, bufio.NewReaderSize(f, 1<<16)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Hash computes the identity of the workspace's current state without
// storing it, reading every file (used by explicit gate evaluation against
// the live workspace).
func Hash(ctx context.Context, ws string, o Options) (string, Manifest, error) {
	m, _, _, err := scan(ctx, ws, o, nil)
	if err != nil {
		return "", m, err
	}
	return m.Hash(), m, nil
}

// Info describes a stored snapshot.
type Info struct {
	Hash      string    `json:"hash"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	CreatedAt time.Time `json:"created_at"`
	Skipped   []string  `json:"skipped,omitempty"`
	Reused    bool      `json:"-"` // Capture found an identical stored snapshot
	// Capture accounting (not stored): objects and bytes newly written to
	// the object store, and how long the capture took.
	NewObjects int     `json:"-"`
	NewBytes   int64   `json:"-"`
	CaptureMs  float64 `json:"-"`
	// Manifest of the captured content (not stored in info.json).
	Manifest Manifest `json:"-"`
}

// Store keeps snapshots under Root/<hash>/{manifest.json,info.json}; file
// contents are objects in the content-addressed store at Root/.cas.
// Published snapshots are never modified.
type Store struct {
	Root    string
	objects *cas.Store
	mu      sync.Mutex
	busy    map[string]*sync.Mutex
	held    map[string]int // snapshot leases: never pruned while held
}

// ObjectsDir is the object store directory inside a snapshot store.
const ObjectsDir = ".cas"

// NewStore creates the store directory with owner-only permissions.
func NewStore(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	objs, err := cas.Open(filepath.Join(root, ObjectsDir))
	if err != nil {
		return nil, err
	}
	s := &Store{Root: root, objects: objs, busy: map[string]*sync.Mutex{}, held: map[string]int{}}
	s.emptyTrash()
	return s, nil
}

const trashDir = ".trash"

// remove deletes a stored snapshot directory: it is first renamed into
// .trash (atomic), so an interrupted removal never leaves a half-deleted
// snapshot under its name; .trash is emptied on open.
func (s *Store) remove(hash string) error {
	t := filepath.Join(s.Root, trashDir)
	if err := os.MkdirAll(t, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(t, hash[:12]+"-")
	if err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(s.Root, hash), filepath.Join(tmp, "s")); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	return os.RemoveAll(tmp)
}

func (s *Store) emptyTrash() {
	ents, _ := os.ReadDir(filepath.Join(s.Root, trashDir))
	for _, e := range ents {
		os.RemoveAll(filepath.Join(s.Root, trashDir, e.Name()))
	}
}

// Hold takes a lease on a stored snapshot: pruning skips it until release
// is called. Captures return their snapshot held (CaptureHeld), so a
// snapshot cannot disappear between its capture and the registration of
// the request that references it.
func (s *Store) Hold(hash string) (release func()) {
	s.mu.Lock()
	s.held[hash]++
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if s.held[hash]--; s.held[hash] <= 0 {
				delete(s.held, hash)
			}
			s.mu.Unlock()
		})
	}
}

func (s *Store) isHeld(hash string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[hash] > 0
}

// Objects returns the content-addressed object store.
func (s *Store) Objects() *cas.Store { return s.objects }

func (s *Store) lock(h string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.busy[h]
	if !ok {
		l = &sync.Mutex{}
		s.busy[h] = l
	}
	return l
}

// legacyTree returns the full-copy content directory of a snapshot stored
// by earlier versions, or "" for content-addressed snapshots.
func (s *Store) legacyTree(hash string) string {
	d := filepath.Join(s.Root, hash, "tree")
	if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
		return d
	}
	return ""
}

// Exists reports whether a snapshot is stored.
func (s *Store) Exists(hash string) bool {
	if !validHash(hash) {
		return false
	}
	_, err := os.Stat(filepath.Join(s.Root, hash, "info.json"))
	return err == nil
}

// complete reports whether every object a stored snapshot needs is present.
func (s *Store) complete(hash string, m Manifest) bool {
	if s.legacyTree(hash) != "" {
		return true
	}
	for _, e := range m.Entries {
		if e.Type == "file" && !s.objects.Has(e.Digest) {
			return false
		}
	}
	return true
}

// Capture stores the workspace's current content as a snapshot. File
// content is copied into the object store only when it is not stored yet,
// and each copy is checked against the digest the file had when it was
// hashed. If the workspace changes during the capture, it is retried; after
// three attempts it fails rather than publishing a state that never existed.
func (s *Store) Capture(ctx context.Context, ws string, o Options) (Info, error) {
	info, release, err := s.CaptureHeld(ctx, ws, o)
	if err == nil {
		release()
	}
	return info, err
}

// CaptureHeld is Capture returning the snapshot held (see Hold): the
// caller releases it once something else references the snapshot.
// Storing new content is admitted against the object store's hard limit
// (cas.ErrCapacity).
func (s *Store) CaptureHeld(ctx context.Context, ws string, o Options) (Info, func(), error) {
	info, err := s.capture(ctx, ws, o)
	if err != nil {
		return info, nil, err
	}
	return info, s.Hold(info.Hash), nil
}

func (s *Store) capture(ctx context.Context, ws string, o Options) (Info, error) {
	t0 := time.Now()
	release := s.objects.Lease() // no object collection until the manifest is published
	defer release()
	for attempt := 0; attempt < 3; attempt++ {
		m, stats, _, err := scan(ctx, ws, o, nil)
		if err != nil {
			return Info{}, err
		}
		h := m.Hash()
		if s.Exists(h) && s.complete(h, m) && !changed(ws, stats) {
			info, err := s.Info(h)
			if err == nil {
				info.Reused, info.Manifest, info.CaptureMs = true, m, ms(time.Since(t0))
				return info, nil
			}
		}
		var newObjects int
		var newBytes int64
		retry := false
		var need int64
		for _, e := range m.Entries {
			if e.Type == "file" && !s.objects.Has(e.Digest) {
				need += e.Size
			}
		}
		release, err := s.objects.Reserve(need)
		if err != nil {
			return Info{}, err
		}
		for _, e := range m.Entries {
			if e.Type != "file" || s.objects.Has(e.Digest) {
				continue
			}
			created, err := s.objects.PutFile(filepath.Join(ws, filepath.FromSlash(e.Path)), e.Digest)
			if errors.Is(err, cas.ErrMismatch) || errors.Is(err, fs.ErrNotExist) {
				retry = true // the file changed (or went away) after it was hashed
				break
			}
			if err != nil {
				release()
				return Info{}, err
			}
			if created {
				newObjects++
				newBytes += e.Size
			}
		}
		release()
		if retry || changed(ws, stats) {
			continue
		}
		info, err := s.publish(m)
		if err != nil {
			return Info{}, err
		}
		info.NewObjects, info.NewBytes, info.Manifest, info.CaptureMs = newObjects, newBytes, m, ms(time.Since(t0))
		return info, nil
	}
	return Info{}, &LimitError{"workspace kept changing during capture; retry when edits settle"}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func changed(ws string, stats map[string]fileStat) bool {
	for rel, st := range stats {
		fi, err := os.Lstat(filepath.Join(ws, filepath.FromSlash(rel)))
		if err != nil || fi.Size() != st.size || !fi.ModTime().Equal(st.mtime) || fi.Mode() != st.mode {
			return true
		}
	}
	return false
}

// publish writes a snapshot's manifest and metadata atomically (a
// temporary directory renamed into place).
func (s *Store) publish(m Manifest) (Info, error) { return s.publishWith(m, false) }

// publishWith: verified means the caller has just checked every object's
// presence and size (Register), so an existing snapshot is not re-checked.
func (s *Store) publishWith(m Manifest, verified bool) (Info, error) {
	h := m.Hash()
	info := Info{Hash: h, Files: len(m.Entries), Bytes: m.Bytes, CreatedAt: time.Now().UTC(), Skipped: m.Skipped}
	l := s.lock(h)
	l.Lock()
	defer l.Unlock()
	if s.Exists(h) {
		if verified || s.legacyTree(h) != "" || s.complete(h, m) {
			return s.Info(h)
		}
	}
	tmp, err := os.MkdirTemp(s.Root, ".capture-")
	if err != nil {
		return info, err
	}
	defer os.RemoveAll(tmp)
	mb, _ := json.Marshal(m)
	if err := writeSynced(filepath.Join(tmp, "manifest.json"), mb); err != nil {
		return info, err
	}
	ib, _ := json.Marshal(info)
	if err := writeSynced(filepath.Join(tmp, "info.json"), ib); err != nil {
		return info, err
	}
	final := filepath.Join(s.Root, h)
	os.RemoveAll(final) // incomplete leftovers (a crash, or objects that were lost)
	if err := os.Rename(tmp, final); err != nil {
		return info, err
	}
	if d, err := os.Open(s.Root); err == nil {
		d.Sync()
		d.Close()
	}
	return info, nil
}

func writeSynced(name string, b []byte) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Info reads stored metadata.
func (s *Store) Info(hash string) (Info, error) {
	var info Info
	if !validHash(hash) {
		return info, fmt.Errorf("snapshot: invalid hash")
	}
	b, err := os.ReadFile(filepath.Join(s.Root, hash, "info.json"))
	if err != nil {
		return info, err
	}
	err = json.Unmarshal(b, &info)
	return info, err
}

// Manifest reads and validates a stored snapshot's manifest: it must hash
// to the snapshot's identity, and every entry must be a safe relative path
// with a valid digest, so a damaged or tampered manifest is never used.
func (s *Store) Manifest(hash string) (Manifest, error) {
	var m Manifest
	if !validHash(hash) {
		return m, fmt.Errorf("snapshot: invalid hash")
	}
	b, err := os.ReadFile(filepath.Join(s.Root, hash, "manifest.json"))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("snapshot %s: manifest: %w", hash[:12], err)
	}
	if err := ValidateManifest(m); err != nil {
		return Manifest{}, fmt.Errorf("snapshot %s: %w", hash[:12], err)
	}
	if m.Hash() != hash {
		return Manifest{}, fmt.Errorf("snapshot %s: manifest does not match the snapshot identity (store corrupted or modified)", hash[:12])
	}
	return m, nil
}

// ValidateManifest checks every entry: safe relative path, valid digest,
// symlinks that stay inside the tree.
func ValidateManifest(m Manifest) error {
	for _, e := range m.Entries {
		ok := safeRel(e.Path) && (e.Type == "file" && cas.ValidDigest(e.Digest) || e.Type == "symlink" && symlinkInside(e.Path, e.Target))
		if !ok {
			return fmt.Errorf("manifest entry %q is invalid", e.Path)
		}
	}
	return nil
}

// Verify checks a stored snapshot: the manifest matches the identity and
// every object's content matches its digest (legacy trees are re-hashed).
func (s *Store) Verify(ctx context.Context, hash string) error {
	if tree := s.legacyTree(hash); tree != "" {
		got, _, err := Hash(ctx, tree, Options{NoGit: true})
		if err != nil {
			return err
		}
		if got != hash {
			return fmt.Errorf("snapshot %s: stored content hashes to %s (store corrupted or modified)", hash[:12], got[:12])
		}
		return nil
	}
	m, err := s.Manifest(hash)
	if err != nil {
		return err
	}
	release := s.objects.Lease()
	defer release()
	for _, e := range m.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.Type == "file" {
			if err := s.objects.Verify(e.Digest); err != nil {
				return fmt.Errorf("snapshot %s: %s: %w", hash[:12], e.Path, err)
			}
		}
	}
	return nil
}

// Materialize writes a stored snapshot into dst (a writable per-execution
// workspace), so executions never write into the store. include, if not
// nil, selects the entries to write (declared check inputs); other files
// are not present in dst at all. Every object is verified while it is
// copied; a corrupted object fails the materialisation. Writes go through
// an os.Root for dst, so no entry can escape it.
func (s *Store) Materialize(hash, dst string, include func(rel string) bool) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	if tree := s.legacyTree(hash); tree != "" {
		return s.materializeLegacy(tree, root, include)
	}
	m, err := s.Manifest(hash)
	if err != nil {
		return err
	}
	return MaterializeManifest(s.objects, m, root, include)
}

// MaterializeManifest writes a validated manifest's entries from the
// object store into root (verified reads; writes cannot leave root).
func MaterializeManifest(objs *cas.Store, m Manifest, root *os.Root, include func(rel string) bool) error {
	release := objs.Lease()
	defer release()
	for _, e := range m.Entries {
		if include != nil && !include(e.Path) {
			continue
		}
		if d := path.Dir(e.Path); d != "." {
			if err := root.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		switch e.Type {
		case "symlink":
			if err := root.Symlink(e.Target, e.Path); err != nil {
				return err
			}
		default:
			perm := fs.FileMode(0o644)
			if e.Exec {
				perm = 0o755
			}
			if err := objs.CopyTo(e.Digest, root, e.Path, perm); err != nil {
				return fmt.Errorf("%s: %w", e.Path, err)
			}
		}
	}
	return nil
}

func (s *Store) materializeLegacy(src string, root *os.Root, include func(string) bool) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil // created on demand below, so excluded directories stay absent
		}
		if include != nil && !include(rel) {
			return nil
		}
		if dir := path.Dir(rel); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			t, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return root.Symlink(t, rel)
		}
		perm := fs.FileMode(0o644)
		if fi.Mode()&0o111 != 0 {
			perm = 0o755
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	})
}

// storedHashes lists the stored snapshot directories.
func (s *Store) storedHashes() []string {
	ents, err := os.ReadDir(s.Root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && validHash(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// Prune deletes stored snapshots older than maxAge that keep does not
// protect. Object content is reclaimed by CollectObjects.
func (s *Store) Prune(maxAge time.Duration, keep func(hash string) bool) (removed int, err error) {
	ents, err := os.ReadDir(s.Root)
	if err != nil {
		return 0, err
	}
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, ".capture-") {
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > time.Hour {
				os.RemoveAll(filepath.Join(s.Root, name))
			}
			continue
		}
		if !validHash(name) || keep(name) || s.isHeld(name) {
			continue // the object store, anything that is not a snapshot, and leased snapshots
		}
		info, err := s.Info(name)
		if err != nil || time.Since(info.CreatedAt) > maxAge {
			if s.remove(name) == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// CollectObjects removes objects no stored snapshot references (older than
// grace). It runs under the object store's exclusive lease, so a capture
// in progress cannot lose objects it already wrote.
func (s *Store) CollectObjects(grace time.Duration, dryRun bool, extra ...func(mark func(string))) (cas.GCResult, error) {
	return s.objects.GC(func(mark func(string)) {
		for _, f := range extra {
			f(mark) // other live object references (artifacts)
		}
		for _, h := range s.storedHashes() {
			if s.legacyTree(h) != "" {
				continue
			}
			m, err := s.Manifest(h)
			if err != nil {
				continue // unusable snapshot: its objects are not protected
			}
			for _, e := range m.Entries {
				if e.Type == "file" {
					mark(e.Digest)
				}
			}
		}
	}, grace, dryRun)
}

// Stats summarises the store.
type Stats struct {
	Snapshots int       `json:"snapshots"`
	Legacy    int       `json:"legacy_snapshots"` // full copies stored by earlier versions
	Objects   cas.Stats `json:"objects"`
}

// Stats returns the store's accounting.
func (s *Store) Stats() Stats {
	st := Stats{Objects: s.objects.Stats()}
	for _, h := range s.storedHashes() {
		st.Snapshots++
		if s.legacyTree(h) != "" {
			st.Legacy++
		}
	}
	return st
}

// Paths returns the file paths recorded in a snapshot's manifest.
func (s *Store) Paths(hash string) ([]string, error) {
	m, err := s.Manifest(hash)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(m.Entries))
	for _, e := range m.Entries {
		out = append(out, e.Path)
	}
	return out, nil
}

// PruneCount removes the oldest unreferenced snapshots until at most max
// remain (max <= 0 disables the bound).
func (s *Store) PruneCount(max int, keep func(hash string) bool) (removed int) {
	if max <= 0 {
		return 0
	}
	var infos []Info
	for _, h := range s.storedHashes() {
		if info, err := s.Info(h); err == nil {
			infos = append(infos, info)
		}
	}
	if len(infos) <= max {
		return 0
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].CreatedAt.Before(infos[j].CreatedAt) })
	excess := len(infos) - max
	for _, info := range infos {
		if excess == 0 {
			break
		}
		if keep(info.Hash) || s.isHeld(info.Hash) {
			continue
		}
		if s.remove(info.Hash) == nil {
			removed++
			excess--
		}
	}
	return removed
}

// PruneOldest removes the oldest unreferenced snapshot (used to bring the
// object store under its size bound). It reports whether one was removed.
func (s *Store) PruneOldest(keep func(hash string) bool) bool {
	var oldest Info
	for _, h := range s.storedHashes() {
		if keep(h) || s.isHeld(h) {
			continue
		}
		if info, err := s.Info(h); err == nil && (oldest.Hash == "" || info.CreatedAt.Before(oldest.CreatedAt)) {
			oldest = info
		}
	}
	if oldest.Hash == "" {
		return false
	}
	return s.remove(oldest.Hash) == nil
}

func validHash(h string) bool { return cas.ValidDigest(h) }

// Register stores a manifest computed elsewhere (a remote client's
// workspace). The manifest must be valid and sorted, its byte count
// must match its entries, and every object it names must already be in the
// store (uploaded and verified); nothing is fetched or trusted otherwise.
func (s *Store) Register(m Manifest) (Info, error) {
	if err := ValidateManifest(m); err != nil {
		return Info{}, err
	}
	// Object sizes are read concurrently (confined lookups cost a system
	// call per path component); errors are reported in manifest order.
	sizes := make([]int64, len(m.Entries))
	errs := make([]error, len(m.Entries))
	ParallelEach(len(m.Entries), func(i int) {
		if m.Entries[i].Type == "file" {
			sizes[i], errs[i] = s.objects.Size(m.Entries[i].Digest)
		}
	})
	var total int64
	for i, e := range m.Entries {
		if i > 0 && m.Entries[i-1].Path >= e.Path {
			return Info{}, fmt.Errorf("manifest entries are not sorted or not unique at %q", e.Path)
		}
		if e.Size < 0 {
			return Info{}, fmt.Errorf("manifest entry %q has a negative size", e.Path)
		}
		total += e.Size
		if e.Type == "file" {
			n, err := sizes[i], errs[i]
			if err != nil {
				return Info{}, fmt.Errorf("%w: object %s (%s) is not stored", ErrMissingObject, e.Digest, e.Path)
			}
			if n != e.Size {
				return Info{}, fmt.Errorf("manifest entry %q claims %d bytes; its content has %d", e.Path, e.Size, n)
			}
		}
	}
	if total != m.Bytes {
		return Info{}, fmt.Errorf("manifest byte count %d does not match its entries (%d)", m.Bytes, total)
	}
	m.Skipped = nil
	return s.publishWith(m, true)
}

// ErrMissingObject: a registered manifest names content the object store
// does not hold.
var ErrMissingObject = errors.New("missing object")

// ParallelEach calls f(0..n-1) on a bounded number of goroutines (8) and
// returns when every call has returned. f must only write its own index.
func ParallelEach(n int, f func(i int)) {
	const workers = 8
	if n < 64 {
		for i := 0; i < n; i++ {
			f(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := int(next.Add(1) - 1); i < n; i = int(next.Add(1) - 1) {
				f(i)
			}
		}()
	}
	wg.Wait()
}
