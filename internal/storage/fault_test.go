package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func mustOpen(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func put(s *Store, i int) error {
	o, _ := PutOp(Requests, rid("req", i), rec{i})
	return s.Commit(o).Wait()
}

func has(s *Store, i int) bool {
	var v rec
	return s.Get(Requests, rid("req", i), &v) == nil && v.A == i
}

// A failed journal write (disk exhaustion) fails that transaction and
// every later one (sticky), signals Failed, and leaves a store that
// recovers exactly the acknowledged transactions.
func TestWriteFailureIsStickyAndRecovers(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	if err := put(s, 1); err != nil {
		t.Fatal(err)
	}
	restore := SetFaultHook(func(p string) error {
		if p == "write" {
			return syscall.ENOSPC
		}
		return nil
	})
	if err := put(s, 2); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("want ENOSPC, got %v", err)
	}
	restore()
	if err := put(s, 3); err == nil {
		t.Fatal("a commit after a journal failure was accepted")
	}
	select {
	case <-s.Failed():
	default:
		t.Fatal("Failed not signalled")
	}
	if s.Err() == nil {
		t.Fatal("no error recorded")
	}
	s.Close()
	r := mustOpen(t, dir)
	defer r.Close()
	if !has(r, 1) || has(r, 2) || has(r, 3) {
		t.Fatalf("recovered state: 1=%v 2=%v 3=%v", has(r, 1), has(r, 2), has(r, 3))
	}
	if err := put(r, 4); err != nil {
		t.Fatalf("the recovered store refuses writes: %v", err)
	}
}

// An fsync failure: the caller is told the change failed, but the bytes
// may have reached the disk, so after recovery the transaction is either
// entirely present or entirely absent (outcome unknown, never torn), and
// the store opens without reporting corruption.
func TestFsyncFailureLeavesAConsistentStore(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	put(s, 1)
	restore := SetFaultHook(func(p string) error {
		if p == "sync" {
			return syscall.EIO
		}
		return nil
	})
	a, _ := PutOp(Requests, rid("req", 2), rec{2})
	b, _ := PutOp(Attempts, rid("att", 2), rec{2})
	if err := s.Commit(a, b).Wait(); err == nil {
		t.Fatal("an fsync failure was acknowledged")
	}
	restore()
	s.Close()
	r := mustOpen(t, dir)
	defer r.Close()
	var x rec
	reqOK := r.Get(Requests, rid("req", 2), &x) == nil
	attOK := r.Get(Attempts, rid("att", 2), &x) == nil
	if reqOK != attOK {
		t.Fatalf("a transaction was torn: request %v attempt %v", reqOK, attOK)
	}
	if !has(r, 1) {
		t.Fatal("an acknowledged transaction was lost")
	}
}

// A crash during a checkpoint (record files partly written, journal
// segments not yet removed) and right after it (files written, segments
// still present) recovers every acknowledged change.
func TestCrashDuringCheckpointRecovers(t *testing.T) {
	for _, point := range []string{"checkpoint-file", "checkpoint-applied"} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			s := mustOpen(t, dir)
			for i := 0; i < 200; i++ {
				if err := put(s, i); err != nil {
					t.Fatal(err)
				}
			}
			img := filepath.Join(t.TempDir(), "crash")
			var n atomic.Int32
			var once sync.Once
			restore := SetFaultHook(func(p string) error {
				if p == point && n.Add(1) == 50 || p == point && point == "checkpoint-applied" {
					once.Do(func() { copyTree(t, dir, img) })
				}
				return nil
			})
			s.Checkpoint()
			restore()
			s.Close()
			if _, err := os.Stat(img); err != nil {
				t.Fatalf("the hook did not run: %v", err)
			}
			r := mustOpen(t, img)
			defer r.Close()
			for i := 0; i < 200; i++ {
				if !has(r, i) {
					t.Fatalf("record %d lost by a crash during the checkpoint", i)
				}
			}
		})
	}
}

// A failing checkpoint (record files cannot be written) keeps every change
// readable and in the journal; the next start replays it.
func TestFailedCheckpointKeepsChanges(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	for i := 0; i < 20; i++ {
		put(s, i)
	}
	restore := SetFaultHook(func(p string) error {
		if p == "checkpoint-file" {
			return syscall.ENOSPC
		}
		return nil
	})
	s.Checkpoint()
	for i := 0; i < 20; i++ {
		if !has(s, i) {
			t.Fatalf("record %d unreadable after a failed checkpoint", i)
		}
	}
	if err := put(s, 99); err != nil {
		t.Fatalf("commits must continue while checkpoints fail: %v", err)
	}
	s.Close()
	restore()
	r := mustOpen(t, dir)
	defer r.Close()
	for _, i := range []int{0, 19, 99} {
		if !has(r, i) {
			t.Fatalf("record %d lost", i)
		}
	}
}

