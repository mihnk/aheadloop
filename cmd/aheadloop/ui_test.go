package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The sign-in link never reaches a command line: the opener receives only
// the path of an owner-only file that redirects to the link.
func TestBrowserHandOffKeepsTheCodeOffTheCommandLine(t *testing.T) {
	dir := t.TempDir()
	link := "http://127.0.0.1:7420/#login=SECRETCODE"
	var arg string
	if err := openViaFile(dir, link, func(p string) error { arg = p; return nil }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(arg, "SECRETCODE") || filepath.Dir(arg) != dir {
		t.Fatalf("opener argument %q", arg)
	}
	fi, err := os.Stat(arg)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("hand-off file: %v %v", fi, err)
	}
	b, _ := os.ReadFile(arg)
	if !strings.Contains(string(b), `location.replace("http://127.0.0.1:7420/#login=SECRETCODE")`) || !strings.Contains(string(b), `http-equiv="refresh"`) {
		t.Fatalf("page: %s", b)
	}
}

// A hand-off file an interrupted run left behind is removed by the next run
// once its grace period has passed; a current one is kept.
func TestStaleHandOffFilesAreRemoved(t *testing.T) {
	dir := t.TempDir()
	stale, fresh := filepath.Join(dir, "ui-open-1.html"), filepath.Join(dir, "ui-open-2.html")
	os.WriteFile(stale, []byte("x"), 0o600)
	os.WriteFile(fresh, []byte("x"), 0o600)
	old := time.Now().Add(-2 * openFileGrace)
	os.Chtimes(stale, old, old)
	if err := openViaFile(dir, "http://127.0.0.1:1/#login=X", func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale hand-off file kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("current hand-off file removed")
	}
}
