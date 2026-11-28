/**
 * Pure presentation logic for live engine data. No React, no I/O.
 * Invariants kept here (AGENTS.md §6): execution status and validity are
 * separate; a gate is never derived from session state; unknown is not
 * zero; nothing is presented as verified without an engine verdict.
 */
import type {
  OrgPool,
  QuotaView,
  AssignmentInfo,
  AssignmentState,
  KubeLatency,
  KubeStatus,
  KubeWorkload,
  TransferStats,
  WorkerCapabilities,
  WorkerInfo,
  CacheAnalytics,
  CIContext,
  CheckState,
  CheckStatus,
  Consumed,
  OutputRef,
  Completion,
  Disposition,
  Dist,
  GateResult,
  LiveEvent,
  Measure,
  SessionItem,
  SessionKind,
  SourceProvenance,
  Verdict,
  VerificationRequest,
} from './contract';

/* ---------- events ---------- */

/** Merges events by sequence number: no duplicates, ascending, bounded. */
export function mergeEvents(prev: LiveEvent[], incoming: LiveEvent[], max: number): LiveEvent[] {
  if (incoming.length === 0) return prev;
  const bySeq = new Map<number, LiveEvent>();
  for (const e of prev) bySeq.set(e.seq, e);
  let changed = false;
  for (const e of incoming) {
    if (!bySeq.has(e.seq)) {
      bySeq.set(e.seq, e);
      changed = true;
    }
  }
  if (!changed) return prev;
  const out = [...bySeq.values()].sort((a, b) => a.seq - b.seq);
  return out.length > max ? out.slice(out.length - max) : out;
}

const EVENT_LABEL: Record<string, string> = {
  'session.started': 'session started',
  'session.completed': 'session ended',
  'session.resumed': 'session resumed',
  'snapshot.created': 'snapshot captured',
  'verification.requested': 'verification requested',
  'verification.queued': 'check queued',
  'verification.started': 'check started',
  'verification.completed': 'check completed',
  'verification.failed': 'check failed',
  'verification.cancelled': 'check cancelled',
  'verification.superseded': 'superseded',
  'verification.shared': 'joined a running execution',
  'verification.reused': 'result reused (not executed)',
  'cache.rejected': 'stored result rejected',
  'cache.pruned': 'caches pruned',
  'agent.wait.started': 'wait started',
  'agent.wait.ended': 'wait ended',
  'gate.evaluated': 'gate evaluated',
  'agent.boundary.evaluated': 'completion boundary',
  'agent.feedback.delivered': 'feedback delivered',
  'agent.child.started': 'subagent started',
  'agent.child.ended': 'subagent ended',
  'workspace.change_observed': 'change observed',
  'workspace.change_coalesced': 'changes coalesced',
  'policy.mismatch': 'workspace policy differs from approved',
  'policy.approved': 'policy approved',
  'daemon.started': 'daemon started',
  'daemon.stopped': 'daemon stopped',
  'daemon.recovered': 'daemon recovered',
};

export function eventLabel(e: LiveEvent): string {
  return EVENT_LABEL[e.type] ?? e.type;
}

/** One-line detail of an event from its recorded data (never invented). */
export function eventDetail(e: LiveEvent): string {
  const d = e.data ?? {};
  const parts: string[] = [];
  const str = (k: string) => (typeof d[k] === 'string' || typeof d[k] === 'number' || typeof d[k] === 'boolean' ? String(d[k]) : null);
  if (e.check) parts.push(e.check);
  const outcome = str('outcome');
  if (outcome) parts.push(outcome);
  const state = str('state');
  if (state && e.type === 'gate.evaluated') parts.push(state);
  const decision = str('decision');
  if (decision) parts.push(`${decision}${str('gate') ? ` (gate ${str('gate')})` : ''}`);
  const trigger = str('trigger');
  if (trigger) parts.push(`trigger ${trigger}`);
  const basis = str('basis');
  if (basis) parts.push(`basis ${basis.replace('_', ' ')}`);
  const ms = typeof d.duration_ms === 'number' ? d.duration_ms : typeof d.queue_ms === 'number' ? d.queue_ms : null;
  if (ms !== null) parts.push(formatMs(ms));
  return parts.join(' · ');
}

/* ---------- requests and checks ---------- */

/**
 * What happened to a request, with every distinction kept: a superseded or
 * interrupted request is not "failed", and an active one is not "pending"
 * once a required check already failed.
 */
export type RequestOutcome = 'running' | 'failing' | 'passed' | 'failed' | 'incomplete' | 'cancelled' | 'superseded' | 'interrupted';

export function requestOutcome(r: VerificationRequest): RequestOutcome {
  switch (r.state) {
    case 'active':
      return r.checks.some((c) => c.required && isFailure(c.status)) ? 'failing' : 'running';
    case 'cancelled':
    case 'superseded':
    case 'interrupted':
      return r.state;
    case 'completed':
      return r.result === 'passed' ? 'passed' : r.result === 'failed' ? 'failed' : 'incomplete';
  }
}

export const REQUEST_OUTCOME_LABEL: Record<RequestOutcome, string> = {
  running: 'running',
  failing: 'failing (still running)',
  passed: 'required passed',
  failed: 'required failed',
  incomplete: 'incomplete (no verdict)',
  cancelled: 'cancelled',
  superseded: 'superseded',
  interrupted: 'interrupted',
};

