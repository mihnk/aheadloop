// Package gitsource binds a verification snapshot to a Git commit.
//
// A client claims a commit by sending the commit object and the commit's
// full recursive tree listing. Nothing in that claim is trusted:
//
//   - the commit object must hash to the claimed commit id;
//   - the tree rebuilt from the listing must hash to the tree the commit
//     names;
//   - every listed blob must hash, from the content the verifier holds
//     for the snapshot, to the listed object id (symlinks from their
//     target; Git LFS files from their canonical pointer).
//
// A snapshot is "verified" for a commit only if it contains exactly the
// commit's files (apart from paths the snapshot rules exclude for every
// snapshot) with the committed content and modes, and nothing else. What
// cannot be checked this way (which repository or pull request the commit
// belongs to, the CI run) is recorded as a claim of the submitting identity.
package gitsource

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/snapshot"
)

// Provenance states.
const (
	Verified    = "verified"    // the snapshot is exactly the commit's content
	Dirty       = "dirty"       // the snapshot differs from the commit (listed)
	Mismatch    = "mismatch"    // the claim is inconsistent (forged or corrupted)
	Unsupported = "unsupported" // the checkout cannot be verified (submodules, ...)
)

// Bounds of a claim.
const (
	MaxCommitObject = 1 << 20
	MaxEntries      = 1 << 20
	maxListed       = 20 // paths listed per difference kind
)

// Entry is one line of `git ls-tree -r --full-tree`.
type Entry struct {
	Mode string `json:"mode"` // 100644 100755 120000 160000
	OID  string `json:"oid"`
	Path string `json:"path"`
}

// Claim is what a client submits about its checkout.
type Claim struct {
	ObjectFormat string  `json:"object_format"` // sha1 | sha256
	Commit       string  `json:"commit"`
	CommitObject []byte  `json:"commit_object"` // the raw commit object (without the "commit <n>\x00" header)
	Tree         []Entry `json:"tree"`
	// LFS lists tracked paths Git LFS manages (filter=lfs): their blob is a
	// pointer to the content the checkout holds.
	LFS []string `json:"lfs,omitempty"`
	// Context is the CI system's description of the run (claimed).
	Context *Context `json:"context,omitempty"`
}

