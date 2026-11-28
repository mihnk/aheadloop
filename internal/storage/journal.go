package storage

// Write-ahead journal with group commit (G10).
//
// Every change is a transaction (one or more record writes or deletes that
// belong together). Transactions are appended to the current journal
// segment as checksummed frames; one fsync makes a whole batch of queued
// transactions durable (group commit). A transaction's Ticket completes only
// after that fsync, so nothing is acknowledged before it is durable. After
// the first write or fsync failure nothing more is written: every queued and
// later transaction fails (fail-stop).
//
// Committed records are checkpointed into the per-record JSON files off the
// committer path (coalesced: the latest version of each record), after which
// the segments they came from are removed, oldest first. Readers see the
// newest committed version (journal first, then files). Opening a store
// replays any segments left by a crash into the record files before anything
// else reads them.
//
// Frame (state format 3): uint32 little-endian payload length, uint32
// CRC-32C of the payload, uint32 CRC-32C of the first 8 header bytes,
// payload = JSON array of ops. The header checksum covers the length, so a
// damaged length is detected as damage instead of being read as a short
// frame. Format 2 frames (no header checksum) are still read, to recover a
// state directory an earlier version left after a crash.
//
// Recovery accepts damage only as a torn final batch: in the last segment
// that holds data, at most one batch before its end, and with no valid frame
// after it. The segment is then moved to wal/discarded (never deleted) and
// reported (Store.Recovery). Any other damage stops the store from opening
// (fail closed).

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mihnk/aheadloop/internal/metrics"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Op is one record change of a transaction. Data nil deletes the record.
type Op struct {
	Kind string          `json:"k"`
	ID   string          `json:"i"`
	Data json.RawMessage `json:"d,omitempty"`
	Del  bool            `json:"x,omitempty"`
}

// PutOp marshals v as a write of kind/id (validated when committed).
func PutOp(kind, id string, v any) (Op, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return Op{}, err
	}
	return Op{Kind: kind, ID: id, Data: b}, nil
}

// DeleteOp deletes kind/id.
func DeleteOp(kind, id string) Op { return Op{Kind: kind, ID: id, Del: true} }

// Ticket completes when its transaction is durable (or failed).
type Ticket struct {
	done chan struct{}
	err  error
}

// Wait blocks until the transaction is durable and returns its error.
func (t *Ticket) Wait() error {
	if t == nil {
		return nil
	}
	<-t.done
	return t.err
}