export function isFailure(s: CheckStatus): boolean {
  return s === 'failed' || s === 'timed_out';
}

export function isTerminal(s: CheckStatus): boolean {
  return s !== 'waiting' && s !== 'queued' && s !== 'running';
}

/** A check outcome that is not a verdict about the code. */
export function isNoVerdict(s: CheckStatus): boolean {
  return s === 'error' || s === 'cancelled' || s === 'interrupted' || s === 'skipped' || s === 'superseded';
}

export type Tone = 'ok' | 'fail' | 'run' | 'muted' | 'block' | 'reuse';

export function checkTone(s: CheckStatus): Tone {
  if (s === 'passed') return 'ok';
  if (isFailure(s)) return 'fail';
  if (s === 'running') return 'run';
  return 'muted';
}

export function outcomeTone(o: RequestOutcome): Tone {
  if (o === 'passed') return 'ok';
  if (o === 'failed' || o === 'failing') return 'fail';
  if (o === 'running') return 'run';
  return 'muted';
}

export interface CheckCounts {
  passed: number;
  failed: number;
  running: number;
  waiting: number;
  noVerdict: number;
  total: number;
}

export function countChecks(checks: CheckState[], requiredOnly = true): CheckCounts {
  const c: CheckCounts = { passed: 0, failed: 0, running: 0, waiting: 0, noVerdict: 0, total: 0 };
  for (const x of checks) {
    if (requiredOnly && !x.required) continue;
    c.total++;
    if (x.status === 'passed') c.passed++;
    else if (isFailure(x.status)) c.failed++;
    else if (x.status === 'running') c.running++;
    else if (x.status === 'waiting' || x.status === 'queued') c.waiting++;
    else c.noVerdict++;
  }
  return c;
}

/* ---------- gates and evidence applicability ---------- */

export interface GateSummary {
  state: GateResult['state'];
  required: number;
  satisfied: number;
  failing: string[];
  pending: string[];
  unknown: string[];
}

export function gateSummary(g: GateResult): GateSummary {
  const v = g.verdicts ?? [];
  const s: GateSummary = { state: g.state, required: v.length, satisfied: 0, failing: [], pending: [], unknown: [] };
  for (const x of v) {
    if (x.status === 'passed') s.satisfied++;
    else if (x.status === 'failed' || x.status === 'timed_out') s.failing.push(x.check);
    else if (x.status === 'in_flight') s.pending.push(x.check);
    else s.unknown.push(x.check);
  }
  return s;
}

export const GATE_LABEL: Record<GateResult['state'], string> = {
  passed: 'passed',
  failed: 'failed',
  pending: 'pending',
  unknown: 'unknown',
};

/**
 * Which evidence a verdict rests on, in words. Every required check is
 * bound to one request of the session; evidence counts only if that request
 * executed it (or joined the execution in flight), or recorded an eligible
 * reuse of a completed result, which is named with its origin.
 */
export function applicability(v: Verdict): string {
  const req = v.request ? `request ${v.request}` : 'no request';
  switch (v.status) {
    case 'passed':
      return v.applied === 'reused'
        ? `reused result of execution ${v.origin_attempt ?? '?'} (identity unchanged; recorded in ${req}); evidence ${v.evidence ?? '?'}`
        : `executed for ${req}; evidence ${v.evidence ?? '?'}`;
    case 'failed':
    case 'timed_out':
      return `executed for ${req}; evidence ${v.evidence ?? '?'} (${v.status})`;
    case 'in_flight':
      return `${req}: result pending (an execution is queued or running)`;
    case 'invalid_evidence':
      return `evidence rejected: ${v.reason ?? 'it does not apply'} (fails closed)`;
    case 'no_verdict':
      return `${req}: the execution produced no verdict (${v.outcome ?? 'no outcome'})`;
    case 'missing':
      return v.reason ?? 'no applicable result';
  }
}

/* ---------- reuse, caches and incremental verification ---------- */

export const DISPOSITION_LABEL: Record<Disposition, string> = {
  executed: 'executed',
  shared: 'shared execution',
  reused: 'reused result',
};

/** How the check got its result; "—" while nothing ran or it was skipped. */
export function dispositionOf(c: CheckState): { label: string; tone: Tone } {
  if (!c.disposition) return { label: '—', tone: 'muted' };
  if (c.disposition === 'reused') return { label: DISPOSITION_LABEL.reused, tone: 'reuse' };
  return { label: DISPOSITION_LABEL[c.disposition], tone: 'muted' };
}

/** What kind of work a check is. */
export function kindLabel(c: CheckState): string | null {
  if (c.kind === 'image') return 'image build';
  if (c.kind === 'dependencies') return 'dependency preparation';
  return null;
}

/** One-line description of a published artifact (identity, size). */
export function outputText(o: OutputRef): string {
  const d = o.digest.replace(/^sha256:/, '').slice(0, 12);
  const files = o.kind === 'directory' && o.files !== undefined ? `, ${o.files} files` : '';
  const size = o.kind === 'image' ? '' : `, ${formatBytes(o.size)}${files}`;
  return `${o.name}: ${o.kind} ${d}${size}`;
}

