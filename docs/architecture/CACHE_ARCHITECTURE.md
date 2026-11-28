# Cache and storage architecture

Implemented in `internal/cas`, `internal/snapshot`, `internal/engine/{identity,results,caches}.go`.
User-facing behaviour: [caching.md](../caching.md). Identity and eligibility:
[VERIFICATION_IDENTITY](VERIFICATION_IDENTITY.md).

Three layers stay separate, and a hit in one never means that a check passed:

| Layer | Stores | Mutability | Satisfies a gate |
| --- | --- | --- | --- |
| Dependency caches | directories tools write | mutable | never |
| Object store (CAS) | snapshot and artifact content | immutable | no (inputs) |
| Completed results | index of passed, reusable evidence | immutable evidence, removable index entries | only as a recorded, validated reuse |

```
workspace --capture--> snapshot manifest --> objects (CAS)
                              |
                              v  per check: identity = policy + definition + source + environment + upstream + artifacts
                 +------------+-------------+
          result entry (eligible)     identical in-flight execution      else: execute
          hit: reuse                  shared: join                         | mounts dependency caches
                                                                           v
                                                         evidence (+ result entry if passed and eligible)
```

## Object store (`internal/cas`)

A snapshot is a manifest (`snapshots/<hash>/{manifest.json,info.json}`); file contents are objects
under `snapshots/.cas/objects/sha256/<2>/<64 hex>`.

| Property | Implementation |
| --- | --- |
| Digests | SHA-256 from `crypto/sha256` |
| Immutability | objects are published read-only (0444) with `link(2)`, which fails if the name exists; never rewritten |
| Atomic writes | content is written completely to `tmp/`, then linked into place; a crash leaves at most a temporary file, never a partial object under an object name |
| Concurrency | any number of writers (identical content: one publishes, others see it) and readers |
| Integrity | every read is verified while it streams; a mismatch fails the read and quarantines the object. A materialization with a corrupted object fails the execution as `error`; the next capture stores the content again. |
| Confinement | paths come only from validated digests; all access goes through `os.Root`; objects must be regular files; manifests are validated (safe relative paths, valid digests, manifest hash equals the snapshot identity) and materialized through an `os.Root` for the destination |
| Collection | marks every object referenced by a stored manifest or a retained artifact; removes others older than 10 minutes. GC takes an exclusive lease; captures, publications and materializations hold shared leases. |
| Interrupted writes | temporary files older than one hour are removed on open and by GC |

Never hand-roll hashing or bypass verified reads. Every writer goes through `Reserve` (below).

### Admission and bounds

| Store | Soft | Hard | Behaviour |
| --- | --- | --- | --- |
| Object store | 80 % of `--objects-max-mb` | `--objects-max-mb` (default 20 GiB) | every capture and artifact publication reserves the bytes it will add before writing; concurrent reservations count together. A reservation that would exceed the limit triggers one collection and a retry; then the request fails (exit 7, capacity message) or the publishing check ends `error`. Above the soft threshold a background collection runs after executions. |
| Dependency caches | 90 % of `--cache-max-mb` | `--cache-max-mb`, per-instance `max_mb` | cannot be enforced while a tool writes. After executions that used caches (at most every 30 s) idle instances are evicted, least recently used first. Above the hard limit, new executions get an empty execution-scoped cache (`mounts[].degraded`). |
| Result entries | | 5,000, result TTL | least recently used first |
| Snapshots | | 500, retention | held snapshots are never pruned |

A capture returns its snapshot held (an in-process lease) until the request referencing it is
registered. Snapshot and cache removals rename into a trash directory first, emptied on start, so
an interrupted removal never leaves a half-deleted directory under its name.

### Durability

| Event | Guarantee |
| --- | --- |
| process crash during a write | no partial object under an object name; manifests are written to a temporary directory, fsynced and renamed (tested with SIGKILL during a large capture) |
| power loss or OS crash | not durable by default: objects are not fsynced individually. A missing object is stored again by the next capture; a truncated or corrupted one is quarantined and fails the execution that needs it. Missing or corrupted objects never produce valid evidence. |
| `--durable-objects` | every new object and its directory are fsynced before use |

A process-crash test does not establish power-loss durability, which is why the default is
described as detect-and-heal.

## Completed results

- After a reuse-eligible execution passes, an entry `results/res_<identity>` points at its
  evidence. No other outcome is stored.
- Lookup is an in-memory map on the engine loop (no I/O). The entry is re-validated before use:
  evidence present and sealed, identity equal in the entry, the evidence and the request, identity
  components reproduce the identity, outcome passed, recorded as reusable and not request-scoped,
  same project, not expired, producer artifacts still retained. Any doubt deletes the entry
  (`cache.rejected` event) and the check executes.
- A hit records `disposition: reused`, the evidence and its origin on the request's check state.
  No attempt record is created; `attempt_id` names the origin execution for provenance.
- Evidence and origin attempts referenced by an entry are retained while the entry exists. Entries
  survive restarts and are re-validated on recovery.

## Dependency caches

- Instance identity: `sha256(project, cache name, path, writers, executor, image ID, image
  platform, key file contents)`, so a toolchain or platform change uses another directory and
  nothing is shared across projects.
- Host path: `caches/v2/<project>/<cache>/<instance>`, derived only from validated components.
  Configuration names only the container path. The daemon creates the directory and refuses to
  mount anything that is not a real directory; metadata lives next to it, outside the mount.
- `writers: exclusive`: the scheduler holds an execution until the instance is free, without
  spending a slot.
- Instances in use are reserved and never removed; the scheduler holds executions that need an
  instance while it is being removed.

## Remote object store

In remote mode the server's object store is the single authority for content; clients and workers
keep their own stores only as caches. Transfer is described in
[DISTRIBUTED_ARCHITECTURE](DISTRIBUTED_ARCHITECTURE.md#content-transfer). The transfer layer
reaches content only through the `cas.Store` API (`Has`, `Size`, `Put` with expected digest,
verified `Open`, `Reserve`, `Lease`, `GC`); another storage backend would implement that set.
Replication and distributed object storage are not implemented.

## Tests

`internal/cas/cas_test.go` (immutability, concurrent writers, quarantine, traversal, GC grace and leases, interrupted writes), `internal/engine/cache_test.go` (cache
hit and incremental cases compared with a fresh-execution oracle), `TestMissingAndTruncatedObjectsHeal`,
`TestCorruptedOrMissingArtifactsFailClosed`, `test/e2e/reuse_test.go` (real Docker, restart, oracle).
Cache or identity changes need tests in `internal/engine/cache_test.go` against the oracle and
real-Docker coverage in `test/e2e/reuse_test.go`.
