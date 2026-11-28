package storage

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func rid(prefix string, i int) string { return fmt.Sprintf("%s_%024x", prefix, i) }

// copyTree copies a state directory as it is at this instant: what a
// crash at this moment leaves on disk (torn tails included).
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil // removed meanwhile (checkpoint)
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600)
	})
}

// Acknowledged means durable: every transaction whose ticket completed
// before a "crash" (an instant copy of the directory) is present, complete,
// after recovery; transactions are all-or-nothing.
func TestAcknowledgedTransactionsSurviveCrash(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var acked sync.Map // i -> true
	var stop atomic.Bool
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := w; !stop.Load() && i < 3000; i += 8 {
				a, _ := PutOp(Requests, rid("req", i), rec{i})
				b, _ := PutOp(Attempts, rid("att", i), rec{i}) // related record: same transaction
				if s.Commit(a, b).Wait() == nil {
					acked.Store(i, true)
				}
			}
		}(w)
	}
	for crash := 0; crash < 5; crash++ {
		time.Sleep(30 * time.Millisecond)
		before := map[int]bool{}
		acked.Range(func(k, _ any) bool { before[k.(int)] = true; return true })
		img := filepath.Join(t.TempDir(), "crash")
		// An instant image: checkpoints (file writes plus segment removal)
		// pause while copying; the committer keeps appending, so torn
		// journal tails are part of the image.
		s.j.ckMu.Lock()
		copyTree(t, dir, img)
		s.j.ckMu.Unlock()
		r, err := Open(img)
		if err != nil {
			t.Fatalf("recovery %d: %v", crash, err)
		}
		reqs, atts := map[int]bool{}, map[int]bool{}
		r.List(Requests, func(id string, raw []byte) error {
			var v rec
			json.Unmarshal(raw, &v)
			reqs[v.A] = true
			return nil
		}, func(id string, err error) { t.Errorf("corrupt record %s after recovery: %v", id, err) })
		r.List(Attempts, func(id string, raw []byte) error {
			var v rec
			json.Unmarshal(raw, &v)
			atts[v.A] = true
			return nil
		}, nil)
		for i := range before {
			if !reqs[i] || !atts[i] {
				t.Fatalf("crash %d: acknowledged transaction %d lost (request %v, attempt %v)", crash, i, reqs[i], atts[i])
			}
		}
		for i := range reqs {
			if !atts[i] {
				t.Fatalf("crash %d: transaction %d recovered partially", crash, i)
			}
		}
		r.Close()
	}
	stop.Store(true)
	wg.Wait()
	st := s.Stats()
	if st.Batches >= st.Transactions {
		t.Errorf("no group commit: %d fsyncs for %d transactions", st.Batches, st.Transactions)
	}
	t.Logf("%d transactions in %d fsync batches, %d checkpoints", st.Transactions, st.Batches, st.Checkpoints)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if segs, _ := segments(filepath.Join(dir, "wal")); len(segs) != 0 {
		t.Fatalf("clean shutdown left journal segments %v", segs)
	}
}

func writeSegment(t *testing.T, dir string, n int64, frames ...[]Op) []byte {
	t.Helper()
	var buf []byte
	for _, f := range frames {
		buf = appendFrame(buf, f)
	}
	os.MkdirAll(filepath.Join(dir, "wal"), 0o700)
	if err := os.WriteFile(filepath.Join(dir, "wal", segName(n)), buf, 0o600); err != nil {
		t.Fatal(err)
	}
	// The writer records the format before its first segment.
	if _, err := os.Stat(filepath.Join(dir, formatFile)); err != nil {
		os.WriteFile(filepath.Join(dir, formatFile), []byte(formatV3), 0o600)
	}
	return buf
}

// appendFrameV2 encodes a format 2 frame (no header checksum), as earlier
// versions wrote it.
func appendFrameV2(buf []byte, ops []Op) []byte {
	payload, _ := json.Marshal(ops)
	var h [8]byte
	binary.LittleEndian.PutUint32(h[0:4], uint32(len(payload)))
	binary.LittleEndian.PutUint32(h[4:8], crc32.Checksum(payload, castagnoli))
	return append(append(buf, h[:]...), payload...)
}

func segPath(dir string, n int64) string { return filepath.Join(dir, "wal", segName(n)) }

func discardedFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Join(dir, "wal", discardedDir))
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// A damaged frame header (length) is never read as a short final frame:
// damage followed by valid frames refuses to open, keeps the segment and
// discards nothing; in format 3 the header checksum detects the damaged
// length itself.
func TestDamagedFrameLengthNeverDropsLaterFrames(t *testing.T) {
	for _, format := range []string{"3", "2"} {
		for _, tc := range []struct {
			name string
			n    func(buf []byte) uint32
		}{
			{"length beyond end of segment", func(buf []byte) uint32 { return uint32(len(buf)) + 100 }},
			{"length out of range", func([]byte) uint32 { return 0xFFFFFFFF }},
			{"length zero", func([]byte) uint32 { return 0 }},
			{"length one bit off", func(buf []byte) uint32 { return binary.LittleEndian.Uint32(buf[0:4]) ^ 0x10 }},
		} {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				var buf []byte
				if format == "3" {
					buf = writeSegment(t, dir, 1, []Op{op(Requests, 1)}, []Op{op(Requests, 2)}, []Op{op(Requests, 3)})
				} else {
					for i := 1; i <= 3; i++ {
						buf = appendFrameV2(buf, []Op{op(Requests, i)})
					}
					os.MkdirAll(filepath.Join(dir, "wal"), 0o700)
					os.WriteFile(filepath.Join(dir, formatFile), []byte(formatV2), 0o600)
				}
				binary.LittleEndian.PutUint32(buf[0:4], tc.n(buf)) // damage the FIRST frame's length
				os.WriteFile(segPath(dir, 1), buf, 0o600)
				s, err := Open(dir)
				if err == nil {
					lost := 0
					for i := 1; i <= 3; i++ {
						if !has(s, i) {
							lost++
						}
					}
					s.Close()
					t.Fatalf("store opened: %d of 3 acknowledged transactions lost", lost)
				}
				if !errors.Is(err, ErrCorruptJournal) {
					t.Fatalf("want ErrCorruptJournal, got %v", err)
				}
				if b, err := os.ReadFile(segPath(dir, 1)); err != nil || len(b) != len(buf) {
					t.Fatalf("damaged segment not kept intact: %v", err)
				}
				if d := discardedFiles(t, dir); len(d) != 0 {
					t.Fatalf("something was discarded: %v", d)
				}
			})
		}
	}
}

// Damage that is the end of the journal (a torn final batch) is accepted,
// but the segment is moved to wal/discarded, never deleted, and reported.
func TestDiscardedTailIsKeptAndReported(t *testing.T) {
	dir := t.TempDir()
	buf := writeSegment(t, dir, 1, []Op{op(Requests, 1)}, []Op{op(Requests, 2)})
	frame1 := len(appendFrame(nil, []Op{op(Requests, 1)}))
	binary.LittleEndian.PutUint32(buf[frame1:frame1+4], 7) // the LAST frame's length
	os.WriteFile(segPath(dir, 1), buf, 0o600)
	s := mustOpen(t, dir)
	rec := s.Recovery()
	if !has(s, 1) || has(s, 2) {
		t.Fatalf("replay: 1=%v 2=%v", has(s, 1), has(s, 2))
	}
	s.Close()
	if len(rec.Discarded) != 1 || rec.Discarded[0].Offset != int64(frame1) || rec.Discarded[0].Bytes != int64(len(buf)-frame1) || rec.Discarded[0].Segment != segName(1) {
		t.Fatalf("discarded tail not reported: %+v", rec)
	}
	b, err := os.ReadFile(rec.Discarded[0].Kept)
	if err != nil || string(b) != string(buf) {
		t.Fatalf("discarded segment not kept intact at %q: %v", rec.Discarded[0].Kept, err)
	}
	if segs, _ := segments(filepath.Join(dir, "wal")); len(segs) != 0 {
		t.Fatalf("segments left: %v", segs)
	}

	// The kept segments are bounded.
	for i := 0; i < keepDiscarded+3; i++ {
		writeSegment(t, dir, int64(10+i), []Op{op(Requests, 1)})
		b, _ := os.ReadFile(segPath(dir, int64(10+i)))
		os.WriteFile(segPath(dir, int64(10+i)), b[:len(b)-1], 0o600)
		mustOpen(t, dir).Close()
	}
	if d := discardedFiles(t, dir); len(d) != keepDiscarded {
		t.Fatalf("%d discarded segments kept, want %d", len(d), keepDiscarded)
	}
}

// Damage more than one batch before the end of the journal is never a torn
// write.
func TestDamageMoreThanOneBatchFromTheEndRefused(t *testing.T) {
	dir := t.TempDir()
	buf := writeSegment(t, dir, 1, []Op{op(Requests, 1)})
	buf = append(buf, make([]byte, frameV3.maxBatch+1)...)
	os.WriteFile(segPath(dir, 1), buf, 0o600)
	if _, err := Open(dir); !errors.Is(err, ErrCorruptJournal) {
		t.Fatalf("damage %d bytes from the end accepted: %v", frameV3.maxBatch+1, err)
	}
}

