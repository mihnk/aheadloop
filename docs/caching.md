# Caching, result reuse and incremental verification

Aheadloop avoids repeated verification work with three separate mechanisms. None implies
another, and a hit in one never means that a check passed.

| Mechanism | What it is | Can satisfy a gate? |
| --- | --- | --- |
| Dependency caches | mutable directories a tool writes (Go build cache, module cache, package store) | never: not evidence, not part of any identity |
| Completed-result reuse | a stored **passed** result of an eligible check with an identical verification identity replaces an execution | yes, only as a recorded, re-validated reuse |
| Incremental verification | declared inputs narrow a check's identity to the files it may read | only through result reuse |

Snapshot content itself is stored once in a content-addressed object store (SHA-256, verified on
every read). That store holds inputs, not results. Internals:
[CACHE_ARCHITECTURE](architecture/CACHE_ARCHITECTURE.md).

## Verification identity

Every check of a request has an identity: a SHA-256 over

- the project and the approved policy revision;
- the fully resolved check definition (command, image reference, environment, limits, network,
  user, read-only root, mounted caches, declared inputs, reuse mode, kind, outputs, uses, build);
- the source: the whole snapshot hash, or the digest of exactly the declared input files;
- the identities of `depends_on` checks, recursively;
- the content digests of consumed artifacts;
- the execution environment: executor and its profile version, resolved image ID, image
  platform, container runtime.

Anything a check reads outside the snapshot is not identified: network services, clocks,
randomness, dependency cache contents. That is why reuse is restricted. Full definition:
[VERIFICATION_IDENTITY](architecture/VERIFICATION_IDENTITY.md).

## Completed-result reuse

A check opts in with `"reuse": "result"`. The opt-in is rejected at configuration load unless the
check has no network access, mounts no project-scoped cache, has no credential-like environment
variable and is not an image build. Eligibility is necessary, not sufficient: the opt-in declares
that the check depends only on its identified inputs, which Aheadloop cannot prove. Opting in
is flagged as weakening by `aheadloop policy diff`.

How it behaves:

- Only passed executions of eligible checks are stored. Failed, timed-out, errored, cancelled,
  interrupted and skipped executions are never stored.
- Before a reuse, the stored entry is re-validated: evidence present and its seal intact,
  identity reproduced from its stored components, outcome passed, recorded as reusable, same
  project, not expired. Any doubt rejects the entry and the check executes.
- A reuse is recorded on the request's check as `disposition: reused` with the origin (execution,
  request, session, time). No execution record is created, and a reused result is never shown as a
  new execution or as time saved.
- The gate accepts a reused result only through that recorded reuse, and only if the check is
  still reuse-eligible under the current approved policy.
- Results never cross projects or environment classes. Entries live at most the retention period
  (default 7 days), at most 5,000, least recently used evicted first. They survive daemon
  restarts and are re-validated on recovery.

Per check, the request records a cache status:

| Status | Meaning |
| --- | --- |
| `hit` | a valid stored result was reused |
| `miss` | nothing stored for this identity; `changed` names the identity components that differ from the newest stored result |
| `rejected` | a stored result failed re-validation |
| `bypassed` | `verify --no-reuse` |
| `ineligible` | not opted in, or not eligible |
| `not_applicable` | `reuse: none` |

and a disposition: `executed`, `shared` (joined an identical queued or running execution) or
`reused`.

On Kubernetes, results are reused only where the operator states the execution nodes are
equivalent (`executor.execution.equivalentNodes`, [kubernetes.md](kubernetes.md)); otherwise the
execution profile says `nodes=unverified` and results are never stored for reuse.

## Invalidation

| Change | Effect |
| --- | --- |
| A file in the check's source (whole snapshot, or a declared input) added, modified, renamed, deleted, or its executable bit or symlink target changed | new identity |
| A file outside the declared inputs | none |
| The approved policy revision | every check of the project |
| The check's definition | that check |
| An upstream `depends_on` identity | dependants, recursively |
| A consumed artifact's bytes | consumers; identical bytes from a re-run producer keep consumers' identity |
| Image ID, image platform, runtime, executor profile, environment class | new identity |

## Incremental verification

```json
{"name": "test-billing", "run": ["go", "test", "./services/billing/..."],
 "inputs": ["go.mod", "libs/money/", "services/billing/"], "reuse": "result"}
```

Declared inputs are enforced, not advisory: the check executes in a workspace that contains only
the selected files. An undeclared dependency makes the check fail visibly ("package not found"),
it cannot make it pass on stale code. A declaration that is too narrow makes the check verify
less than intended; narrowing inputs is flagged as weakening. No declaration means the whole
snapshot.

An unaffected check without applicable stored evidence still executes. Aheadloop never skips a
check: the only way not to execute it is an eligible, validated reuse of a passed result with the
identical identity. Each check also records `change` against the session's previous request:
`unchanged`, or the changed identity components and up to 10 changed paths within its inputs.