// Crash before commit: a transaction whose write has not happened is not
// acknowledged and not present after recovery.
func TestCrashBeforeCommitIsNotAcknowledged(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	put(s, 1)
	img := filepath.Join(t.TempDir(), "crash")
	gate := make(chan struct{})
	restore := SetFaultHook(func(p string) error {
		if p == "write" {
			copyTree(t, dir, img) // the instant before the journal write
			<-gate
		}
		return nil
	})
	done := make(chan error, 1)
	go func() { done <- put(s, 2) }()
	for {
		if _, err := os.Stat(img); err == nil {
			break
		}
	}
	select {
	case <-done:
		t.Fatal("acknowledged before the write")
	default:
	}
	close(gate)
	<-done
	restore()
	s.Close()
	r := mustOpen(t, img)
	defer r.Close()
	if !has(r, 1) || has(r, 2) {
		t.Fatal("crash before commit: wrong state")
	}
}

// Two processes never write the same state directory.
func TestSecondOpenIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	if _, err := Open(dir); !errors.Is(err, ErrLocked) {
		t.Fatalf("second open: %v", err)
	}
	s.Close()
	r := mustOpen(t, dir)
	r.Close()
}

// After the first write failure nothing more is written: batches already
// queued behind the failed one, and later ones, fail without touching the
// segment. A write cut short (ENOSPC mid-frame) is cut off the segment, so
// the store reopens with exactly the acknowledged transactions; if that
// truncation fails, the torn final batch is discarded on recovery, kept
// and reported.
func TestNothingIsWrittenAfterAWriteFailure(t *testing.T) {
	for _, truncate := range []bool{true, false} {
		t.Run(map[bool]string{true: "truncated", false: "truncate fails"}[truncate], func(t *testing.T) {
			dir := t.TempDir()
			s := mustOpen(t, dir)
			if err := put(s, 0); err != nil {
				t.Fatal(err)
			}
			var writes, afterFail atomic.Int32
			var failed atomic.Bool
			gate, entered := make(chan struct{}), make(chan struct{})
			restore := SetFaultHook(func(p string) error {
				switch p {
				case "write":
					if writes.Add(1) == 1 {
						close(entered)
						<-gate // let more transactions queue behind the failing batch
					} else if failed.Load() {
						afterFail.Add(1)
					}
				case "write-partial":
					if !failed.Load() {
						failed.Store(true)
						return syscall.ENOSPC
					}
				case "truncate":
					if !truncate {
						return syscall.EIO
					}
				}
				return nil
			})
			defer restore()
			var wg sync.WaitGroup
			errs := make([]error, 50)
			wg.Add(1)
			go func() { defer wg.Done(); errs[1] = put(s, 1) }()
			<-entered
			for i := 2; i < 50; i++ {
				wg.Add(1)
				go func(i int) { defer wg.Done(); errs[i] = put(s, i) }(i)
			}
			for len(s.j.in) < 10 {
				time.Sleep(time.Millisecond)
			}
			close(gate)
			wg.Wait()
			for i := 1; i < 50; i++ {
				if errs[i] == nil {
					t.Fatalf("transaction %d acknowledged after the journal failed", i)
				}
			}
			s.Close()
			if afterFail.Load() > 0 {
				t.Fatalf("journal wrote %d more batches after its first write failure", afterFail.Load())
			}
			restore()
			r, err := Open(dir)
			if err != nil {
				t.Fatalf("store refuses to open after a failed write: %v", err)
			}
			defer r.Close()
			for i := 1; i < 50; i++ {
				if has(r, i) {
					t.Fatalf("unacknowledged transaction %d recovered", i)
				}
			}
			if !has(r, 0) {
				t.Fatal("acknowledged transaction lost")
			}
			if d := r.Recovery().Discarded; truncate && len(d) != 0 || !truncate && len(d) != 1 {
				t.Fatalf("discarded tails: %+v", d)
			}
		})
	}
}

