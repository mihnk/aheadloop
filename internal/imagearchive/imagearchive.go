// Package imagearchive inspects a container image archive (the OCI image
// layout that `docker save` writes, which also carries the Docker
// manifest.json) without a container runtime: it hashes every blob, checks
// that each blob's content matches its digest, and walks the index from
// index.json to the image manifests and their configurations.
//
// Remote execution moves built images between workers as such
// archives. The server verifies that the identity a worker claims for a
// built image (platform manifest or configuration digest) is really the
// archive's content before accepting the result; a consumer's worker loads
// only an archive that hashed to the expected digest.
//
// Only the Go standard library is used (archive/tar, crypto/sha256).
package imagearchive

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// Media types.
const (
	MediaIndex          = "application/vnd.oci.image.index.v1+json"
	MediaManifest       = "application/vnd.oci.image.manifest.v1+json"
	MediaDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	MediaDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
)

// Limits: metadata blobs are small; the archive bounds the number of
// entries so a hostile archive cannot exhaust memory.
const (
	maxEntries  = 100000
	maxMetaBlob = 4 << 20
	maxMetaAll  = 64 << 20
)

// Image is one image manifest found in the archive.
type Image struct {
	ManifestDigest string `json:"manifest_digest"`
	ConfigDigest   string `json:"config_digest"`
	Platform       string `json:"platform,omitempty"`
	Attestation    bool   `json:"attestation,omitempty"` // an attestation manifest, not a runnable image
}

// Info describes a verified archive.
type Info struct {
	// TopDigest is the digest of the archive's top-level image (what the
	// image store names the loaded image under the containerd store).
	TopDigest string   `json:"top_digest"`
	Images    []Image  `json:"images"`
	RepoTags  []string `json:"repo_tags,omitempty"`
	Blobs     int      `json:"blobs"`
}

type descriptor struct {
	MediaType   string                                      `json:"mediaType"`
	Digest      string                                      `json:"digest"`
	Platform    *struct{ OS, Architecture, Variant string } `json:"platform,omitempty"`
	Annotations map[string]string                           `json:"annotations,omitempty"`
}

type index struct {
	MediaType string       `json:"mediaType"`
	Manifests []descriptor `json:"manifests"`
}

type manifest struct {
	MediaType string       `json:"mediaType"`
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
}

