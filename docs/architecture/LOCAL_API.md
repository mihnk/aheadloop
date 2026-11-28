# Local API, version 1

The daemon serves HTTP/1.1 with JSON bodies on a Unix domain socket only,
`$AHEADLOOP_HOME/run/aheadloop.sock` (0600, in a 0700 directory). It has no TCP listener. This is
the contract for the CLI, the agent hooks and the browser adapter (`aheadloop ui`), which exposes
a separate read-only API ([WEB_ADAPTER](WEB_ADAPTER.md)). The central server serves the same `/v1`
endpoints over mutual TLS, each with an authorization rule
([DISTRIBUTED_SECURITY](DISTRIBUTED_SECURITY.md)). Types: `internal/api`, `internal/engine/types.go`.

## Conventions

- Every response carries `Aheadloop-API: 1`; `GET /v1/status` returns `"api": 1`.
- Requests use `Content-Type: application/json`; bodies are limited to 1 MiB; unknown fields are
  rejected (400 `invalid`).
- Errors are `{"code": "<code>", "error": "<message>"}`:

| HTTP | code | Meaning | CLI exit |
| --- | --- | --- | --- |
| 400 | `invalid` | bad input, invalid configuration, missing workspace | 2 |
| 404 | `not_found` | unknown id | 2 |
| 409 | `policy_not_approved` | the project has no approved policy | 8 |
| 409 | `session_ended` | the session has ended | 7 |
| 429 | `queue_full` | execution queue full, or storage backlog | 7 |
| 429 | `limit` | session or active-request limit, or a quota | 7 |
| 503 | `stopping` | shutting down or draining | 7 |
| 422 | `source_rejected` | a CI snapshot is not exactly the claimed commit | 10 |
| 500 | `internal` | unexpected error | 5 |

- Ids: `sess_`, `req_`, `att_`, `ev_`, `pol_`, `prj_`, `art_` plus 24 hex digits. Snapshot ids are
  SHA-256 hex. Times are RFC 3339 UTC.
- Long-poll endpoints (`wait`, `gate` with `wait`, `watch`, `boundary`) take `timeout_seconds`.
  Closing the connection ends the wait and never cancels work.
- Stability: **stable** (field meaning will not change within v1; fields may be added),
  **provisional** (may change in a minor release), **internal** (hooks only, no compatibility
  promise). Clients must ignore unknown fields.

## Daemon and sessions

| Method and path | Body or query | Response | Stability |
| --- | --- | --- | --- |
| `GET /v1/status` | | version, api, pid, counters, limits, `draining` | stable |
| `POST /v1/shutdown` | `{"drain_seconds"?}` | 202 | stable |
| `POST /v1/sessions` | `{"workspace","agent","developer"?,"team"?}` | 201 `Session` | stable |
| `GET /v1/sessions` | `?state=&provider=&offset=&limit=` | `[Session]`, newest first | stable |
| `GET /v1/sessions/{id}` | | `Session` | stable |
| `POST /v1/sessions/{id}/end` | `{"cancel_pending"?}` | `Session` | stable |

`Session`: identity (`id`, `project_id`, `workspace`, `agent`, `developer`, `team`), state
(`state`, `created_at`, `ended_at`, `last_request`, `completion`), integration (`provider`,
`provider_session`, `children[]`), blocking (`blocking_instrumentation`, `blocked_ms`,
`blocked_declared_ms`, `blocked_integration_ms`), remote fields (`remote`, `client`,
`reported_snapshot`).

## Requests

| Method and path | Body or query | Response | Stability |
| --- | --- | --- | --- |
| `POST /v1/requests` | `{"session","checks"?,"trigger"?,"no_reuse"?,"fresh_caches"?,"idempotency_key"?}` | 201 `Request` (snapshot captured) | stable; reuse fields provisional |
| `GET /v1/requests` | `?session=&state=&offset=&limit=` | `[Request]`, newest first | stable |
| `GET /v1/requests/{id}` | | `Request` | stable |
| `POST /v1/requests/{id}/wait` | `{"checks"?,"all"?,"kind"?,"correlation"?,"timeout_seconds"?}` | `{"request","released","kind","waited_ms"}` | stable |
| `POST /v1/requests/{id}/cancel` | | `Request` | stable |
| `GET /v1/requests/{id}/logs` | `?check=&tail_bytes=` | `text/plain` | stable |

`Request`: identity (`id`, `session_id`, `project_id`, `snapshot`, sizes), policy
(`policy_revision`, `config_digest`, `observed_config_digest`, `policy_mismatch`,
`policy_changes[]`), lifecycle (`trigger`, for example `manual`, `change` or `boundary`; `state`;
`result` for required checks; `optional_failed[]`; `superseded_by`; times), `no_reuse`,
`fresh_caches`, `checks[]`.