// The same on a real full file system: AL_STORAGE_RAMDIR names a small
// RAM disk (not run by default). A batch hits ENOSPC mid-write, a batch
// queued behind it is never written, space comes back, and the store
// reopens.
func TestRealENOSPCStoreReopens(t *testing.T) {
	ram := os.Getenv("AL_STORAGE_RAMDIR")
	if ram == "" {
		t.Skip("AL_STORAGE_RAMDIR not set")
	}
	dir := filepath.Join(ram, "state")
	os.RemoveAll(dir)
	defer os.RemoveAll(dir)
	s := mustOpen(t, dir)
	if err := put(s, 1); err != nil {
		t.Fatal(err)
	}
	s.Checkpoint()
	// Fill the volume, then leave about 64 KiB free.
	filler := filepath.Join(ram, "filler")
	defer os.Remove(filler)
	f, _ := os.Create(filler)
	chunk := make([]byte, 64<<10)
	for {
		if _, err := f.Write(chunk); err != nil {
			break
		}
	}
	f.Sync()
	fi, _ := f.Stat()
	f.Truncate(fi.Size() - 64<<10)
	f.Sync()
	f.Close()
	big := strings.Repeat("a", 80<<10)
	type bigrec struct{ S string }
	var calls atomic.Int32
	entered, gate := make(chan struct{}), make(chan struct{})
	restore := SetFaultHook(func(p string) error {
		if p != "write" {
			return nil
		}
		switch calls.Add(1) {
		case 1:
			close(entered)
			<-gate
		case 2:
			os.Remove(filler) // space comes back
		}
		return nil
	})
	defer restore()
	var wg sync.WaitGroup
	var errA, errB error
	wg.Add(1)
	go func() {
		defer wg.Done()
		o, _ := PutOp(Requests, rid("req", 2), bigrec{big})
		errA = s.Commit(o).Wait()
	}()
	<-entered
	wg.Add(1)
	go func() {
		defer wg.Done()
		o, _ := PutOp(Requests, rid("req", 3), bigrec{big[:64<<10]})
		errB = s.Commit(o).Wait()
	}()
	time.Sleep(200 * time.Millisecond)
	close(gate)
	wg.Wait()
	if errA == nil || errB == nil {
		t.Fatalf("a commit was acknowledged on a full disk: A=%v B=%v", errA, errB)
	}
	if calls.Load() != 1 {
		t.Fatalf("%d journal writes, want 1 (nothing after the failure)", calls.Load())
	}
	s.Close()
	restore()
	r, err := Open(dir)
	if err != nil {
		t.Fatalf("after a transient ENOSPC (space now free) the store refuses to open: %v", err)
	}
	defer r.Close()
	if !has(r, 1) || r.Get(Requests, rid("req", 2), &rec{}) == nil || r.Get(Requests, rid("req", 3), &rec{}) == nil {
		t.Fatal("wrong state after reopening")
	}
}

// A checkpoint that keeps failing is reported (CheckpointErr, Stats), does
// not start a new segment per attempt, keeps every change readable and
// replayable, and fail-stops the store after ckptMaxFailures attempts.
func TestPersistentCheckpointFailureIsReportedAndFailStops(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	for i := 0; i < 20; i++ {
		if err := put(s, i); err != nil {
			t.Fatal(err)
		}
	}
	restore := SetFaultHook(func(p string) error {
		if p == "checkpoint-file" {
			return syscall.EACCES
		}
		return nil
	})
	defer restore()
	if err := s.Checkpoint(); !errors.Is(err, syscall.EACCES) {
		t.Fatalf("checkpoint failure not returned: %v", err)
	}
	if err := s.CheckpointErr(); !errors.Is(err, syscall.EACCES) {
		t.Fatalf("CheckpointErr: %v", err)
	}
	segsBefore, _ := segments(filepath.Join(dir, "wal"))
	for i := 0; ; i++ {
		select {
		case <-s.Failed():
		default:
			if i > ckptMaxFailures {
				t.Fatalf("not failed after %d failed checkpoints (stats %+v)", i, s.Stats())
			}
			if err := put(s, 100+i); err != nil {
				t.Fatalf("commit refused before the failure limit (%d attempts): %v", i, err)
			}
			s.Checkpoint()
			continue
		}
		break
	}
	st := s.Stats()
	if st.CheckpointFailures < ckptMaxFailures || st.CheckpointFailing < ckptMaxFailures || st.Checkpoints != 0 {
		t.Fatalf("stats: %+v", st)
	}
	if segs, _ := segments(filepath.Join(dir, "wal")); len(segs) != len(segsBefore) {
		t.Fatalf("failed checkpoints started segments: %v -> %v", segsBefore, segs)
	}
	for i := 0; i < 20; i++ {
		if !has(s, i) {
			t.Fatalf("record %d unreadable", i)
		}
	}
	if err := put(s, 999); err == nil {
		t.Fatal("commit accepted after the fail-stop")
	}
	if s.Err() == nil || !errors.Is(s.Err(), syscall.EACCES) {
		t.Fatalf("Err: %v", s.Err())
	}
	s.Close()
	restore()
	r := mustOpen(t, dir)
	defer r.Close()
	for _, i := range []int{0, 19, 100, 105} {
		if !has(r, i) {
			t.Fatalf("record %d lost", i)
		}
	}
}