/** One-line description of a consumed artifact. */
export function consumedText(u: Consumed): string {
  const d = u.digest.replace(/^sha256:/, '').slice(0, 12);
  return u.mount === '(image)' ? `runs in image ${u.producer} (${d})` : `${u.producer}.${u.output} ${d} at ${u.mount} (read-only)`;
}

/** "2 executed · 1 shared · 3 reused" over terminal checks. */
export function dispositionCounts(checks: CheckState[]): string {
  const n = { executed: 0, shared: 0, reused: 0 };
  for (const c of checks) if (c.disposition && isTerminal(c.status)) n[c.disposition]++;
  const parts = [`${n.executed} executed`];
  if (n.shared) parts.push(`${n.shared} shared`);
  if (n.reused) parts.push(`${n.reused} reused`);
  return parts.join(' · ');
}

/** The result-cache decision for a check, in words (never invented). */
export function cacheText(c: CheckState): string {
  const l = c.cache;
  if (!l) return 'no cache decision recorded (recorded by an earlier version)';
  switch (l.status) {
    case 'hit': {
      const o = l.origin;
      return o ? `hit: reused execution ${o.attempt} (finished ${o.finished_at}, ran ${formatMs(o.duration_ms)})` : 'hit';
    }
    case 'miss':
      return `miss: ${l.reason ?? 'no stored result'}`;
    case 'rejected':
      return `rejected: ${l.reason ?? 'the stored result failed validation'}`;
    case 'bypassed':
      return 'bypassed: fresh execution requested';
    case 'ineligible':
      return `not reusable: ${l.reason ?? 'the check does not opt into result reuse'}`;
    case 'not_applicable':
      return 'never reused: executes for every request (reuse "none")';
  }
}

/** Whether a check's inputs changed since the session's previous request. */
export function changeText(c: CheckState): string | null {
  const ch = c.change;
  if (!ch) return null;
  if (ch.unchanged) return `inputs unchanged since ${ch.since}`;
  const what = (ch.components ?? []).join(', ') || 'identity';
  const paths = ch.paths?.length ? `: ${ch.paths.join(', ')}${ch.more ? ` (+${ch.more} more)` : ''}` : '';
  return `changed since ${ch.since}: ${what}${paths}`;
}

/** Source of a check's identity: the whole snapshot or declared inputs. */
export function sourceText(c: CheckState): string {
  const i = c.inputs;
  if (!i) return 'whole snapshot (identity of an earlier version)';
  return i.source === 'declared' ? `declared inputs (${i.source_files} files)` : `whole snapshot (${i.source_files} files)`;
}

/** Reuse rate as a percentage; null (unknown) without eligible lookups. */
export function reuseRate(a: CacheAnalytics): string {
  return a.reuse_rate === null ? '—' : `${Math.round(a.reuse_rate * 1000) / 10}%`;
}

export function formatMeasure(m: Measure, pick: 'p50' | 'p90' | 'max'): string {
  const v = m[pick];
  if (v === null || m.count === 0) return '—';
  return m.unit === 'us' ? (v >= 1000 ? `${(v / 1000).toFixed(1)} ms` : `${Math.round(v)} µs`) : formatMs(v);
}

export function gateTone(state: GateResult['state'] | Completion['gate']): Tone {
  if (state === 'passed') return 'ok';
  if (state === 'failed') return 'fail';
  return 'muted';
}

/* ---------- snapshots ---------- */

export interface SnapshotEntry {
  hash: string;
  ordinal: number;
  files: number;
  bytes: number;
  firstSeen: string;
  requests: string[];
  latest: VerificationRequest;
}

/** Distinct snapshots of a session, oldest first, from its requests. */
export function snapshotHistory(requests: VerificationRequest[]): SnapshotEntry[] {
  const sorted = [...requests].sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at) || a.id.localeCompare(b.id));
  const out: SnapshotEntry[] = [];
  const idx = new Map<string, SnapshotEntry>();
  for (const r of sorted) {
    let s = idx.get(r.snapshot);
    if (!s) {
      s = { hash: r.snapshot, ordinal: out.length + 1, files: r.snapshot_files, bytes: r.snapshot_bytes, firstSeen: r.created_at, requests: [], latest: r };
      idx.set(r.snapshot, s);
      out.push(s);
    }
    s.requests.push(r.id);
    s.latest = r;
  }
  return out;
}

/* ---------- sessions ---------- */

/**
 * What can be said about a session's activity. Without a declared or
 * integration-observed wait the agent's activity is not known: it is never
 * shown as idle or developing.
 */
export type SessionActivity = 'blocked' | 'verifying' | 'no-signal' | 'ended';

export function sessionActivity(it: SessionItem): SessionActivity {
  if (it.session.state === 'ended') return 'ended';
  if (it.blocked_now) return 'blocked';
  if (it.active_requests > 0) return 'verifying';
  return 'no-signal';
}

export const ACTIVITY_LABEL: Record<SessionActivity, string> = {
  blocked: 'blocked on verification',
  verifying: 'verifying in background',
  'no-signal': 'no verification activity',
  ended: 'ended',
};

