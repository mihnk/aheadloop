# Distributed architecture

Implemented in `internal/server`, `internal/worker`, `internal/remote`, `internal/pki`,
`internal/protocol` and `internal/imagearchive`. Deployment: [distributed-deployment.md](../distributed-deployment.md).

## One binary, three roles, one engine

| Role | Owns | Needs |
| --- | --- | --- |
| Client (`client.json` with `"mode": "remote"`) | the workspace: hashing, missing-content upload, hooks, waiting, the gate of its workspace | no Docker |
| Central server | authoritative state: sessions, policies, requests, scheduling, assignments, evidence, gates, artifacts, object store, organization, events | no Docker |
| Worker | execution: input materialization, Docker or BuildKit (or Kubernetes Jobs), limits, output upload | Docker or a cluster |

The server runs the same `internal/engine` as the standalone daemon. It has two narrow seams:

- **Runner** (`engine.Runner`, implemented by the server's worker pool). The engine still decides
  *what* runs next (scheduling, deduplication, supersession, reuse, dependencies, quotas); the
  runner decides *where* (a compatible worker with capacity) and transports the job.
- **Remote sessions.** The server cannot read a workspace. A remote session's workspace identity
  is the latest snapshot its client registered; every engine path that would read the workspace
  (submit, change signals, gates, completion boundaries, feedback, policy status) reads that
  snapshot.

Do not add a second engine or a separate service. Standalone stays the default, and remote mode
never falls back to local execution.

## One remote verification

1. The client hashes the workspace with the approved policy's snapshot rules, fetched from the
   server.
2. It asks which objects the project lacks and uploads only those. The server publishes an object
   only if its bytes hash to the digest.
3. It registers the manifest. The server recomputes the canonical manifest hash, refuses
   non-canonical order, duplicates, unsafe paths and escaping symlinks, checks each entry's size
   against the stored object and that the object was uploaded for this project, and applies the
   policy's exclusions and limits.
4. The client sends the ordinary `POST /v1/requests`. The engine plans identities and schedules;
   for each runnable attempt the pool reserves a compatible worker (environment class, platform,
   builder, enforceable limits, a free slot, CPU and memory).
5. The worker long-polls, accepts the generation, downloads only the objects in the assignment's
   scope, verifies each, materializes, executes, streams its log, uploads declared outputs and
   submits a fenced result.
6. The server validates the result against its own state (generation, worker identity and
   instance, environment, outputs, manifests, sizes, image archives). Only then does it become
   evidence, through the same engine code path as a local execution.
7. Gates, waits, feedback and the console read the server. The client's gate sends the hash it
   computed from every local file; the server decides applicability.

## Content transfer

| Call | Scope | Behaviour |
| --- | --- | --- |
| `POST /v2/objects/missing` | client, own session | digests the project must upload (at most 50,000 per call) |
| `PUT /v2/objects/{digest}?session=` | client | Content-Length required (at most `max_upload_mb`); reserved first; published only if it hashes to the digest; then owned by the project |
| `POST /v2/sessions/{id}/snapshot` | client | manifest validation, then the session's workspace identity |
| `GET /v2/sessions/{id}/capture` | client | the approved policy's snapshot rules |
| `GET /v2/assignments/{id}/objects/{digest}` | worker, current generation | only objects of the assignment's inputs |
| `POST /v2/assignments/{id}/missing`, `PUT .../objects/{digest}` | worker, running generation | outputs; owned by the project only once the result is accepted |
| `GET /v2/artifacts/{id}/manifest`, `.../objects/{digest}` | readers of the artifact's project | verified download |

- Caller-supplied hashes are never trusted: uploads are hashed while streamed; downloads are
  verified while streamed (an abort, never a complete wrong object) and again by the receiver.
- Knowing a digest is not access: an object is present for a project only after it was uploaded or
  produced for that project (`state/acl/<project>`). Identical content is stored once; deduplication
  is in storage, not in authorization.
- Admission: uploads reserve their declared length against the hard limit and the storage quotas;
  at the limit the server collects once and retries, then refuses (507, CLI exit 7).
- Collection never removes objects younger than 10 minutes, objects of retained snapshots,
  reported snapshots or retained artifacts, or anything while a lease is held.
- Concurrent transfers are bounded (32 per identity, 256 in total); callers wait up to 30 s.

## Client synchronization

Clients keep a per-workspace digest index (`<home>/sync/<hash>.json`, 0600) as an optimization
hint. A file reuses its indexed digest only if size, mode, modification time, change time, inode
and device are identical and its modification time is older than the index by more than 2 s;
otherwise it is read and hashed. Every sync still walks and stats every file. A damaged index, an
unavailable change time or any doubt means re-reading.

Authoritative operations read every file: the gate (`aheadloop gate`) and the completion boundary.
If an index ever produced a wrong identity, the authoritative gate computes the true one, which has
no evidence, so the gate does not pass. `aheadloop remote sync [--full]` shows what a sync read and
uploaded.

## Worker materialization

| Layer | What | Bound |
| --- | --- | --- |
| Worker object store | `home/objects`: verified cache of server content; fetched only if absent | `store_max_mb` |
| Verified input trees | `home/trees/<key>`: the job's snapshot scope materialized once from verified objects; files 0444, directories 0555 | `trees_max_mb` (default 4096; `-1` disables); LRU, never a leased tree |
| Execution workspace | `home/work/<assignment>/workspace` | removed after the job |

- `"workspace": "readonly"` checks get the verified tree bind-mounted read-only (no copy).
- Writable checks get a private copy: `FICLONE` reflink where the Linux filesystem supports it,
  else `copy_file_range`, else a plain copy. Never a hardlink: execution writes never reach the
  shared tree.
- Before each reuse every file of the tree is re-hashed against its manifest digest and size,
  symlink targets are compared and unknown files are refused. Metadata equality is only a first
  filter, never proof.
- Trees are built through `os.Root` from validated manifests; symlinks are recreated, never
  followed. Interrupted builds leave only `.tmp-*` directories, removed at start.
- Between verification and use, a process running as the worker's own user could still change a
  file (trusted-worker model).

## Placement

The pool chooses, among compatible, enabled, healthy workers with capacity, the least loaded (slot
ratio). If a worker that already holds the job's input tree and every consumed artifact and image
is at most 0.5 slot-ratio busier, it is chosen instead. Locality never waits for a busy worker.

- Workers advertise a bounded locality summary (input-tree keys, artifact and image digests). Hints
  are server-internal and never evidence: inputs are still downloaded and verified, or a reused tree
  re-verified. A stale hint costs only a download.
- Reservations (slots, declared CPU and memory) belong to an assignment generation and are released
  on completion, failure, cancellation, lease expiry, revocation, restart and leave; a double
  release changes nothing. Container limits enforce; reservations account. Observed host load is
  display only.
- Workers are indexed by environment key; feasibility is computed once per placement key per
  scheduling round.
- A job no registered worker can run fails at once, naming the requirement. A job whose compatible
  workers are busy waits (`held_by: worker` with the placement reason).
- Environment class selection: [VERIFICATION_IDENTITY](VERIFICATION_IDENTITY.md#environment-classes-remote-mode).
  Worker lifecycle (drain, disable, enable) and pools: [resource-governance.md](../resource-governance.md).

## Behavioural differences from standalone

| | Standalone | Distributed |
| --- | --- | --- |
| Trust | the same OS user | every call authenticated (mTLS) and authorized by role and project |
| Workspace identity | the daemon reads the workspace | the client computes and registers it; the server validates the manifest and content ownership |
| Policy approval | the local user | administrators, or a developer credential with `policy:approve` |
| Environment identity | the local Docker engine | the environment class the request chose |
| Dependency caches | per project in the daemon home | per project on each worker; none persistent on Kubernetes |
| Images between checks | local image store | portable archive in the server's object store, verified and loaded by the consumer's worker |
| Lost execution | daemon crash: interrupted | lost worker: reassigned if `"retry": "lost"` and eligible, else interrupted |
| Unreachable control plane | not verified | not verified; never a local fallback |

## Persistence and restart

The server uses the same durable storage as the daemon ([PERSISTENCE](PERSISTENCE.md)), plus
`workers` and `assignments` records (bounded). Lease renewals stay in memory. On restart the engine
interrupts active requests, every non-terminal assignment becomes `interrupted` and is fenced off,
a new epoch is announced and workers re-register and release what they held. Reservations and slot
accounting are in memory and rebuilt empty.

## Limits

- One server: no high availability, consensus, distributed object storage or autoscaling.
- Workers are trusted ([DISTRIBUTED_SECURITY](DISTRIBUTED_SECURITY.md)).
- Tested topologies: processes on one host; workers in separate Linux VMs with their own Docker
  engines; a kind cluster. Not tested: separate physical machines, NAT, slow or lossy links.
