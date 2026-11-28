/**
 * The browser API contract `aheadloop.ui/v1` (served by `aheadloop ui`).
 * Field names follow the engine's JSON. These types describe what the Go
 * adapter sends (internal/webui); they are not a backend design.
 * See docs/architecture/WEB_ADAPTER.md.
 */

export type Iso = string;

export interface Envelope<T> {
  api: 'aheadloop.ui/v1';
  fetched_at: Iso;
  data: T;
  meta?: PageMeta | CursorMeta;
}

export interface PageMeta {
  total: number;
  limit: number;
  offset: number;
}

export interface CursorMeta {
  next: number;
  gap?: boolean;
}

export interface ApiErrorBody {
  error: { code: string; message: string };
}

/* ---------- system ---------- */

export interface DaemonStatus {
  version: string;
  api: number;
  pid: number;
  started_at: Iso;
  home: string;
  max_parallel: number;
  max_queue: number;
  running: number;
  queued: number;
  active_sessions: number;
  active_requests: number;
  draining?: boolean;
  limits: {
    max_active_sessions: number;
    max_active_requests: number;
    max_session_active_requests: number;
    max_snapshots: number;
    max_retained_requests: number;
  };
  scheduler_ns_per_decision: number;
  executor_error?: string;
}

export interface SystemView {
  ui: { version: string; api: number; started_at: Iso; mode: 'live' };
  daemon: { state: 'running' | 'not_running' | 'unreachable'; error?: string; status?: DaemonStatus };
  docker: { state: 'available' | 'unavailable'; version?: string; error?: string };
  host: { os: string; arch: string };
  binary: string;
  /** present in remote mode (the console reads the central server). */
  remote?: { server: string; state: 'connected' | 'unreachable' | 'refused'; error?: string; identity?: WhoAmI };
}

/* ---------- distributed operation ---------- */

export interface WhoAmI {
  name: string;
  role: 'admin' | 'developer' | 'observer' | 'worker';
  projects?: string[];
  permissions?: string[];
  not_after: Iso;
  server_version: string;
  protocols: string[];
  epoch: string;
}

export interface EnvironmentId {
  executor?: string;
  runtime?: string;
  profile?: string;
  platform?: string;
}

export interface WorkerCapabilities {
  os: string;
  arch: string;
  backends?: string[];
  platforms?: string[];
  environment: EnvironmentId;
  build?: EnvironmentId;
  builder_limits?: { name?: string; cpus?: number; memory_mb?: number };
  slots: number;
  cpus: number;
  memory_mb: number;
  run_limits: boolean;
  cache_max_bytes: number;
  cache_bytes: number;
  store_free_bytes?: number;
  healthy: boolean;
  health_reason?: string;
  /** measured host utilization (Linux only); absent when not measurable */
  observed?: { load1: number; mem_available_mb: number; measured_at: Iso };
  /** present only for Kubernetes executors; read from the Kubernetes API or counted by the worker */
  kubernetes?: KubeStatus;
}

/** workload states of a Kubernetes backend (KubeStatus.states keys). */
export type KubeState = 'creating' | 'pending' | 'unschedulable' | 'starting' | 'running' | 'collecting' | 'finished';

/** a measured latency distribution (ms) over the most recent ≤ 512 Jobs. */
export interface KubeLatency {
  p50_ms: number;
  p95_ms: number;
  n: number;
}

/** one Aheadloop Job as Kubernetes reports it. */
export interface KubeWorkload {
  job: string;
  assignment: string;
  generation: number;
  kind: 'run' | 'build' | string;
  state: KubeState | string;
  /** scheduling or failure reason from Kubernetes */
  reason?: string;
  node?: string;
  cpus: number;
  memory_mb: number;
  created: Iso;
  scheduled?: Iso;
  started?: Iso;
}

