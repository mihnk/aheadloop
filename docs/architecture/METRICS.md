# Prometheus metrics

Implemented in `internal/metrics` (standard library) and `internal/server/metrics.go`. The central server
serves them on its ops listener (`ops_listen`; Helm: port 9090) at `GET /metrics`, Prometheus text format 0.0.4.
The standalone daemon does not serve metrics.

## Access

- `/metrics` requires `Authorization: Bearer <token>`; the token is read from `metrics_token_file` (Helm:
  `metrics.tokenSecret`, key `token`, ≥ 16 characters). Without a token file the endpoint is disabled (404). Wrong
  or missing token: 401.
- `/healthz` and `/readyz` on the same listener carry no data and need no token (kubelet probes).
- The ops port is a separate plain-HTTP listener: no API, no content, no administration. The chart's NetworkPolicy
  admits it only from `metrics.scrapers` (probes from the kubelet are not subject to NetworkPolicy).
- Prometheus Operator (optional): `metrics.serviceMonitor.enabled=true` renders a ServiceMonitor that reads the
  bearer token from the same Secret. Plain Prometheus: `authorization: {credentials_file: …}` in the scrape config.

## Cardinality

Label values come only from closed sets (outcomes, states, scope kinds, wait kinds) or configured names (workers).
Never session, request, attempt, artifact, digest or agent identifiers.

## Metrics

| Metric | Type | Labels | Meaning |
| --- | --- | --- | --- |
| `aheadloop_build_info` | gauge | version, role | 1 |
| `aheadloop_process_heap_bytes`, `_memory_bytes`, `_goroutines` | gauge | — | server process (Go runtime) |
| `aheadloop_sessions_active` | gauge | — | active sessions |
| `aheadloop_requests_pending` | gauge | — | active verification requests |
| `aheadloop_checks_queued` | gauge | held_by = none, quota, capacity | executions waiting to start; `capacity` is the demand signal for scaling, `quota` is governance (scaling does not help) |
| `aheadloop_executions_active` | gauge | — | executions running |
| `aheadloop_execution_duration_seconds` | histogram | outcome | measured execution time |
| `aheadloop_queue_wait_seconds` | histogram | — | enqueue to start (assignment latency on the server side) |
| `aheadloop_agent_blocked_seconds_total` | counter | kind = declared, integration | explicit agent wait time |
| `aheadloop_results_reused_total` | counter | — | checks satisfied by result reuse (not executions) |
| `aheadloop_admission_rejections_total` | counter | reason = `<dimension>,<scope kind>` | governance refusals (sessions, pending, rate, storage, results-evicted, ...) |
| `aheadloop_cas_bytes`, `_objects`, `_reserved_bytes`, `_limit_bytes` | gauge | — | physical object store |
| `aheadloop_wal_commit_seconds` | histogram | — | journal batch write + fsync |
| `aheadloop_wal_transactions_total` | counter | — | committed transactions |
| `aheadloop_wal_pending_bytes` | gauge | — | committed, not yet checkpointed |
| `aheadloop_wal_checkpoint_failures_total` | counter | — | failed journal checkpoints |
| `aheadloop_wal_checkpoint_failing` | gauge | — | consecutive failed checkpoints (fail-stop after 20) |
| `aheadloop_audit_write_failures_total` | counter | — | audit records that could not be written (also an `audit.failed` event) |
| `aheadloop_storage_failed` | gauge | — | 1 when the store refused changes (fail-stop) |
| `aheadloop_workers` | gauge | state | registered workers |
| `aheadloop_worker_slots`, `_reserved_slots`, `_reserved_cpus`, `_reserved_memory_bytes` | gauge | worker | capacity and reservations |
| `aheadloop_kubernetes_workloads` | gauge | worker, state = pending, unschedulable, starting, running, collecting, finished | Jobs as read from the Kubernetes API by the executor |
| `aheadloop_kubernetes_withheld_slots` | gauge | worker | slots withheld because Kubernetes is not starting Jobs |
| `aheadloop_kubernetes_jobs_created_total`, `_api_errors_total` | counter | worker | executor counters (reset when the executor restarts) |

BuildKit activity: build Jobs appear in `aheadloop_kubernetes_workloads` of the executor that runs builds and in
`aheadloop_execution_duration_seconds`. Measured latency distributions of the executor (create, schedule, start,
cleanup, admission wait) are in its status (console, `aheadloop worker list --json`), not in Prometheus histograms.

## Alerting recommendations (not shipped as rules)

| Alert | Expression (example) | Why |
| --- | --- | --- |
| storage failure | `aheadloop_storage_failed == 1` | the server fail-stopped; restart and volume |
| journal slow | `histogram_quantile(0.99, rate(aheadloop_wal_commit_seconds_bucket[5m])) > 0.25` | slow volume, every acknowledgment waits for it |
| object store near limit | `aheadloop_cas_bytes / aheadloop_cas_limit_bytes > 0.9` | uploads will be refused |
| capacity demand | `aheadloop_checks_queued{held_by="capacity"} > 0` for 10m | add executors, slots or nodes |
| Kubernetes not starting Jobs | `aheadloop_kubernetes_withheld_slots > 0` for 10m, or `aheadloop_kubernetes_workloads{state="unschedulable"} > 0` | cluster capacity, quotas, taints |
| API errors | `rate(aheadloop_kubernetes_api_errors_total[5m]) > 0.1` | API server or RBAC problem |
| no healthy worker | `sum(aheadloop_workers{state="healthy"}) == 0` | nothing can execute |
| agents waiting | `rate(aheadloop_agent_blocked_seconds_total[15m])` above your baseline | verification latency felt by agents |
