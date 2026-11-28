package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
)

// InputSet selects a check's declared inputs from a snapshot.
//
// Each pattern is a slash-separated path relative to the workspace root,
// matched segment by segment with path.Match syntax ("*" never crosses a
// "/"). A path is selected when its leading segments match a pattern: the
// pattern names the file itself or a directory containing it. A trailing
// "/" restricts the pattern to directories. Examples: "go.mod",
// "services/billing/", "libs/*/", "*.go".
//
// Declared inputs are enforced, not advisory: a check with declared inputs
// executes in a workspace that contains only the selected files, so it
// cannot read undeclared workspace files, and its identity covers exactly
// what it can read from the snapshot.
type InputSet struct {
	patterns [][]string
	dirOnly  []bool
	raw      []string
}

// NewInputSet compiles patterns (validated by the configuration).
func NewInputSet(patterns []string) InputSet {
	s := InputSet{raw: append([]string(nil), patterns...)}
	for _, p := range patterns {
		s.dirOnly = append(s.dirOnly, strings.HasSuffix(p, "/"))
		s.patterns = append(s.patterns, strings.Split(strings.TrimSuffix(p, "/"), "/"))
	}
	return s
}

// Empty reports whether no inputs are declared (the whole snapshot).
func (s InputSet) Empty() bool { return len(s.patterns) == 0 }

// Match reports whether rel is a declared input.
func (s InputSet) Match(rel string) bool {
	parts := strings.Split(rel, "/")
	for i, p := range s.patterns {
		if len(parts) < len(p) || (s.dirOnly[i] && len(parts) == len(p)) {
			continue
		}
		ok := true
		for k := range p {
			if m, _ := path.Match(p[k], parts[k]); !m {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// Select returns the manifest entries that are declared inputs.
func (s InputSet) Select(m Manifest) Manifest {
	var out Manifest
	for _, e := range m.Entries {
		if s.Match(e.Path) {
			out.Entries = append(out.Entries, e)
			out.Bytes += e.Size
		}
	}
	return out
}

// Digest is the identity of the declared inputs within a manifest: the
// patterns plus every selected entry (path, type, mode, content). Added,
// removed, renamed and modified inputs all change it; files outside the
// declaration do not.
func (s InputSet) Digest(m Manifest) (digest string, files int) {
	sel := s.Select(m)
	h := sha256.New()
	h.Write([]byte("aheadloop/inputs/v1\x00"))
	for _, p := range s.raw {
		fmt.Fprintf(h, "%s\x00", p)
	}
	h.Write([]byte{'\n'})
	h.Write([]byte(sel.Hash()))
	return hex.EncodeToString(h.Sum(nil)), len(sel.Entries)
}

// Changed lists up to max paths whose entry differs between two manifests
// within the input set (nil set: every path). Used for invalidation reasons.
func Changed(old, cur Manifest, s *InputSet, max int) (paths []string, more int) {
	key := func(e Entry) string { return fmt.Sprintf("%s|%v|%s|%s", e.Type, e.Exec, e.Digest, e.Target) }
	a := map[string]string{}
	for _, e := range old.Entries {
		if s == nil || s.Match(e.Path) {
			a[e.Path] = key(e)
		}
	}
	add := func(p string) {
		if len(paths) < max {
			paths = append(paths, p)
		} else {
			more++
		}
	}
	seen := map[string]bool{}
	for _, e := range cur.Entries {
		if s != nil && !s.Match(e.Path) {
			continue
		}
		seen[e.Path] = true
		if k, ok := a[e.Path]; !ok || k != key(e) {
			add(e.Path)
		}
	}
	for _, e := range old.Entries {
		if _, ok := a[e.Path]; ok && !seen[e.Path] {
			add(e.Path + " (deleted)")
		}
	}
	return paths, more
}
