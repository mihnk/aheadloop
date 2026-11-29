package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goModules = `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "golang:1@sha256:` + "0000000000000000000000000000000000000000000000000000000000000000" + `"},
 "checks": [
  {"name": "deps", "kind": "dependencies", "verify": "go-modules", "network": "bridge", "inputs": ["go.mod", "go.sum"], "reuse": "result",
   "env": {"GOMODCACHE": "/workspace/gomod", "GOFLAGS": "-modcacherw", "GOTOOLCHAIN": "local"%s},
   "outputs": [{"name": "modules", "path": "gomod/"}]%s},
  {"name": "test", "run": ["go", "test", "./..."], "uses": [{"artifact": "deps.modules", "path": "/gomod"}]}
 ]}`

func gm(env, extra string) string {
	return strings.Replace(strings.Replace(goModules, "%s", env, 1), "%s", extra, 1)
}

// A verified Go module download has a fixed command and may be reused.
func TestVerifiedGoModulesAreReuseEligible(t *testing.T) {
	c, err := Parse([]byte(gm("", "")))
	if err != nil {
		t.Fatal(err)
	}
	d, _ := c.Check("deps")
	if strings.Join(d.Run, " ") != strings.Join(GoModulesRun, " ") {
		t.Fatalf("run: %v", d.Run)
	}
	if p := d.ReuseProblems(); len(p) != 0 {
		t.Fatalf("reuse problems: %v", p)
	}
	// without verify the same phase is never reused: reuse "result" is refused
	unverified := strings.Replace(gm("", ""), `"verify": "go-modules", `, `"run": ["go", "mod", "download"], `, 1)
	if _, err := Parse([]byte(unverified)); err == nil || !strings.Contains(err.Error(), "not reusable") {
		t.Fatalf("an unverified network download with reuse result: %v", err)
	}
}

// Anything outside the verified shape is a configuration error.
func TestVerifiedGoModulesRejectUnsupportedConfigurations(t *testing.T) {
	for name, cfg := range map[string]string{
		"own command":        gm("", `, "run": ["go", "mod", "download"]`),
		"mod=mod":            strings.Replace(gm("", ""), `"-modcacherw"`, `"-mod=mod"`, 1),
		"insecure":           gm(`, "GOINSECURE": "*"`, ""),
		"toolchain download": strings.Replace(gm("", ""), `"GOTOOLCHAIN": "local"`, `"GOTOOLCHAIN": "auto"`, 1),
		"other input":        strings.Replace(gm("", ""), `"inputs": ["go.mod", "go.sum"]`, `"inputs": ["go.mod", "go.sum", "main.go"]`, 1),
		"no go.sum":          strings.Replace(gm("", ""), `"inputs": ["go.mod", "go.sum"]`, `"inputs": ["go.mod"]`, 1),
		"cache elsewhere":    strings.Replace(gm("", ""), `"GOMODCACHE": "/workspace/gomod"`, `"GOMODCACHE": "/workspace/other"`, 1),
		"no network":         strings.Replace(gm("", ""), `"network": "bridge"`, `"network": "none"`, 1),
	} {
		if _, err := Parse([]byte(cfg)); err == nil || !strings.Contains(err.Error(), "go-modules") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// "**" is rejected with the supported alternative instead of silently
// matching nothing.
func TestRecursiveGlobIsRejectedWithTheAlternative(t *testing.T) {
	for _, cfg := range []string{
		`{"version": 2, "project": {"id": "p"}, "defaults": {"image": "i"}, "snapshot": {"exclude": ["**/testdata/"]}, "checks": [{"name": "a", "run": ["x"]}]}`,
		`{"version": 2, "project": {"id": "p"}, "defaults": {"image": "i"}, "checks": [{"name": "a", "run": ["x"], "outputs": [{"name": "o", "path": "o/", "exclude": ["**/*.pem"]}]}]}`,
	} {
		if _, err := Parse([]byte(cfg)); err == nil || !strings.Contains(err.Error(), `"**" is not supported`) || !strings.Contains(err.Error(), "testdata/") {
			t.Errorf("%v", err)
		}
	}
	if _, err := Parse([]byte(`{"version": 2, "project": {"id": "p"}, "defaults": {"image": "i"}, "snapshot": {"exclude": ["testdata/", "*.log"]}, "checks": [{"name": "a", "run": ["x"]}]}`)); err != nil {
		t.Fatal(err)
	}
}

// init proposes the verified module download for a module with external
// dependencies; the generated configuration is valid as is.
func TestTemplateProposesVerifiedModulesForExternalDependencies(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/x\n\ngo 1.27\n\nrequire github.com/google/uuid v1.6.0\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "go.sum"), []byte("github.com/google/uuid v1.6.0 h1:x\n"), 0o644)
	c := Template(ws)
	if _, err := Parse(Marshal(c)); err != nil {
		t.Fatalf("generated configuration: %v", err)
	}
	d, ok := c.Check("deps")
	if !ok || d.Verify != VerifyGoModules || len(d.ReuseProblems()) != 0 {
		t.Fatalf("deps: %+v", d)
	}
	b, _ := c.Check("build")
	if len(b.Uses) != 1 || b.Env["GOMODCACHE"] != "/gomod" || b.Network != "none" {
		t.Fatalf("build: %+v", b)
	}
	// a module without external requirements keeps the plain template
	os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/x\n\ngo 1.27\n"), 0o644)
	plain := Template(ws)
	if _, ok := plain.Check("deps"); ok {
		t.Fatal("deps phase for a module without requirements")
	}
}

