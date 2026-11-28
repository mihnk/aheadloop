# Persistence: write-ahead journal with group commit

Implemented in `internal/storage/journal.go`, `storage.go` and the engine's commit path. Standard
library only; no database.

## Design

```
engine loop step --persist()--> pending ops --commitPending()--> journal queue (bounded, 4,096 transactions)
                                                                       |
                                          committer: frames, one fsync per batch (group commit)
                                                                       | ticket done
                                          dirty map (newest committed versions, readable)
                                                                       |
                      checkpointer: coalesced writes into the record files, one barrier, then remove segments
```

- **Transactions.** The changes of one loop step form one transaction: one frame, all or nothing
  on recovery. An organization change and its audit record are one transaction. A frame (state
  format 3) is a 12-byte header (payload length, CRC-32C of the payload, CRC-32C of the length and
  payload checksum) followed by the JSON operations. The header checksum covers the length, so a
  damaged length is detected as damage, never read as a short final frame. A transaction is at
  most 16 MiB encoded; a larger one is refused when it is committed.
- **Invalid transactions.** `Store.Commit` refuses a transaction with an unknown kind, an invalid
  id or JSON, or more than 16 MiB, and fails the store: the caller has already applied it in
  memory, and the callers construct these values themselves, so only a programming error gets
  here. `Store.Put` and `Store.Delete` return the same errors without failing the store.
- **Durable acknowledgement.** `Engine.do` returns only after the transaction holding every change
  made so far is fsynced. Every API answer (admission, gate, session start, approval, cancel) is
  consistent with durable state. The loop never waits for the disk; callers do.
- **Group commit.** The committer writes the queued frames as one batch of at most 8 MiB (or one
  larger transaction alone) and issues one fsync; concurrent callers share a flush. A batch is
  written only after the previous one is fsynced, so at most one batch is unacknowledged at any
  time.
- **Checkpoints** run when 16 MiB are committed, after commits pause for 1 s, every 30 s and at
  shutdown. The newest version of each record is written through a temporary file and a rename,
  every touched record directory is fsynced, then one barrier (macOS: `F_FULLFSYNC` on the state
  directory; elsewhere fsync per file plus an fsync of the state directory). Segments are removed
  only after the barrier, oldest first, each removal fsynced before the next, so what a crash
  leaves is always the newest run of segments. Every directory fsync error counts: a checkpoint
  whose directory sync fails has failed, and a segment whose creation cannot be synced fails the
  journal.
- **Failed checkpoints** keep their segments; their changes stay readable. The same checkpoint is
  retried (in the background at most once per second) before anything else, and no new segment is
  started meanwhile, so failures do not multiply segments. `Store.CheckpointErr` returns the last
  failure while checkpoints fail, `Store.Stats` counts them (`checkpoint_failures`, consecutive
  `checkpoint_failing`). After 20 consecutive failures, or as soon as more than the backlog limit
  (512 MiB by default) is committed while checkpoints fail, the journal fails like a failed
  commit (below). A failed final checkpoint makes `Store.Close` return its error and keeps the
  journal for the next start.
- **Reads** return the newest committed version: journal first, then files.
- **Backpressure.** The store reports overload when the queue is three quarters full or more than
  512 MiB is committed but not checkpointed. Admission is then refused with 429 `queue_full`,
  never queued behind the backlog.
- **Idempotent retries.** `verify --idempotency-key K` (8-64 of `[A-Za-z0-9_-]`, unique per
  session): a retry returns the request the first submission created, checked before any planning.
  The remote client sets a random key and retries a lost answer up to 3 times with it.
- **Pool writes** (assignments, workers) are queued without waiting: never an fsync under the pool
  lock or on the engine loop. A server restart fences every open generation anyway.

## No effect escapes an undurable step

| Effect | Rule |
| --- | --- |
| execution start (container, Job, worker assignment) | waits for the commit of the step that created the attempt; a failed commit never starts it |
| worker result acknowledgement | only after the engine's record (evidence, request state) is durable; until then `503 not_recorded` and the worker retries |
| events (clients, console, hooks) | buffered per step and published after its commit, in commit order; dropped if the commit failed |
| replies to waiters, gate and watch callers from a later step | returned after a durability barrier |

