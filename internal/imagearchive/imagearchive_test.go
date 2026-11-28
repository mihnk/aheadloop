package imagearchive

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func archive(t *testing.T, tamper, traverse bool) ([]byte, string, string) {
	layer := []byte("layer")
	cfg := []byte(`{"os":"linux"}`)
	man := []byte(`{"schemaVersion":2,"mediaType":"` + MediaManifest + `","config":{"digest":"sha256:` + sha(cfg) + `"},"layers":[{"digest":"sha256:` + sha(layer) + `"}]}`)
	idx := []byte(`{"manifests":[{"mediaType":"` + MediaManifest + `","digest":"sha256:` + sha(man) + `","platform":{"OS":"linux","Architecture":"arm64"}},` +
		`{"mediaType":"` + MediaManifest + `","digest":"sha256:` + sha(man) + `","annotations":{"vnd.docker.reference.type":"attestation-manifest"}}]}`)
	top := []byte(`{"manifests":[{"mediaType":"` + MediaIndex + `","digest":"sha256:` + sha(idx) + `"}]}`)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, b []byte) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg})
		tw.Write(b)
	}
	add("index.json", top)
	for _, b := range [][]byte{layer, cfg, man, idx} {
		name := "blobs/sha256/" + sha(b)
		if tamper && bytes.Equal(b, layer) {
			b = []byte("LAYER")
		}
		add(name, b)
	}
	if traverse {
		add("../../etc/x", []byte("x"))
	}
	tw.Close()
	return buf.Bytes(), "sha256:" + sha(man), "sha256:" + sha(cfg)
}

func TestInspectVerifiesBlobsAndFindsImages(t *testing.T) {
	b, man, cfg := archive(t, false, false)
	info, err := Inspect(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if img, ok := info.Find(man); !ok || img.ConfigDigest != cfg || img.Platform != "linux/arm64" {
		t.Fatalf("find manifest: %+v", img)
	}
	if _, ok := info.Find(cfg); !ok {
		t.Fatal("find config")
	}
	if _, ok := info.Find("sha256:" + sha([]byte("other"))); ok {
		t.Fatal("found an image that is not in the archive")
	}
	if b, _, _ := archive(t, true, false); true {
		if _, err := Inspect(bytes.NewReader(b)); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("tampered blob: %v", err)
		}
	}
	if b, _, _ := archive(t, false, true); true {
		if _, err := Inspect(bytes.NewReader(b)); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Fatalf("path traversal: %v", err)
		}
	}
	if _, err := Inspect(strings.NewReader("not a tar")); err == nil {
		t.Fatal("garbage accepted")
	}
}