/** The completion state of a session (latest completion boundary). */
export function completionState(s: SessionItem['session']): { label: string; tone: Tone; verified: boolean } {
  const c = s.completion;
  if (!c) return { label: s.state === 'ended' ? 'ended without a completion check (unverified)' : 'no completion check yet', tone: 'muted', verified: false };
  switch (c.gate) {
    case 'passed':
      return { label: 'completion verified (gate passed)', tone: 'ok', verified: true };
    case 'failed':
      return { label: c.decision === 'block' ? 'completion blocked (gate failed)' : 'finished with failed gate (unverified)', tone: 'fail', verified: false };
    case 'pending':
      return { label: 'finished while verification ran (unverified)', tone: 'muted', verified: false };
    case 'unknown':
      return { label: 'finished with unknown gate (unverified)', tone: 'muted', verified: false };
    case 'not_evaluated':
      return { label: 'completion not evaluated (unverified)', tone: 'muted', verified: false };
  }
}

export function providerLabel(p: string | undefined): string {
  if (p === 'claude-code') return 'Claude Code';
  if (p === 'codex') return 'Codex';
  return 'CLI (manual)';
}

export type AttentionKind = 'blocked' | 'failing' | 'unverified-end';

export interface Attention {
  kind: AttentionKind;
  session: string;
  summary: string;
  since: string;
}

/** Sessions that need a look, most urgent first. */
export function attention(items: SessionItem[]): Attention[] {
  const out: Attention[] = [];
  for (const it of items) {
    const s = it.session;
    const r = it.last_request;
    if (it.blocked_now) {
      out.push({ kind: 'blocked', session: s.id, summary: `waiting (${it.blocked_now.kind}) on ${it.blocked_now.request}`, since: it.blocked_now.since });
    } else if (s.state === 'active' && r && (requestOutcome(r) === 'failed' || requestOutcome(r) === 'failing')) {
      const failed = r.checks.filter((c) => c.required && isFailure(c.status)).map((c) => c.check);
      out.push({ kind: 'failing', session: s.id, summary: `required failed: ${failed.join(', ')}`, since: r.completed_at ?? r.created_at });
    } else if (s.state === 'ended' && s.completion && s.completion.gate !== 'passed') {
      out.push({ kind: 'unverified-end', session: s.id, summary: completionState(s).label, since: s.ended_at ?? s.completion.at });
    }
  }
  const order: Record<AttentionKind, number> = { blocked: 0, failing: 1, 'unverified-end': 2 };
  return out.sort((a, b) => order[a.kind] - order[b.kind] || Date.parse(b.since) - Date.parse(a.since));
}

/* ---------- numbers ---------- */

export function formatMs(ms: number | null | undefined): string {
  if (ms == null || !Number.isFinite(ms)) return '—';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  const s = ms / 1000;
  if (s < 60) return `${s < 10 ? s.toFixed(1) : Math.round(s)} s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(Math.round(s % 60)).padStart(2, '0')}s`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, '0')}m`;
}

/** A measured distribution value, or explicitly unavailable when nothing was measured. */
export type Measured = { kind: 'measured'; ms: number; count: number } | { kind: 'unavailable'; reason: string };

export function measured(d: Dist, pick: 'p50_ms' | 'p90_ms' | 'max_ms' | 'sum_ms', what: string): Measured {
  const v = d[pick];
  if (d.count === 0 || v === null) return { kind: 'unavailable', reason: `no ${what} recorded yet` };
  return { kind: 'measured', ms: v, count: d.count };
}

export function shortHash(h: string | undefined, n = 12): string {
  if (!h) return '—';
  return h.length > n ? h.slice(0, n) : h;
}

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MiB`;
  return `${(n / 1024 / 1024 / 1024).toFixed(1)} GiB`;
}

/** Seconds between two instants (end defaults to now). */
export function elapsedMs(from: string, to?: string, now: number = Date.now()): number {
  return Math.max(0, (to ? Date.parse(to) : now) - Date.parse(from));
}

/* ---------- distributed operation ---------- */

/** Free and used slots of a worker; unhealthy or offline workers offer none. */
export function workerSlots(w: WorkerInfo): { used: number; total: number; free: number } {
  const total = w.capabilities.slots;
  const free = w.state === 'healthy' ? Math.max(0, total - w.used_slots) : 0;
  return { used: w.used_slots, total, free };
}

/** Fleet capacity: only healthy workers count as available capacity. */
export function fleetCapacity(ws: WorkerInfo[]): { healthy: number; total: number; freeSlots: number; usedSlots: number } {
  let healthy = 0;
  let freeSlots = 0;
  let usedSlots = 0;
  for (const w of ws) {
    usedSlots += w.used_slots;
    if (w.state === 'healthy') {
      healthy++;
      freeSlots += workerSlots(w).free;
    }
  }
  return { healthy, total: ws.length, freeSlots, usedSlots };
}

const ACTIVE: AssignmentState[] = ['queued', 'assigned', 'accepted', 'running'];

export function assignmentActive(a: AssignmentInfo): boolean {
  return ACTIVE.includes(a.state);
}