// Done reports whether the ticket completed.
func (t *Ticket) Done() bool {
	if t == nil {
		return true
	}
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

func doneTicket(err error) *Ticket {
	t := &Ticket{done: make(chan struct{}), err: err}
	close(t.done)
	return t
}

// ErrOverloaded is returned when the journal's backlog is above its bound.
var ErrOverloaded = errors.New("storage: commit backlog is full")

// ErrCorruptJournal: a committed journal segment failed verification.
var ErrCorruptJournal = errors.New("storage: corrupt journal segment")

const (
	maxQueuedTx     = 4096
	maxBatchBytes   = 8 << 20                // a batch is filled up to this size; one transaction may exceed it alone
	maxFramePayload = 2 * maxBatchBytes      // largest encoded transaction; larger ones are refused on commit
	journalMaxSize  = 512 << 20              // committed but not yet checkpointed
	ckptInterval    = 250 * time.Millisecond // how often the checkpoint policy is evaluated
	ckptBytes       = 16 << 20               // checkpoint when this much is committed...
	ckptIdle        = time.Second            // ...or once commits paused this long...
	ckptMaxAge      = 30 * time.Second       // ...and at least this often
	ckptRetry       = time.Second            // a failed checkpoint is retried in the background at most this often
	ckptMaxFailures = 20                     // consecutive failed checkpoints after which the journal fail-stops
	keepDiscarded   = 16                     // segments kept under wal/discarded (oldest removed first)
	discardedDir    = "discarded"
	formatFile      = "FORMAT"
	formatV2        = "aheadloop-state/2 journal\n" // frames without a header checksum (read for recovery only)
	formatV3        = "aheadloop-state/3 journal\n"
	opOverhead      = 32 // upper bound of the JSON around one op's kind, id and data
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// frameFormat describes one journal frame layout.
type frameFormat struct {
	name string
	hdr  int
	// maxBatch is the largest write the committer of that format issues: a
	// damaged tail longer than this cannot be a torn final batch.
	maxBatch int64
	// header returns the payload length and checksum of a frame header,
	// ok=false if the header itself is invalid.
	header func(h []byte) (n, crc uint32, ok bool)
}

var (
	frameV3 = frameFormat{name: "3", hdr: 12, maxBatch: 12 + maxFramePayload, header: func(h []byte) (uint32, uint32, bool) {
		n := binary.LittleEndian.Uint32(h[0:4])
		ok := crc32.Checksum(h[0:8], castagnoli) == binary.LittleEndian.Uint32(h[8:12]) && n > 0 && n <= maxFramePayload
		return n, binary.LittleEndian.Uint32(h[4:8]), ok
	}}
	// The format 2 committer filled a batch while it was below
	// maxBatchBytes and could then add one frame of any size.
	frameV2 = frameFormat{name: "2", hdr: 8, maxBatch: maxBatchBytes + 8 + maxFramePayload, header: func(h []byte) (uint32, uint32, bool) {
		n := binary.LittleEndian.Uint32(h[0:4])
		return n, binary.LittleEndian.Uint32(h[4:8]), n > 0 && n <= maxFramePayload // n == 0 is never written
	}}
)

type tx struct {
	ops   []Op
	t     *Ticket
	frame []byte // encoded by the committer
}

type entry struct {
	data []byte
	del  bool
}

// JournalStats are cumulative counters (measurement and diagnostics).
type JournalStats struct {
	Transactions       int64 `json:"transactions"`
	Batches            int64 `json:"batches"` // one fsync each
	Checkpoints        int64 `json:"checkpoints"`
	CheckpointFailures int64 `json:"checkpoint_failures"` // failed checkpoint attempts (cumulative)
	CheckpointFailing  int   `json:"checkpoint_failing"`  // consecutive failed attempts (0: the last one succeeded)
	Queued             int   `json:"queued"`
	PendingBytes       int64 `json:"pending_bytes"` // committed, not yet checkpointed
}

// Recovery describes what opening the store found in the journal.
type Recovery struct {
	Segments     int             `json:"segments"`     // journal segments replayed
	Transactions int             `json:"transactions"` // transactions replayed
	Format       string          `json:"format"`       // frame format of the replayed segments ("2" or "3"), empty if none
	Discarded    []DiscardedTail `json:"discarded,omitempty"`
}

// DiscardedTail is damage at the end of the journal accepted as a torn final
// batch (a write that was never acknowledged). The segment is kept under
// wal/discarded for inspection; the frames before the damage were replayed.
type DiscardedTail struct {
	Segment string `json:"segment"` // segment file name
	Kept    string `json:"kept"`    // where the segment was moved
	Offset  int64  `json:"offset"`  // first discarded byte
	Bytes   int64  `json:"bytes"`   // bytes discarded
	Reason  string `json:"reason"`
}

type journal struct {
	s    *Store
	dir  string
	in   chan tx
	gate sync.RWMutex // commit sends hold it shared; close takes it exclusively
	ckMu sync.Mutex   // one checkpoint at a time (older versions never overwrite newer)

	mu         sync.Mutex
	dirty      map[string]entry // committed since the last rotation (newest)
	ckpt       map[string]entry // being checkpointed, or kept after a failed checkpoint
	pending    int64            // bytes committed, not yet checkpointed
	failed     error
	failCh     chan struct{}      // closed on the first failure
	commitLat  *metrics.Histogram // batch write + fsync
	closed     bool
	stats      JournalStats
	maxPending int64     // backlog bound (bytes committed, not yet checkpointed)
	lastTx     time.Time // newest commit
	firstTx    time.Time // oldest change not yet checkpointed
	recovery   Recovery

	// A failed checkpoint keeps its rotation (ckpt, segments <= ckptUpTo)
	// and is retried as it was: no new segment is started meanwhile.
	ckptFailing  int
	ckptUpTo     int64
	ckptErr      error
	ckptLastFail time.Time

	rotate  chan chan rotation
	kick    chan struct{}
	stop    chan struct{}
	done    sync.WaitGroup
	seg     *os.File
	segNo   int64
	segSize int64
}

type rotation struct {
	ops  map[string]entry
	upTo int64 // segments <= upTo are covered
}

func key(kind, id string) string { return kind + "/" + id }

func segName(n int64) string { return fmt.Sprintf("%016d.wal", n) }

// openJournal recovers any segments left by a crash into the record files,
// records the state format, and starts the committer and checkpointer.
func openJournal(s *Store) (*journal, error) {
	dir := filepath.Join(s.Dir, "wal")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	format, err := readFormat(s.Dir)
	if err != nil {
		return nil, err
	}
	frames := frameV3
	switch format {
	case formatV2:
		frames = frameV2
	case "":
		// Every version writes the marker before its first segment.
		if segs, err := segments(dir); err != nil {
			return nil, err
		} else if len(segs) > 0 {
			return nil, fmt.Errorf("%w: %s holds journal segments but %s has no state format marker; the store was not opened and nothing was discarded", ErrCorruptJournal, dir, s.Dir)
		}
	}
	last, rec, err := recoverSegments(s, dir, frames)
	if err != nil {
		return nil, err
	}
	if format != formatV3 {
		// Migration 1 -> 3 and 2 -> 3: the record files are unchanged; only
		// new segments use format 3 frames, and none exists before this
		// marker is durable.
		if err := writeAtomic(filepath.Join(s.Dir, formatFile), []byte(formatV3), true); err != nil {
			return nil, err
		}
	}
	j := &journal{s: s, dir: dir, in: make(chan tx, maxQueuedTx), dirty: map[string]entry{}, rotate: make(chan chan rotation), maxPending: journalMaxSize,
		kick: make(chan struct{}, 1), stop: make(chan struct{}), segNo: last + 1, failCh: make(chan struct{}), recovery: rec,
		commitLat: metrics.NewHistogram([]float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5})}
	f, err := createSegment(dir, j.segNo)
	if err != nil {
		return nil, err
	}
	j.seg = f
	j.done.Add(2)
	go j.committer()
	go j.checkpointer()
	return j, nil
}

// readFormat returns the state format marker ("" if there is none). An
// unknown or newer format is refused.
func readFormat(root string) (string, error) {
	p := filepath.Join(root, formatFile)
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch string(b) {
	case formatV2, formatV3:
		return string(b), nil
	}
	if !strings.HasPrefix(string(b), "aheadloop-state/") {
		return "", fmt.Errorf("storage: unrecognized state format in %s", p)
	}
	return "", fmt.Errorf("storage: state format %q is newer than this version supports", strings.TrimSpace(string(b)))
}

// createSegment creates segment n durably (its directory entry synced).
func createSegment(dir string, n int64) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, segName(n)), os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syncDir(dir); err != nil {
		f.Close() // an empty segment is harmless on recovery
		return nil, err
	}
	return f, nil
}

