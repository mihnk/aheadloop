package gitsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Capture builds the claim for the checkout at dir: HEAD, its commit
// object, its full tree and the paths Git LFS manages. It reads Git's
// object database only; the workspace content is compared by the
// verifier, never here.
func Capture(ctx context.Context, dir string) (*Claim, error) {
	git := func(stdin []byte, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		var errb bytes.Buffer
		cmd.Stderr = &errb
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
		}
		return out, nil
	}
	if out, err := git(nil, "rev-parse", "--is-inside-work-tree"); err != nil || strings.TrimSpace(string(out)) != "true" {
		return nil, errors.New("not a Git work tree (CI verification needs a Git checkout)")
	}
	// A shallow clone is enough: only HEAD's commit and tree are read.
	format := "sha1"
	if out, err := git(nil, "rev-parse", "--show-object-format"); err == nil {
		format = strings.TrimSpace(string(out))
	}
	out, err := git(nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, fmt.Errorf("the checkout has no commit: %w", err)
	}
	c := &Claim{ObjectFormat: format, Commit: strings.TrimSpace(string(out))}
	if c.CommitObject, err = git(nil, "cat-file", "commit", c.Commit); err != nil {
		return nil, err
	}
	list, err := git(nil, "ls-tree", "-r", "-z", "--full-tree", c.Commit)
	if err != nil {
		return nil, err
	}
	var blobs []string
	for _, rec := range bytes.Split(list, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		meta, p, ok := bytes.Cut(rec, []byte{'\t'})
		f := strings.Fields(string(meta))
		if !ok || len(f) != 3 {
			return nil, fmt.Errorf("unexpected ls-tree output %q", rec)
		}
		c.Tree = append(c.Tree, Entry{Mode: f[0], OID: f[2], Path: string(p)})
		if f[1] == "blob" && f[0] != "120000" {
			blobs = append(blobs, string(p))
		}
		if len(c.Tree) > MaxEntries {
			return nil, fmt.Errorf("the commit has more than %d entries", MaxEntries)
		}
	}
	if len(blobs) > 0 {
		in := []byte(strings.Join(blobs, "\x00") + "\x00")
		if out, err := git(in, "check-attr", "-z", "--stdin", "filter"); err == nil {
			f := bytes.Split(out, []byte{0})
			for i := 0; i+2 < len(f); i += 3 {
				if string(f[i+2]) == "lfs" {
					c.LFS = append(c.LFS, string(f[i]))
				}
			}
		}
	}
	return c, nil
}

// Status summarizes the local Git view of the checkout (for messages only;
// the verifier decides).
func Status(ctx context.Context, dir string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain=v1", "--untracked-files=normal").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

var prRef = regexp.MustCompile(`^refs/pull/([0-9]+)/(merge|head)$`)

// DetectContext reads the CI system's run description from the environment
// (GitHub Actions, GitLab CI, Jenkins). Values are labels: they are never
// executed or interpolated into commands.
func DetectContext(env func(string) string) *Context {
	switch {
	case env("GITHUB_ACTIONS") == "true":
		c := &Context{Provider: "github-actions", Repository: env("GITHUB_REPOSITORY"), RunID: env("GITHUB_RUN_ID"),
			RunAttempt: env("GITHUB_RUN_ATTEMPT"), Workflow: env("GITHUB_WORKFLOW"), Job: env("GITHUB_JOB"), Event: env("GITHUB_EVENT_NAME"),
			Ref: env("GITHUB_REF"), HeadRef: env("GITHUB_HEAD_REF"), BaseRef: env("GITHUB_BASE_REF")}
		if m := prRef.FindStringSubmatch(c.Ref); m != nil {
			c.PullRequest = m[1]
		}
		if p := env("GITHUB_EVENT_PATH"); p != "" {
			if f, err := os.Open(p); err == nil {
				var ev struct {
					PullRequest *struct {
						Number int `json:"number"`
						Head   struct {
							SHA string `json:"sha"`
						} `json:"head"`
						Base struct {
							SHA string `json:"sha"`
						} `json:"base"`
					} `json:"pull_request"`
				}
				if json.NewDecoder(io.LimitReader(f, 25<<20)).Decode(&ev) == nil && ev.PullRequest != nil {
					c.HeadSHA, c.BaseSHA = ev.PullRequest.Head.SHA, ev.PullRequest.Base.SHA
					if ev.PullRequest.Number > 0 {
						c.PullRequest = fmt.Sprint(ev.PullRequest.Number)
					}
				}
				f.Close()
			}
		}
		return SanitizeContext(c)
	case env("GITLAB_CI") == "true":
		return SanitizeContext(&Context{Provider: "gitlab-ci", Repository: env("CI_PROJECT_PATH"), RunID: env("CI_PIPELINE_ID"),
			Job: env("CI_JOB_ID"), Event: env("CI_PIPELINE_SOURCE"), Ref: env("CI_COMMIT_REF_NAME"), PullRequest: env("CI_MERGE_REQUEST_IID"),
			HeadSHA: env("CI_MERGE_REQUEST_SOURCE_BRANCH_SHA"), BaseSHA: env("CI_MERGE_REQUEST_TARGET_BRANCH_SHA"),
			HeadRef: env("CI_MERGE_REQUEST_SOURCE_BRANCH_NAME"), BaseRef: env("CI_MERGE_REQUEST_TARGET_BRANCH_NAME")})
	case env("JENKINS_URL") != "":
		return SanitizeContext(&Context{Provider: "jenkins", RunID: env("BUILD_NUMBER"), Job: env("JOB_NAME"),
			Ref: env("BRANCH_NAME"), PullRequest: env("CHANGE_ID"), HeadRef: env("CHANGE_BRANCH"), BaseRef: env("CHANGE_TARGET")})
	}
	return nil
}

// RunKey identifies one CI job attempt (retries of the same step share it).
func RunKey(c *Context) string {
	if c == nil || c.RunID == "" {
		return ""
	}
	return strings.Join([]string{c.Provider, c.Repository, c.RunID, c.RunAttempt, c.Workflow, c.Job}, "\x00")
}