/** What an assignment's state means for verification: only "completed" carries a verdict. */
export function assignmentText(a: AssignmentInfo): { label: string; tone: Tone } {
  switch (a.state) {
    case 'completed':
      return { label: a.outcome ? `completed (${a.outcome})` : 'completed', tone: a.outcome === 'passed' ? 'ok' : 'fail' };
    case 'failed':
      return { label: 'failed (no verdict)', tone: 'fail' };
    case 'lost':
      return { label: 'lost (lease expired or worker stopped)', tone: 'block' };
    case 'interrupted':
      return { label: 'interrupted (never passed)', tone: 'block' };
    case 'cancelled':
    case 'superseded':
      return { label: a.state, tone: 'muted' };
    default:
      return { label: a.state, tone: 'run' };
  }
}

export function workerTone(w: WorkerInfo): Tone {
  switch (w.state) {
    case 'healthy':
      return 'ok';
    case 'revoked':
    case 'incompatible':
      return 'fail';
    case 'disabled':
    case 'drained':
    case 'offline':
      return 'muted';
    default:
      return 'block'; // draining, unavailable
  }
}

/** Configured allocatable capacity vs reservations; observed host load is separate and only when measured. */
export function capacityText(w: WorkerInfo): { reserved: string; observed: string } {
  const c = w.capabilities;
  const reserved = `${w.used_cpus.toFixed(1)}/${c.cpus} CPU · ${w.used_memory_mb}/${c.memory_mb} MB reserved`;
  const o = c.observed;
  return { reserved, observed: o ? `host load ${o.load1.toFixed(2)} · ${o.mem_available_mb} MB available (measured)` : 'host utilization not measurable' };
}

/** One-line description of an execution's content movement (measured by the worker). */
export function transferText(t: TransferStats | undefined): string | null {
  if (!t) return null;
  const tree = t.tree_reused ? 'input tree reused' : 'input tree built';
  return `${formatBytes(t.bytes_downloaded)} downloaded (${t.objects_fetched} objects; ${t.objects_reused} already on the worker) · ${tree} · ${t.materialize_mode} ${t.materialize_ms.toFixed(0)} ms`;
}

/** Reassignments are visible: generation > 1 means earlier generations were lost or fenced off. */
export function generationText(a: { generation?: number }): string | null {
  return a.generation && a.generation > 1 ? `generation ${a.generation} (earlier generations fenced off)` : null;
}

/** Builder capability, never claiming limits a worker did not verify. */
export function builderText(c: WorkerCapabilities): string {
  if (!c.build?.executor) return 'no builder';
  const l = c.builder_limits;
  if (l?.cpus && l.memory_mb) return `limited builder (${l.cpus} CPU, ${l.memory_mb} MB enforced)`;
  return 'default builder (build CPU/memory not enforced)';
}

/* ---------- Kubernetes execution backend ---------- */

/** A worker whose checks run as Kubernetes Jobs (its status may not have been reported yet). */
export function isKubernetes(w: WorkerInfo): boolean {
  return w.capabilities.environment.executor === 'kubernetes' || w.capabilities.kubernetes !== undefined;
}

/** Lifecycle order of a Kubernetes workload; unknown states sort after these, alphabetically. */
export const KUBE_STATE_ORDER = ['creating', 'pending', 'unschedulable', 'starting', 'running', 'collecting', 'finished'] as const;

/** States in which a Job holds a slot but its check container is not running yet. */
const KUBE_NOT_RUNNING = new Set<string>(['creating', 'pending', 'unschedulable', 'starting']);

/** Job counts by state in a stable order, zeros (and invalid counts) omitted. */
export function kubeStateSummary(states: KubeStatus['states'] | undefined): { state: string; count: number }[] {
  if (!states) return [];
  const rank = (s: string) => {
    const i = (KUBE_STATE_ORDER as readonly string[]).indexOf(s);
    return i < 0 ? KUBE_STATE_ORDER.length : i;
  };
  return Object.entries(states)
    .filter((e): e is [string, number] => typeof e[1] === 'number' && Number.isFinite(e[1]) && e[1] > 0)
    .sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b))
    .map(([state, count]) => ({ state, count }));
}

/** One-line Job state summary; an empty backend says so instead of showing zeros. */
export function kubeStateText(states: KubeStatus['states'] | undefined): string {
  const parts = kubeStateSummary(states);
  return parts.length === 0 ? 'no Jobs' : parts.map((p) => `${p.count} ${p.state}`).join(' · ');
}

/** Tone of a Kubernetes workload state. This is execution progress only, never a verdict. */
export function kubeStateTone(state: string): Tone {
  switch (state) {
    case 'running':
    case 'collecting':
      return 'run';
    case 'unschedulable':
      return 'block';
    default:
      return 'muted';
  }
}

function spanMs(from: string | undefined, to: string | number | undefined): number | null {
  if (!from || to === undefined) return null;
  const a = Date.parse(from);
  const b = typeof to === 'number' ? to : Date.parse(to);
  if (!Number.isFinite(a) || !Number.isFinite(b)) return null;
  return Math.max(0, b - a);
}

/**
 * Where a Kubernetes workload spends its time, from Kubernetes' own timestamps:
 * scheduling (created → scheduled; or still pending/unschedulable, with the
 * scheduler's reason) and container start (scheduled → started). `now` is the
 * instant the status was measured. Missing timestamps are "not reported", never 0.
 */