// validateOps checks a transaction before it is queued: known kinds, valid
// ids and JSON, and an encoded size within one frame.
func validateOps(s *Store, ops []Op) error {
	if len(ops) == 0 {
		return errors.New("storage: empty transaction")
	}
	size := 2
	for _, o := range ops {
		if _, err := s.path(o.Kind, o.ID); err != nil {
			return err
		}
		if !o.Del && !json.Valid(o.Data) {
			return fmt.Errorf("storage: invalid JSON for %s/%s", o.Kind, o.ID)
		}
		size += opOverhead + len(o.Kind) + len(o.ID) + len(o.Data)
	}
	if size > maxFramePayload {
		return fmt.Errorf("storage: transaction of up to %d bytes exceeds the %d byte limit", size, maxFramePayload)
	}
	return nil
}

// commit queues a transaction. It blocks while the queue is full
// (backpressure); callers that must not block check Overloaded first.
//
// A transaction that fails validation is refused. With failStop (Commit)
// it also fails the journal: the caller has already applied the change in
// memory, which would then be ahead of the disk. Valid ids, kinds and JSON
// are produced by the callers' own code, so this happens only through a
// programming error. Put and Delete validate without failStop: nothing was
// applied and the caller gets the error.
func (j *journal) commit(ops []Op, failStop bool) *Ticket {
	if err := validateOps(j.s, ops); err != nil {
		if failStop {
			err = fmt.Errorf("storage: invalid transaction (no further changes are accepted): %w", err)
			j.mu.Lock()
			if !j.closed {
				j.fail(err)
			}
			j.mu.Unlock()
		}
		return doneTicket(err)
	}
	j.gate.RLock()
	defer j.gate.RUnlock()
	j.mu.Lock()
	if j.failed != nil || j.closed {
		err := j.failed
		if err == nil {
			err = errors.New("storage: closed")
		}
		j.mu.Unlock()
		return doneTicket(err)
	}
	j.mu.Unlock()
	t := &Ticket{done: make(chan struct{})}
	j.in <- tx{ops: ops, t: t}
	return t
}

func (j *journal) overloaded() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.in) > maxQueuedTx*3/4 || j.pending > j.maxPending
}

// encode fills t.frame. A transaction that cannot be encoded passed
// validation, so it is a programming error: the journal fails.
func (j *journal) encode(t *tx) {
	f, err := encodeFrame(t.ops)
	if err != nil {
		j.mu.Lock()
		j.fail(fmt.Errorf("storage: cannot encode a transaction (no further changes are accepted): %w", err))
		j.mu.Unlock()
		return
	}
	t.frame = f
}