// Context describes a CI run as the CI system reports it. The verifier
// cannot check any of it against the forge; it is recorded as a claim of
// the authenticated identity that submitted it.
type Context struct {
	Provider    string `json:"provider,omitempty"` // github-actions | gitlab-ci | jenkins | generic
	Repository  string `json:"repository,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	RunAttempt  string `json:"run_attempt,omitempty"`
	Workflow    string `json:"workflow,omitempty"`
	Job         string `json:"job,omitempty"`
	Event       string `json:"event,omitempty"`
	Ref         string `json:"ref,omitempty"`
	HeadRef     string `json:"head_ref,omitempty"`
	BaseRef     string `json:"base_ref,omitempty"`
	PullRequest string `json:"pull_request,omitempty"`
	HeadSHA     string `json:"head_sha,omitempty"`
	BaseSHA     string `json:"base_sha,omitempty"`
}

// Source is the verified provenance of a snapshot.
type Source struct {
	Status       string   `json:"status"`
	Problem      string   `json:"problem,omitempty"`
	ObjectFormat string   `json:"object_format,omitempty"`
	Commit       string   `json:"commit,omitempty"`
	Tree         string   `json:"tree,omitempty"`
	Parents      []string `json:"parents,omitempty"`
	Snapshot     string   `json:"snapshot"`
	Files        int      `json:"files"`               // committed files verified in the snapshot
	LFS          int      `json:"lfs_files,omitempty"` // of which Git LFS content (pointer verified)
	// Excluded counts committed paths the snapshot rules exclude (built-in
	// sensitive-file patterns and snapshot.exclude): checks would never see
	// them, so the snapshot is not exactly the commit and the source is
	// unsupported (fail closed). ExcludedPaths lists the first of them.
	Excluded      int      `json:"excluded,omitempty"`
	ExcludedPaths []string `json:"excluded_paths,omitempty"`
	// ExcludedAllowed counts the excluded paths the approved policy accepts
	// (ci.allow_excluded): verified, but not part of the snapshot.
	ExcludedAllowed int      `json:"excluded_allowed,omitempty"`
	Submodules      []string `json:"submodules,omitempty"`
	Modified        []string `json:"modified,omitempty"`
	Missing         []string `json:"missing,omitempty"`
	Untracked       []string `json:"untracked,omitempty"`
	Differences     int      `json:"differences,omitempty"` // all differences, including unlisted ones
	// Head is the claimed pull request head: "commit" if it is the
	// verified commit, "merge-parent" if it is a parent of the verified
	// (merge) commit, "unverified" otherwise.
	Head       string    `json:"head,omitempty"`
	Context    *Context  `json:"context,omitempty"`
	ReportedBy string    `json:"reported_by,omitempty"` // identity that submitted the claim
	VerifiedAt time.Time `json:"verified_at"`
}

// Clean reports a verified, clean checkout.
func (s *Source) Clean() bool { return s != nil && s.Status == Verified }

// Summary is one line for logs and errors.
func (s *Source) Summary() string {
	if s == nil {
		return "no source provenance"
	}
	switch s.Status {
	case Verified:
		if s.ExcludedAllowed > 0 {
			return fmt.Sprintf("snapshot is commit %s (%d files) except %d excluded path(s) the approved policy accepts (ci.allow_excluded)", short(s.Commit), s.Files, s.ExcludedAllowed)
		}
		return fmt.Sprintf("snapshot is exactly commit %s (%d files)", short(s.Commit), s.Files)
	case Dirty:
		var parts []string
		for _, x := range []struct {
			n    string
			list []string
		}{{"modified", s.Modified}, {"missing", s.Missing}, {"untracked", s.Untracked}} {
			if len(x.list) > 0 {
				parts = append(parts, fmt.Sprintf("%s: %s", x.n, strings.Join(x.list, ", ")))
			}
		}
		return fmt.Sprintf("the workspace is not commit %s (%d differences; %s)", short(s.Commit), s.Differences, strings.Join(parts, "; "))
	}
	return s.Status + ": " + s.Problem
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

var (
	hexRE   = regexp.MustCompile(`^[0-9a-f]+$`)
	modeOK  = map[string]bool{"100644": true, "100755": true, "120000": true, "160000": true}
	labelRE = regexp.MustCompile(`^[\x20-\x7e]{0,200}$`)
)

func newHash(format string) (func() hash.Hash, int, error) {
	switch format {
	case "sha1":
		return sha1.New, 40, nil
	case "sha256":
		return sha256.New, 64, nil
	}
	return nil, 0, fmt.Errorf("object format %q is not supported (sha1 or sha256)", format)
}

// objectID returns the Git object id of an object of type typ.
func objectID(nh func() hash.Hash, typ string, body []byte) string {
	h := nh()
	fmt.Fprintf(h, "%s %d\x00", typ, len(body))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// BlobID streams content of size n into a Git blob id.
func BlobID(format string, r io.Reader, n int64) (string, error) {
	nh, _, err := newHash(format)
	if err != nil {
		return "", err
	}
	h := nh()
	fmt.Fprintf(h, "blob %d\x00", n)
	c, err := io.Copy(h, io.LimitReader(r, n+1))
	if err != nil {
		return "", err
	}
	if c != n {
		return "", fmt.Errorf("content has %d bytes, expected %d", c, n)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// LFSPointer is the canonical Git LFS pointer of content with this SHA-256
// and size (https://github.com/git-lfs/git-lfs/blob/main/docs/spec.md).
func LFSPointer(sha256hex string, size int64) []byte {
	return []byte("version https://git-lfs.github.com/spec/v1\noid sha256:" + sha256hex + "\nsize " + strconv.FormatInt(size, 10) + "\n")
}

// SanitizeContext drops unprintable or oversized values (labels only).
func SanitizeContext(c *Context) *Context {
	if c == nil {
		return nil
	}
	out := *c
	for _, f := range []*string{&out.Provider, &out.Repository, &out.RunID, &out.RunAttempt, &out.Workflow, &out.Job, &out.Event,
		&out.Ref, &out.HeadRef, &out.BaseRef, &out.PullRequest, &out.HeadSHA, &out.BaseSHA} {
		if !labelRE.MatchString(*f) {
			*f = ""
		}
	}
	if out == (Context{}) {
		return nil
	}
	return &out
}

// parseCommit returns the tree and parents named by a raw commit object.
func parseCommit(raw []byte, idLen int) (tree string, parents []string, err error) {
	hdr, _, _ := bytes.Cut(raw, []byte("\n\n"))
	for _, line := range strings.Split(string(hdr), "\n") {
		k, v, _ := strings.Cut(line, " ")
		switch {
		case k == "tree" && tree == "":
			tree = v
		case k == "parent":
			parents = append(parents, v)
		}
	}
	if len(tree) != idLen || !hexRE.MatchString(tree) {
		return "", nil, errors.New("the commit object names no valid tree")
	}
	for _, p := range parents {
		if len(p) != idLen || !hexRE.MatchString(p) {
			return "", nil, errors.New("the commit object names an invalid parent")
		}
	}
	return tree, parents, nil
}

type treeNode struct {
	entries map[string]*treeChild
}

type treeChild struct {
	mode string
	oid  []byte    // blobs and gitlinks
	sub  *treeNode // trees
}

// buildTree returns the root tree id of the listing.
func buildTree(nh func() hash.Hash, entries []Entry) (string, error) {
	root := &treeNode{entries: map[string]*treeChild{}}
	for _, e := range entries {
		raw, _ := hex.DecodeString(e.OID)
		parts := strings.Split(e.Path, "/")
		n := root
		for i, p := range parts {
			c := n.entries[p]
			if i == len(parts)-1 {
				if c != nil {
					return "", fmt.Errorf("path %q is listed twice or is also a directory", e.Path)
				}
				n.entries[p] = &treeChild{mode: e.Mode, oid: raw}
				break
			}
			if c == nil {
				c = &treeChild{mode: "40000", sub: &treeNode{entries: map[string]*treeChild{}}}
				n.entries[p] = c
			} else if c.sub == nil {
				return "", fmt.Errorf("path %q is below a file", e.Path)
			}
			n = c.sub
		}
	}
	var write func(n *treeNode) []byte
	write = func(n *treeNode) []byte {
		names := make([]string, 0, len(n.entries))
		for k := range n.entries {
			names = append(names, k)
		}
		// Git orders tree entries by name, a directory as if it ended in "/".
		key := func(k string) string {
			if n.entries[k].sub != nil {
				return k + "/"
			}
			return k
		}
		sort.Slice(names, func(i, j int) bool { return key(names[i]) < key(names[j]) })
		var b bytes.Buffer
		for _, k := range names {
			c := n.entries[k]
			oid := c.oid
			if c.sub != nil {
				oid = write(c.sub)
			}
			b.WriteString(c.mode + " " + k + "\x00")
			b.Write(oid)
		}
		h := nh()
		fmt.Fprintf(h, "tree %d\x00", b.Len())
		h.Write(b.Bytes())
		return h.Sum(nil)
	}
	return hex.EncodeToString(write(root)), nil
}

// Objects reads snapshot content by SHA-256 digest (verified reads).
type Objects func(digest string) (io.ReadCloser, error)

// Verifier checks claims against snapshots. It remembers Git blob ids of
// content it already hashed (bounded), so a commit verified after a
// development snapshot of the same files reads only what changed.
type Verifier struct {
	mu    sync.Mutex
	cache map[string]string // format/sha256 -> blob id
}

// NewVerifier returns a verifier.
func NewVerifier() *Verifier { return &Verifier{cache: map[string]string{}} }

const maxCache = 500_000

// Verify compares a claim with snapshot m (identity snap). excluded tells
// which paths the snapshot rules exclude for every snapshot. Only the
// verifier's own computation decides the status; the claim's listing is
// accepted only after it reproduces the commit's tree id.
func (v *Verifier) Verify(c *Claim, snap string, m snapshot.Manifest, excluded func(string) bool, read Objects) *Source {
	return v.VerifyAllowing(c, snap, m, excluded, nil, read)
}

// VerifyAllowing is Verify where committed paths that are excluded but
// match allowed (the approved ci.allow_excluded) are accepted: counted, not
// compared, and named in the summary.
func (v *Verifier) VerifyAllowing(c *Claim, snap string, m snapshot.Manifest, excluded, allowed func(string) bool, read Objects) *Source {
	s := &Source{Snapshot: snap, VerifiedAt: time.Now().UTC()}
	if c == nil {
		s.Status, s.Problem = Unsupported, "no source claim"
		return s
	}
	s.ObjectFormat, s.Commit, s.Context = c.ObjectFormat, c.Commit, SanitizeContext(c.Context)
	bad := func(f string, a ...any) *Source {
		s.Status, s.Problem = Mismatch, fmt.Sprintf(f, a...)
		return s
	}
	nh, idLen, err := newHash(c.ObjectFormat)
	if err != nil {
		s.Status, s.Problem = Unsupported, err.Error()
		return s
	}
	if len(c.Commit) != idLen || !hexRE.MatchString(c.Commit) {
		return bad("invalid commit id")
	}
	if len(c.CommitObject) == 0 || len(c.CommitObject) > MaxCommitObject {
		return bad("the commit object is missing or too large")
	}
	if got := objectID(nh, "commit", c.CommitObject); got != c.Commit {
		return bad("the commit object does not hash to commit %s", short(c.Commit))
	}
	tree, parents, err := parseCommit(c.CommitObject, idLen)
	if err != nil {
		return bad("%v", err)
	}
	s.Tree, s.Parents = tree, parents
	if len(c.Tree) > MaxEntries {
		s.Status, s.Problem = Unsupported, fmt.Sprintf("the commit has more than %d entries", MaxEntries)
		return s
	}
	for _, e := range c.Tree {
		if !modeOK[e.Mode] || len(e.OID) != idLen || !hexRE.MatchString(e.OID) || e.Path == "" || strings.HasPrefix(e.Path, "/") ||
			path.Clean(e.Path) != e.Path || strings.HasPrefix(e.Path, "../") || e.Path == ".." || strings.Contains(e.Path, "\x00") {
			return bad("invalid tree entry %q", e.Path)
		}
	}
	if got, err := buildTree(nh, c.Tree); err != nil {
		return bad("tree listing: %v", err)
	} else if got != tree {
		return bad("the tree listing does not hash to the commit's tree %s", short(tree))
	}
	// The listing is now exactly the commit's tree.
	if h := c.Context; h != nil && h.HeadSHA != "" {
		switch {
		case h.HeadSHA == c.Commit:
			s.Head = "commit"
		case slices.Contains(parents, h.HeadSHA):
			s.Head = "merge-parent"
		default:
			s.Head = "unverified"
		}
	}
	lfs := map[string]bool{}
	for _, p := range c.LFS {
		lfs[p] = true
	}
	byPath := make(map[string]snapshot.Entry, len(m.Entries))
	for _, e := range m.Entries {
		byPath[e.Path] = e
	}
	seen := make(map[string]bool, len(c.Tree))
	note := func(list *[]string, p string) {
		s.Differences++
		if len(*list) < maxListed {
			*list = append(*list, p)
		}
	}
	for _, e := range c.Tree {
		seen[e.Path] = true
		if e.Mode == "160000" {
			if len(s.Submodules) < maxListed {
				s.Submodules = append(s.Submodules, e.Path)
			}
			continue
		}
		if excluded(e.Path) {
			s.Excluded++
			if allowed != nil && allowed(e.Path) {
				s.ExcludedAllowed++
				continue
			}
			if len(s.ExcludedPaths) < maxListed {
				s.ExcludedPaths = append(s.ExcludedPaths, e.Path)
			}
			continue
		}
		se, ok := byPath[e.Path]
		if !ok {
			note(&s.Missing, e.Path)
			continue
		}
		switch e.Mode {
		case "120000":
			if se.Type != "symlink" || objectID(nh, "blob", []byte(se.Target)) != e.OID {
				note(&s.Modified, e.Path)
				continue
			}
		default:
			if se.Type != "file" || se.Exec != (e.Mode == "100755") {
				note(&s.Modified, e.Path)
				continue
			}
			id, err := v.blob(c.ObjectFormat, se, read)
			if err != nil {
				s.Status, s.Problem = Unsupported, fmt.Sprintf("the content of %s cannot be read: %v", e.Path, err)
				return s
			}
			if id != e.OID {
				if lfs[e.Path] && objectID(nh, "blob", LFSPointer(se.Digest, se.Size)) == e.OID {
					s.LFS++
				} else {
					note(&s.Modified, e.Path)
					continue
				}
			}
		}
		s.Files++
	}
	for _, e := range m.Entries {
		if !seen[e.Path] {
			note(&s.Untracked, e.Path)
		}
	}
	switch {
	case s.Excluded > s.ExcludedAllowed:
		s.Status = Unsupported
		s.Problem = fmt.Sprintf("the commit contains %d path(s) that the snapshot rules exclude (built-in sensitive-file patterns or snapshot.exclude), so checks would not see them: %s; "+
			"remove them from the commit or from snapshot.exclude, or accept them explicitly in the approved policy (ci.allow_excluded)", s.Excluded-s.ExcludedAllowed, strings.Join(s.ExcludedPaths, ", "))
	case len(s.Submodules) > 0:
		s.Status, s.Problem = Unsupported, "the commit has submodules ("+strings.Join(s.Submodules, ", ")+"): snapshots do not capture submodule content, so the checkout cannot be verified"
	case s.Differences > 0:
		s.Status = Dirty
		s.Problem = s.Summary()
	default:
		s.Status = Verified
	}
	return s
}

func (v *Verifier) blob(format string, e snapshot.Entry, read Objects) (string, error) {
	key := format + "/" + e.Digest
	v.mu.Lock()
	id, ok := v.cache[key]
	v.mu.Unlock()
	if ok {
		return id, nil
	}
	rc, err := read(e.Digest)
	if err != nil {
		return "", err
	}
	id, err = BlobID(format, rc, e.Size)
	if cerr := rc.Close(); err == nil {
		err = cerr // the verified reader reports corrupt content on close
	}
	if err != nil {
		return "", err
	}
	v.mu.Lock()
	if len(v.cache) >= maxCache {
		clear(v.cache)
	}
	v.cache[key] = id
	v.mu.Unlock()
	return id, nil
}
