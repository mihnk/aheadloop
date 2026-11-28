package artifact

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mihnk/aheadloop/internal/cas"
	"github.com/mihnk/aheadloop/internal/config"
)

// tree writes n distinct files of size bytes under dir/out.
func tree(b *testing.B, n, size int) string {
	dir := b.TempDir()
	for i := 0; i < n; i++ {
		p := filepath.Join(dir, "out", fmt.Sprintf("d%02d/f%05d", i%40, i))
		os.MkdirAll(filepath.Dir(p), 0o755)
		buf := make([]byte, size)
		copy(buf, fmt.Sprintf("file %d", i))
		os.WriteFile(p, buf, 0o644)
	}
	return dir
}

// publishing 2,000 new 4 KiB files into an empty store.
func BenchmarkPublishNew2000x4KiB(b *testing.B) {
	ws := tree(b, 2000, 4096)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		objs, _ := cas.Open(b.TempDir())
		b.StartTimer()
		if _, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/", MaxMB: 1024}); err != nil {
			b.Fatal(err)
		}
	}
}

// Publishing identical content again (everything already stored).
func BenchmarkPublishExisting2000x4KiB(b *testing.B) {
	ws := tree(b, 2000, 4096)
	objs, _ := cas.Open(b.TempDir())
	Publish(objs, ws, config.Output{Name: "o", Path: "out/", MaxMB: 1024})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Publish(objs, ws, config.Output{Name: "o", Path: "out/", MaxMB: 1024}); err != nil {
			b.Fatal(err)
		}
	}
}

// Materialising (verified copy) a 2,000-file artifact for a consumer.
func BenchmarkMaterialize2000x4KiB(b *testing.B) {
	ws := tree(b, 2000, 4096)
	objs, _ := cas.Open(b.TempDir())
	p, _ := Publish(objs, ws, config.Output{Name: "o", Path: "out/", MaxMB: 1024})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := Materialize(objs, p.Kind, p.ManifestObject, p.Digest, filepath.Join(b.TempDir(), "m")); err != nil {
			b.Fatal(err)
		}
	}
}
