package e2e

// Verified Go module downloads with real Docker and the network: the
// configuration aheadloop init proposes for a module with external
// dependencies, a download that is reused only while go.mod and go.sum are
// unchanged, a module go.sum does not pin, corrupted stored module content,
// and an unsupported configuration.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const goImage = "golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280"

func TestRealVerifiedGoModules(t *testing.T) {
	e := newEnv(t)
	if out, err := exec.Command("docker", "run", "--rm", alpine, "wget", "-q", "-O", "/dev/null", "https://proxy.golang.org/github.com/google/uuid/@v/list").CombinedOutput(); err != nil {
		t.Skipf("the module proxy is unreachable from a container (this test needs the network): %v %s", err, out)
	}
	ws := filepath.Join(t.TempDir(), "gomods")
	if out, err := exec.Command("cp", "-R", "../../examples/go-artifacts", ws).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	os.Remove(filepath.Join(ws, "aheadloop.json"))
	os.RemoveAll(filepath.Join(ws, "out"))
	e.must(ws, 0, "init")
	cfg, _ := os.ReadFile(filepath.Join(ws, "aheadloop.json"))
	if !bytes.Contains(cfg, []byte(`"verify": "go-modules"`)) || bytes.Contains(cfg, []byte(`"run": null`)) {
		t.Fatalf("init did not propose a verified module download:\n%s", cfg)
	}
	e.start(ws, "gomods")
	edit := func(rel, add string) {
		f, err := os.OpenFile(filepath.Join(ws, rel), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(add)
		f.Close()
	}

	// 1. The first request downloads, verifies and publishes the modules.
	r1 := e.verify4(ws)
	if r1.Result != "passed" || r1.of("deps").Disposition != "executed" || len(r1.of("deps").Outputs) != 1 {
		t.Fatalf("first request: %s %+v", r1.Result, r1.Checks)
	}
	if out := e.must(ws, 0, "logs", "--request", r1.ID, "--check", "deps"); !strings.Contains(out, "1 module(s) downloaded, each pinned by go.sum") {
		t.Fatalf("deps log:\n%s", out)
	}
	mods := r1.of("deps").Outputs[0].Digest

	// 2. A source change keeps go.mod and go.sum: no download, the stored
	// modules are reused; the consumers execute on the new snapshot.
	edit("internal/id/id.go", "\n// change 1\n")
	r2 := e.verify4(ws)
	if r2.Result != "passed" || r2.of("deps").Disposition != "reused" || r2.of("build").Disposition != "executed" {
		t.Fatalf("source change: %s %+v", r2.Result, r2.Checks)
	}

	// 3. Corrupted stored module content is never used: the reused result
	// is rejected and the download runs again, or the consumer fails.
	corrupted := 0
	filepath.Walk(e.home, func(p string, fi os.FileInfo, err error) error {
		if err != nil || !fi.Mode().IsRegular() || !strings.Contains(p, "objects") {
			return nil
		}
		if b, _ := os.ReadFile(p); bytes.Contains(b, []byte("package uuid")) {
			os.Chmod(p, 0o644)
			if os.WriteFile(p, append(b, []byte("\nfunc init() { panic(\"tampered\") }\n")...), 0o644) == nil {
				corrupted++
			}
		}
		return nil
	})
	if corrupted == 0 {
		t.Fatal("no stored module object found to corrupt")
	}
	edit("internal/id/id.go", "\n// change 2\n")
	r3 := e.verify4(ws)
	if r3.Result == "passed" || r3.of("build").Status != "error" || !strings.Contains(r3.of("build").Reason, "corrupted") {
		t.Fatalf("FALSE GATE ACCEPTANCE: corrupted modules used: %s %+v", r3.Result, r3.Checks)
	}
	// The damaged result is no longer reused: the next request downloads
	// again, and its publication repairs every damaged object.
	edit("internal/id/id.go", "\n// change 2b\n")
	r3b := e.verify4(ws)
	if r3b.Result != "passed" || r3b.of("deps").Disposition != "executed" || r3b.of("deps").Outputs[0].Digest != mods {
		t.Fatalf("after corruption: %s %+v", r3b.Result, r3b.Checks)
	}
	t.Logf("corrupted %d stored object(s): consumer %s, then deps %s and the request %s", corrupted, r3.of("build").Status, r3b.of("deps").Disposition, r3b.Result)

	// 4. A changed go.mod is a new download identity: it executes again and
	// publishes the same content.
	edit("go.mod", "\n// change 3\n")
	r4 := e.verify4(ws)
	if r4.Result != "passed" || r4.of("deps").Disposition != "executed" || r4.of("deps").Outputs[0].Digest != mods {
		t.Fatalf("go.mod change: %s %+v", r4.Result, r4.Checks)
	}

	// 5. A module go.sum does not pin fails the download; nothing consumes it.
	sum, _ := os.ReadFile(filepath.Join(ws, "go.sum"))
	var kept []string
	for _, l := range strings.Split(string(sum), "\n") {
		if !strings.Contains(l, "uuid v1.6.0 h1:") {
			kept = append(kept, l)
		}
	}
	os.WriteFile(filepath.Join(ws, "go.sum"), []byte(strings.Join(kept, "\n")), 0o644)
	r5 := e.verify4(ws)
	if r5.Result == "passed" || r5.of("deps").Status != "failed" || r5.of("build").Status == "passed" {
		t.Fatalf("unpinned module accepted: %s %+v", r5.Result, r5.Checks)
	}
	if out := e.must(ws, 0, "logs", "--request", r5.ID, "--check", "deps"); !strings.Contains(out, "github.com/google/uuid v1.6.0") || !strings.Contains(out, "pinned by go.sum") {
		t.Fatalf("deps log:\n%s", out)
	}
	os.WriteFile(filepath.Join(ws, "go.sum"), sum, 0o644)

	// 5b. A local replacement into the repository is not part of the phase's
	// workspace (only go.mod and go.sum are): the download fails closed.
	mod, _ := os.ReadFile(filepath.Join(ws, "go.mod"))
	os.MkdirAll(filepath.Join(ws, "third_party", "uuid"), 0o755)
	os.WriteFile(filepath.Join(ws, "third_party", "uuid", "go.mod"), []byte("module github.com/google/uuid\n\ngo 1.21\n"), 0o644)
	edit("go.mod", "\nreplace github.com/google/uuid => ./third_party/uuid\n")
	if r := e.verify4(ws); r.Result == "passed" || r.of("deps").Status != "failed" {
		t.Fatalf("local replacement accepted: %s %+v", r.Result, r.Checks)
	}
	os.WriteFile(filepath.Join(ws, "go.mod"), mod, 0o644)
	os.RemoveAll(filepath.Join(ws, "third_party"))

	// 5c. A module that only an authenticated source could serve (here: a
	// host that does not exist) fails closed: no credentials reach the phase.
	edit("go.mod", "\nrequire git.aheadloop.invalid/private v1.0.0\n")
	edit("go.sum", "git.aheadloop.invalid/private v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\ngit.aheadloop.invalid/private v1.0.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n")
	if r := e.verify4(ws); r.Result == "passed" || r.of("deps").Status != "failed" || r.of("build").Status == "passed" {
		t.Fatalf("unreachable private module accepted: %s %+v", r.Result, r.Checks)
	}
	os.WriteFile(filepath.Join(ws, "go.mod"), mod, 0o644)
	os.WriteFile(filepath.Join(ws, "go.sum"), sum, 0o644)

	// 6. Configurations that could weaken module authentication, carry
	// credentials or run workspace-built tools cannot be approved (the
	// workspace file alone never changes the approved policy).
	for _, tc := range []struct {
		set  func(deps map[string]any)
		want string
	}{
		{func(d map[string]any) { d["env"].(map[string]any)["GONOSUMDB"] = "*" }, "does not allow env GONOSUMDB"},
		{func(d map[string]any) { d["env"].(map[string]any)["GOPROXY"] = "https://user:token@proxy.example.org" }, "must not contain credentials"},
		{func(d map[string]any) { d["image_from"] = "build" }, "not image_from"},
	} {
		var c map[string]any
		json.Unmarshal(cfg, &c)
		tc.set(c["checks"].([]any)[0].(map[string]any))
		bad, _ := json.MarshalIndent(c, "", "  ")
		os.WriteFile(filepath.Join(ws, "aheadloop.json"), bad, 0o644)
		if so, se, code := e.run(ws, "policy", "approve", "--yes", "--allow-weakening", "--actor", "e2e"); code == 0 || !strings.Contains(so+se, tc.want) {
			t.Fatalf("unsupported configuration approved (want %q): %d %s %s", tc.want, code, so, se)
		}
	}
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), cfg, 0o644)

	// The final gate passes, and an independent check of a plain copy (the
	// go command's own download and verification, no Aheadloop) agrees.
	e.must(ws, 0, "verify")
	var g gateResult
	e.jsonOut(ws, 0, &g, "gate", "--wait")
	if g.State != "passed" {
		t.Fatalf("final gate %s: %+v", g.State, g.Verdicts)
	}
	cp := t.TempDir()
	exec.Command("sh", "-c", "cd '"+ws+"' && tar --exclude=./.aheadloop --exclude=./gomod -cf - . | (cd '"+cp+"' && tar -xf -)").Run()
	if out, err := exec.Command("docker", "run", "--rm", "-v", cp+":/w", "-w", "/w", "-e", "GOFLAGS=-mod=readonly", "-e", "GOTOOLCHAIN=local", "-e", "CGO_ENABLED=0", goImage,
		"sh", "-c", "go mod verify && go build ./... && go vet ./... && test -z \"$(gofmt -l .)\" && go test ./...").CombinedOutput(); err != nil {
		t.Fatalf("FALSE GATE ACCEPTANCE: the oracle rejects the workspace: %v\n%s", err, out)
	}
}