/** the state of a Kubernetes execution backend (observability only, never evidence). */
export interface KubeStatus {
  cluster: string;
  /** the API server's gitVersion */
  api_version: string;
  namespace: string;
  build_namespace?: string;
  states: Partial<Record<KubeState | string, number>>;
  /** configured concurrent Jobs */
  max_jobs: number;
  /** Jobs not yet running before slots are withheld */
  max_pending: number;
  /** slots withheld because Kubernetes is not starting Jobs */
  withheld?: number;
  create_per_second: number;
  created: number;
  deleted: number;
  api_errors: number;
  api_requests: number;
  /** keys: create, schedule, start, cleanup */
  latency?: Partial<Record<'create' | 'schedule' | 'start' | 'cleanup' | string, KubeLatency>>;
  workloads?: KubeWorkload[];
  measured_at: Iso;
}

export type WorkerState = 'healthy' | 'unavailable' | 'draining' | 'drained' | 'disabled' | 'incompatible' | 'revoked' | 'unhealthy' | 'offline';

export interface TransferStats {
  bytes_downloaded: number;
  objects_reused: number;
  objects_fetched: number;
  bytes_uploaded: number;
  tree_reused: boolean;
  materialize_mode: 'copy' | 'reflink' | 'readonly-shared' | 'none' | string;
  materialize_ms: number;
  fetch_ms: number;
}

export interface WorkerInfo {
  id: string;
  instance?: string;
  version?: string;
  protocol?: string;
  state: WorkerState;
  reason?: string;
  capabilities: WorkerCapabilities;
  registered_at: Iso;
  last_heartbeat?: Iso;
  used_slots: number;
  used_cpus: number;
  used_memory_mb: number;
  active?: string[];
  completed: number;
  lost: number;
  stale_rejected: number;
  class?: string;
  admin?: '' | 'draining' | 'disabled';
  admin_reason?: string;
  reserved_slots?: number;
  locality_trees?: number;
}

export type AssignmentState = 'queued' | 'assigned' | 'accepted' | 'running' | 'completed' | 'failed' | 'cancelled' | 'superseded' | 'interrupted' | 'lost';

export interface AssignmentTransition {
  state: AssignmentState;
  generation: number;
  worker?: string;
  at: Iso;
  reason?: string;
}

export interface AssignmentInfo {
  id: string;
  kind: 'run' | 'build';
  attempt: string;
  project: string;
  session?: string;
  check: string;
  snapshot?: string;
  worker?: string;
  generation: number;
  state: AssignmentState;
  reason?: string;
  outcome?: string;
  retry_safe: boolean;
  requires?: string;
  created_at: Iso;
  updated_at: Iso;
  lease_until?: Iso;
  history?: AssignmentTransition[];
  epoch: string;
  dispatch_ms?: number;
  placement?: string;
  class?: string;
  reserved_cpus?: number;
  reserved_memory_mb?: number;
  transfer?: TransferStats;
}

/* ---------- sessions and requests ---------- */

export interface Completion {
  at: Iso;
  mode: 'block' | 'report' | '';
  gate: 'passed' | 'failed' | 'pending' | 'unknown' | 'not_evaluated';
  decision: 'allow' | 'block';
  snapshot?: string;
  request?: string;
  waited_ms: number;
  why: string;
}

export interface ChildAgent {
  id: string;
  type?: string;
  started_at?: Iso;
  ended_at?: Iso;
}

/** CI-integrated verification: how a session is classified (engine SessionKind). */
export type SessionKind = 'developer' | 'agent' | 'ci';

/**
 * A CI run as the CI system describes it. Every field is a CLAIM of the
 * authenticated CI identity that submitted it; the server cannot check it
 * against the forge.
 */
export interface CIContext {
  provider?: string;
  repository?: string;
  run_id?: string;
  run_attempt?: string;
  workflow?: string;
  job?: string;
  event?: string;
  ref?: string;
  head_ref?: string;
  base_ref?: string;
  pull_request?: string;
  head_sha?: string;
  base_sha?: string;
}

