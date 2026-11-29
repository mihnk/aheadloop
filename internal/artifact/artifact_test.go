package artifact

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
)

func TestPublishMaterializeRoundTripAndIdentity(t *testing.T) {
	ws := t.TempDir()
	os.MkdirAll(filepath.Join(ws, "out/sub"), 0o755)
	os.WriteFile(filepath.Join(ws, "out/a"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(ws, "out/sub/run.sh"), []byte("#!/bin/sh"), 0o755)
	os.Symlink("a", filepath.Join(ws, "out/link"))
	objs, _ := cas.Open(t.TempDir())
	p, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/"})
	if err != nil || p.Kind != evidence.ArtifactDirectory || p.Files != 3 {
		t.Fatalf("%+v %v", p, err)
	}
	q, _ := Publish(objs, ws, config.Output{Name: "o", Path: "out/"})
	if q.Digest != p.Digest || q.NewBytes != 0 {
		t.Fatalf("identical content: %+v", q)
	}
	dst := filepath.Join(t.TempDir(), "m")
	if err := Materialize(objs, p.Kind, p.ManifestObject, p.Digest, dst); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(dst, "sub/run.sh")); fi.Mode()&0o111 == 0 {
		t.Fatal("executable bit lost")
	}
	if l, _ := os.Readlink(filepath.Join(dst, "link")); l != "a" {
		t.Fatal("symlink lost")
	}
	// Identity covers content, names and modes.
	os.Chmod(filepath.Join(ws, "out/a"), 0o755)
	r, _ := Publish(objs, ws, config.Output{Name: "o", Path: "out/"})
	if r.Digest == p.Digest {
		t.Fatal("mode change kept the identity")
	}
	// A manifest object that does not match the identity is refused.
	if err := Materialize(objs, p.Kind, r.ManifestObject, p.Digest, filepath.Join(t.TempDir(), "x")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched manifest: %v", err)
	}
}

func TestPublishRefusals(t *testing.T) {
	objs, _ := cas.Open(t.TempDir())
	ws := t.TempDir()
	if _, err := Publish(objs, ws, config.Output{Name: "o", Path: "missing/"}); !errors.Is(err, ErrMissing) {
		t.Fatalf("missing: %v", err)
	}
	os.MkdirAll(filepath.Join(ws, "out"), 0o755)
	os.WriteFile(filepath.Join(ws, "out/big"), make([]byte, 2<<20), 0o644)
	if _, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/", MaxMB: 1}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized: %v", err)
	}
	os.Remove(filepath.Join(ws, "out/big"))
	os.WriteFile(filepath.Join(ws, "out/.env"), []byte("SECRET=1"), 0o644)
	if _, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/"}); !errors.Is(err, ErrSecret) {
		t.Fatalf("secret: %v", err)
	}
	os.Remove(filepath.Join(ws, "out/.env"))
	os.Symlink("../../outside", filepath.Join(ws, "out/esc"))
	if _, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/"}); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("escaping symlink: %v", err)
	}
	os.Remove(filepath.Join(ws, "out/esc"))
	objs.SetLimits(10, 8)
	os.WriteFile(filepath.Join(ws, "out/f"), make([]byte, 100), 0o644)
	if _, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/"}); !errors.Is(err, cas.ErrCapacity) {
		t.Fatalf("capacity: %v", err)
	}
}

// Every secret-looking path is named at once (bounded), never a value; the
// module cache of a verified Go module download is not refused.
func TestSecretRefusalNamesEveryPathAndVerifiedModulesAreExempt(t *testing.T) {
	objs, _ := cas.Open(t.TempDir())
	ws := t.TempDir()
	writeFile := func(t *testing.T, ws, rel, content string) {
		os.MkdirAll(filepath.Dir(filepath.Join(ws, rel)), 0o755)
		os.WriteFile(filepath.Join(ws, rel), []byte(content), 0o644)
	}
	for i := 0; i < 25; i++ {
		writeFile(t, ws, fmt.Sprintf("out/mod%02d/testdata/cert.pem", i), "-----BEGIN CERTIFICATE-----")
	}
	writeFile(t, ws, "out/key.p12", "x")
	writeFile(t, ws, "out/ok.go", "package x")
	_, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/"})
	if !errors.Is(err, ErrSecret) || !strings.Contains(err.Error(), "26 file(s)") || !strings.Contains(err.Error(), "and 6 more") || strings.Contains(err.Error(), "BEGIN") {
		t.Fatalf("refusal: %v", err)
	}
	if _, err := PublishWith(objs, ws, config.Output{Name: "o", Path: "out/"}, PublishOptions{VerifiedModules: true}); err != nil {
		t.Fatalf("verified modules: %v", err)
	}
}

// Publishing content whose objects are stored but damaged (same size, so
// only reading them shows it) stores every damaged object again: one passed
// execution repairs the whole artifact.
func TestPublishRepairsDamagedObjects(t *testing.T) {
	ws := t.TempDir()
	os.MkdirAll(filepath.Join(ws, "out"), 0o755)
	for i := 0; i < 5; i++ {
		os.WriteFile(filepath.Join(ws, "out", fmt.Sprintf("f%d", i)), []byte(fmt.Sprintf("content %d", i)), 0o644)
	}
	dir := t.TempDir()
	objs, _ := cas.Open(dir)
	p, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/"})
	if err != nil {
		t.Fatal(err)
	}
	damaged := 0
	filepath.Walk(filepath.Join(dir, "objects"), func(name string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			if b, _ := os.ReadFile(name); strings.HasPrefix(string(b), "content ") {
				b[0] ^= 1 // same size
				os.Chmod(name, 0o644)
				os.WriteFile(name, b, 0o444)
				damaged++
			}
		}
		return nil
	})
	if damaged != 5 {
		t.Fatalf("damaged %d objects", damaged)
	}
	if err := Materialize(objs, p.Kind, p.ManifestObject, p.Digest, filepath.Join(t.TempDir(), "m")); err == nil {
		t.Fatal("damaged objects materialized")
	}
	q, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/"})
	if err != nil || q.Digest != p.Digest {
		t.Fatalf("republish: %+v %v", q, err)
	}
	if err := Materialize(objs, p.Kind, p.ManifestObject, p.Digest, filepath.Join(t.TempDir(), "m2")); err != nil {
		t.Fatalf("not repaired: %v", err)
	}
}
