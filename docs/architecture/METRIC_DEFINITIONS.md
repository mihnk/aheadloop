# Metric definitions

Every number the live console shows, what it means, and what it does **not** mean. All values
are computed by the daemon (`engine.Analytics`, `GET /v1/analytics`) from records it retains
(retention 7 days by default, at most 5,000 requests, 500 snapshots). Nothing is estimated;
values that cannot be measured are listed as unavailable.

Rules:

- **Unknown is not zero.** A distribution with no samples has `count: 0` and `null` percentiles;
  the UI shows "—" with an "n/a" mark and the reason.
- Missing measurements are never shown as successful ones.
- Running verification does not mean an agent is blocked.
- A deduplicated execution is not a proven saving.

## Counts

| Metric | Definition | Not |
| --- | --- | --- |
| Verification requests | Retained requests, by state (`active`, `completed`, `cancelled`, `superseded`, `interrupted`), by result (`passed`, `failed`, `incomplete`: required checks only) and by trigger (`manual`, `change`, `boundary`). | Tasks. A request is one snapshot verified with one policy revision. |
| Superseded requests | Requests ended because the same session submitted a newer snapshot while nobody was blocked on them. | Failures. |
| Executions | Retained attempts (physical check executions): finished, cancelled, interrupted, running, queued. | Requests or checks; one execution can serve several requests. |
| Shared in flight (deduplicated) | Check results a request received by joining an execution that was already queued or running for another request with the identical input identity (cacheable checks only). | A cost saving. The second request did not run that execution, but what it would have cost is unknown. Completed results are never reused to skip an execution. |
| Completed checks | Check results in requests that reached an outcome. `failed` = `failed` + `timed_out`; "without verdict" = `error`, `cancelled`, `interrupted`, `skipped`. Superseded counted separately. | |
| Sessions | Retained sessions by provider (`claude-code`, `codex`, `manual`) and by blocking instrumentation. | People. A session is one agent run in one workspace. |

## Durations

All in milliseconds; p50 / p90 / max are nearest-rank over the retained samples.

| Metric | Start → end | Samples |
| --- | --- | --- |
| Time to first feedback | request created → first required check that failed, or the moment the request completed with all required checks passed | requests with a required verdict (incomplete, superseded, cancelled, interrupted requests have none) |
| Queue latency | execution enqueued → started | started executions |
| Execution duration | container start → finish, from the executor result | executions with a verdict (`passed`, `failed`, `timed_out`) |

## Blocked time

| Metric | Definition | Not |
| --- | --- | --- |
| Declared waits | Sum of waits clients declared: `aheadloop wait`, synchronous `aheadloop verify`. | All blocked time. |
| Integration-observed waits | Sum of waits an agent integration observed (completion-boundary waits in the Stop hook), only for sessions with `blocking_instrumentation = integration`. Shown as "—" for sessions without an integration. | Time the agent idled or polled outside those waits: unknown. |
| Blocked now | A session has an open declared or integration-observed wait. | "Idle" or "developing": without a wait the console says "no verification activity", never what the agent is doing. |

## Gates and completion

| Metric | Definition |
| --- | --- |
| Completion boundaries | For each session, the latest completion boundary (`session.completion`): gate `passed` / `failed` / `pending` / `unknown` / `not_evaluated`, decision `allow` / `block`, mode. A session is **verified** only if its latest completion gate passed; ending without one, or with any other state, is "unverified". |
| Gate evaluations | `gate.evaluated` events by state within the retained event window (5,000 events). Quiet evaluations by observers (the web UI) are not counted. |
| Gate now (session view) | A read-only evaluation of the approved required checks for the session's workspace as it is at that moment. |

## Occupancy and scheduling

| Metric | Definition |
| --- | --- |
| Worker occupancy now | running executions / `--max-parallel` (local container slots, not machines). |
| Execution time in the last hour | Sum of the overlap of every execution with the last hour (measured). Not divided into a percentage because `--max-parallel` may have changed in that hour. |
| Recorded scheduling decisions | One per started execution since the daemon started: basis (`only_candidate`, `aged`, `agent_waiting`, `fair_share`, `fifo`), runnable candidates, items held back by a project limit, queue time. Also stored in the `verification.started` event (`basis`). |

## Caches and incremental verification

Counted over the retained requests (one sample per check of a request), from what the engine recorded
when the check was decided. Definitions: [CACHE_ARCHITECTURE.md](CACHE_ARCHITECTURE.md).

| Metric | Definition | Not |
| --- | --- | --- |
| Result-cache lookups | Lookups of reuse-eligible checks: hits + misses + rejected. Bypassed (`--no-reuse`), ineligible and `reuse: none` checks are counted separately and are not lookups. | |
| Reused results (hits) | Check results satisfied by a stored passed result with the identical identity, without an execution ("work not executed"). | Saved time or cost: what the execution would have taken now is unknown. The origin execution's duration is shown as provenance only. |
| Misses, miss reasons | Eligible lookups without an applicable result: "no stored result", "invalidated (inputs changed)" (an earlier stored result of the same check has another identity), "last execution did not pass", "stored result rejected" (failed validation). | Failures. |
| Invalidations | Misses where the check's newest stored result has a different identity; `changed` names the components (source inputs, check definition, policy revision, image, platform, execution environment, dependency X). | |
| Reuse rate | hits / lookups; `null` (shown "—") without eligible lookups. | A rate over all checks: ineligible and non-cacheable checks are outside it. |
| Check results by source | Terminal check results by disposition: `executed` (an execution was started for the request), `shared` (joined an identical running execution), `reused`. | |
| Executions | Physical executions (attempt records), as before. Reuse never creates an attempt. | |
| Inputs unchanged / changed | Checks whose identity equals / differs from the same check in the session's previous request. | Whether the check executed (see dispositions). |
| Incremental requests | Requests with at least one declared-input check. | |
| Lookup overhead | Measured time of each eligible lookup on the engine loop, including validation of the stored result, in µs (p50/p90/max). | End-to-end request latency. |
| Snapshot capture overhead | Measured duration of each request's snapshot capture (hashing, copying new content into the object store), ms; plus the bytes of content newly stored. | |
| Cache storage | Measured on demand (`aheadloop cache status`, prune, the console's cache view; time shown): object store objects/bytes, snapshots, result entries and hits, dependency cache instances and bytes, configured bounds. | Continuous measurement. |

## Artifacts and builds

| Metric | Definition | Not |
| --- | --- | --- |
| Artifacts | Retained artifact records and their logical size (sum of artifact sizes); their content is deduplicated inside the object store, whose bytes are the disk usage. | Evidence that anything passed. |
| Image build duration | The build check's execution duration (container builds are always executed). | Aheadloop reuse: BuildKit's layer cache makes warm builds fast; that is the builder's caching. |
| Degraded cache mounts | Executions that ran with an empty cache because project caches were above the hard limit (`mounts[].degraded`). | |

## Unavailable (by design)

| Metric | Why |
| --- | --- |
| Avoided compute cost | Not known what an execution would have cost elsewhere. |
| Avoided execution time | A reused result did not run, so its duration now is unknown. |
| Verified task throughput | Agent task boundaries are not recorded; requests and sessions are not tasks. |
| Human productivity | Agent durations say nothing about developer time. |
| Total blocked time | Only declared and integration-observed waits are measured. |
| Baseline comparison | No pre-adoption baseline exists. |
