package executor

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A repository must not choose the BuildKit frontend (it decides how RUN
// steps run, network included): syntax directives naming any frontend but
// Docker's official one, directives in any other comment style
// BuildKit reads, JSON or C-style headers and the BUILDKIT_SYNTAX build
// argument are refused; ordinary Dockerfiles are accepted.
func TestBuildFrontendSelectionIsRefused(t *testing.T) {
	write := func(content string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	refused := map[string]string{
		"other frontend":       "# syntax=docker.io/evil/dockerfile:1\nFROM alpine\n",
		"lookalike":            "# syntax=docker/dockerfile-evil:1\nFROM alpine\n",
		"official twice":       "# syntax=docker/dockerfile:1\n# syntax=evil\nFROM alpine\n",
		"official in c style":  "// syntax=docker/dockerfile:1\nFROM alpine\n",
		"no space":             "#syntax=evil/frontend\nFROM alpine\n",
		"spaces and case":      "  #   SynTax   =   evil\nFROM alpine\n",
		"after comments":       "# a comment\n\n# escape=`\n# syntax=evil\nFROM alpine\n",
		"after shebang":        "#!/usr/bin/env buildctl\n# syntax=evil\nFROM alpine\n",
		"byte order mark":      "\xef\xbb\xbf# syntax=evil\nFROM alpine\n",
		"crlf":                 "# syntax=evil\r\nFROM alpine\r\n",
		"double slash":         "// syntax=evil\nFROM alpine\n",
		"c comment":            "/* syntax=evil */\nFROM alpine\n",
		"json":                 `{"syntax": "evil/frontend"}`,
		"only directive":       "# syntax=evil",
		"oversized header":     strings.Repeat("# padding\n", (maxDockerfileHeader/10)+1) + "FROM alpine\n",
		"tab before directive": "\t# syntax=evil\nFROM alpine\n",
	}
	for name, df := range refused {
		if err := CheckBuildFrontend(write(df), "Dockerfile", nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	accepted := map[string]string{
		"plain":              "FROM alpine\nRUN true\n",
		"comments":           "# build the service\n# escape=\\\nFROM alpine\n",
		"directive too late": "FROM alpine\n# syntax=ignored/by/buildkit\n",
		"official frontend":  "# syntax=docker/dockerfile:1\nFROM alpine\n",
		"official, pinned":   "# syntax=docker.io/docker/dockerfile:1.10@sha256:" + strings.Repeat("a", 64) + "\nFROM alpine\n",
		"empty":              "",
	}
	for name, df := range accepted {
		if err := CheckBuildFrontend(write(df), "Dockerfile", map[string]string{"VERSION": "1"}); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	for _, k := range []string{"BUILDKIT_SYNTAX", "buildkit_syntax"} {
		if err := CheckBuildFrontend(write("FROM alpine\n"), "Dockerfile", map[string]string{k: "evil"}); err == nil {
			t.Errorf("build arg %s accepted", k)
		}
	}
}

// The Dockerfile is read only inside the build context and only as a
// regular file: a link out of the context, a FIFO (which would block) or a
// directory is refused, as is a path outside the context.
func TestBuildFrontendCheckReadsOnlyTheContext(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "Dockerfile")
	os.WriteFile(outside, []byte("FROM alpine\n"), 0o644)
	dir := t.TempDir()
	os.Symlink(outside, filepath.Join(dir, "link"))
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link", "fifo", "sub", "../Dockerfile", "/etc/hosts", "missing"} {
		if err := CheckBuildFrontend(dir, name, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