// A torn frame followed by complete frames (what the committer wrote after
// a failed write before it stopped writing on failure) is not a torn tail:
// the store refuses to open and keeps the segment. The committer no longer
// produces it (TestNothingIsWrittenAfterAWriteFailure).
func TestTornFrameFollowedByFramesRefused(t *testing.T) {
	for _, format := range []string{"3", "2"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			enc, marker := appendFrame, formatV3
			if format == "2" {
				enc, marker = appendFrameV2, formatV2
			}
			good := enc(nil, []Op{op(Requests, 1)})
			torn := enc(nil, []Op{op(Requests, 2)})
			torn = torn[:len(torn)-7] // partial write: ENOSPC mid-frame
			later := enc(enc(nil, []Op{op(Requests, 3)}), []Op{op(Requests, 4)})
			os.MkdirAll(filepath.Join(dir, "wal"), 0o700)
			os.WriteFile(filepath.Join(dir, formatFile), []byte(marker), 0o600)
			os.WriteFile(segPath(dir, 1), append(append(good, torn...), later...), 0o600)
			if _, err := Open(dir); !errors.Is(err, ErrCorruptJournal) {
				t.Fatalf("want ErrCorruptJournal, got %v", err)
			}
			if _, err := os.Stat(segPath(dir, 1)); err != nil {
				t.Fatal("segment not kept")
			}
		})
	}
}

// A zero-filled tail (the file was extended but the data never reached the
// disk) is a torn final batch, never a valid empty frame.
func TestZeroFilledTailIsATornBatch(t *testing.T) {
	for _, format := range []string{"3", "2"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			var buf []byte
			if format == "3" {
				buf = writeSegment(t, dir, 1, []Op{op(Requests, 1)})
			} else {
				buf = appendFrameV2(nil, []Op{op(Requests, 1)})
				os.MkdirAll(filepath.Join(dir, "wal"), 0o700)
				os.WriteFile(filepath.Join(dir, formatFile), []byte(formatV2), 0o600)
			}
			os.WriteFile(segPath(dir, 1), append(buf, make([]byte, 4096)...), 0o600)
			s, err := Open(dir)
			if err != nil {
				t.Fatalf("unacknowledged zero-filled tail refuses open: %v", err)
			}
			defer s.Close()
			if !has(s, 1) {
				t.Fatal("acknowledged frame lost")
			}
			if d := s.Recovery().Discarded; len(d) != 1 || d[0].Bytes != 4096 {
				t.Fatalf("zero tail not reported: %+v", d)
			}
		})
	}
}

// A state directory of format 2 with journal segments (an earlier version
// crashed) is replayed with format 2 frames and then marked format 3; new
// segments use format 3.
func TestFormat2JournalReplayedAndMigrated(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "wal"), 0o700)
	os.WriteFile(filepath.Join(dir, formatFile), []byte(formatV2), 0o600)
	buf := appendFrameV2(appendFrameV2(nil, []Op{op(Requests, 1)}), []Op{op(Requests, 2), op(Attempts, 2)})
	os.WriteFile(segPath(dir, 4), buf[:len(buf)-3], 0o600) // torn final frame
	s := mustOpen(t, dir)
	if !has(s, 1) || has(s, 2) {
		t.Fatalf("format 2 replay: 1=%v 2=%v", has(s, 1), has(s, 2))
	}
	if r := s.Recovery(); r.Format != "2" || r.Transactions != 1 || len(r.Discarded) != 1 {
		t.Fatalf("recovery report: %+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, formatFile)); string(b) != formatV3 {
		t.Fatalf("format not migrated: %q", b)
	}
	put(s, 3)
	b, _ := os.ReadFile(segPath(dir, 5))
	if _, _, ok := frameV3.header(b[:frameV3.hdr]); !ok {
		t.Fatal("new segment is not format 3")
	}
	s.Close()
	r := mustOpen(t, dir)
	defer r.Close()
	if !has(r, 1) || !has(r, 3) {
		t.Fatal("records lost after migration")
	}

	// Segments without a format marker are never guessed.
	dir2 := t.TempDir()
	os.MkdirAll(filepath.Join(dir2, "wal"), 0o700)
	os.WriteFile(segPath(dir2, 1), appendFrame(nil, []Op{op(Requests, 1)}), 0o600)
	if _, err := Open(dir2); !errors.Is(err, ErrCorruptJournal) {
		t.Fatalf("segments without a format marker: %v", err)
	}
}

// An all-zero format 3 header is invalid (a zero-filled region is never a
// frame).
func TestZeroHeaderIsInvalid(t *testing.T) {
	if _, _, ok := frameV3.header(make([]byte, frameV3.hdr)); ok {
		t.Fatal("zero header accepted")
	}
}

func op(kind string, i int) Op { o, _ := PutOp(kind, rid(kind[:3], i), rec{i}); return o }