export type SourceStatus = 'verified' | 'dirty' | 'mismatch' | 'unsupported';

/**
 * Source provenance of a request's snapshot. The commit/tree/file binding
 * (status "verified") was checked by the server from content; `context`,
 * and `head` other than "commit" / "merge-parent", are claims.
 */
export interface SourceProvenance {
  status: SourceStatus | string;
  problem?: string;
  object_format?: string;
  commit?: string;
  tree?: string;
  parents?: string[];
  snapshot: string;
  files: number;
  lfs_files?: number;
  excluded?: number;
  submodules?: string[];
  modified?: string[];
  missing?: string[];
  untracked?: string[];
  differences?: number;
  head?: 'commit' | 'merge-parent' | 'unverified' | string;
  context?: CIContext;
  reported_by?: string;
  verified_at: Iso;
}

export interface Session {
  id: string;
  project_id: string;
  workspace: string;
  /** Remote sessions */
  remote?: boolean;
  client?: string;
  reported_snapshot?: string;
  agent: string;
  developer: string;
  team: string;
  state: 'active' | 'ended';
  created_at: Iso;
  ended_at?: Iso;
  policy_at_start?: string;
  provider?: string;
  provider_session?: string;
  /** "ci" for CI sessions (aheadloop ci verify); absent otherwise */
  kind?: 'ci' | string;
  /** the CI run as the submitting identity described it (claimed) */
  ci?: CIContext;
  /** opaque CI job-attempt key; never displayed */
  ci_key?: string;
  blocking_instrumentation: 'declared_only' | 'integration';
  children?: ChildAgent[];
  blocked_ms: number;
  blocked_declared_ms: number;
  blocked_integration_ms: number;
  last_request?: string;
  boundary_blocks?: number;
  completion?: Completion;
}

export interface Waiter {
  session: string;
  request: string;
  kind: 'declared' | 'integration';
  since: Iso;
}

export type CheckStatus =
  | 'waiting'
  | 'queued'
  | 'running'
  | 'passed'
  | 'failed'
  | 'timed_out'
  | 'error'
  | 'cancelled'
  | 'interrupted'
  | 'skipped'
  | 'superseded';

/* ---------- reuse, caches, incremental verification ---------- */

/** How a check of a request got its result. */
export type Disposition = 'executed' | 'shared' | 'reused';

export type CacheStatus = 'hit' | 'miss' | 'rejected' | 'bypassed' | 'ineligible' | 'not_applicable';

/** Provenance of a reused result: the execution that produced it. */
export interface Origin {
  evidence: string;
  attempt: string;
  request?: string;
  session?: string;
  finished_at: Iso;
  duration_ms: number;
}

export interface CacheLookup {
  status: CacheStatus;
  reason?: string;
  changed?: string[];
  lookup_ns: number;
  origin?: Origin;
}

/** Comparison with the same check of the session's previous request. */
export interface InputChange {
  since: string;
  unchanged: boolean;
  components?: string[];
  paths?: string[];
  more?: number;
}

export interface IdentityInputs {
  schema: string;
  project: string;
  policy: string;
  check: string;
  check_digest: string;
  source: 'snapshot' | 'declared';
  source_digest: string;
  source_files: number;
  upstream?: Record<string, string>;
  environment: { executor: string; image_ref: string; image_id: string; platform?: string; runtime?: string; profile?: string };
}

export interface CacheUse {
  name: string;
  path: string;
  scope: 'project' | 'execution';
  writers: 'shared' | 'exclusive';
  read_only?: boolean;
  max_mb?: number;
  instance?: string;
  degraded?: string;
}

/* ---------- artifacts and image builds ---------- */

export type ArtifactKind = 'file' | 'directory' | 'image' | 'oci';

/** An artifact an execution published (identity by content). */
export interface OutputRef {
  name: string;
  kind: ArtifactKind;
  digest: string;
  artifact: string;
  size: number;
  files?: number;
}

