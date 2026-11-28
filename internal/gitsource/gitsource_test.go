package gitsource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/snapshot"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, rel, content string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	os.Chmod(p, mode)
}

func repo(t *testing.T, format string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run(t, dir, "init", "-q", "--object-format="+format, "-b", "main")
	write(t, dir, "go.mod", "module x\n", 0o644)
	write(t, dir, "cmd/main.go", "package main\nfunc main() {}\n", 0o644)
	write(t, dir, "scripts/run.sh", "#!/bin/sh\necho ok\n", 0o755)
	write(t, dir, ".env.example", "A=1\n", 0o644) // excluded by the built-in rules
	write(t, dir, ".gitignore", "build/\n", 0o644)
	os.Symlink("cmd/main.go", filepath.Join(dir, "link"))
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-q", "-m", "one")
	return dir
}

// verify snapshots dir (as the engine does) and verifies claim c.
func verify(t *testing.T, dir string, c *Claim) *Source {
	t.Helper()
	h, m, err := snapshot.Hash(context.Background(), dir, snapshot.Options{})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, e := range m.Entries {
		if e.Type == "file" {
			files[e.Digest] = filepath.Join(dir, e.Path)
		}
	}
	matcher := snapshot.NewMatcher(nil)
	// the fixture commits .env.example (excluded by the built-in rules); the
	// policy of these tests accepts it explicitly (ci.allow_excluded)
	allowed := snapshot.NewMatcherOnly([]string{".env.example"}).Excluded
	return NewVerifier().VerifyAllowing(c, h, m, matcher.Excluded, allowed, func(d string) (io.ReadCloser, error) { return os.Open(files[d]) })
}

// A committed path the snapshot rules exclude makes the checkout
// unverifiable unless the approved policy accepts it.
func TestExcludedCommittedPathIsUnsupportedUnlessAllowed(t *testing.T) {
	dir := repo(t, "sha1")
	c := capture(t, dir)
	h, m, err := snapshot.Hash(context.Background(), dir, snapshot.Options{})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, e := range m.Entries {
		files[e.Digest] = filepath.Join(dir, e.Path)
	}
	read := func(d string) (io.ReadCloser, error) { return os.Open(files[d]) }
	s := NewVerifier().Verify(c, h, m, snapshot.NewMatcher(nil).Excluded, read)
	if s.Status != Unsupported || s.Clean() || len(s.ExcludedPaths) != 1 || s.ExcludedPaths[0] != ".env.example" {
		t.Fatalf("%+v", s)
	}
	other := snapshot.NewMatcherOnly([]string{"*.pem"}).Excluded // an unrelated allowance
	if s := NewVerifier().VerifyAllowing(c, h, m, snapshot.NewMatcher(nil).Excluded, other, read); s.Clean() {
		t.Fatalf("an allowance for other paths: %+v", s)
	}
}

func capture(t *testing.T, dir string) *Claim {
	t.Helper()
	c, err := Capture(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCleanCheckoutIsVerified(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			dir := repo(t, format)
			s := verify(t, dir, capture(t, dir))
			if s.Status != Verified || s.Files != 5 || s.Excluded != 1 || s.ExcludedAllowed != 1 || strings.Contains(s.Summary(), "exactly") || s.Commit != run(t, dir, "rev-parse", "HEAD") || s.Tree != run(t, dir, "rev-parse", "HEAD^{tree}") {
				t.Fatalf("%+v", s)
			}
		})
	}
}

