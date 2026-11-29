package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// GoImage is the pinned default image for Go projects.
const GoImage = "golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280"

// Template returns a starter configuration (version 2) for the workspace.
// Go modules get build/vet/fmt/test checks; anything else gets a single
// placeholder check the user must edit.
//
// fmt is proposed as optional: reported, never failing a gate. Existing
// repositories are often not clean under the newest gofmt, and a first
// verification that fails on code nobody touched says nothing about the
// user's work. The user can make it required (a strengthening, approved
// like any policy change). Policies already approved are not affected.
//
// build, vet and test mount the project's Go build cache (fast, but mutable
// shared state), so they share identical in-flight executions only. fmt
// reads nothing but the sources and opts into completed-result reuse.
func Template(workspace string) Config {
	id := sanitizeID(filepath.Base(workspace))
	f := false
	if _, err := os.Stat(filepath.Join(workspace, "go.mod")); err == nil {
		if goExternalModules(workspace) {
			return goWithModules(id)
		}
		return Config{
			Version: Version, Project: Project{ID: id},
			Defaults:    Defaults{Image: GoImage, TimeoutSeconds: 600, CPUs: 2, MemoryMB: 2048, Network: "none"},
			Concurrency: Concurrency{MaxParallel: 4},
			Caches:      []Cache{{Name: "go-build", Path: "/cache/go-build", Scope: ScopeProject, Writers: WritersShared, MaxMB: 4096}},
			Checks: []Check{
				{Name: "build", Run: []string{"go", "build", "./..."}, Env: goEnv(), Caches: []string{"go-build"}},
				{Name: "vet", Run: []string{"go", "vet", "./..."}, Env: goEnv(), Caches: []string{"go-build"}, DependsOn: []string{"build"}},
				// fmt prints the diff gofmt wants, so the failure is actionable for
				// an agent that cannot run gofmt itself. Optional (see Template).
				{Name: "fmt", Run: []string{"sh", "-c", "out=\"$(gofmt -l -d .)\"; test -z \"$out\" || { printf '%s\\n' \"$out\"; echo 'gofmt: the files above are not formatted (apply the diff, or run gofmt -w)'; exit 1; }"}, Env: goEnv(), Reuse: ReuseResult, Required: &f},
				{Name: "test", Run: []string{"go", "test", "./..."}, Env: goEnv(), Caches: []string{"go-build"}, DependsOn: []string{"build"}},
				{Name: "test-uncached", Run: []string{"go", "test", "-count=1", "./..."}, Env: goEnv(), Caches: []string{"go-build"}, Reuse: ReuseNone, Required: &f, DependsOn: []string{"build"}},
			},
		}
	}
	return Config{
		Version: Version, Project: Project{ID: id},
		Defaults: Defaults{Image: "alpine:3", TimeoutSeconds: 600, CPUs: 1, MemoryMB: 1024, Network: "none"},
		Checks:   []Check{{Name: "check", Run: []string{"sh", "-c", "echo 'edit aheadloop.json to define your checks'; exit 1"}}},
	}
}

// Migrate converts a version 1 configuration to version 2 with the same
// meaning: "cacheable": false becomes "reuse": "none", everything else
// keeps in-flight sharing only. Nothing is opted into result reuse; that is
// a separate, reviewed decision. A version 2 configuration is returned
// unchanged.
func Migrate(c Config) Config {
	if c.Version != Version1 {
		return c
	}
	out := c
	out.Version = Version2
	out.Checks = make([]Check, len(c.Checks))
	for i, ch := range c.Checks {
		if ch.Cacheable != nil && !*ch.Cacheable {
			ch.Reuse = ReuseNone
		}
		ch.Cacheable = nil
		out.Checks[i] = ch
	}
	out.Caches = append([]Cache(nil), c.Caches...)
	return out
}

// goExternalModules reports a module that requires other modules and has
// a go.sum: its checks need those modules, which the network-less checks
// cannot download.
func goExternalModules(workspace string) bool {
	if _, err := os.Stat(filepath.Join(workspace, "go.sum")); err != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(workspace, "go.mod"))
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l == "require (" || strings.HasPrefix(l, "require ") {
			return true
		}
	}
	return false
}

// goWithModules is the Go template for a module with external
// dependencies: a verified module download (verify "go-modules": fixed
// command, go.sum-pinned content, reused while go.mod and go.sum are
// unchanged) whose module cache the network-less checks mount read-only.
func goWithModules(id string) Config {
	f := false
	env := goEnv()
	env["GOMODCACHE"] = "/gomod"
	mods := []Use{{Artifact: "deps.modules", Path: "/gomod"}}
	return Config{
		Version: Version, Project: Project{ID: id},
		Defaults:    Defaults{Image: GoImage, TimeoutSeconds: 600, CPUs: 2, MemoryMB: 2048, Network: "none"},
		Concurrency: Concurrency{MaxParallel: 4},
		Caches:      []Cache{{Name: "go-build", Path: "/cache/go-build", Scope: ScopeProject, Writers: WritersShared, MaxMB: 4096}},
		Checks: []Check{
			{Name: "deps", Kind: KindDependencies, Verify: VerifyGoModules, Network: "bridge", Inputs: []string{"go.mod", "go.sum"}, Reuse: ReuseResult,
				Env:     map[string]string{"GOMODCACHE": "/workspace/gomod", "GOFLAGS": "-modcacherw", "GOTOOLCHAIN": "local"},
				Outputs: []Output{{Name: "modules", Path: "gomod/", MaxMB: 4096, Exclude: []string{"cache/download/sumdb/"}}}},
			{Name: "build", Run: []string{"go", "build", "./..."}, Env: env, Uses: mods, Caches: []string{"go-build"}},
			{Name: "vet", Run: []string{"go", "vet", "./..."}, Env: env, Uses: mods, Caches: []string{"go-build"}, DependsOn: []string{"build"}},
			{Name: "fmt", Run: []string{"sh", "-c", "out=\"$(gofmt -l -d .)\"; test -z \"$out\" || { printf '%s\\n' \"$out\"; echo 'gofmt: the files above are not formatted (apply the diff, or run gofmt -w)'; exit 1; }"}, Env: goEnv(), Reuse: ReuseResult, Required: &f},
			{Name: "test", Run: []string{"go", "test", "./..."}, Env: env, Uses: mods, Caches: []string{"go-build"}, DependsOn: []string{"build"}},
			{Name: "test-uncached", Run: []string{"go", "test", "-count=1", "./..."}, Env: env, Uses: mods, Caches: []string{"go-build"}, Reuse: ReuseNone, Required: &f, DependsOn: []string{"build"}},
		},
	}
}

func goEnv() map[string]string {
	return map[string]string{"GOCACHE": "/cache/go-build", "GOFLAGS": "-buildvcs=false -mod=readonly", "GOTOOLCHAIN": "local", "GOPROXY": "off", "CGO_ENABLED": "0"}
}

var nonID = regexp.MustCompile(`[^a-z0-9._-]+`)

func sanitizeID(s string) string {
	s = nonID.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-._")
	if s == "" {
		s = "project"
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// Marshal renders a configuration as indented JSON.
func Marshal(c Config) []byte {
	b, _ := json.MarshalIndent(c, "", "  ")
	return append(b, '\n')
}