/** An artifact a check consumed (mounted read-only). */
export interface Consumed {
  mount: string;
  producer: string;
  output: string;
  artifact: string;
  kind: ArtifactKind;
  digest: string;
  size: number;
}

export interface ArtifactRecord {
  id: string;
  name: string;
  kind: ArtifactKind;
  digest: string;
  size: number;
  files?: number;
  project_id: string;
  check: string;
  attempt: string;
  evidence: string;
  policy_revision: string;
  platform?: string;
  created_at: Iso;
  image?: string;
  builder?: string;
  base_images?: { ref: string; id?: string }[];
  context_digest?: string;
  path?: string;
  worker?: string;
  transfer_object?: string;
  image_identity?: { kind: string; local_id?: string; index_digest?: string; manifest_digest?: string; config_digest?: string; attestations?: string };
  provenance_object?: string;
}

export interface CheckState {
  check: string;
  required: boolean;
  cacheable: boolean;
  reuse?: 'none' | 'in_flight' | 'result';
  disposition?: Disposition;
  cache?: CacheLookup;
  change?: InputChange;
  inputs?: IdentityInputs;
  mounts?: CacheUse[];
  kind?: 'dependencies' | 'image' | '';
  outputs?: OutputRef[];
  consumes?: Consumed[];
  depends_on?: string[];
  status: CheckStatus;
  identity: string;
  image: string;
  image_id: string;
  attempt_id?: string;
  shared?: boolean;
  exit_code: number;
  reason?: string;
  tail?: string;
  evidence_id?: string;
  started_at?: Iso;
  finished_at?: Iso;
  duration_ms?: number;
  /** Remote execution */
  worker?: string;
  assignment?: string;
  generation?: number;
  scheduling?: string;
  input_bytes?: number;
  placement?: string;
  transfer?: TransferStats;
  /** CI policy: this request's own execution is required (no reuse, no sharing) */
  fresh?: boolean;
}

export type RequestState = 'active' | 'completed' | 'cancelled' | 'superseded' | 'interrupted';

export interface VerificationRequest {
  id: string;
  session_id: string;
  project_id: string;
  snapshot: string;
  snapshot_files: number;
  snapshot_bytes: number;
  policy_revision: string;
  config_digest: string;
  observed_config_digest?: string;
  policy_mismatch?: boolean;
  policy_changes?: string[];
  trigger?: 'manual' | 'change' | 'boundary' | string;
  state: RequestState;
  result?: 'passed' | 'failed' | 'incomplete';
  optional_failed?: string[];
  superseded_by?: string;
  feedback_notified?: boolean;
  created_at: Iso;
  completed_at?: Iso;
  checks: CheckState[];
  no_reuse?: boolean;
  fresh_caches?: boolean;
  capture_ms?: number;
  new_objects?: number;
  new_bytes?: number;
  mode?: 'snapshot' | 'incremental';
  /** "ci" when evaluated with the CI merge policy; absent otherwise */
  gate?: 'ci' | string;
  /** source provenance (Git commit binding) of the snapshot */
  source?: SourceProvenance;
}

export interface SessionItem {
  session: Session;
  /** engine classification; absent from older servers (see sessionKindOf) */
  session_kind?: SessionKind;
  blocked_now?: Waiter;
  active_requests: number;
  last_request?: VerificationRequest;
}

export interface Verdict {
  check: string;
  status: 'passed' | 'failed' | 'timed_out' | 'in_flight' | 'missing' | 'no_verdict' | 'invalid_evidence';
  outcome?: string;
  evidence?: string;
  reason?: string;
  request?: string;
  /** How the evidence applies to the bound request. */
  applied?: 'executed' | 'reused';
  origin_attempt?: string;
}

export interface GateObservation {
  basis: 'stat-validated' | 'full';
  rehashed: number;
  files: number;
  at: Iso;
  note: string;
}