// Inspect reads an archive and verifies every blob against its name.
func Inspect(r io.Reader) (Info, error) {
	var info Info
	tr := tar.NewReader(r)
	blobs := map[string]bool{}
	meta := map[string][]byte{}
	var metaTotal int64
	var indexJSON, dockerManifest []byte
	for n := 0; ; n++ {
		if n > maxEntries {
			return info, errors.New("archive has too many entries")
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return info, fmt.Errorf("read archive: %w", err)
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "..") {
			return info, fmt.Errorf("unsafe archive path %q", h.Name)
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			continue // directories; links are not followed
		}
		switch {
		case name == "index.json" || name == "manifest.json":
			b, err := io.ReadAll(io.LimitReader(tr, maxMetaBlob+1))
			if err != nil || len(b) > maxMetaBlob {
				return info, fmt.Errorf("%s too large or unreadable", name)
			}
			if name == "index.json" {
				indexJSON = b
			} else {
				dockerManifest = b
			}
		case strings.HasPrefix(name, "blobs/sha256/"):
			want := strings.TrimPrefix(name, "blobs/sha256/")
			if len(want) != 64 || strings.Contains(want, "/") {
				return info, fmt.Errorf("unexpected blob name %q", name)
			}
			hs := sha256.New()
			var buf []byte
			var w io.Writer = hs
			small := h.Size <= maxMetaBlob && metaTotal+h.Size <= maxMetaAll
			if small {
				buf = make([]byte, 0, h.Size)
				w = io.MultiWriter(hs, &sliceWriter{&buf})
			}
			if _, err := io.Copy(w, tr); err != nil {
				return info, fmt.Errorf("read blob: %w", err)
			}
			got := hex.EncodeToString(hs.Sum(nil))
			if got != want {
				return info, fmt.Errorf("blob %s does not match its digest (content hashes to %s)", want[:12], got[:12])
			}
			blobs["sha256:"+got] = true
			if small {
				meta["sha256:"+got] = buf
				metaTotal += int64(len(buf))
			}
			info.Blobs++
		}
	}
	if indexJSON == nil {
		return info, errors.New("archive has no index.json (not an OCI image layout)")
	}
	var top index
	if err := json.Unmarshal(indexJSON, &top); err != nil || len(top.Manifests) == 0 {
		return info, errors.New("invalid index.json")
	}
	info.TopDigest = top.Manifests[0].Digest
	var walk func(d descriptor, depth int) error
	walk = func(d descriptor, depth int) error {
		if depth > 4 {
			return errors.New("index nesting too deep")
		}
		if !blobs[d.Digest] {
			return fmt.Errorf("blob %s referenced by the index is missing", d.Digest)
		}
		b, ok := meta[d.Digest]
		if !ok {
			return fmt.Errorf("metadata blob %s too large", d.Digest)
		}
		switch d.MediaType {
		case MediaIndex, MediaDockerList:
			var ix index
			if err := json.Unmarshal(b, &ix); err != nil {
				return fmt.Errorf("invalid index %s", d.Digest)
			}
			for _, m := range ix.Manifests {
				if err := walk(m, depth+1); err != nil {
					return err
				}
			}
		case MediaManifest, MediaDockerManifest:
			var m manifest
			if err := json.Unmarshal(b, &m); err != nil {
				return fmt.Errorf("invalid manifest %s", d.Digest)
			}
			if !blobs[m.Config.Digest] {
				return fmt.Errorf("configuration %s of manifest %s is missing", m.Config.Digest, d.Digest)
			}
			for _, l := range m.Layers {
				if !blobs[l.Digest] {
					return fmt.Errorf("layer %s of manifest %s is missing", l.Digest, d.Digest)
				}
			}
			img := Image{ManifestDigest: d.Digest, ConfigDigest: m.Config.Digest,
				Attestation: d.Annotations["vnd.docker.reference.type"] == "attestation-manifest"}
			if d.Platform != nil {
				img.Platform = d.Platform.OS + "/" + d.Platform.Architecture
				if d.Platform.Variant != "" {
					img.Platform += "/" + d.Platform.Variant
				}
			}
			info.Images = append(info.Images, img)
		default:
			return fmt.Errorf("unsupported media type %q", d.MediaType)
		}
		return nil
	}
	for _, d := range top.Manifests {
		if err := walk(d, 0); err != nil {
			return info, err
		}
	}
	if dockerManifest != nil {
		var dm []struct {
			Config   string
			RepoTags []string
		}
		if json.Unmarshal(dockerManifest, &dm) == nil {
			for _, x := range dm {
				info.RepoTags = append(info.RepoTags, x.RepoTags...)
			}
		}
	}
	if len(runnable(info.Images)) == 0 {
		return info, errors.New("archive contains no runnable image manifest")
	}
	return info, nil
}

func runnable(imgs []Image) []Image {
	var out []Image
	for _, i := range imgs {
		if !i.Attestation {
			out = append(out, i)
		}
	}
	return out
}

// Find returns the runnable image whose manifest or configuration digest
// is id.
func (i Info) Find(id string) (Image, bool) {
	for _, img := range runnable(i.Images) {
		if img.ManifestDigest == id || img.ConfigDigest == id {
			return img, true
		}
	}
	return Image{}, false
}

type sliceWriter struct{ b *[]byte }

func (w *sliceWriter) Write(p []byte) (int, error) { *w.b = append(*w.b, p...); return len(p), nil }