func (j *journal) committer() {
	defer j.done.Done()
	var batch []tx
	var buf []byte
	var carry *tx // taken from the queue but did not fit the previous batch
	for {
		var first tx
		if carry != nil {
			first, carry = *carry, nil
		} else {
			select {
			case t, ok := <-j.in:
				if !ok {
					return
				}
				j.encode(&t)
				first = t
			case reply := <-j.rotate:
				reply <- j.doRotate()
				continue
			}
		}
		batch, buf = append(batch[:0], first), append(buf[:0], first.frame...)
		// A batch never exceeds maxBatchBytes unless it is one transaction:
		// recovery bounds a torn final batch by the largest write.
	drain:
		for len(buf) < maxBatchBytes {
			select {
			case t, ok := <-j.in:
				if !ok {
					break drain
				}
				j.encode(&t)
				if len(buf)+len(t.frame) > maxBatchBytes {
					carry = &t
					break drain
				}
				batch = append(batch, t)
				buf = append(buf, t.frame...)
			default:
				break drain
			}
		}
		j.mu.Lock()
		if j.failed == nil && j.ckptFailing > 0 && j.pending > j.maxPending {
			j.fail(fmt.Errorf("storage: %d bytes are committed but cannot be checkpointed (no further changes are accepted): %w", j.pending, j.ckptErr))
		}
		err := j.failed
		j.mu.Unlock()
		big := false
		// After a failure nothing more is written: the segment ends at the
		// failed batch (a torn frame followed by more frames would be
		// indistinguishable from corruption).
		if err == nil {
			good := j.segSize
			t0 := time.Now()
			werr := j.write(buf)
			j.commitLat.Observe(time.Since(t0).Seconds())
			if werr != nil {
				j.dropTail(good)
			}
			j.mu.Lock()
			if werr != nil {
				j.fail(fmt.Errorf("storage: journal write failed (no further changes are accepted): %w", werr))
			} else {
				for _, t := range batch {
					for _, o := range t.ops {
						j.dirty[key(o.Kind, o.ID)] = entry{data: o.Data, del: o.Del}
					}
				}
				j.pending += int64(len(buf))
				j.lastTx = time.Now()
				if j.firstTx.IsZero() {
					j.firstTx = j.lastTx
				}
				j.stats.Batches++
				j.stats.Transactions += int64(len(batch))
			}
			err = j.failed
			big = j.pending > ckptBytes
			j.mu.Unlock()
		}
		for _, t := range batch {
			t.t.err = err
			close(t.t.done)
		}
		if big {
			j.poke()
		}
	}
}

func (j *journal) write(buf []byte) error {
	if err := fault("write"); err != nil {
		return err
	}
	if err := fault("write-partial"); err != nil {
		j.seg.Write(buf[:len(buf)/2]) // tests: a write cut short (ENOSPC mid-frame)
		return err
	}
	if _, err := j.seg.Write(buf); err != nil {
		return err
	}
	j.segSize += int64(len(buf))
	if err := fault("sync"); err != nil {
		return err
	}
	return j.seg.Sync()
}

// dropTail (committer, after a failed batch) truncates the segment back to
// the end of the last durable batch: the failed batch was never
// acknowledged. Best effort: if it fails, recovery accepts the torn final
// batch anyway.
func (j *journal) dropTail(good int64) {
	if fault("truncate") != nil {
		return
	}
	if j.seg.Truncate(good) == nil {
		j.seg.Sync()
		j.segSize = good
	}
}

// fail records the first failure (mu held). The outcome of the transactions
// of the failed batch is unknown: they may or may not be found after a
// restart (a write that reached the disk before its fsync failed). Their
// callers were told the change failed, so a retry must be idempotent.
func (j *journal) fail(err error) {
	if j.failed == nil {
		j.failed = err
		close(j.failCh)
	}
}

// faultHook injects storage failures (tests only; nil in production).
var faultHook atomic.Pointer[func(point string) error]

func fault(point string) error {
	if f := faultHook.Load(); f != nil {
		return (*f)(point)
	}
	return nil
}