export interface GateResult {
  state: 'passed' | 'failed' | 'pending' | 'unknown';
  snapshot: string;
  verdicts: Verdict[] | null;
  session: string;
  mode: 'workspace' | 'snapshot' | 'request' | 'observed';
  observation?: GateObservation;
  request?: string;
  policy_revision?: string;
  config_digest?: string;
  policy_mismatch?: boolean;
  problems?: string[];
  advisory: string;
}

export interface LiveEvent {
  seq: number;
  time: Iso;
  type: string;
  project?: string;
  session?: string;
  agent?: string;
  developer?: string;
  team?: string;
  request?: string;
  attempt?: string;
  check?: string;
  snapshot?: string;
  data?: Record<string, unknown>;
}

export interface SessionDetail extends SessionItem {
  requests: VerificationRequest[];
  requests_total: number;
  gate_now?: GateResult;
  gate_now_error?: string;
  events: LiveEvent[];
}

export interface RequestDetail {
  request: VerificationRequest;
  gate?: GateResult;
  gate_error?: string;
  events: LiveEvent[];
}

export interface LogView {
  request: string;
  check: string;
  text: string;
  truncated: boolean;
  redactions: number;
}

/* ---------- scheduler ---------- */

export interface QueueEntry {
  attempt: string;
  check: string;
  project: string;
  session: string;
  agent?: string;
  team?: string;
  developer?: string;
  enqueued_at: Iso;
  age_ms: number;
  agent_waiting: boolean;
  wait_kind?: string;
  cacheable: boolean;
  requests: string[];
  held_by?: 'project_limit' | 'capacity' | 'worker';
  aged: boolean;
  placement?: string;
}

export interface RunningEntry {
  attempt: string;
  check: string;
  project: string;
  session: string;
  started_at: Iso;
  elapsed_ms: number;
  queue_ms: number;
  expected_ms?: number;
  agent_waiting: boolean;
  cacheable: boolean;
  requests: string[];
  worker?: string;
}

export interface Decision {
  at: Iso;
  attempt: string;
  check: string;
  project: string;
  session: string;
  team?: string;
  developer?: string;
  basis: 'only_candidate' | 'aged' | 'agent_waiting' | 'fair_share' | 'fifo' | 'fallback' | string;
  candidates: number;
  held: number;
  queue_ms: number;
  agent_waiting: boolean;
  consumers: number;
  worker?: string;
}

export interface SchedulerView {
  at: Iso;
  policy: string;
  max_parallel: number;
  running: number;
  max_queue: number;
  queued: number;
  max_queue_age_ms: number;
  draining?: boolean;
  projects: { project: string; running: number; queued: number; limit: number }[] | null;
  queue: QueueEntry[] | null;
  running_executions: RunningEntry[] | null;
  dependency_waits: { request: string; session: string; check: string; depends_on: string[] }[] | null;
  waiters: Waiter[] | null;
  decisions: Decision[] | null;
  decisions_since: Iso;
}

/* ---------- analytics ---------- */

export interface Dist {
  count: number;
  p50_ms: number | null;
  p90_ms: number | null;
  max_ms: number | null;
  sum_ms: number | null;
}

