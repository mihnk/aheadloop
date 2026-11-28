# Worker protocol and assignment fencing

Protocol `aheadloop.worker/v1`, implemented in `internal/protocol`, `internal/server/workerapi.go`,
`internal/server/pool.go` and `internal/worker`.

HTTPS (TLS 1.3, mutual authentication), JSON bodies, standard library only. Workers initiate
every connection: a worker needs outbound access to the server URL and exposes no endpoint. Every
call is authenticated with the worker's credential (role `worker`; other roles get 403).

## Assignments and fencing

An attempt is the engine's execution of one check identity. In distributed mode an attempt is
carried out by one **assignment** with a unique id and a **generation** (1, 2, ...). Each
generation is one worker's lease on the work. The fencing token is (assignment id, generation,
worker instance): every assignment call presents it, and anything else is rejected (409 `stale`)
without changing state.

Delivery is at-least-once with fencing, not exactly-once execution. A check may physically run
more than once (for example on a partitioned worker and on its replacement). At most one
generation's result is accepted, and only a validated, current generation becomes evidence.

```
 (reserve)
 ---------> queued --> assigned --> accepted --> running --> completed | failed | cancelled | superseded
              ^           |             |            |        interrupted | lost
              |           +--- lost ----+--- lost ---+
              +------------ reassign (generation + 1, retry-eligible only) <-- lost
```

| From | To | When |
| --- | --- | --- |
| — | queued | the engine scheduled the attempt; a worker slot is reserved |
| queued | assigned | inputs computed; offered to the reserved worker |
| assigned | accepted | the worker acknowledged within `ack_seconds` |
| assigned | lost | no acknowledgement in time |
| accepted | running | the worker started the execution |
| accepted, running | lost | lease expired; worker restarted (new instance), left, or stopped on its own; credential revoked |
| accepted, running | completed | a validated result with a verdict (passed, failed, timed out) |
| accepted, running | failed | a validated result without a verdict (error), or a result that failed validation |
| any active | cancelled, superseded | the engine cancelled the attempt |
| any active | interrupted | server shutdown or restart; no compatible worker for a reassignment within the check's timeout |
| lost | queued | reassignment of a retry-eligible check, at most `max_retries` times (default 2) |

Any other transition is ignored (out-of-order or duplicate reports). Every transition is persisted
with its generation, worker, time and reason (the last 64 per assignment).

**Retry eligibility.** A lost generation is reassigned only for checks that opt in with
`"retry": "lost"` and have no network access, no persistent writable cache and no credential-like
environment (`config.Resolved.RetryProblems`; an opt-in that violates them is a configuration
error). Otherwise the attempt ends `interrupted` and the gate cannot pass.

## Failure handling

| Event | Outcome |
| --- | --- |
| duplicate delivery | acquire returns the unaccepted generation again; the worker ignores generations it already holds |
| duplicate result | identical payload: `duplicate` (200); different payload: 409 `conflict`; the first accepted result stays |
| delayed, stale or unrelated result | 409 `stale`; counted per worker; event `assignment.stale_result`; never evidence |
| worker crash | lease expires -> lost -> reassigned if eligible |
| graceful worker stop | `leave`: held generations are lost immediately |
| worker restart | the new instance's registration makes the old instance's generations lost |
| network partition | server: lease expiry -> lost. Worker: after a whole lease without contact it stops its executions and discards their results; if it reconnects first, the heartbeat tells it to release the stale generation |
| lease or acknowledgement expired on a worker | the worker takes no new generation until heard from again, so a partitioned worker never receives its own lost generation back |
| server restart | requests interrupted; generations fenced; new epoch; workers re-register |
| cancellation race | a result accepted before the cancellation stands; after it the generation is terminal and the result is stale; a worker that does not acknowledge a cancellation within 15 s is ended anyway |
| result not yet durable | the server answers `503 not_recorded` until the engine's record is durable; the worker keeps the result and retries (a duplicate) |

An `interrupted` or `cancelled` outcome is never a verdict. An errored outcome, including a result
that failed validation, skips dependants. Evidence records the worker, assignment and generation
inside its seal.

## Endpoints

| Call | Purpose |
| --- | --- |
| `POST /v2/worker/register` | start a worker instance: protocols offered, version, instance id, capabilities, locality summary. The server answers with the common protocol or 426 `unsupported`. |
| `POST /v2/worker/heartbeat` | capabilities, health and held generations; renews leases. The answer lists generations to `cancel` and to `release`, and `reregister` after a server restart. |
| `POST /v2/worker/acquire` | long poll (up to 20 s) for work, including image-resolution jobs; unaccepted generations are returned again |
| `POST /v2/worker/leave` | graceful shutdown |
| `POST /v2/assignments/{id}/accept` | acknowledge a generation within `ack_seconds` |
| `GET /v2/assignments/{id}/inputs` | snapshot entries in scope and consumed artifacts' verified manifests |
| `GET /v2/assignments/{id}/objects/{digest}` | download one input object |
| `POST /v2/assignments/{id}/status` | `running`; the answer carries `cancel` |
| `POST /v2/assignments/{id}/log?offset=` | raw log chunk (up to 256 KiB), idempotent by offset |
| `POST /v2/assignments/{id}/missing`, `PUT /v2/assignments/{id}/objects/{digest}` | upload outputs while running |
| `POST /v2/assignments/{id}/result` | structured result: outcome, exit code, timings, outputs, observed environment, log size |
| `POST /v2/resolve/{id}` | answer an image-resolution job |

Every assignment call except `result` renews the lease. The fence travels as query parameters
(`generation`, `instance`) or body fields.

## Server-side validation (`validateResult`)

Before a result becomes evidence the server checks the fence, the worker identity and instance,
that the observed environment equals the identified class, every output's manifest and objects
against uploaded content, kinds and sizes, image archives against the claimed identity, and log
completeness. Never accept a result without the fence and this validation.

## Bounds and timeouts

| | Value |
| --- | --- |
| JSON body | 8 MiB, unknown fields rejected |
| Log | 256 KiB per chunk; the check's log limit in total (default 8 MiB) |
| Missing-object list | 50,000 digests per call |
| Uploads | `max_upload_mb` (64) per workspace object, `max_output_mb` (4096) per output object |
| Heartbeat / lease / ack | 3 s / 15 s / 10 s (`server.json`) |
| Long poll | 20 s server side, 40 s client timeout |
| Worker retries | register and acquire: exponential backoff 1 s to 15 s; result: retried while the lease may hold, stopped by any definite answer |

## Versioning

The worker offers a list of protocols and the server picks one it supports (currently only v1). An
incompatible worker is refused at registration, never assigned work, and the refusal is recorded
(`worker.rejected`). Clients send `Aheadloop-Client: aheadloop.client/v1` and get 426 for an
unknown version. Responses carry `Aheadloop-Server` (version and protocols). `aheadloop remote
status` shows both sides.

## Tests

`internal/server/failure_test.go` (fencing, duplicates, unrelated results, lease expiry,
reassignment, crash, cancellation, server restart, mixed versions), `internal/server/transfer_test.go`,
`internal/server/durable_test.go`, `test/e2e/distributed_test.go` (real processes and Docker,
including a worker paused with SIGSTOP). New lifecycle or authorization logic needs fail-closed
tests for stale, duplicate, unauthorized and cross-project cases.