// doRotate (committer goroutine) starts a new segment and hands every
// change committed so far to the checkpointer.
func (j *journal) doRotate() rotation {
	j.mu.Lock()
	failed, empty := j.failed != nil, len(j.dirty) == 0
	j.mu.Unlock()
	if failed {
		// After a failure the current segment may end in a torn frame: it
		// must stay the last segment, and nothing is checkpointed. The next
		// start replays it.
		return rotation{upTo: -1}
	}
	if j.segSize == 0 && empty {
		return rotation{upTo: j.segNo - 1}
	}
	next, err := createSegment(j.dir, j.segNo+1)
	if err != nil {
		j.mu.Lock()
		j.fail(fmt.Errorf("storage: cannot start a journal segment (no further changes are accepted): %w", err))
		j.mu.Unlock()
		return rotation{upTo: -1}
	}
	j.seg.Close()
	j.seg, j.segNo, j.segSize = next, j.segNo+1, 0
	j.mu.Lock()
	ops := j.dirty // only the committer (this goroutine) adds to dirty
	j.dirty = map[string]entry{}
	j.ckpt = ops
	j.mu.Unlock()
	return rotation{ops: ops, upTo: j.segNo - 1}
}

func (j *journal) poke() {
	select {
	case j.kick <- struct{}{}:
	default:
	}
}

func (j *journal) checkpointer() {
	defer j.done.Done()
	t := time.NewTicker(ckptInterval)
	defer t.Stop()
	for {
		select {
		case <-j.stop:
			return
		case <-t.C:
		case <-j.kick:
		}
		// Checkpoint when enough is committed, when commits pause, or when
		// the oldest change is old: under load, repeated versions of the
		// same record coalesce and checkpoint I/O stays off the commit path.
		// A failed checkpoint is retried at most every ckptRetry.
		j.mu.Lock()
		now := time.Now()
		var due bool
		if j.ckptFailing > 0 {
			due = now.Sub(j.ckptLastFail) >= ckptRetry
		} else {
			due = len(j.dirty) > 0 && (j.pending >= ckptBytes || now.Sub(j.lastTx) >= ckptIdle || now.Sub(j.firstTx) >= ckptMaxAge)
		}
		due = due && j.failed == nil
		j.mu.Unlock()
		if due {
			j.checkpointOnce()
		}
	}
}

// checkpointOnce writes the committed changes into the record files and
// removes the journal segments they came from. On failure the segments are
// kept (they are replayed on the next start), the changes stay readable,
// and the same checkpoint is retried first next time, without starting
// another segment. ckptMaxFailures consecutive failures, or a backlog above
// the bound while checkpoints fail, fail the journal.
func (j *journal) checkpointOnce() error {
	j.ckMu.Lock()
	defer j.ckMu.Unlock()
	j.mu.Lock()
	if j.failed != nil {
		err := j.failed
		j.mu.Unlock()
		return err // see doRotate
	}
	retry, ops, upTo := j.ckptFailing > 0, j.ckpt, j.ckptUpTo
	j.mu.Unlock()
	if retry {
		if err := j.finish(ops, upTo); err != nil {
			return j.checkpointFailed(err, upTo)
		}
	}
	reply := make(chan rotation)
	select {
	case j.rotate <- reply:
	case <-j.stop:
		return nil
	}
	r := <-reply
	if r.upTo < 0 {
		j.mu.Lock()
		defer j.mu.Unlock()
		return j.failed
	}
	j.mu.Lock()
	j.firstTx = j.lastTx // changes committed from now on are newer than this rotation
	if len(j.dirty) == 0 {
		j.firstTx = time.Time{}
	}
	j.mu.Unlock()
	if err := j.finish(r.ops, r.upTo); err != nil {
		return j.checkpointFailed(err, r.upTo)
	}
	return nil
}

// finish applies a rotation's changes and removes its segments.
func (j *journal) finish(ops map[string]entry, upTo int64) error {
	if err := j.apply(ops); err != nil {
		return err
	}
	if err := fault("checkpoint-applied"); err != nil {
		return err
	}
	if err := removeSegments(j.dir, upTo); err != nil {
		return err
	}
	j.mu.Lock()
	j.ckpt = nil
	j.ckptFailing, j.ckptErr = 0, nil
	j.pending = 0
	for _, e := range j.dirty {
		j.pending += int64(len(e.data))
	}
	j.stats.Checkpoints++
	j.mu.Unlock()
	return nil
}

// checkpointFailed records a failed checkpoint (its changes stay in ckpt,
// readable, and its segments stay on disk).
func (j *journal) checkpointFailed(err error, upTo int64) error {
	err = fmt.Errorf("storage: checkpoint failed (its journal segments are kept): %w", err)
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ckptUpTo = upTo
	j.ckptFailing++
	j.stats.CheckpointFailures++
	j.ckptErr, j.ckptLastFail = err, time.Now()
	if j.ckptFailing >= ckptMaxFailures {
		j.fail(fmt.Errorf("storage: %d checkpoints failed in a row (no further changes are accepted): %w", j.ckptFailing, err))
	} else if j.pending > j.maxPending {
		j.fail(fmt.Errorf("storage: %d bytes are committed but cannot be checkpointed (no further changes are accepted): %w", j.pending, err))
	}
	return err
}