func TestWorkspaceDifferencesAreDirty(t *testing.T) {
	cases := map[string]struct {
		change func(dir string)
		check  func(s *Source) bool
	}{
		"same SHA, modified content": {func(d string) { write(t, d, "cmd/main.go", "package main\nfunc main() { panic(1) }\n", 0o644) },
			func(s *Source) bool { return len(s.Modified) == 1 && s.Modified[0] == "cmd/main.go" }},
		"untracked file": {func(d string) { write(t, d, "cmd/extra.go", "package main\n", 0o644) },
			func(s *Source) bool { return len(s.Untracked) == 1 && s.Untracked[0] == "cmd/extra.go" }},
		"deleted file": {func(d string) { os.Remove(filepath.Join(d, "go.mod")) },
			func(s *Source) bool { return len(s.Missing) == 1 && s.Missing[0] == "go.mod" }},
		"executable bit": {func(d string) { os.Chmod(filepath.Join(d, "scripts/run.sh"), 0o644) },
			func(s *Source) bool { return len(s.Modified) == 1 && s.Modified[0] == "scripts/run.sh" }},
		"symlink target": {func(d string) { os.Remove(filepath.Join(d, "link")); os.Symlink("go.mod", filepath.Join(d, "link")) },
			func(s *Source) bool { return len(s.Modified) == 1 && s.Modified[0] == "link" }},
		"generated file outside .gitignore": {func(d string) { write(t, d, "gen/out.txt", "x", 0o644) },
			func(s *Source) bool { return len(s.Untracked) == 1 }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := repo(t, "sha1")
			claim := capture(t, dir)
			tc.change(dir)
			s := verify(t, dir, claim)
			if s.Status != Dirty || !tc.check(s) || s.Clean() {
				t.Fatalf("%+v", s)
			}
		})
	}
	// Ignored files never enter a snapshot, so they do not make it dirty.
	dir := repo(t, "sha1")
	write(t, dir, "build/app", "binary", 0o755)
	if s := verify(t, dir, capture(t, dir)); s.Status != Verified {
		t.Fatalf("ignored build output: %+v", s)
	}
}

func TestForgedClaimsAreRejected(t *testing.T) {
	dir := repo(t, "sha1")
	write(t, dir, "cmd/main.go", "package main\n// two\nfunc main() {}\n", 0o644)
	run(t, dir, "commit", "-q", "-am", "two")
	good := capture(t, dir)
	first := run(t, dir, "rev-parse", "HEAD~1")
	forge := map[string]func(c *Claim){
		"another commit's SHA": func(c *Claim) { c.Commit = first },
		"edited commit object": func(c *Claim) { c.CommitObject = []byte(strings.Replace(string(c.CommitObject), "two", "one", 1)) },
		"edited tree listing": func(c *Claim) {
			for i := range c.Tree {
				if c.Tree[i].Path == "go.mod" {
					c.Tree[i].OID = strings.Repeat("a", 40)
				}
			}
		},
		"dropped tree entry":  func(c *Claim) { c.Tree = c.Tree[1:] },
		"path traversal":      func(c *Claim) { c.Tree[0].Path = "../x" },
		"unsupported format":  func(c *Claim) { c.ObjectFormat = "md5" },
		"duplicated entry":    func(c *Claim) { c.Tree = append(c.Tree, c.Tree[0]) },
		"empty commit object": func(c *Claim) { c.CommitObject = nil },
	}
	for name, f := range forge {
		t.Run(name, func(t *testing.T) {
			c := *good
			c.Tree = append([]Entry(nil), good.Tree...)
			f(&c)
			if s := verify(t, dir, &c); s.Clean() {
				t.Fatalf("forged claim verified: %+v", s)
			}
		})
	}
	// The listing of the first commit is consistent but the workspace is the
	// second commit's content: a claimed (real) SHA is not enough.
	run(t, dir, "stash", "-q") // no-op safety
	old := t.TempDir()
	run(t, dir, "worktree", "add", "-q", old, first)
	c := capture(t, old)
	if s := verify(t, dir, c); s.Status != Dirty || s.Modified[0] != "cmd/main.go" {
		t.Fatalf("first commit's claim against the second commit's content: %+v", s)
	}
}