// A failed checkpoint that succeeds on retry clears the failure, removes
// the kept segments and checkpoints what was committed meanwhile.
func TestCheckpointRecoversAfterTransientFailure(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	defer s.Close()
	put(s, 1)
	var fail atomic.Bool
	fail.Store(true)
	restore := SetFaultHook(func(p string) error {
		if p == "checkpoint-file" && fail.Load() {
			return syscall.ENOSPC
		}
		return nil
	})
	defer restore()
	if s.Checkpoint() == nil {
		t.Fatal("checkpoint did not fail")
	}
	put(s, 2)
	fail.Store(false)
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if s.CheckpointErr() != nil || s.Stats().CheckpointFailing != 0 {
		t.Fatalf("failure not cleared: %v", s.CheckpointErr())
	}
	for _, i := range []int{1, 2} {
		if _, err := os.Stat(filepath.Join(dir, Requests, rid("req", i)+".json")); err != nil {
			t.Fatalf("record %d not checkpointed", i)
		}
	}
	if segs, _ := segments(filepath.Join(dir, "wal")); len(segs) != 1 {
		t.Fatalf("segments after a successful checkpoint: %v", segs)
	}
}

// While checkpoints fail, a backlog above the limit fail-stops the store
// before the next write.
func TestCheckpointFailureBacklogFailStops(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	defer s.Close()
	s.SetBacklogLimit(4 << 10)
	restore := SetFaultHook(func(p string) error {
		if p == "checkpoint-file" {
			return syscall.EIO
		}
		return nil
	})
	defer restore()
	put(s, 0)
	s.Checkpoint()
	for i := 1; i < 1000; i++ {
		if put(s, i) != nil {
			select {
			case <-s.Failed():
				return
			default:
				t.Fatal("commit failed but the store did not fail")
			}
		}
	}
	t.Fatalf("backlog of %d bytes accepted while checkpoints fail", s.Stats().PendingBytes)
}

// Directory fsync errors are not ignored: a failed directory sync during a
// checkpoint fails the checkpoint (segments kept), and one while starting
// a segment fails the journal.
func TestDirSyncFailures(t *testing.T) {
	t.Run("checkpoint", func(t *testing.T) {
		dir := t.TempDir()
		s := mustOpen(t, dir)
		put(s, 1)
		var n atomic.Int32
		restore := SetFaultHook(func(p string) error {
			if p == "dirsync" && n.Add(1) > 1 { // the new segment's sync succeeds
				return syscall.EIO
			}
			return nil
		})
		err := s.Checkpoint()
		restore()
		if !errors.Is(err, syscall.EIO) {
			t.Fatalf("checkpoint with a failed directory sync: %v", err)
		}
		if segs, _ := segments(filepath.Join(dir, "wal")); len(segs) < 2 {
			t.Fatalf("segments removed after a failed checkpoint: %v", segs)
		}
		if s.Err() != nil {
			t.Fatalf("one failed checkpoint failed the store: %v", s.Err())
		}
		s.Close()
		r := mustOpen(t, dir)
		defer r.Close()
		if !has(r, 1) {
			t.Fatal("record lost")
		}
	})
	t.Run("segment", func(t *testing.T) {
		dir := t.TempDir()
		s := mustOpen(t, dir)
		put(s, 1)
		restore := SetFaultHook(func(p string) error {
			if p == "dirsync" {
				return syscall.EIO
			}
			return nil
		})
		s.Checkpoint()
		restore()
		select {
		case <-s.Failed():
		default:
			t.Fatal("a failed segment start did not fail the journal")
		}
		if put(s, 2) == nil {
			t.Fatal("commit accepted")
		}
		s.Close()
		r := mustOpen(t, dir)
		defer r.Close()
		if !has(r, 1) || has(r, 2) {
			t.Fatal("wrong state after recovery")
		}
	})
}

// A committed transaction that fails validation fails the store (the
// caller already applied it in memory); Put and Delete only return the
// error.
func TestInvalidCommitFailStops(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	defer s.Close()
	if err := s.Put(Requests, "../x", rec{}); err == nil {
		t.Fatal("invalid id accepted")
	}
	if err := s.Delete("nope", rid("req", 1)); err == nil {
		t.Fatal("invalid kind accepted")
	}
	if err := s.Put(Requests, rid("req", 1), struct{ S string }{strings.Repeat("x", maxFramePayload)}); err == nil {
		t.Fatal("oversized transaction accepted")
	}
	if err := put(s, 1); err != nil {
		t.Fatalf("store failed by a refused Put: %v", err)
	}
	if err := s.Commit(Op{Kind: Requests, ID: rid("req", 2), Data: []byte("{")}).Wait(); err == nil {
		t.Fatal("invalid JSON committed")
	}
	select {
	case <-s.Failed():
	default:
		t.Fatal("an invalid Commit did not fail the store")
	}
}