func (j *journal) checkpointErr() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.ckptErr
}

func (j *journal) apply(ops map[string]entry) error {
	keys := make([]string, 0, len(ops))
	for k := range ops {
		keys = append(keys, k)
	}
	errs := make([]error, len(keys))
	dirs := map[string]bool{}
	for _, k := range keys {
		dirs[strings.SplitN(k, "/", 2)[0]] = true
	}
	parallel(len(keys), func(i int) {
		kind, id, _ := strings.Cut(keys[i], "/")
		p, err := j.s.path(kind, id)
		if err != nil {
			errs[i] = err
			return
		}
		if e := ops[keys[i]]; e.del {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				errs[i] = err
			}
		} else if err := fault("checkpoint-file"); err != nil {
			errs[i] = err
		} else {
			errs[i] = writeAtomicWith(p, e.data, false, dataSync)
		}
	})
	for d := range dirs {
		if err := syncDir(filepath.Join(j.s.Dir, d)); err != nil {
			errs = append(errs, err)
		}
	}
	// One barrier makes every file and rename above durable before the
	// journal segments they came from may be removed.
	if err := barrier(j.s.Dir); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// lookup returns the newest committed version of a record held by the
// journal (found reports whether the journal knows the record at all).
func (j *journal) lookup(k string) (entry, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if e, ok := j.dirty[k]; ok {
		return e, true
	}
	if e, ok := j.ckpt[k]; ok {
		return e, true
	}
	return entry{}, false
}

// overlay returns the journal's view of one kind (id -> entry).
func (j *journal) overlay(kind string) map[string]entry {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]entry{}
	for _, m := range []map[string]entry{j.ckpt, j.dirty} { // dirty last: newest wins
		for k, e := range m {
			if kd, id, _ := strings.Cut(k, "/"); kd == kind {
				out[id] = e
			}
		}
	}
	return out
}

// close drains queued transactions, checkpoints everything and removes the
// journal segments (a clean shutdown leaves only record files). If the
// final checkpoint fails, the segments are kept (replayed on the next
// start) and its error is returned.
func (j *journal) close() error {
	j.gate.Lock() // waits for commits being queued; later ones are refused
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		j.gate.Unlock()
		return nil
	}
	j.closed = true
	j.mu.Unlock()
	j.gate.Unlock()
	for len(j.in) > 0 { // queued transactions are still committed
		time.Sleep(time.Millisecond)
	}
	ckErr := j.checkpointOnce()
	close(j.stop)
	close(j.in)
	j.done.Wait()
	j.seg.Close()
	j.mu.Lock()
	failed, left := j.failed, len(j.dirty)+len(j.ckpt)
	j.mu.Unlock()
	if failed != nil {
		return failed
	}
	if left > 0 {
		if ckErr == nil {
			ckErr = errors.New("storage: changes left after the final checkpoint")
		}
		return ckErr
	}
	return removeSegments(j.dir, j.segNo)
}

func (j *journal) statsNow() JournalStats {
	j.mu.Lock()
	defer j.mu.Unlock()
	st := j.stats
	st.Queued, st.PendingBytes, st.CheckpointFailing = len(j.in), j.pending, j.ckptFailing
	return st
}

// ---------- frames and recovery ----------

// encodeFrame encodes ops as one format 3 frame. HTML escaping is off, so
// the payload is never larger than the ops' data plus the JSON around it
// (validateOps bounds that).
func encodeFrame(ops []Op) ([]byte, error) {
	var b bytes.Buffer
	b.Write(make([]byte, frameV3.hdr))
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ops); err != nil {
		return nil, err
	}
	f := b.Bytes()
	f = f[:len(f)-1] // Encode ends with a newline
	payload := f[frameV3.hdr:]
	if len(payload) == 0 || len(payload) > maxFramePayload {
		return nil, fmt.Errorf("storage: encoded transaction of %d bytes is out of range", len(payload))
	}
	binary.LittleEndian.PutUint32(f[0:4], uint32(len(payload)))
	binary.LittleEndian.PutUint32(f[4:8], crc32.Checksum(payload, castagnoli))
	binary.LittleEndian.PutUint32(f[8:12], crc32.Checksum(f[0:8], castagnoli))
	return f, nil
}