Quota reservations and running counts are derived from live state and never persisted. Object
ownership entries (ACL) are appended without fsync: a lost entry only means the content must be
uploaded again (fails closed).

## Failed commits

The journal's first write or fsync error is sticky: every later commit fails, and nothing more is
written. Transactions already queued behind the failed batch complete with the error without
being written, so the segment ends with the failed batch. The committer then cuts the failed
batch off the segment (truncate to the end of the last fsynced batch, best effort); if that does
not happen, recovery discards it as a torn final batch. The engine then
**fail-stops**: every call returns a storage error (reads too, because memory may hold changes the
disk does not), nothing more is dispatched, running executions are cancelled, and the server exits
non-zero (readiness fails meanwhile). The restart recovers the durable state only. After an fsync
failure the failed transaction's outcome is unknown; it is recovered entirely or not at all, never
torn, so callers must retry idempotently. After a failure the journal neither rotates nor
checkpoints, so a torn frame can only be at the end of the last segment that holds data. The
journal also fails when a new segment cannot be created durably, when checkpoints keep failing
(above) and when an invalid transaction is committed.

## Single writer

`storage.Open` takes an exclusive `flock` on `state/LOCK` for the life of the process (the server
also holds `run/server.lock`); a second process fails. On Kubernetes this is the third guard after
the replica count and `ReadWriteOncePod`.

## Recovery

`storage.Open` replays every segment in order into the record files before anything reads them,
then removes the segments, oldest first. `Store.Recovery` reports how many segments and
transactions were replayed, their frame format, and any discarded tail.

Damage is a frame whose header is incomplete or fails its checksum, whose length is zero or above
16 MiB, that extends past the end of its segment, or whose payload checksum does not match. It is
accepted as a torn final batch only when all of these hold:

- it is in the last segment that holds data (empty segments after it were never written);
- it starts no more than one maximal batch before the end of that segment (format 3: 16 MiB plus
  one 12-byte header; format 2: 24 MiB plus 8 bytes, the largest write of the earlier committer);
- no valid frame (header and payload checksums both matching) follows it anywhere in that tail.

| Found | Outcome |
| --- | --- |
| a torn final batch (the rules above), including a zero-filled tail | the frames before it are replayed; the segment is moved to `wal/discarded/` (never deleted) and reported in `Store.Recovery().Discarded` |
| damage followed by a valid frame, damage more than one batch from the end, damage in an earlier segment, a checksummed frame that is not a transaction | the store refuses to open (`ErrCorruptJournal`); nothing is discarded; the segment is kept for the operator |
| journal segments but no `state/FORMAT` | the store refuses to open: the frame format is never guessed |
| clean shutdown | only record files remain |

The discarded tail is most likely the one unacknowledged batch of a crash, but a damaged final
acknowledged frame looks the same, which is why the segment is kept. `wal/discarded/` keeps the
newest 16 such segments; older ones are removed when a new one is added. Until the engine reports
`Store.Recovery` as an event, the kept file is the only trace.

Corrupt record files are reported (`storage.corrupt` events) and skipped, never silently
rewritten.

## Format, backup, downgrade

- `state/FORMAT` records the format (`aheadloop-state/3 journal`). Format 3 adds the frame header
  checksum; record files are unchanged since format 2. A format 2 state directory is opened: its
  journal segments, if a crash left any, are replayed with format 2 frames under the same
  recovery rules, then the marker is set to format 3 before the first format 3 segment exists. A
  state without a marker (format 1, record files only) is marked format 3. An unknown newer format
  is refused. An interrupted marker write is redone.