export function kubeDelayText(w: KubeWorkload, now: number): { scheduling: string; start: string } {
  const reason = w.reason ? `: ${w.reason}` : '';
  if (w.state === 'creating') {
    return { scheduling: 'Job being created through the Kubernetes API', start: 'not started' };
  }
  if (!w.scheduled) {
    const waited = spanMs(w.created, now);
    const forText = waited === null ? '' : ` for ${formatMs(waited)}`;
    if (w.state === 'unschedulable') return { scheduling: `unschedulable${forText}${reason || ': no reason reported'}`, start: 'not started' };
    if (w.state === 'pending') return { scheduling: `waiting for Kubernetes scheduling${forText}${reason}`, start: 'not started' };
    return { scheduling: 'scheduling time not reported', start: w.started ? 'container started (time to start not reported)' : 'not reported' };
  }
  const sched = spanMs(w.created, w.scheduled);
  const scheduling = sched === null ? 'scheduling time not reported' : `scheduled after ${formatMs(sched)}`;
  if (w.started) {
    const st = spanMs(w.scheduled, w.started);
    return { scheduling, start: st === null ? 'container start time not reported' : `container started ${formatMs(st)} after scheduling` };
  }
  if (KUBE_NOT_RUNNING.has(w.state)) {
    const st = spanMs(w.scheduled, now);
    return { scheduling, start: `container starting${st === null ? '' : ` for ${formatMs(st)}`} (images, inputs)${reason}` };
  }
  return { scheduling, start: 'container start time not reported' };
}

/** A measured latency distribution, or "not measured yet" (never an invented number). */
export function latencyText(lat: KubeLatency | undefined): string {
  if (!lat || !(lat.n > 0) || !Number.isFinite(lat.p50_ms) || !Number.isFinite(lat.p95_ms)) return 'not measured yet';
  return `p50 ${formatMs(lat.p50_ms)} · p95 ${formatMs(lat.p95_ms)} (n=${lat.n}, measured)`;
}

/** Jobs that hold a slot but whose check container is not running yet. */
export function kubeNotRunning(k: KubeStatus): number {
  return kubeStateSummary(k.states).reduce((n, s) => (KUBE_NOT_RUNNING.has(s.state) ? n + s.count : n), 0);
}

/** Backpressure: slots the worker stops advertising while Kubernetes does not start the Jobs it already has. */
export function withheldText(k: KubeStatus): string {
  const waiting = kubeNotRunning(k);
  if (!k.withheld) {
    return `no slots withheld (${waiting} of at most ${k.max_pending} Jobs waiting to run)`;
  }
  return (
    `${k.withheld} of ${k.max_jobs} slots withheld: ${waiting} Jobs are not running yet (limit ${k.max_pending}), ` +
    'so the worker takes no new work until Kubernetes starts them; further assignments wait in the Aheadloop queue'
  );
}

/** The Kubernetes BuildKit builder, if the worker offers image builds. */
export function kubeBuilderText(c: WorkerCapabilities): string {
  const b = c.build;
  if (b?.executor === 'kubernetes' && b.profile?.startsWith('kubernetes-buildkit/')) {
    return `BuildKit builder in Kubernetes (${b.profile.split(';')[0]}; per-Pod limits)`;
  }
  if (b?.executor) return `builder ${b.executor} (not a Kubernetes BuildKit builder)`;
  return 'no image builder (image builds are not offered)';
}

/* ---------- organization and governance ---------- */

/** "used/limit" with "–" for no limit (a missing limit is not zero). */
export function usedOf(used: number, limit?: number, unit = ''): string {
  const u = Number.isInteger(used) ? String(used) : used.toFixed(1);
  return limit ? `${u}/${limit}${unit}` : `${u}${unit} / –`;
}

/** Pressure of a scope against its hard limits (measured usage only). */
export function quotaTone(q: QuotaView): Tone {
  const l = q.limits;
  const ratios = [
    l.slots ? q.running.slots / l.slots : 0,
    l.cpus ? q.running.cpus / l.cpus : 0,
    l.memory_mb ? q.running.memory_mb / l.memory_mb : 0,
    l.sessions ? q.sessions / l.sessions : 0,
    l.pending_requests ? q.pending_requests / l.pending_requests : 0,
  ];
  const r = Math.max(...ratios);
  if (r >= 1) return 'block';
  if (r >= 0.8) return 'run';
  return Object.values(l).some((v) => v) ? 'ok' : 'muted';
}

export function rejectionsText(r?: Record<string, number>): string {
  if (!r) return '—';
  const parts = Object.entries(r)
    .filter(([, n]) => n > 0)
    .sort((a, b) => b[1] - a[1])
    .map(([k, n]) => `${n} ${k.replace('_', ' ')}`);
  return parts.length ? parts.join(' · ') : '—';
}

export function poolAccessText(p: OrgPool): string {
  if (!p.restricted) return 'shared: every project without a pinned pool';
  const t = p.teams?.length ? `teams ${p.teams.join(', ')}` : '';
  const pr = p.projects?.length ? `projects ${p.projects.join(', ')}` : '';
  return `restricted to ${[t, pr].filter(Boolean).join('; ') || 'what you may not see'}`;
}

