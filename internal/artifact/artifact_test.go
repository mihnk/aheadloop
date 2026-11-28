package artifact

import (
	"errors"
	"os"
	"path/filepath"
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
