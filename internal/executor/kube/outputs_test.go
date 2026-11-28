package kube

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type tarEntry struct {
	name, link string
	typ        byte
	body       string
	size       int64
}

func archive(t *testing.T, es ...tarEntry) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Mode: 0o644, Size: int64(len(e.body))}
		if e.size > 0 {
			h.Size = e.size
		}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			tw.Write([]byte(e.body))
			if pad := h.Size - int64(len(e.body)); pad > 0 {
				tw.Write(make([]byte, pad))
			}
		}
	}
	tw.Close()
	return &b
}

// An execution's collector upload is the check's output: it may contain
// anything the (untrusted) check wrote. The executor accepts only declared
// paths, inside the workspace, of regular files, directories and symlinks,
// within the size and entry bounds, and never writes outside the root.
func TestOutputUploadRejectsMaliciousArchives(t *testing.T) {
	declared := map[string]bool{"out": true}
	cases := map[string]*bytes.Buffer{
		"path traversal":      archive(t, tarEntry{name: "out/../../escape", typ: tar.TypeReg, body: "x"}),
		"absolute path":       archive(t, tarEntry{name: "/etc/passwd", typ: tar.TypeReg, body: "x"}),
		"undeclared path":     archive(t, tarEntry{name: "src/main.go", typ: tar.TypeReg, body: "x"}),
		"hard link":           archive(t, tarEntry{name: "out/l", typ: tar.TypeLink, link: "/var/run/aheadloop/token"}),
		"device":              archive(t, tarEntry{name: "out/dev", typ: tar.TypeChar}),
		"fifo":                archive(t, tarEntry{name: "out/fifo", typ: tar.TypeFifo}),
		"write through link":  archive(t, tarEntry{name: "out", typ: tar.TypeSymlink, link: "/tmp"}, tarEntry{name: "out/x", typ: tar.TypeReg, body: "x"}),
		"over the size bound": archive(t, tarEntry{name: "out/big", typ: tar.TypeReg, size: 2 << 20}),
	}
	var many []tarEntry
	for i := 0; i <= maxOutputEntries; i++ {
		many = append(many, tarEntry{name: "out/d" + strings.Repeat("x", i%7) + "/", typ: tar.TypeDir})
	}
	cases["too many entries"] = archive(t, many...)
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			outside := t.TempDir()
			if err := extractOutputs(a, dir, declared, 1<<20, false); err == nil {
				t.Fatal("accepted")
			}
			if ents, _ := os.ReadDir(outside); len(ents) != 0 {
				t.Fatal("wrote outside the workspace")
			}
			if _, err := os.Stat("/tmp/x"); err == nil && name == "write through link" {
				t.Fatal("wrote through a symlink")
			}
		})
	}
	dir := t.TempDir()
	ok := archive(t, tarEntry{name: "out/", typ: tar.TypeDir}, tarEntry{name: "out/app", typ: tar.TypeReg, body: "binary"},
		tarEntry{name: "out/link", typ: tar.TypeSymlink, link: "app"})
	if err := extractOutputs(ok, dir, declared, 1<<20, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "out/app")); string(b) != "binary" {
		t.Fatal("declared output not written")
	}
}

// The collector archives symlinks as links (never followed, so a link to
// the Pod credential uploads only its target path) and refuses special
// files instead of skipping them.
func TestCollectorNeverFollowsLinksOrOpensSpecialFiles(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "out"), 0o755)
	secret := filepath.Join(t.TempDir(), "token")
	os.WriteFile(secret, []byte("SECRET-TOKEN"), 0o600)
	os.Symlink(secret, filepath.Join(root, "out", "token"))
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := writeRooted(tw, r, "out"); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	if strings.Contains(b.String(), "SECRET-TOKEN") {
		t.Fatal("the collector followed a symlink to a credential")
	}
	if err := syscall.Mkfifo(filepath.Join(root, "out", "fifo"), 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	if err := writeRooted(tar.NewWriter(&bytes.Buffer{}), r, "out"); err == nil {
		t.Fatal("a FIFO was collected")
	}
}

// A build output is one regular file (the image archive). An upload that
// makes it a symlink (to any target) or a directory is refused, and the
// executor opens the archive only as a regular file without following a
// link, so it never reads a file of its own host.
func TestBuildOutputSymlinkIsRefusedAndNeverFollowed(t *testing.T) {
	declared := map[string]bool{"image.tar": true}
	for name, a := range map[string]*bytes.Buffer{
		"symlink":     archive(t, tarEntry{name: "image.tar", typ: tar.TypeSymlink, link: "/etc/hosts"}),
		"directory":   archive(t, tarEntry{name: "image.tar/", typ: tar.TypeDir}),
		"nested file": archive(t, tarEntry{name: "image.tar/x", typ: tar.TypeReg, body: "x"}),
	} {
		dir := t.TempDir()
		if err := extractOutputs(a, dir, declared, 1<<20, true); err == nil {
			t.Errorf("%s: build output accepted", name)
		}
		if f, err := openRegular(dir, "image.tar"); err == nil {
			f.Close()
			t.Errorf("%s: opened the build output", name)
		}
	}
	// openRegular never follows a link, even one placed outside the upload.
	dir := t.TempDir()
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, "image.tar")); err != nil {
		t.Fatal(err)
	}
	if f, err := openRegular(dir, "image.tar"); err == nil {
		f.Close()
		t.Fatal("followed a symlink build output to /etc/hosts")
	}
	// A regular archive is accepted and opened.
	dir = t.TempDir()
	if err := extractOutputs(archive(t, tarEntry{name: "image.tar", typ: tar.TypeReg, body: "tar"}), dir, declared, 1<<20, true); err != nil {
		t.Fatal(err)
	}
	f, err := openRegular(dir, "image.tar")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}