export function auditTone(outcome: string): Tone {
  return outcome === 'allowed' ? 'ok' : outcome === 'denied' ? 'fail' : 'muted';
}

/** Scope keys are shown with their kind first: "team backend". */
export function scopeText(scope: string): string {
  if (scope === 'org') return 'organization';
  const [kind, name] = scope.split('/', 2);
  return name ? `${kind} ${name}` : scope;
}

/* ---------- CI-integrated verification: session kinds, source provenance ---------- */

/** Agent names the engine treats as a person at a terminal (engine SessionKind). */
const DEVELOPER_AGENTS = ['', 'manual', 'developer', 'human', 'cli', 'unknown', 'none'];

/**
 * Developer, coding-agent or CI session. The engine's `session_kind` wins;
 * without it (older servers) the engine's rule is applied to the session.
 */
export function sessionKindOf(it: { session: SessionItem['session']; session_kind?: SessionKind }): SessionKind {
  if (it.session_kind === 'developer' || it.session_kind === 'agent' || it.session_kind === 'ci') return it.session_kind;
  const s = it.session;
  if (s.kind === 'ci') return 'ci';
  if (s.provider) return 'agent';
  return DEVELOPER_AGENTS.includes((s.agent ?? '').toLowerCase()) ? 'developer' : 'agent';
}

export const SESSION_KIND_LABEL: Record<SessionKind, string> = {
  developer: 'developer',
  agent: 'coding agent',
  ci: 'CI',
};

/** Who is behind the session, as the agent column shows it. */
export function sessionAgentLabel(it: { session: SessionItem['session']; session_kind?: SessionKind }): string {
  if (sessionKindOf(it) === 'ci') return ciProviderLabel(it.session.ci?.provider);
  return providerLabel(it.session.provider);
}

/** The CI system's name (reported by the CI identity). */
export function ciProviderLabel(p: string | undefined): string {
  switch (p) {
    case 'github-actions':
      return 'GitHub Actions';
    case 'gitlab-ci':
      return 'GitLab CI';
    case 'jenkins':
      return 'Jenkins';
    case undefined:
    case '':
    case 'generic':
      return 'CI';
    default:
      return claimText(p);
  }
}

/**
 * A reported value, as text. Values that look like URLs or carry
 * credentials are withheld: the console never shows or links them.
 */
export function claimText(v: string): string {
  return /:\/\/|[^\s/@]+:[^\s/@]+@/.test(v) ? '(withheld: looks like a URL or credential)' : v;
}

/** A commit or tree id, shortened (the full id belongs in a title). */
export function shortCommit(sha: string | undefined, n = 12): string {
  if (!sha) return '—';
  return sha.length > n ? sha.slice(0, n) : sha;
}

/** A record id shortened for labels: kind prefix plus 8 characters. */
export function shortId(id: string | undefined): string {
  if (!id) return '?';
  const m = /^([a-z]+_)(.+)$/.exec(id);
  if (!m) return id.length > 12 ? id.slice(0, 12) : id;
  const rest = m[2] ?? '';
  return m[1] + (rest.length > 8 ? rest.slice(0, 8) : rest);
}

/** One reported fact of a CI run; always a claim, never verified here. */
export interface ClaimRow {
  label: string;
  value: string;
  claimed: true;
}