Inputs are declared by the developer; Aheadloop does not infer them from imports or build
graphs. `examples/go-monorepo` and `scripts/demo-incremental.sh` show a shared library with two
services.

## Dependency caches

Declared under `caches` ([configuration.md](configuration.md#caches)) and mounted by checks that
name them.

- `scope: project` is a persistent directory per project, cache, toolchain image, platform,
  writer model and `key_files` content. It is mutable state written by the code under test, so it
  can be contaminated. It is never part of an identity, never evidence, and a check that mounts
  one (read-write or read-only) cannot use result reuse. A poisoned cache can affect only
  executions that mount it, never stored evidence.
- `scope: execution` is an empty directory per execution; it carries no state and keeps reuse
  eligibility.
- `writers: exclusive` serializes writers; read-only users (`"name:ro"`) run concurrently with each
  other. The scheduler holds an execution until the instance is free.
- `key_files` (for example `go.sum`) select a different, cold instance when they change.
- Configuration names only the container path. The daemon creates the host directory under its
  home and refuses anything that is not a real directory.
- Downloading into a cache needs `network: bridge`; such a check is never reuse-eligible. To
  reuse Go module downloads, use a verified module phase instead of a cache
  ([artifacts.md](artifacts.md#verified-go-modules)).
- Storage: on Linux a cache instance is a host directory bind-mounted into the container. On
  Docker Desktop (macOS, Windows) bind mounts cross the VM's file sharing, which made a warm Go
  build cache slower than no cache (measured: +250 ms per check on macOS, more under
  concurrency). There each instance is a Docker named volume (`aheadloop-cache-<hash>`, labelled
  `aheadloop.cache`) inside the VM, keyed by the same instance directory and removed with the
  instance.
  - An instance's size is its volume (measured with `docker system df`) plus whatever its host
    directory holds (for example content written before volumes were used). When Docker cannot
    report volume sizes, only the directories are counted until it can.
  - `AHEADLOOP_CACHE_VOLUMES=1` or `=0` overrides the platform default for the daemon. Switching
    it off leaves existing volumes in place (remove them with `cache prune --all-deps` before
    switching).
  - Remote workers and the Kubernetes executor never use volumes.
  - Execution-scoped (and `--no-cache`) caches get a volume that is removed when the execution
    ends; daemon recovery removes any a crash left.
  - Aheadloop removes only volumes whose names it derives from its own instance directories, or
    that carry its instance and scratch labels; other Docker volumes are never touched.
  - Deleting a daemon home does not delete its volumes: run `aheadloop cache prune --all-deps`
    first. `docker volume ls --filter label=aheadloop.cache` lists the cache volumes of every
    home on the machine (`aheadloop.instance` names the home).
  - A new volume is created owned by root. A short helper container makes its root directory
    (not its content) owned by the check's user. It runs as root because changing an owner
    needs root, but with only the `CHOWN` capability, no network, a read-only root file system
    and only that volume mounted. It never runs the check's image, which `image_from` builds from
    workspace content: it uses `busybox` 1.37.0 pinned by its image index digest (pulled once if
    missing). Check images without `chown` (distroless) can use caches.

Bounds: `--cache-max-mb` (default 20 GiB) bounds all project caches; per-instance `max_mb`;
instances unused for 14 days are removed. Pruning runs in the background after executions that
used caches; above the hard limit, new executions get an empty execution-scoped cache (recorded on
the check as degraded). A running execution can exceed the bound until it ends.

On remote workers, dependency caches are per project on each worker, bounded by the worker's
`cache_max_mb`. The Kubernetes executor has no persistent caches: every execution gets empty cache
directories.

## Commands

```bash
aheadloop cache status                      # every layer: counts, bytes, bounds
aheadloop cache ls [--kind results|deps]    # result entries, or dependency cache instances
aheadloop cache prune --dry-run             # what retention would remove
aheadloop cache prune [--all-results] [--all-deps]
aheadloop verify --no-reuse                 # execute every check (in-flight sharing still applies)
aheadloop verify --fresh-caches             # empty dependency caches for this request's executions
aheadloop verify --no-cache                 # both
```

Pruning removes only Aheadloop-managed cache data under the daemon home. It never touches
workspaces, evidence or history, and never removes anything in use. `--all-results` removes result
entries; the evidence they pointed to stays.

## Limitations

- Result reuse rests on the developer's declaration that an opted-in check is deterministic for
  its identified inputs. Aheadloop enforces no network, no persistent caches and enforced declared
  inputs, but cannot detect clocks, randomness or reads of non-snapshot state inside the image.
- Executions receive a private copy of their inputs (no copy-on-write in standalone mode).
- `--fresh-caches` executions of checks with project caches are not shared with warm executions.