export interface Analytics {
  generated_at: Iso;
  since?: Iso;
  retention_days: number;
  requests: { total: number; by_state: Record<string, number>; by_result: Record<string, number>; by_trigger: Record<string, number>; superseded: number };
  executions: { total: number; finished: number; cancelled: number; interrupted: number; running: number; queued: number; deduplicated: number };
  checks: { completed: number; by_outcome: Record<string, number>; failed: number; no_verdict: number; superseded: number };
  queue_latency: Dist;
  execution_duration: Dist;
  time_to_first_feedback: Dist;
  declared_blocked: { total_ms: number; sessions: number };
  integration_blocked: { total_ms: number; sessions: number };
  sessions: { total: number; active: number; by_provider: Record<string, number>; by_instrumentation: Record<string, number> };
  completions: { by_gate: Record<string, number>; blocked: number; sessions_without_completion: number };
  gate_evaluations: { by_state: Record<string, number>; window_events: number; window_since?: Iso };
  occupancy: { running: number; max_parallel: number; busy_ms_last_hour: number };
  cache: CacheAnalytics;
  unavailable: { metric: string; reason: string }[];
  scope?: 'all' | 'projects';
  transfer?: { assignments: number; bytes_downloaded: number; bytes_uploaded: number; objects_fetched: number; objects_reused: number; trees_reused: number; materialize_modes: Record<string, number> };
  /** Central server: organization part of the analytics answer. */
  organization?: OrgAnalytics;
  remote?: {
    assignments: number;
    by_state: Record<string, number>;
    reassigned: number;
    lost_generations: number;
    failures: number;
    reserved_cpus: number;
    reserved_memory_mb: number;
    dispatch_p50_ms?: number;
    workers?: number;
    occupied_slots?: number;
    allocatable_slots?: number;
  };
}

export interface Measure {
  unit: 'us' | 'ms';
  count: number;
  p50: number | null;
  p90: number | null;
  max: number | null;
}

export interface CacheAnalytics {
  lookups: number;
  hits: number;
  misses: number;
  rejected: number;
  bypassed: number;
  ineligible: number;
  not_applicable: number;
  invalidations: number;
  reuse_rate: number | null;
  miss_reasons: Record<string, number>;
  dispositions: Record<string, number>;
  inputs_unchanged: number;
  inputs_changed: number;
  incremental_requests: number;
  lookup_overhead: Measure;
  capture_overhead: Measure;
  captured_new_bytes: number;
  result_entries: number;
  storage: CacheStorage | null;
}

export interface CacheInstance {
  project: string;
  cache: string;
  instance: string;
  path?: string;
  writers?: string;
  max_mb?: number;
  image_ref?: string;
  platform?: string;
  created_at?: Iso;
  last_used: Iso;
  uses?: number;
  bytes: number;
  files: number;
  in_use: boolean;
  legacy?: boolean;
}

export interface CacheStorage {
  measured_at: Iso;
  objects: { dir: string; objects: number; bytes: number; quarantined: number };
  snapshots: number;
  legacy_snapshots: number;
  results: number;
  result_hits: number;
  artifacts?: number;
  artifact_bytes?: number;
  dependency_bytes: number;
  dependency_instances: number;
  instances?: CacheInstance[] | null;
  limits: { dependency_max_bytes: number; dependency_ttl_ns: number; objects_max_bytes: number; max_results: number; result_ttl_ns: number; max_snapshots: number };
}

export interface ResultEntry {
  id: string;
  identity: string;
  project_id: string;
  check: string;
  evidence: string;
  attempt: string;
  created_at: Iso;
  expires_at: Iso;
  hits: number;
  last_hit?: Iso;
}

export interface CacheView {
  storage: CacheStorage;
  results: ResultEntry[];
}

/* ---------- projects and policies ---------- */

export interface ProjectView {
  id: string;
  approved?: string;
  approved_at?: Iso;
  approvals: number;
  sessions: number;
  active_sessions: number;
  last_activity?: Iso;
  workspaces: string[];
}

export interface PolicyCheck {
  name: string;
  run: string[];
  image: string;
  depends_on?: string[];
  required: boolean;
  cacheable: boolean;
  network: string;
  timeout_seconds: number;
  cpus: number;
  memory_mb: number;
  reuse?: 'none' | 'in_flight' | 'result';
  inputs?: string[];
  caches?: CacheUse[] | null;
  reusable?: boolean;
}

export interface Approval {
  revision: string;
  previous?: string;
  at: Iso;
  actor?: string;
  source: string;
  note?: string;
  weakening?: string[];
}