func TestMergeCommitAndPullRequestHead(t *testing.T) {
	dir := repo(t, "sha1")
	run(t, dir, "checkout", "-q", "-b", "feature")
	write(t, dir, "cmd/feature.go", "package main\n", 0o644)
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-q", "-m", "feature")
	head := run(t, dir, "rev-parse", "HEAD")
	run(t, dir, "checkout", "-q", "main")
	write(t, dir, "README", "base change\n", 0o644)
	run(t, dir, "add", "-A")
	run(t, dir, "commit", "-q", "-m", "base")
	base := run(t, dir, "rev-parse", "HEAD")
	run(t, dir, "merge", "-q", "--no-ff", "-m", "merge", "feature")
	c := capture(t, dir)
	c.Context = &Context{Provider: "github-actions", HeadSHA: head, BaseSHA: base, PullRequest: "7"}
	s := verify(t, dir, c)
	if s.Status != Verified || s.Head != "merge-parent" || len(s.Parents) != 2 {
		t.Fatalf("%+v", s)
	}
	c.Context.HeadSHA = strings.Repeat("b", 40)
	if s := verify(t, dir, c); s.Head != "unverified" {
		t.Fatalf("an unrelated head claim was accepted: %+v", s)
	}
	// A different merge commit (another base) is another tree: the earlier
	// merge's claim does not verify the new content.
	run(t, dir, "reset", "-q", "--hard", "HEAD~1")
	write(t, dir, "README", "another base\n", 0o644)
	run(t, dir, "commit", "-q", "-am", "base2")
	run(t, dir, "merge", "-q", "--no-ff", "-m", "merge2", "feature")
	if s := verify(t, dir, c); s.Clean() {
		t.Fatalf("the old merge commit's claim verified the new merge: %+v", s)
	}
}

func TestLFSPointersAndSubmodules(t *testing.T) {
	dir := repo(t, "sha1")
	content := strings.Repeat("large binary content\n", 100)
	sum := sha256.Sum256([]byte(content))
	write(t, dir, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n", 0o644)
	run(t, dir, "add", ".gitattributes")
	// Commit the pointer (as git-lfs's clean filter would), then put the
	// smudged content in the work tree (as a checkout with LFS would).
	write(t, dir, "data/model.bin", string(LFSPointer(hex.EncodeToString(sum[:]), int64(len(content)))), 0o644)
	run(t, dir, "-c", "filter.lfs.clean=cat", "-c", "filter.lfs.smudge=cat", "add", "data/model.bin")
	run(t, dir, "commit", "-q", "-m", "lfs")
	write(t, dir, "data/model.bin", content, 0o644)
	c := capture(t, dir)
	if len(c.LFS) != 1 || c.LFS[0] != "data/model.bin" {
		t.Fatalf("lfs paths: %v", c.LFS)
	}
	if s := verify(t, dir, c); s.Status != Verified || s.LFS != 1 {
		t.Fatalf("%+v", s)
	}
	write(t, dir, "data/model.bin", content+"tampered", 0o644)
	if s := verify(t, dir, c); s.Status != Dirty {
		t.Fatalf("changed LFS content verified: %+v", s)
	}
	write(t, dir, "data/model.bin", content, 0o644)

	sub := run(t, dir, "rev-parse", "HEAD")
	run(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+sub+",vendor/sub")
	run(t, dir, "commit", "-q", "-m", "submodule")
	if s := verify(t, dir, capture(t, dir)); s.Status != Unsupported || len(s.Submodules) != 1 {
		t.Fatalf("submodule: %+v", s)
	}
}

func TestDetectGitHubContext(t *testing.T) {
	ev := filepath.Join(t.TempDir(), "event.json")
	os.WriteFile(ev, []byte(`{"pull_request":{"number":12,"head":{"sha":"`+strings.Repeat("c", 40)+`"},"base":{"sha":"`+strings.Repeat("d", 40)+`"}}}`), 0o600)
	env := map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_REPOSITORY": "o/r", "GITHUB_RUN_ID": "9", "GITHUB_RUN_ATTEMPT": "2",
		"GITHUB_JOB": "verify", "GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/12/merge", "GITHUB_EVENT_PATH": ev,
		"GITHUB_HEAD_REF": "feature\n$(rm -rf /)"}
	c := DetectContext(func(k string) string { return env[k] })
	if c.Provider != "github-actions" || c.PullRequest != "12" || c.HeadSHA != strings.Repeat("c", 40) || c.RunAttempt != "2" {
		t.Fatalf("%+v", c)
	}
	if c.HeadRef != "" {
		t.Fatalf("a control character in a label was kept: %q", c.HeadRef)
	}
	if RunKey(c) == "" || RunKey(nil) != "" {
		t.Fatal("run key")
	}
}
