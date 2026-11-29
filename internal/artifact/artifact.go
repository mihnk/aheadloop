// Package artifact publishes the declared outputs of an execution as
// immutable, content-identified artifacts in the object store, and
// materialises them for consumers (docs/artifacts.md).
//
// An artifact is a tree manifest (the same format as a snapshot manifest)
// stored as an object, plus one object per file. Its identity (Digest) is
// the manifest hash: paths, types, executable bits, content digests and
// symlink targets. Publishing never changes anything already stored, and an
// artifact's existence says nothing about whether a check passed.
package artifact

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// Errors (each makes the execution end without a verdict).
var (
	ErrMissing  = errors.New("declared output was not produced")
	ErrUnsafe   = errors.New("output contains an unsafe entry")
	ErrTooLarge = errors.New("output exceeds its size bound")
	ErrSecret   = errors.New("output contains a file matching a secret pattern")
	ErrInvalid  = errors.New("artifact content is missing, corrupted or does not match its identity")
)

// MaxFiles bounds the entries of one artifact.
const MaxFiles = 200_000

// Published describes a stored artifact.
type Published struct {
	Kind           string `json:"kind"`            // file | directory
	Digest         string `json:"digest"`          // identity: the manifest hash
	ManifestObject string `json:"manifest_object"` // object holding the manifest
	Size           int64  `json:"size"`
	Files          int    `json:"files"`
	NewBytes       int64  `json:"new_bytes"` // content not stored before
}

func hashFile(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func inside(rel, target string) bool {
	if target == "" || filepath.IsAbs(target) {
		return false
	}
	j := path.Clean(path.Join(path.Dir(rel), filepath.ToSlash(target)))
	return j != ".." && !strings.HasPrefix(j, "../") && j != "."
}

// Publish stores output out of an execution workspace. Symlinks must be
// relative and stay inside the output; special files, files matching the
// built-in secret patterns (unless excluded by the output's own exclude
// patterns) and outputs above their size bound are refused. New content is
// admitted against the object store's hard limit before it is stored.
func Publish(objs *cas.Store, workspace string, out config.Output) (Published, error) {
	return PublishWith(objs, workspace, out, PublishOptions{})
}

// PublishOptions qualify an output.
type PublishOptions struct {
	// VerifiedModules: the output is the module cache of a verify
	// "go-modules" phase. Its content is exactly the modules go.sum pins
	// (the phase starts from an empty cache and fails if go.sum changes), not
	// files from the workspace, so files that look like credentials (test
	// certificates of dependencies) are not refused.
	VerifiedModules bool
}

// maxSecretPaths bounds the secret-looking paths a refusal names.
const maxSecretPaths = 20

// PublishWith is Publish with options.
func PublishWith(objs *cas.Store, workspace string, out config.Output, opt PublishOptions) (Published, error) {
	var p Published
	rel := strings.TrimSuffix(out.Path, "/")
	full := filepath.Join(workspace, filepath.FromSlash(rel))
	fi, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return p, fmt.Errorf("%w: %s", ErrMissing, out.Path)
	}
	if err != nil {
		return p, err
	}
	limit := int64(out.MaxMB) << 20
	if limit <= 0 {
		limit = int64(config.DefaultOutputMB) << 20
	}
	exclude := snapshot.NewMatcher(nil) // the built-in secret patterns
	userExclude := snapshot.NewMatcherOnly(out.Exclude)
	var m snapshot.Manifest
	sources := map[string]string{} // digest -> a file with that content
	var secrets []string           // every secret-looking path is reported at once (bounded)
	secretCount := 0
	add := func(rel, name string, mode fs.FileMode, size int64) error {
		if userExclude.Excluded(rel) {
			return nil
		}
		if !opt.VerifiedModules && exclude.Excluded(rel) {
			secretCount++
			if len(secrets) < maxSecretPaths {
				secrets = append(secrets, rel)
			}
			return nil
		}
		if secretCount > 0 {
			return nil // refused anyway: keep walking only to name the other paths
		}
		if m.Bytes += size; m.Bytes > limit {
			return fmt.Errorf("%w: %s is larger than %d MiB", ErrTooLarge, out.Path, limit>>20)
		}
		if len(m.Entries) >= MaxFiles {
			return fmt.Errorf("%w: more than %d files", ErrTooLarge, MaxFiles)
		}
		d, err := hashFile(name)
		if err != nil {
			return err
		}
		sources[d] = name
		m.Entries = append(m.Entries, snapshot.Entry{Path: rel, Type: "file", Exec: mode&0o111 != 0, Size: size, Digest: d})
		return nil
	}
	switch {
	case fi.Mode().IsRegular():
		p.Kind = evidence.ArtifactFile
		if err := add(path.Base(rel), full, fi.Mode(), fi.Size()); err != nil {
			return p, err
		}
	case fi.IsDir():
		p.Kind = evidence.ArtifactDirectory
		err := filepath.WalkDir(full, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if name == full {
				return nil
			}
			r, _ := filepath.Rel(full, name)
			r = filepath.ToSlash(r)
			info, err := os.Lstat(name)
			if err != nil {
				return err
			}
			switch {
			case info.IsDir():
				if userExclude.Excluded(r + "/x") {
					return filepath.SkipDir
				}
				return nil
			case info.Mode()&fs.ModeSymlink != 0:
				if userExclude.Excluded(r) {
					return nil
				}
				t, err := os.Readlink(name)
				if err != nil {
					return err
				}
				if !inside(r, t) {
					return fmt.Errorf("%w: symlink %s -> %s leaves the output", ErrUnsafe, r, t)
				}
				m.Entries = append(m.Entries, snapshot.Entry{Path: r, Type: "symlink", Target: filepath.ToSlash(t)})
				return nil
			case info.Mode().IsRegular():
				return add(r, name, info.Mode(), info.Size())
			default:
				return fmt.Errorf("%w: %s is not a regular file, directory or symlink", ErrUnsafe, r)
			}
		})
		if err != nil {
			return p, err
		}
	default:
		return p, fmt.Errorf("%w: %s is not a file or directory", ErrUnsafe, out.Path)
	}
	if secretCount > 0 {
		more := ""
		if secretCount > len(secrets) {
			more = fmt.Sprintf(" and %d more", secretCount-len(secrets))
		}
		return p, fmt.Errorf("%w: %d file(s): %s%s (exclude them in the output's exclude patterns if they are not secret)",
			ErrSecret, secretCount, strings.Join(secrets, ", "), more)
	}
	if err := snapshot.ValidateManifest(m); err != nil {
		return p, fmt.Errorf("%w: %v", ErrUnsafe, err)
	}
	// An object already stored under a digest is read and verified before
	// it is relied on: a damaged one (quarantined by Verify) is stored again
	// from the output just hashed, so one passed execution repairs every
	// damaged file of its artifact, not only the first one a consumer hit.
	lease := objs.Lease()
	defer lease()
	present := map[string]bool{}
	var need int64
	for _, e := range m.Entries {
		if _, seen := present[e.Digest]; e.Type != "file" || seen {
			continue
		}
		ok := objs.Has(e.Digest) && objs.Verify(e.Digest) == nil
		present[e.Digest] = ok
		if !ok {
			need += e.Size
		}
	}
	release, err := objs.Reserve(need)
	if err != nil {
		return p, err
	}
	defer release()
	stored := map[string]bool{}
	for _, e := range m.Entries {
		if e.Type != "file" || stored[e.Digest] || present[e.Digest] {
			continue
		}
		stored[e.Digest] = true
		created, err := objs.PutFile(sources[e.Digest], e.Digest)
		if err != nil {
			return p, err
		}
		if created {
			p.NewBytes += e.Size
		}
	}
	mb, _ := json.Marshal(m)
	mo, _, _, err := objs.Put(bytes.NewReader(mb), "")
	if err != nil {
		return p, err
	}
	p.Digest, p.ManifestObject, p.Size, p.Files = m.Hash(), mo, m.Bytes, len(m.Entries)
	return p, nil
}

