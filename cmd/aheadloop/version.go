package main

import (
	"fmt"
	"io/fs"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/webui"
)

// Build metadata. scripts/release-build.sh and the Dockerfile set them with
// -ldflags "-X main.version=... -X main.release=true -X main.commit=...
// -X main.treeState=clean|modified". commit and treeState are used only when
// the Go toolchain recorded no version control information (an image build
// has no .git); they are never guessed.
var (
	release   = ""
	commit    = ""
	treeState = ""
)

type buildInfo struct {
	Version    string   `json:"version"`
	Build      string   `json:"build"` // "release" or "development"
	Reason     string   `json:"reason,omitempty"`
	Commit     string   `json:"commit,omitempty"`
	Modified   *bool    `json:"modified,omitempty"`
	CommitTime string   `json:"commit_time,omitempty"`
	Go         string   `json:"go"`
	Platform   string   `json:"platform"`
	Protocols  []string `json:"protocols"`
	DaemonAPI  int      `json:"daemon_api"`
	BrowserAPI int      `json:"browser_api"`
	Console    string   `json:"console"` // "embedded" or "not embedded"
}

func currentBuild() buildInfo {
	b := buildInfo{Version: version, Go: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Protocols: []string{protocol.WorkerV1, protocol.ClientV1}, DaemonAPI: engine.APIVersion, BrowserAPI: webui.APIVersion,
		Console: "not embedded"}
	if _, err := fs.Stat(webui.Embedded(), "index.html"); err == nil {
		b.Console = "embedded"
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				b.Commit = s.Value
			case "vcs.time":
				b.CommitTime = s.Value
			case "vcs.modified":
				m := s.Value == "true"
				b.Modified = &m
			}
		}
	}
	if b.Commit == "" && commit != "" {
		b.Commit = commit
		if treeState == "clean" || treeState == "modified" {
			m := treeState == "modified"
			b.Modified = &m
		}
	}
	b.Build, b.Reason = buildKind(b)
	return b
}

// buildKind: a release build is one built as a release (release=true) of a
// release version from a known commit with no uncommitted changes. Anything
// else is a development build, with the reason.
func buildKind(b buildInfo) (string, string) {
	switch {
	case release != "true":
		return "development", "not built as a release"
	case strings.Contains(b.Version, "dev"):
		return "development", "development version"
	case b.Commit == "":
		return "development", "source commit unknown"
	case b.Modified == nil:
		return "development", "source tree state unknown"
	case *b.Modified:
		return "development", "source tree had uncommitted changes"
	}
	return "release", ""
}

func (c *cli) cmdVersion() error {
	b := currentBuild()
	return c.print(b, func() {
		fmt.Fprintln(c.out, "aheadloop", b.Version)
		kind := b.Build
		if b.Reason != "" {
			kind += " (" + b.Reason + ")"
		}
		src := "unknown"
		if b.Commit != "" {
			src = b.Commit
			if b.Modified != nil && *b.Modified {
				src += " with uncommitted changes"
			}
			if b.CommitTime != "" {
				src += ", committed " + b.CommitTime
			}
		}
		fmt.Fprintf(c.out, "  build      %s\n  commit     %s\n  go         %s\n  platform   %s\n  protocols  %s\n  api        daemon %d, browser %d\n  console    %s\n",
			kind, src, b.Go, b.Platform, strings.Join(b.Protocols, " "), b.DaemonAPI, b.BrowserAPI, b.Console)
	})
}