export interface PolicyChange {
  kind: 'check_added' | 'check_removed' | 'check_changed' | 'setting_changed' | 'project_changed' | string;
  check?: string;
  field?: string;
  from?: string;
  to?: string;
  weakening?: boolean;
  note?: string;
}

export interface PolicyDiff {
  changes: PolicyChange[] | null;
  weakening?: string[];
}

export interface ProjectDetailView {
  project: ProjectView & { revision?: { id: string; digest: string; raw: string; created_at: Iso }; checks: PolicyCheck[]; history: Approval[] | null; revisions: string[] | null };
  workspace?: string;
  pending?: { approved?: string; observed?: string; observed_error?: string; matches: boolean; diff?: PolicyDiff | null };
  pending_error?: string;
}

/* ---------- integrations ---------- */

export interface HookStatus {
  provider: string;
  file: string;
  installed: 'yes' | 'partial' | 'no' | 'error';
  events?: string[];
  binary?: string;
  stale_binary?: boolean;
  error?: string;
}

export interface IntegrationsView {
  report: {
    providers: {
      provider: string;
      detected: { provider: string; binary?: string; version?: string; error?: string };
      workspaces: { workspace: string; status: HookStatus[] }[];
    }[];
  };
  runtime: Record<string, { sessions: number; active: number; last_seen?: Iso }>;
}

/* ---------- organization and governance (central server) ---------- */

/** Hard limits of a scope; a missing or zero field means no limit. */
export interface Quota {
  sessions?: number;
  pending_requests?: number;
  slots?: number;
  cpus?: number;
  memory_mb?: number;
  rate_per_minute?: number;
}

export interface ScopeUsage {
  slots: number;
  cpus: number;
  memory_mb: number;
}

export interface QuotaView {
  scope: string; // org | team/<t> | project/<p> | developer/<identity>
  limits: Quota;
  running: ScopeUsage; // reservations of running executions, measured now
  sessions: number;
  pending_requests: number;
  queued_executions: number;
  rejections?: Record<string, number>; // since server start
}

export interface OrgMember {
  identity: string;
  kind: 'human' | 'service';
  role: 'member' | 'admin';
}

export interface OrgTeam {
  name: string;
  weight: number;
  members: OrgMember[] | null;
  projects: string[] | null;
}

export interface OrgProject {
  id: string;
  team: string;
  pool?: string;
  fallback?: string;
}

export interface PoolCapacity {
  workers: number;
  healthy: number;
  slots: number;
  used_slots: number;
  cpus: number;
  used_cpus: number;
  memory_mb: number;
  used_memory_mb: number;
  platforms: string[] | null;
  builders: number;
}

export interface OrgPool {
  name: string;
  restricted: boolean;
  workers: string[] | null;
  teams?: string[] | null;
  projects?: string[] | null;
  capacity: PoolCapacity;
}

export interface OrgIdentity {
  name: string;
  role: string;
  kind: 'human' | 'service' | 'worker';
  teams?: Record<string, string>;
  projects?: string[] | null;
  active: boolean;
  not_after: Iso;
}

export interface OrgView {
  name: string;
  revision: number;
  teams: OrgTeam[] | null;
  projects: OrgProject[] | null;
  pools: OrgPool[] | null;
  you: OrgIdentity;
  org_admin: boolean;
  scope: 'all' | 'member';
}

export interface AuditRecord {
  id: string;
  seq: number;
  time: Iso;
  actor: string;
  actor_role: string;
  action: string;
  target: string;
  scope: string;
  outcome: 'allowed' | 'denied' | string;
  detail?: string;
  correlation: string;
}

export interface AuditPage {
  records: AuditRecord[] | null;
  chain_verified?: boolean;
  chain_problem?: string;
  retained: number;
  note: string;
}

export interface OrgAnalytics {
  scope: string;
  active_developers: number | null;
  active_sessions: number | null;
  quotas: QuotaView[] | null;
  pools: OrgPool[] | null;
  resource_rejections: number;
}
