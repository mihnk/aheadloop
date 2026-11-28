# Architecture

Design documents for contributors. They describe current behaviour and the invariants code changes
must keep. User-facing guides are one level up in [docs/](../).

| Document | Covers |
| --- | --- |
| [ENGINE](ENGINE.md) | packages, entities and states, request flow, scheduling, deduplication, supersession, waits |
| [EXECUTION_MODEL](EXECUTION_MODEL.md) | snapshot selection and safety, the Docker executor, outcome mapping |
| [DAEMON_LIFECYCLE](DAEMON_LIFECYCLE.md) | home layout, start, stop, crash recovery, retention |
| [VERIFICATION_IDENTITY](VERIFICATION_IDENTITY.md) | identity, environment classes, reuse eligibility, applicability, gate semantics |
| [POLICY_REVISIONS](POLICY_REVISIONS.md) | approved policies, weakening detection, who can approve |
| [CACHE_ARCHITECTURE](CACHE_ARCHITECTURE.md) | object store, result entries, dependency cache instances, storage admission, durability |
| [PERSISTENCE](PERSISTENCE.md) | write-ahead journal, durable acknowledgement, fail-stop, recovery, what crash tests prove |
| [DISTRIBUTED_ARCHITECTURE](DISTRIBUTED_ARCHITECTURE.md) | roles, one engine with a remote runner, content transfer, client sync, worker trees, placement |
| [WORKER_PROTOCOL](WORKER_PROTOCOL.md) | `aheadloop.worker/v1`, assignment states, fencing, failure handling, result validation |
| [DISTRIBUTED_SECURITY](DISTRIBUTED_SECURITY.md) | mTLS and the credential registry, roles, content access, trusted-worker model |
| [KUBERNETES_EXECUTOR](KUBERNETES_EXECUTOR.md) | Jobs, Pod trust separation, Pod security, RBAC, reconciliation, capacity |
| [METRICS](METRICS.md) | Prometheus metrics and access |
| [METRIC_DEFINITIONS](METRIC_DEFINITIONS.md) | what every console and analytics value means and does not mean |
| [LOCAL_API](LOCAL_API.md) | daemon API v1 |
| [WEB_ADAPTER](WEB_ADAPTER.md) | `aheadloop ui`, browser API, live updates, frontend structure |
| [AGENT_FEEDBACK_PROTOCOL](AGENT_FEEDBACK_PROTOCOL.md) | `aheadloop.feedback/v1` |
| [decisions/](decisions/README.md) | architecture decision records |

## Invariants

1. Execution status and result validity are separate ([ADR-0001](decisions/0001-separate-execution-result-evidence-applicability.md)).
2. A gate passes only with an applicable passed verdict for every required check under the
   identity recomputed for the target snapshot and approved policy. Everything else fails closed.
3. A result for an obsolete snapshot never satisfies the current gate.
4. Reuse is recorded separately from execution, references its evidence, and happens only for
   eligible checks through a validated hit. Caches are never evidence.
5. Agent-reported completion and session state are never gate inputs.
6. Shared work is cancelled only when no consumer still needs it.
7. A verdict is never overwritten by a later non-verdict for the same identity.
8. A published snapshot is immutable; its identity covers every non-excluded file, including
   untracked ones.
9. Nothing is acknowledged before it is durable.
10. A worker result becomes evidence only with a current fence and server-side validation.
11. Measured, estimated and unavailable values are always distinguishable.