// appendFrame appends ops as one format 3 frame (tests and tools; ops are
// valid).
func appendFrame(buf []byte, ops []Op) []byte {
	f, err := encodeFrame(ops)
	if err != nil {
		panic(err)
	}
	return append(buf, f...)
}

func segments(dir string) ([]int64, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, e := range ents {
		var n int64
		if _, err := fmt.Sscanf(e.Name(), "%016d.wal", &n); err == nil && e.Name() == segName(n) {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a] < out[b] })
	return out, nil
}

// recoverSegments replays every segment, in order, into the record files and
// removes them (a segment from which a torn tail was discarded is moved to
// wal/discarded instead). It returns the highest segment number seen.
func recoverSegments(s *Store, dir string, frames frameFormat) (int64, Recovery, error) {
	var rec Recovery
	segs, err := segments(dir)
	if err != nil || len(segs) == 0 {
		return 0, rec, err
	}
	rec.Format, rec.Segments = frames.name, len(segs)
	state := map[string]entry{}
	// A torn tail is acceptable only in the last segment that holds data:
	// empty segments after it were started but never written.
	lastData := len(segs) - 1
	for lastData > 0 {
		if fi, err := os.Stat(filepath.Join(dir, segName(segs[lastData]))); err != nil || fi.Size() > 0 {
			break
		}
		lastData--
	}
	var tail *DiscardedTail
	var tailSeg int64
	for i, n := range segs {
		d, err := readSegment(filepath.Join(dir, segName(n)), frames, i >= lastData, func(ops []Op) error {
			for _, o := range ops {
				if _, err := s.path(o.Kind, o.ID); err != nil {
					return err
				}
				state[key(o.Kind, o.ID)] = entry{data: o.Data, del: o.Del}
			}
			rec.Transactions++
			return nil
		})
		if err != nil {
			return 0, rec, fmt.Errorf("%w %s (format %s): %v (the store was not opened; nothing was discarded)", ErrCorruptJournal, segName(n), frames.name, err)
		}
		if d != nil {
			d.Segment, tail, tailSeg = segName(n), d, n
		}
	}
	j := &journal{s: s}
	if err := j.apply(state); err != nil {
		return 0, rec, fmt.Errorf("storage: replaying the journal: %w", err)
	}
	// Oldest first, each removal durable before the next: what remains after
	// a crash here is a contiguous run of the newest segments, whose replay
	// over the record files gives the same state.
	for _, n := range segs {
		if tail != nil && n == tailSeg {
			kept, err := keepSegment(dir, n)
			if err != nil {
				return 0, rec, fmt.Errorf("storage: keeping journal segment %s with a discarded tail: %w", segName(n), err)
			}
			tail.Kept = kept
			rec.Discarded = append(rec.Discarded, *tail)
			continue
		}
		if err := removeSegment(dir, n); err != nil {
			return 0, rec, fmt.Errorf("storage: removing replayed journal segment: %w", err)
		}
	}
	return segs[len(segs)-1], rec, nil
}

// readSegment calls fn for every frame of a segment. Damage is accepted as
// a torn final batch (returned, not an error) only in the last segment that
// holds data, at most one batch before its end, and with no valid frame
// after it; anything else is an error.
func readSegment(p string, frames frameFormat, last bool, fn func([]Op) error) (*DiscardedTail, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := fi.Size()
	r := bufio.NewReaderSize(f, 1<<20)
	hdr := int64(frames.hdr)
	var off int64
	damage := func(reason string) (*DiscardedTail, error) {
		if !last {
			return nil, fmt.Errorf("%s at offset %d of a segment followed by later segments", reason, off)
		}
		rem := size - off
		if rem > frames.maxBatch {
			return nil, fmt.Errorf("%s at offset %d, %d bytes before the end of the journal (more than one batch: not a torn write)", reason, off, rem)
		}
		b := make([]byte, rem)
		if _, err := f.ReadAt(b, off); err != nil {
			return nil, err
		}
		if at := findFrame(b[1:], frames); at >= 0 {
			return nil, fmt.Errorf("%s at offset %d is followed by a valid frame at offset %d (not a torn write)", reason, off, off+1+int64(at))
		}
		return &DiscardedTail{Offset: off, Bytes: rem, Reason: reason}, nil
	}
	h := make([]byte, frames.hdr)
	for off < size {
		if size-off < hdr {
			return damage("incomplete frame header")
		}
		if _, err := io.ReadFull(r, h); err != nil {
			return nil, err
		}
		n, crc, ok := frames.header(h)
		if !ok {
			return damage("invalid frame header")
		}
		if int64(n) > size-off-hdr {
			return damage("frame extends past the end of the segment")
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return nil, err
		}
		if crc32.Checksum(payload, castagnoli) != crc {
			return damage("checksum mismatch")
		}
		// A checksummed frame that is not a transaction was written that
		// way: never a torn write.
		var ops []Op
		if err := json.Unmarshal(payload, &ops); err != nil {
			return nil, fmt.Errorf("frame at offset %d: %v", off, err)
		}
		if len(ops) == 0 {
			return nil, fmt.Errorf("frame at offset %d: empty transaction", off)
		}
		if err := fn(ops); err != nil {
			return nil, err
		}
		off += hdr + int64(n)
	}
	return nil, nil
}

