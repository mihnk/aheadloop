package integrations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A repository that commits .codex, .claude or the managed file as a
// symbolic link never makes an install write through it (it could point at
// global agent configuration).
func TestInstallRefusesSymlinksBelowTheRepository(t *testing.T) {
	for _, tc := range []struct{ provider, scope, link, target string }{
		{Codex, "", ".codex", ".codex"},
		{ClaudeCode, "project", ".claude", ".claude"},
		{ClaudeCode, "", ".claude/settings.local.json", "settings.json"},
		{Generic, "", "AGENTS.md", "AGENTS.md"},
	} {
		home := t.TempDir() // stands in for $HOME
		global := filepath.Join(home, "global")
		os.MkdirAll(filepath.Join(global, ".codex"), 0o755)
		os.MkdirAll(filepath.Join(global, ".claude"), 0o755)
		os.WriteFile(filepath.Join(global, "settings.json"), []byte("{}"), 0o644)
		os.WriteFile(filepath.Join(global, "AGENTS.md"), []byte("# global\n"), 0o644)
		repo := filepath.Join(home, "repo")
		os.MkdirAll(filepath.Dir(filepath.Join(repo, tc.link)), 0o755)
		if err := os.Symlink(filepath.Join(global, tc.target), filepath.Join(repo, tc.link)); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(filepath.Join(global, tc.target))
		_, err := Install(tc.provider, InstallOptions{Root: repo, Scope: tc.scope, Binary: "/usr/local/bin/aheadloop"})
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("%s via %s: %v", tc.provider, tc.link, err)
		}
		after, _ := os.ReadFile(filepath.Join(global, tc.target))
		if string(before) != string(after) {
			t.Fatalf("%s: the link target changed", tc.provider)
		}
		if m, _ := filepath.Glob(filepath.Join(global, "*", "*")); len(m) > 0 {
			t.Fatalf("%s: wrote %v", tc.provider, m)
		}
	}
}