- Backup: see [Backup and restore](#backup-and-restore).
- Downgrade: a version that writes format 2 refuses a format 3 state ("newer than this version
  supports"), so it never misreads format 3 frames. Downgrading past format 3 means restoring a
  state taken before the upgrade. Within format 3, stop the new version cleanly, then start the
  old one; after a crash, start the new version once first so it replays its journal.

## Backup and restore

What a backup must contain (a server directory `D` from `aheadloop server init`; a standalone
home has the same layout under `~/.aheadloop`, without `pki/` and `acl/`):

| Path | Contents | Back up |
| --- | --- | --- |
| `D/server.json` | listen address, relative paths | yes |
| `D/pki/access.json`, `*.pem` certificates | credential registry (issued, revoked), CA and server certificates | yes |
| `D/pki/ca-key.pem` | CA private key: issues credentials | separately, offline |
| `D/pki/server-key.pem` | the server's TLS key | yes (with the state; or reissue) |
| `D/state/state/` | `FORMAT`, journal (`wal/`), records: policies, approvals, workspace bindings, sessions, requests, evidence, results, artifacts, workers, assignments, organization, audit | yes |
| `D/state/snapshots/` (and `.cas/objects/`) | snapshot manifests and the content-addressed objects | yes |
| `D/state/acl/` | object ownership per project (storage quotas) | yes |
| `D/state/logs/`, `events/` | execution logs, event log | optional |
| `run/`, `work/`, `trash/`, `caches/`, `.cas/tmp/` | transient | no |

Workers hold caches only and need no backup.

Procedure (cold, the tested one):

1. Stop the server (or `aheadloop daemon stop`). A clean stop checkpoints the journal.
2. Archive the directory without the CA private key and without the transient directories; archive
   `pki/ca-key.pem` separately (mode 0600, kept offline).
3. Restore: extract the archive into the new directory, then the CA key if credentials must be
   issued there. Paths in `server.json` are relative; change `listen` if needed.
4. Start the server. It replays nothing (clean stop) or recovers the journal (crash image).

`scripts/demo-backup-restore.sh` runs this against a throwaway server and checks, after the
restore on a new port: the approved policy, organization and memberships, quotas, the request and
its result, artifact references, the credential registry (a revoked credential stays revoked), the
audit history and its hash chain, every restored object against its digest, that the workspace's
gate still passes from the restored evidence, that new work verifies and that the restored CA
issues credentials.

Never copy a running process's directory file by file: checkpoints rewrite records and remove
segments, and object collection removes files, while the copy runs. An atomic snapshot of the
whole volume (a CSI VolumeSnapshot, an LVM or ZFS snapshot) is a crash image, which the journal
recovers; objects written without fsync can then be missing or truncated and are detected when
read (fail closed). Restoring an older `pki/access.json` brings back credentials revoked since:
revoke them again after a restore. Process-termination tests do not show power-loss behaviour.

## What the tests show and do not show

- `internal/storage/journal_test.go`: acknowledged transactions survive instant crash images
  taken while 8 writers commit; recovered transactions are never partial; torn tail versus
  corruption; a damaged frame length (formats 2 and 3) never drops later frames; a discarded tail
  is kept and reported, and the kept segments are bounded; damage more than one batch from the
  end, or followed by valid frames, refuses to open; a zero-filled tail is a torn batch; format 2
  replay and migration to format 3; replay order and deletes.
- `internal/storage/fault_test.go` (fault injection through `storage.SetFaultHook`, tests only):
  sticky write failure (ENOSPC); nothing is written after a write cut short mid-frame, and the
  store reopens with exactly the acknowledged transactions (with and without the truncation);
  fsync failure (EIO) leaves an all-or-nothing store; crash images during and after a checkpoint;
  a failed checkpoint keeps changes readable, is reported, starts no segments, recovers on retry,
  and fail-stops after 20 attempts or above the backlog limit; directory fsync failures fail the
  checkpoint or the journal; an invalid `Commit` fail-stops; a second open is refused.
  `TestRealENOSPCStoreReopens` repeats the mid-frame ENOSPC on a real full file system when
  `AL_STORAGE_RAMDIR` names a small RAM disk; it is skipped by default.
- `internal/engine/durable_test.go`: events and callers wait for durability; executions start only
  after their attempt is durable; a full disk fail-stops the engine and a restart recovers exactly
  the acknowledged state.
- `internal/engine/admission_test.go`: every acknowledged request is recovered from admission crash
  images, and a retry with the same key returns the same request.
- `internal/server/durable_test.go`: a worker's result is acknowledged only after the durable record.
- Real processes: server processes killed with SIGKILL during concurrent submissions, and server
  Pod restarts during execution on Kubernetes.

These establish **process-crash safety**: whatever was acknowledged survives a killed process, and
nothing partial is recovered. They do **not** establish power-loss durability. That depends on the
storage honouring fsync (`F_FULLFSYNC` on macOS; on Kubernetes the volume driver and its backend);
no power-cut test has been run.