// findFrame returns the offset of the first complete, valid frame in b, or
// -1. A damaged frame followed by a valid one is not a torn write.
func findFrame(b []byte, frames frameFormat) int {
	for i := 0; i+frames.hdr < len(b); i++ {
		n := binary.LittleEndian.Uint32(b[i : i+4])
		if n == 0 || int64(n) > int64(len(b)-i-frames.hdr) {
			continue
		}
		_, crc, ok := frames.header(b[i : i+frames.hdr])
		if !ok {
			continue
		}
		p := b[i+frames.hdr : i+frames.hdr+int(n)]
		if p[0] == '[' && p[len(p)-1] == ']' && crc32.Checksum(p, castagnoli) == crc {
			return i
		}
	}
	return -1
}

// removeSegment removes one segment durably.
func removeSegment(dir string, n int64) error {
	if err := os.Remove(filepath.Join(dir, segName(n))); err != nil && !os.IsNotExist(err) {
		return err
	}
	return syncDir(dir)
}

// removeSegments removes the segments <= upTo, oldest first, each removal
// durable before the next (see recoverSegments). It stops at the first
// error, so the segments left are always the newest ones.
func removeSegments(dir string, upTo int64) error {
	segs, err := segments(dir)
	if err != nil {
		return err
	}
	for _, n := range segs {
		if n > upTo {
			break
		}
		if err := removeSegment(dir, n); err != nil {
			return err
		}
	}
	return nil
}

// keepSegment moves a segment with a discarded tail to wal/discarded and
// keeps at most keepDiscarded such segments (oldest removed first). It
// returns the new path.
func keepSegment(dir string, n int64) (string, error) {
	dd := filepath.Join(dir, discardedDir)
	if err := os.MkdirAll(dd, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dd, fmt.Sprintf("%020d-%s", time.Now().UnixNano(), segName(n)))
	if err := os.Rename(filepath.Join(dir, segName(n)), dst); err != nil {
		return "", err
	}
	if err := syncDir(dd); err != nil {
		return "", err
	}
	if err := syncDir(dir); err != nil {
		return "", err
	}
	// Pruning is best effort: a failure only keeps more files.
	if ents, err := os.ReadDir(dd); err == nil && len(ents) > keepDiscarded {
		for _, e := range ents[:len(ents)-keepDiscarded] { // ReadDir sorts by name: oldest first
			os.Remove(filepath.Join(dd, e.Name()))
		}
		syncDir(dd)
	}
	return dst, nil
}

// syncDir makes a directory's entries durable. Its error matters: a
// rename, creation or removal is not durable until it succeeds.
func syncDir(d string) error {
	if err := fault("dirsync"); err != nil {
		return err
	}
	f, err := os.Open(d)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// writeAtomic writes p through a synced temporary file and a rename
// (directory sync optional: callers that write many files sync once and
// end with a barrier).
func writeAtomic(p string, b []byte, dirSync bool) error {
	return writeAtomicWith(p, b, dirSync, func(f *os.File) error { return f.Sync() })
}

func writeAtomicWith(p string, b []byte, dirSync bool, sync func(*os.File) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := sync(tmp); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if dirSync {
		return syncDir(filepath.Dir(p))
	}
	return nil
}

// parallel runs f(0..n-1) on up to 8 goroutines.
func parallel(n int, f func(int)) {
	if n < 16 {
		for i := 0; i < n; i++ {
			f(i)
		}
		return
	}
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				f(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}

// SetFaultHook installs a storage fault injector at the named points
// ("write", "write-partial" (half the batch is written, then the error),
// "sync", "truncate" (skips cutting a failed batch off the segment),
// "dirsync", "checkpoint-file", "checkpoint-applied") and returns a
// function that removes it. Tests only: production never sets it.
func SetFaultHook(f func(point string) error) (restore func()) {
	old := faultHook.Swap(&f)
	return func() { faultHook.Store(old) }
}