// Load reads and validates an artifact manifest: the object must exist and
// verify, the entries must be safe and the manifest must hash to digest.
func Load(objs *cas.Store, manifestObject, digest string) (snapshot.Manifest, error) {
	var m snapshot.Manifest
	r, _, err := objs.Open(manifestObject)
	if err != nil {
		return m, fmt.Errorf("%w: manifest: %v", ErrInvalid, err)
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, 256<<20))
	if err != nil {
		return m, fmt.Errorf("%w: manifest: %v", ErrInvalid, err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%w: manifest: %v", ErrInvalid, err)
	}
	if err := snapshot.ValidateManifest(m); err != nil || m.Hash() != digest {
		return snapshot.Manifest{}, fmt.Errorf("%w: manifest does not match the artifact identity", ErrInvalid)
	}
	return m, nil
}

// Present reports whether every object of an artifact is in the store
// (content is still verified when it is read).
func Present(objs *cas.Store, manifestObject, digest string) bool {
	m, err := Load(objs, manifestObject, digest)
	if err != nil {
		return false
	}
	for _, e := range m.Entries {
		if e.Type == "file" && !objs.Has(e.Digest) {
			return false
		}
	}
	return true
}

// Materialize writes an artifact to dst: a directory artifact into the
// directory dst, a file artifact as the file dst. Every object is verified
// while it is copied; any missing or corrupted content fails it.
func Materialize(objs *cas.Store, kind, manifestObject, digest, dst string) error {
	m, err := Load(objs, manifestObject, digest)
	if err != nil {
		return err
	}
	dir, include := dst, (func(string) bool)(nil)
	if kind == evidence.ArtifactFile {
		if len(m.Entries) != 1 || m.Entries[0].Type != "file" {
			return fmt.Errorf("%w: a file artifact must hold one file", ErrInvalid)
		}
		dir = filepath.Dir(dst)
		m.Entries[0].Path = filepath.Base(dst)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := snapshot.MaterializeManifest(objs, m, root, include); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

// Objects lists the objects an artifact references (for garbage
// collection marking): the manifest object and every file.
func Objects(objs *cas.Store, manifestObject, digest string, mark func(string)) {
	mark(manifestObject)
	if m, err := Load(objs, manifestObject, digest); err == nil {
		for _, e := range m.Entries {
			if e.Type == "file" {
				mark(e.Digest)
			}
		}
	}
}
