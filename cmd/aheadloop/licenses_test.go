package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoLicenseMatchesToolchain(t *testing.T) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Skip("no go toolchain:", err)
	}
	want, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "LICENSE"))
	if err != nil {
		t.Skip("toolchain has no LICENSE:", err)
	}
	if string(want) != goLicense {
		t.Fatal("cmd/aheadloop/notices/go-LICENSE differs from the toolchain's LICENSE: copy it again")
	}
}

func TestLicenseNotices(t *testing.T) {
	text, err := licenseNotices()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Copyright 2009 The Go Authors") || !strings.Contains(text, "Apache License") {
		t.Fatal("Go notice missing")
	}
}

func TestAheadloopLicenseMatchesRepository(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "LICENSE"))
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != aheadloopLicense {
		t.Fatal("cmd/aheadloop/notices/aheadloop-LICENSE differs from the repository LICENSE: copy it again")
	}
	if !strings.Contains(aheadloopLicense, "Apache License") {
		t.Fatal("not the Apache License")
	}
}