/** The CI run's reported fields, in reading order; absent fields are left out. */
export function ciContextRows(ctx: CIContext | undefined): ClaimRow[] {
  if (!ctx) return [];
  const pr = ctx.pull_request?.replace(/^#/, '');
  const rows: [string, string | undefined][] = [
    ['CI system', ctx.provider ? ciProviderLabel(ctx.provider) : undefined],
    ['Repository', ctx.repository],
    ['Run', ctx.run_id ? `${ctx.run_id}${ctx.run_attempt ? ` (attempt ${ctx.run_attempt})` : ''}` : undefined],
    ['Workflow / job', [ctx.workflow, ctx.job].filter(Boolean).join(' / ') || undefined],
    ['Event', ctx.event],
    ['Ref', ctx.ref],
    ['Pull request', pr ? `#${pr}` : undefined],
    ['Head ref', ctx.head_ref],
    ['Base ref', ctx.base_ref],
    ['Head SHA', ctx.head_sha],
    ['Base SHA', ctx.base_sha],
  ];
  return rows.filter((r): r is [string, string] => !!r[1]).map(([label, value]) => ({ label, value: claimText(value), claimed: true }));
}

/** "org/repo · PR #12 · run 42 (attempt 2)", or null when nothing was reported. */
export function ciContextSummary(ctx: CIContext | undefined): string | null {
  if (!ctx) return null;
  const pr = ctx.pull_request?.replace(/^#/, '');
  const parts = [
    ctx.repository ? claimText(ctx.repository) : '',
    pr ? `PR #${claimText(pr)}` : ctx.ref ? claimText(ctx.ref) : '',
    ctx.run_id ? `run ${claimText(ctx.run_id)}${ctx.run_attempt ? ` (attempt ${claimText(ctx.run_attempt)})` : ''}` : '',
  ].filter(Boolean);
  return parts.length ? parts.join(' · ') : null;
}

/**
 * The source binding of a request in one line. Only status "verified" is a
 * binding the server checked from content; anything else is not verified.
 */
export function sourceProvenance(src: SourceProvenance | undefined): { label: string; tone: Tone; verified: boolean } | null {
  if (!src) return null;
  const commit = src.commit ? `commit ${shortCommit(src.commit)}` : 'the reported commit';
  const problem = src.problem ? `: ${src.problem}` : '';
  switch (src.status) {
    case 'verified': {
      const lfs = src.lfs_files ? ` (${src.lfs_files} Git LFS)` : '';
      const excl = src.excluded ? ` · ${src.excluded} excluded by snapshot rules` : '';
      return { label: `${commit} verified: ${src.files} files${lfs}${excl}`, tone: 'ok', verified: true };
    }
    case 'dirty':
      return { label: `checkout differs from ${commit}${src.differences ? ` (${src.differences} differences)` : ''}; not verified${problem}`, tone: 'fail', verified: false };
    case 'mismatch':
      return { label: `snapshot does not match ${commit}; not verified${problem}`, tone: 'fail', verified: false };
    case 'unsupported':
      return { label: `source binding not verifiable${problem}`, tone: 'muted', verified: false };
    default:
      return { label: `source ${src.status}; not verified${problem}`, tone: 'muted', verified: false };
  }
}

/** Short form for tables: "commit abc123…" only when verified. */
export function sourceShort(src: SourceProvenance | undefined): { label: string; verified: boolean } | null {
  if (!src) return null;
  if (src.status === 'verified') return { label: `commit ${shortCommit(src.commit, 10)} verified`, verified: true };
  return { label: `source ${src.status} (not verified)`, verified: false };
}

/** Listed differences of an unverified checkout, bounded; null when none. */
export function sourceDifferences(src: SourceProvenance | undefined, max = 5): string | null {
  if (!src) return null;
  const parts: string[] = [];
  let listed = 0;
  for (const [what, xs] of [
    ['modified', src.modified],
    ['missing', src.missing],
    ['untracked', src.untracked],
    ['submodules', src.status === 'verified' ? undefined : src.submodules],
  ] as const) {
    if (!xs?.length) continue;
    listed += xs.length;
    parts.push(`${what}: ${xs.slice(0, max).join(', ')}${xs.length > max ? ` (+${xs.length - max})` : ''}`);
  }
  if (!parts.length) return null;
  const more = src.differences && src.differences > listed ? ` · ${src.differences - listed} more not listed` : '';
  return parts.join(' · ') + more;
}

/**
 * How the claimed pull request head relates to the verified commit. Only
 * "commit" and "merge-parent" were checked; anything else is a claim.
 */
export function headClaim(src: SourceProvenance | undefined): { label: string; verified: boolean } | null {
  if (!src?.head) return null;
  const sha = src.context?.head_sha ? ` ${shortCommit(claimText(src.context.head_sha))}` : '';
  if (src.status !== 'verified') return { label: `reported PR head${sha} (claimed; the source is not verified)`, verified: false };
  switch (src.head) {
    case 'commit':
      return { label: `reported PR head${sha} is the verified commit`, verified: true };
    case 'merge-parent':
      return { label: `reported PR head${sha} is a parent of the verified merge commit`, verified: true };
    default:
      return { label: `reported PR head${sha} is not the verified commit or its parent (claimed, not verified)`, verified: false };
  }
}

/** Which gate policy evaluated a request. */
export function gatePolicyLabel(r: { gate?: string }): string {
  if (r.gate === 'ci') return 'CI merge policy';
  return r.gate ? r.gate : 'standard';
}

export const FRESH_LABEL = 'fresh execution required';

/**
 * Where a check's result came from. A reused result names its origin
 * execution and is never shown as executed; a fresh requirement that was
 * not met (reused or shared) is shown as a contradiction, not as success.
 * No time saved is estimated.
 */
export function checkProvenance(c: CheckState): { label: string; tone: Tone } | null {
  const unmet = c.fresh ? ' although a fresh execution was required' : '';
  switch (c.disposition) {
    case 'reused':
      return { label: `reused from execution ${shortId(c.cache?.origin?.attempt)}${unmet}`, tone: c.fresh ? 'fail' : 'reuse' };
    case 'shared':
      return { label: `${DISPOSITION_LABEL.shared}${unmet}`, tone: c.fresh ? 'fail' : 'muted' };
    case 'executed':
      return { label: DISPOSITION_LABEL.executed, tone: 'muted' };
    default:
      return c.fresh ? { label: FRESH_LABEL, tone: 'muted' } : null;
  }
}

/** Compact per-check markers for tables: reused, shared, fresh. */
export function provenanceBadges(c: CheckState): { label: string; tone: Tone; title: string }[] {
  const out: { label: string; tone: Tone; title: string }[] = [];
  const full = checkProvenance(c)?.label ?? '';
  if (c.disposition === 'reused') out.push({ label: 'reused', tone: c.fresh ? 'fail' : 'reuse', title: full });
  else if (c.disposition === 'shared') out.push({ label: 'shared', tone: c.fresh ? 'fail' : 'muted', title: full });
  if (c.fresh) out.push({ label: 'fresh', tone: c.disposition === 'reused' || c.disposition === 'shared' ? 'fail' : 'muted', title: FRESH_LABEL });
  return out;
}