A check state carries `check`, `required`, `depends_on`, `status`, `identity`, `image`,
`image_id`, `attempt_id`, `exit_code`, `reason`, `tail`, `evidence_id` and times, plus
(provisional) `reuse`, `check_digest`, `inputs` (identity components), `disposition` (`executed`,
`shared`, `reused`), `cache` (`status`, `reason`, `changed[]`, `origin` of a reused result),
`change` (versus the session's previous request), `mounts[]` (cache uses, `degraded`), `kind`,
`outputs[]`, `consumes[]`, and in remote mode `worker`, `assignment`, `generation`, `scheduling`,
`placement`. For a reused check, `attempt_id` names the origin execution; no execution was created.

Waits cover the required checks by default (every check if none is required); `all` adds optional
ones; `checks` names a set. `released` is `complete`, `failure`, `request_ended`, `timeout` or
`disconnected`. `kind`: `declared` (default; counts as blocked time and protects from
supersession), `integration`, or `background` (counts nothing, protects nothing).

## Gates, feedback, policy

| Method and path | Body | Response | Stability |
| --- | --- | --- | --- |
| `POST /v1/gate` | `{"session","snapshot"?,"request"?,"wait"?,"quiet"?,"observe"?,"timeout_seconds"?}` | `GateResult` | stable; `observe` provisional |
| `POST /v1/feedback` | `{"session","request"?,"gate"?}` | `aheadloop.feedback/v1` ([AGENT_FEEDBACK_PROTOCOL](AGENT_FEEDBACK_PROTOCOL.md)) | stable |
| `POST /v1/policy` | `{"workspace"}` | `PolicyStatus` | provisional |
| `POST /v1/policy/approve` | `{"workspace","expect_digest"?,"allow_weakening"?,"actor"?,"source"?,"note"?,"only_if_unset"?}` | `ApproveResult` | provisional |

- `GateResult`: `state`, `snapshot`, `verdicts[]` (`check`, `status`, `outcome`, `evidence`,
  `reason`, `request`, `applied`: `executed` or `reused`, `origin_attempt`), `session`, `mode`
  (`workspace`, `snapshot`, `request`, or `observed` for console observations), `request`,
  `policy_revision`, `config_digest`, `policy_mismatch`, `problems[]`, `advisory`.
- `request` evaluates the gate for one request (its snapshot, its own request-scoped results).
  `quiet` emits no `gate.evaluated` event. `observe` returns a stat-validated, non-authoritative
  identification of the workspace, labelled as such. A gate never starts verification.
- `PolicyStatus`: `project_id`, `workspace`, `approved`, `approved_digest`, `observed`,
  `observed_digest`, `observed_error`, `matches`, `diff` (`changes[]`, `weakening[]`), `history[]`,
  `approved_raw`.

## Observability, caches, artifacts

| Method and path | Response | Stability |
| --- | --- | --- |
| `GET /v1/projects`, `GET /v1/projects/{id}` | project summaries; approved revision, checks, history, revisions | provisional |
| `GET /v1/scheduler` | capacity, queue, running executions, dependency waits, waiters, latest decisions | provisional |
| `GET /v1/analytics` | measured analytics (`?project=`, `?team=` in remote mode) | provisional |
| `GET /v1/session-items` | sessions with blocked state and latest request in one pass | provisional |
| `GET /v1/cache`, `GET /v1/cache/results`, `POST /v1/cache/prune` | storage of every cache layer; result entries; prune (`dry_run`, `all_results`, `all_dependencies`) | provisional |
| `GET /v1/artifacts`, `GET /v1/artifacts/{id}` | artifact records; detail with entries (up to 200) and consumers | provisional |
| `POST /v1/artifacts/{id}/export`, `POST /v1/artifacts/prune` | export to a new absolute path (never overwrites); prune (`dry_run`) | provisional |

Analytics distinguish measured, estimated and unavailable values; blocked time outside declared
and integration waits is reported as unavailable, never zero.

## Remote mode additions

`StartSessionInput` and attach gain `project`; `SubmitInput` gains `snapshot` (registered by the
client); policy inputs gain `config` (the reviewed bytes). Additional endpoints: `GET /v1/whoami`
(identity, role, projects, permissions, expiry, server version, protocols, epoch), `GET
/v1/workers`, `GET /v1/workers/{id}`, `POST /v1/workers/{id}/drain|disable|enable`, `GET
/v1/assignments`, and the organization endpoints (`/v1/org`, teams, projects, identities, quotas,
pools, `/v1/audit`). Transfer and worker endpoints are under `/v2`
([DISTRIBUTED_ARCHITECTURE](DISTRIBUTED_ARCHITECTURE.md#content-transfer),
[WORKER_PROTOCOL](WORKER_PROTOCOL.md)).

## Agent integrations (internal)

| Method and path | Body | Response |
| --- | --- | --- |
| `POST /v1/integrations/attach` | `{"provider","provider_session","workspace","source"?,"developer"?,"team"?}` | `{"session","created","resumed","policy_approved","policy_revision"}` |
| `POST /v1/integrations/find` | `{"provider","provider_session","workspace"}` | `Session` or 404 |
| `POST /v1/integrations/change` | `{"session","source"?,"dedup"?}` | 202 `{"token","duplicate","pending"}` |
| `POST /v1/integrations/watch` | `{"session","token","timeout_seconds"?}` | `{"status","request"?,"error"?}` |
| `POST /v1/integrations/boundary` | `{"session","timeout_seconds"?,"max_blocks"?,"block","correlation"?}` | `{"decision","why","gate","request","feedback","waited_ms"}` |
| `POST /v1/integrations/child` | `{"session","agent_id","agent_type"?,"event":"start\|stop"}` | `{}` |

Watch statuses: `superseded`, `failed`, `passed`, `incomplete`, `already_reported`, `timeout`,
`session_ended`, `daemon_stopping`, `error`.

## Events

`GET /v1/events?session=&request=&type=&limit=` returns the newest matching events (default 200,
maximum 5,000), oldest first. `type` matches an exact type or a prefix (`type=agent`).

Cursor mode: `GET /v1/events?after=<seq>&limit=...` returns `{"events":[...],"next":<seq>,"gap":bool}`
with events whose `seq > after`. Pass `next` as the next `after`. `gap: true` means events after
the cursor were already evicted from the retained window (the newest 5,000, reloaded from disk at
start).

Event fields: `seq` (stable and monotonic across restarts), `time`, `type`; correlation (`project`,
`session`, `agent`, `developer`, `team`, `request`, `attempt`, `check`, `snapshot`); `data`
(identifiers, outcomes and timings only, never check output). Clients deduplicate by `seq`.
