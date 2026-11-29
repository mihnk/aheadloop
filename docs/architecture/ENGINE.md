# Verification engine

One Go binary, `aheadloop`, is the CLI, the local daemon, the central server, the worker and the
Kubernetes executor. There is one verification engine (`internal/engine`). The daemon runs it
with a local Docker runner; the server runs the same engine with a remote runner that places
work on workers. Standard library first; `go.mod` has no `require` entries.

## Packages

```
cmd/aheadloop/            CLI entry points for every role
internal/config/          aheadloop.json: parse, validate, resolve defaults, templates, migration
internal/policy/          immutable policy revisions, approval records, weakening detection
internal/snapshot/        workspace selection, content identity, snapshot store, declared inputs
internal/cas/             content-addressed object store (SHA-256, verified reads, os.Root)
internal/evidence/        outcomes, verification identity, sealed evidence records
internal/gate/            fail-closed gate evaluation
internal/scheduler/       queue-ordering policies (pure functions)
internal/engine/          coordinator: sessions, requests, attempts, dependencies, dedup,
                          supersession, waits, reuse, artifacts, gates, governance, recovery
internal/executor/        execution backend boundary
internal/executor/docker/ Docker executor (docker CLI, BuildKit builds)
internal/executor/kube/   Kubernetes executor backend (Jobs)
internal/kube/            narrow Kubernetes API client
internal/artifact/        artifact publication and materialization
internal/imagearchive/    verification of container image archives
internal/storage/         durable state: write-ahead journal and record files
internal/events/          JSONL event log with rotation and an in-memory window
internal/feedback/        aheadloop.feedback/v1
internal/integrations/    agent hook adapters and project-local installers
internal/gitsource/       binding a snapshot to a Git commit (CI)
internal/api/             daemon protocol types and client
internal/daemon/          daemon lock, socket, routes, lifecycle
internal/server/          central server: API, worker pool, transfer, organization, metrics
internal/worker/          remote worker: acquire, materialize, execute, report
internal/remote/          client side of remote mode
internal/protocol/        distributed wire types
internal/pki/             private CA, credential registry
internal/metrics/         Prometheus text format
internal/webui/           read-only browser adapter (aheadloop ui)
internal/ids/             prefixed random identifiers
test/e2e/                 real binary, real Docker (and opt-in Kubernetes) tests with an independent oracle
```

All session, request, attempt and evidence state is owned by one goroutine, the engine loop.
That is why it lives in one package: splitting it would add interfaces without adding isolation.
I/O (snapshot capture, image resolution, disk writes, executions) happens outside the loop.

## Entities

| Entity | Identifier | Notes |
| --- | --- | --- |
| Session | `sess_<24 hex>` | `active` -> `ended`. Ending a session never changes evidence or gates. |
| Snapshot | SHA-256 manifest hash | immutable, content-addressed workspace capture |
| Verification request | `req_<24 hex>` | one snapshot x a set of checks (dependencies added); `active` -> `completed`, `cancelled`, `superseded` or `interrupted` |
| Execution attempt | `att_<24 hex>` | one execution of one check identity; `queued` -> `running` -> `finished`, `cancelled` or `interrupted`; a list of consumer requests |
| Evidence | `ev_<24 hex>` | immutable record of an attempt that ran, sealed with `record_digest` |
| Policy revision | `pol_<24 hex>` | immutable approved configuration |
| Project record | `prj_<24 hex>` | approved revision and approval history |

A completed request's `result` covers required checks: `passed`, `failed` (a required check
failed or timed out) or `incomplete` (a required check ended without a verdict).

Per-request check states: `waiting` (dependencies), `queued`, `running`, then `passed`, `failed`,
`timed_out`, `error`, `cancelled`, `skipped`, `superseded` or `interrupted`. Only `passed`,
`failed` and `timed_out` are verdicts. Execution status and result validity are kept separate:
applicability is computed by the gate ([VERIFICATION_IDENTITY](VERIFICATION_IDENTITY.md)).

## Request flow

1. `aheadloop verify` submits `POST /v1/requests {session, checks}`.
2. Outside the loop: capture the workspace into the snapshot store, resolve each image to its
   content ID, compare the workspace configuration with the approved policy.
3. On the loop: create the request; supersede the session's earlier active requests that nobody
   is waiting on; for each check compute its identity, then wait for dependencies, reuse an
   eligible stored result, join an identical in-flight execution, or enqueue a new attempt.
4. Dispatch: filter attempts by project concurrency, exclusive cache availability, quotas and (in
   remote mode) whether a compatible worker has capacity; then pick with the scheduler.
5. Runner: materialize a private copy of the inputs, execute, remove the copy, post the result.
6. On completion: seal and persist evidence, update every consumer request, publish artifacts,
   advance or skip dependants, complete requests, release waiters, dispatch again.

Nothing derived from a loop step leaves the engine before that step is durable: events, replies,
execution starts and result acknowledgements wait for the journal commit ([PERSISTENCE](PERSISTENCE.md)).

## Scheduling

The policy is agent-aware fair share (`scheduler.AgentAware`):

- Fair share: team (weighted, in remote mode), then developer, then FIFO. Service is charged in
  expected milliseconds (an EWMA of observed durations per project and check, 10 s prior) and
  corrected with the measured duration on completion.
- Work an agent is explicitly blocked on (a declared or integration wait) is preferred while its
  team is within the fairness band (slack 0.25); among blocked work, the least remaining expected
  work first.
- Starvation guard: an item queued longer than 60 s runs first, at most once per 60 s per team.
- A check is runnable only after all its dependencies passed in the same request.
- Bounds: `--max-parallel` globally, `concurrency.max_parallel` per project, `--max-queue` for the
  queue (admission returns `queue_full`).

Scheduling decisions are recorded with their reason (`GET /v1/scheduler`).

## Deduplication, supersession, cancellation

- **In-flight sharing** applies to checks with `reuse` other than `none` and an identical
  identity while an attempt is queued or running. The joining request becomes a consumer of the
  existing attempt.
- **Consumers.** Cancelling or superseding one request removes that consumer only. An attempt is
  stopped only when no consumer remains.
- **Supersession.** A new request in a session supersedes the session's earlier active requests,
  except requests someone is actively waiting on (`declared` or `integration` waits; `background`
  waits protect nothing). Attempts the superseded requests leave without consumers are stopped
  only after the new request is planned, so an attempt with an identity the new request needs
  (for example an explicit `verify` of content a change already submitted) is joined and keeps
  running instead of being cancelled and restarted.
- **Disconnects.** A client disconnect or wait timeout ends the wait, never the request. Requests
  end through `cancel`, supersession, `session end --cancel-pending` or shutdown.

## Waits and blocked time

Waits have a kind: `declared` (`aheadloop wait`, synchronous `verify`), `integration` (the
completion boundary) and `background` (hook watchers). Only the first two are recorded as blocked
time, per session, between `agent.wait.started` and `agent.wait.ended`. Blocked time is never
inferred from execution duration; time an agent spends blocked outside these waits is not
measured and is reported as unavailable, not zero.

## Engineering rules for engine changes

Address races, deadlocks and goroutine leaks; bounded queues and backpressure; cancellation
propagation; duplicate and out-of-order events; worker and partial failures; starvation; and
invalid evidence or incorrect gate acceptance. New gate, evidence, reuse or authorization logic
needs fail-closed tests. A passed gate that the independent oracle in `test/e2e` rejects is a
release-blocking defect.