// A torn final frame was never acknowledged: ignored. Damage before the end
// of a segment, or in an earlier segment, refuses to open (nothing is
// discarded silently).
func TestTornTailIgnoredCorruptionRefused(t *testing.T) {
	dir := t.TempDir()
	buf := writeSegment(t, dir, 1, []Op{op(Requests, 1)}, []Op{op(Requests, 2), op(Attempts, 2)})
	os.WriteFile(filepath.Join(dir, "wal", segName(1)), buf[:len(buf)-5], 0o600) // torn second frame
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("torn tail refused: %v", err)
	}
	var r rec
	if err := s.Get(Requests, rid("req", 1), &r); err != nil || r.A != 1 {
		t.Fatalf("committed frame lost: %v", err)
	}
	if s.Get(Requests, rid("req", 2), &r) == nil || s.Get(Attempts, rid("att", 2), &r) == nil {
		t.Fatal("torn transaction applied (partially or fully)")
	}
	s.Close()

	dir2 := t.TempDir()
	buf = writeSegment(t, dir2, 1, []Op{op(Requests, 1)}, []Op{op(Requests, 2)})
	buf[12] ^= 0xff // inside the first frame, followed by another frame
	os.WriteFile(filepath.Join(dir2, "wal", segName(1)), buf, 0o600)
	if _, err := Open(dir2); !errors.Is(err, ErrCorruptJournal) {
		t.Fatalf("corrupt frame inside a segment: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "wal", segName(1))); err != nil {
		t.Fatal("corrupt segment was discarded")
	}

	dir3 := t.TempDir()
	b1 := writeSegment(t, dir3, 1, []Op{op(Requests, 1)})
	writeSegment(t, dir3, 2, []Op{op(Requests, 2)})
	os.WriteFile(filepath.Join(dir3, "wal", segName(1)), b1[:len(b1)-3], 0o600) // torn, but not the last segment
	if _, err := Open(dir3); !errors.Is(err, ErrCorruptJournal) {
		t.Fatalf("damaged earlier segment: %v", err)
	}
}

// Replay applies segments in order (the newest version wins, deletes stay
// deleted) and reading sees committed changes before any checkpoint.
func TestReplayOrderDeletesAndReadThrough(t *testing.T) {
	dir := t.TempDir()
	a, _ := PutOp(Requests, rid("req", 1), rec{1})
	b, _ := PutOp(Requests, rid("req", 1), rec{2})
	writeSegment(t, dir, 3, []Op{a, op(Requests, 5)})
	writeSegment(t, dir, 4, []Op{b, DeleteOp(Requests, rid("req", 5))})
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var r rec
	if s.Get(Requests, rid("req", 1), &r); r.A != 2 {
		t.Fatalf("replay order: %d", r.A)
	}
	if s.Get(Requests, rid("req", 5), &r) == nil {
		t.Fatal("deleted record replayed")
	}
	// Read-through before a checkpoint, including deletion.
	s.Put(Requests, rid("req", 7), rec{7})
	s.Delete(Requests, rid("req", 1))
	n := 0
	s.List(Requests, func(id string, raw []byte) error { n++; return nil }, nil)
	if n != 1 || s.Get(Requests, rid("req", 1), &r) == nil {
		t.Fatalf("read-through: %d records", n)
	}
	// New segments continue after the highest replayed number.
	if s.j.segNo <= 4 {
		t.Fatalf("segment numbering restarted at %d", s.j.segNo)
	}
	s.Close()
}

// Versioned migration: a legacy state (record files, no FORMAT) opens
// unchanged and is marked; an unknown newer format is refused.
func TestFormatMigration(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, Requests), 0o700)
	os.WriteFile(filepath.Join(dir, Requests, rid("req", 9)+".json"), []byte(`{"A":9}`), 0o600)
	os.WriteFile(filepath.Join(dir, formatFile+".tmp-1"), []byte("partial"), 0o600) // interrupted earlier attempt
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var r rec
	if err := s.Get(Requests, rid("req", 9), &r); err != nil || r.A != 9 {
		t.Fatalf("legacy record: %v", err)
	}
	s.Close()
	if b, _ := os.ReadFile(filepath.Join(dir, formatFile)); string(b) != formatV3 {
		t.Fatalf("format not recorded: %q", b)
	}
	os.WriteFile(filepath.Join(dir, formatFile), []byte("aheadloop-state/9 future\n"), 0o600)
	if _, err := Open(dir); err == nil {
		t.Fatal("newer state format accepted")
	}
}

// Commits after close are refused; the queue bound is reported.
func TestClosedAndOverload(t *testing.T) {
	s, _ := Open(t.TempDir())
	if s.Overloaded() {
		t.Fatal("idle store overloaded")
	}
	s.Close()
	if err := s.Put(Requests, rid("req", 1), rec{}); err == nil {
		t.Fatal("commit after close accepted")
	}
}
