// Package repo holds repository hygiene tests (no Docker).
package repo

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func root(t *testing.T) string {
	r, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Scripts and browser tests never write generated screenshots or
// measurement output into the repository's committed docs/ assets.
func TestCommittedAssetsAreGuarded(t *testing.T) {
	r := root(t)
	guard := filepath.Join(r, "scripts", "assets-guard.sh")
	run := func(env ...string) (string, error) {
		cmd := exec.Command("bash", "-c", `source "$1" && shots_dir test`, "x", guard)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("AL_SHOTS=" + filepath.Join(r, "docs", "images")); err == nil {
		t.Fatalf("guard accepted a directory inside docs/: %s", out)
	}
	if out, err := run("AL_SHOTS=" + t.TempDir()); err != nil {
		t.Fatalf("guard refused a directory outside the repository: %s", out)
	}
	if out, err := run(); err != nil || !strings.HasPrefix(strings.TrimSpace(out), "/tmp/al-shots-test.") {
		t.Fatalf("default is not a temporary directory: %q %v", out, err)
	} else {
		os.RemoveAll(strings.TrimSpace(out))
	}
	// No script defaults its output into docs/.
	bad := regexp.MustCompile(`\$\{AL_(SHOTS|EVIDENCE):-[^}]*docs/`)
	files, _ := filepath.Glob(filepath.Join(r, "scripts", "*.sh"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if bad.Match(b) {
			t.Errorf("%s defaults its output into docs/", filepath.Base(f))
		}
	}
	cfg, _ := os.ReadFile(filepath.Join(r, "frontend", "playwright.config.ts"))
	if !strings.Contains(string(cfg), "committed documentation assets are never overwritten") {
		t.Error("playwright.config.ts lacks the documentation asset guard")
	}
}

// The browser-test guard is exercised, not only present: Playwright loads
// the configuration (a configuration that fails to load once hid it).
func TestPlaywrightConfigGuardLoads(t *testing.T) {
	r := root(t)
	fe := filepath.Join(r, "frontend")
	if _, err := os.Stat(filepath.Join(fe, "node_modules", ".bin", "playwright")); err != nil {
		t.Skip("frontend dependencies not installed (pnpm install --frozen-lockfile)")
	}
	list := func(shots string) (string, error) {
		cmd := exec.Command(filepath.Join(fe, "node_modules", ".bin", "playwright"), "test", "--list", "e2e/multihost.spec.ts")
		cmd.Dir = fe
		cmd.Env = append(os.Environ(), "AL_SHOTS="+shots)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := list(filepath.Join(r, "docs", "images")); err == nil || !strings.Contains(out, "committed documentation assets are never overwritten") {
		t.Fatalf("screenshots into docs/ not refused: %v\n%s", err, out)
	}
	if out, err := list(t.TempDir()); err != nil {
		t.Fatalf("configuration does not load for a temporary directory: %v\n%s", err, out)
	}
}
