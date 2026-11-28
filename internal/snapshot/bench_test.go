package snapshot

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func benchTree(b *testing.B, files, size int) string {
	ws := b.TempDir()
	buf := make([]byte, size)
	for i := 0; i < files; i++ {
		p := filepath.Join(ws, fmt.Sprintf("d%02d/f%05d.go", i%50, i))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, buf, 0o644)
	}
	return ws
}

func BenchmarkHash1000x4KiB(b *testing.B) {
	ws := benchTree(b, 1000, 4096)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := Hash(ctx, ws, Options{NoGit: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCapture1000x4KiB(b *testing.B) {
	ws := benchTree(b, 1000, 4096)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st, _ := NewStore(b.TempDir())
		if _, err := st.Capture(ctx, ws, Options{NoGit: true}); err != nil {
			b.Fatal(err)
		}
	}
}

// distinctTree writes files with distinct content (no deduplication).
func distinctTree(b *testing.B, files, size int) string {
	ws := b.TempDir()
	for i := 0; i < files; i++ {
		p := filepath.Join(ws, fmt.Sprintf("d%02d/f%05d.go", i%50, i))
		os.MkdirAll(filepath.Dir(p), 0o755)
		buf := make([]byte, size)
		copy(buf, fmt.Sprintf("file %d\n", i))
		os.WriteFile(p, buf, 0o644)
	}
	return ws
}

// capture into an empty object store (every file copied).
func BenchmarkCaptureCold5000x4KiB(b *testing.B) {
	ws := distinctTree(b, 5000, 4096)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		st, _ := NewStore(b.TempDir())
		b.StartTimer()
		if _, err := st.Capture(ctx, ws, Options{NoGit: true}); err != nil {
			b.Fatal(err)
		}
	}
}

// one file changed since the previous capture (only it is copied).
func BenchmarkCaptureOneChanged5000x4KiB(b *testing.B) {
	ws := distinctTree(b, 5000, 4096)
	st, _ := NewStore(b.TempDir())
	st.Capture(ctx, ws, Options{NoGit: true})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		os.WriteFile(filepath.Join(ws, "d00/f00000.go"), []byte(fmt.Sprintf("changed %d", i)), 0o644)
		info, err := st.Capture(ctx, ws, Options{NoGit: true})
		if err != nil || info.NewObjects != 1 {
			b.Fatalf("%v %+v", err, info)
		}
	}
}

// full hash (explicit gate) vs stat-validated observation (UI).
func BenchmarkHash5000x4KiB(b *testing.B) {
	ws := distinctTree(b, 5000, 4096)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := Hash(ctx, ws, Options{NoGit: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkObserveUnchanged5000x4KiB(b *testing.B) {
	ws := distinctTree(b, 5000, 4096)
	old := time.Now().Add(-time.Hour)
	filepath.WalkDir(ws, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			os.Chtimes(p, old, old)
		}
		return nil
	})
	ob := NewObserver(4)
	ob.Observe(ctx, ws, Options{NoGit: true})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if o, err := ob.Observe(ctx, ws, Options{NoGit: true}); err != nil || o.Rehashed != 0 {
			b.Fatalf("%v %+v", err, o.Rehashed)
		}
	}
}
