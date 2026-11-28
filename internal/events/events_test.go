package events

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestRotationAndWindow(t *testing.T) {
	l, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l.MaxBytes, l.Keep, l.Window = 2000, 2, 10
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := 0; k < 25; k++ {
				l.Emit(Event{Type: VerificationQueued, Request: "req_x"})
			}
		}()
	}
	wg.Wait()
	l.Close()
	if r := l.Recent(0, nil); len(r) != 10 || r[9].Seq != 200 {
		t.Fatalf("window %d last seq %d", len(r), r[len(r)-1].Seq)
	}
	files, _ := filepath.Glob(filepath.Join(l.Dir, "events.jsonl*"))
	if len(files) > 3 {
		t.Fatalf("rotation kept %d files", len(files))
	}
	for _, f := range files {
		if fi, _ := os.Stat(f); fi.Size() > 2000 || fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s size %d mode %v", f, fi.Size(), fi.Mode())
		}
	}
}

func TestReloadContinuesSequenceAndRepairsTornTail(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		l.Emit(Event{Type: SessionStarted, Session: "sess_a"})
	}
	l.Close()
	// Simulate a crash mid-write: a torn final line plus a malformed line.
	f, _ := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("not json\n{\"seq\":6,\"type\":\"verification.qu")
	f.Close()
	l2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if l2.Skipped() != 1 {
		t.Fatalf("skipped %d", l2.Skipped())
	}
	l2.Emit(Event{Type: SessionCompleted})
	l2.Close()
	r := l2.Recent(0, nil)
	if len(r) != 6 || r[5].Seq != 6 || r[5].Type != SessionCompleted {
		t.Fatalf("reloaded %+v", r)
	}
	// The torn line is gone; the file is valid JSON lines again (except the
	// pre-existing malformed line, which is skipped, never rewritten).
	l3, _ := Open(dir)
	defer l3.Close()
	if got := l3.Recent(0, nil); len(got) != 6 {
		t.Fatalf("after second reload: %d", len(got))
	}
}

func TestCursorPagination(t *testing.T) {
	l, _ := Open(t.TempDir())
	defer l.Close()
	l.Window = 50
	for i := 0; i < 120; i++ {
		s := "sess_a"
		if i%2 == 1 {
			s = "sess_b"
		}
		l.Emit(Event{Type: VerificationQueued, Session: s})
	}
	p := l.After(0, 10, nil)
	if !p.Gap && p.Events[0].Seq != 71 {
		t.Fatalf("first page %+v", p.Events[0])
	}
	seen := map[int64]bool{}
	cur := int64(70)
	for {
		p := l.After(cur, 7, func(e Event) bool { return e.Session == "sess_a" })
		if len(p.Events) == 0 {
			break
		}
		for _, e := range p.Events {
			if seen[e.Seq] || e.Seq <= cur || e.Session != "sess_a" {
				t.Fatalf("duplicate or out of order %d", e.Seq)
			}
			seen[e.Seq] = true
		}
		cur = p.Next
	}
	if len(seen) != 25 {
		t.Fatalf("saw %d", len(seen))
	}
	if g := l.After(5, 1, nil); !g.Gap {
		t.Fatal("expected gap for evicted cursor")
	}
}