// The fixed command overrides checksum database exemptions and fails unless
// every downloaded module is pinned by go.sum; checksum settings and Go
// workspaces are not configurable.
func TestVerifiedGoModulesPinEveryModule(t *testing.T) {
	cmd := strings.Join(GoModulesRun, " ")
	for _, want := range []string{"GOENV=off", "GOSUMDB=sum.golang.org", "GONOSUMDB=aheadloop.invalid", "GOPRIVATE=aheadloop.invalid",
		"GONOPROXY=aheadloop.invalid", "GOINSECURE=aheadloop.invalid", "GOAUTH=off", "NETRC=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null",
		"GOWORK=off", "GOTOOLCHAIN=local", "go env GOFLAGS GOTOOLCHAIN GOSUMDB GONOSUMDB GOPRIVATE GONOPROXY GOINSECURE", "go mod verify", "not pinned by go.sum", "cmp -s go.sum"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("fixed command lacks %q", want)
		}
	}
	for _, k := range []string{"GOSUMDB", "GONOSUMDB", "GOPRIVATE", "GONOPROXY", "GOINSECURE"} {
		ch := Check{Name: "deps", Kind: KindDependencies, Verify: VerifyGoModules, Network: "bridge", Inputs: []string{"go.mod", "go.sum"},
			Env:     map[string]string{"GOMODCACHE": "/workspace/gomod", "GOTOOLCHAIN": "local", k: "off"},
			Outputs: []Output{{Name: "modules", Path: "gomod/"}}}
		if p := goModulesProblems(ch); len(p) == 0 {
			t.Errorf("env %s accepted", k)
		}
	}
	ch := Check{Name: "deps", Kind: KindDependencies, Verify: VerifyGoModules, Network: "bridge", Inputs: []string{"go.mod", "go.sum", "go.work"},
		Env:     map[string]string{"GOMODCACHE": "/workspace/gomod", "GOTOOLCHAIN": "local"},
		Outputs: []Output{{Name: "modules", Path: "gomod/"}}}
	if p := goModulesProblems(ch); len(p) == 0 {
		t.Error("go.work input accepted")
	}
}

// The verified download runs only in an image the approved policy names
// (never one built from workspace content), and its proxy setting never
// carries credentials; without one, the Go default is explicit so the
// image's environment cannot choose it.
func TestVerifiedGoModulesImageAndProxy(t *testing.T) {
	base := func(env map[string]string) Check {
		e := map[string]string{"GOMODCACHE": "/workspace/gomod", "GOTOOLCHAIN": "local"}
		for k, v := range env {
			e[k] = v
		}
		return Check{Name: "deps", Kind: KindDependencies, Verify: VerifyGoModules, Network: "bridge", Inputs: []string{"go.mod", "go.sum"},
			Env: e, Outputs: []Output{{Name: "modules", Path: "gomod/"}}}
	}
	if p := goModulesProblems(base(nil)); len(p) != 0 {
		t.Fatalf("valid phase rejected: %v", p)
	}
	ch := base(nil)
	ch.ImageFrom = "image"
	if p := goModulesProblems(ch); len(p) == 0 {
		t.Error("image_from accepted")
	}
	for _, v := range []string{"https://proxy.example.org,direct", "https://proxy.example.org/go|off", "direct", "off"} {
		if p := goModulesProblems(base(map[string]string{"GOPROXY": v})); len(p) != 0 {
			t.Errorf("GOPROXY %q rejected: %v", v, p)
		}
	}
	for _, v := range []string{"https://user:token@proxy.example.org", "https://token@proxy.example.org,direct", "file:///tmp/mods", "https://p.example.org/?token=x", "", "proxy.example.org"} {
		if p := goModulesProblems(base(map[string]string{"GOPROXY": v})); len(p) == 0 {
			t.Errorf("GOPROXY %q accepted", v)
		}
	}
	c := Config{Version: Version2, Checks: []Check{base(nil)}}
	c.Checks[0].Reuse = ReuseResult
	r := c.Resolve()[0]
	if r.Env["GOPROXY"] != DefaultGoProxy || c.Checks[0].Env["GOPROXY"] != "" {
		t.Fatalf("default GOPROXY not explicit (or written into the policy): %v", r.Env)
	}
	if p := r.ReuseProblems(); len(p) != 0 {
		t.Fatalf("verified phase not reusable: %v", p)
	}
	// Defence in depth: a resolved phase that does not run the fixed command
	// (or runs in a built image) is never reusable.
	r.Run = []string{"sh", "-c", "curl example.org"}
	if p := r.ReuseProblems(); len(p) == 0 {
		t.Fatal("altered command reusable")
	}
}

// New Go policies propose fmt as optional (an existing repository that is
// not gofmt-clean must not start with a failed gate); build, vet and test
// stay required. Both Go templates, with and without external modules.
func TestGoTemplatesProposeOptionalFmt(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/x\n\ngo 1.27\n"), 0o644)
	plain := Template(ws)
	os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/x\n\ngo 1.27\n\nrequire github.com/google/uuid v1.6.0\n"), 0o644)
	os.WriteFile(filepath.Join(ws, "go.sum"), []byte("github.com/google/uuid v1.6.0 h1:x\n"), 0o644)
	mods := Template(ws)
	for name, c := range map[string]Config{"plain": plain, "modules": mods} {
		parsed, err := Parse(Marshal(c))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := map[string]bool{"build": true, "vet": true, "test": true, "fmt": false, "test-uncached": false}
		for _, ch := range parsed.Resolve() {
			if req, ok := want[ch.Name]; ok {
				if ch.Required != req {
					t.Errorf("%s: check %s required=%v, want %v", name, ch.Name, ch.Required, req)
				}
				delete(want, ch.Name)
			}
		}
		if len(want) != 0 {
			t.Errorf("%s: missing checks %v", name, want)
		}
	}
}
