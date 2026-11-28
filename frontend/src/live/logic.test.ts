import { describe, expect, it } from 'vitest';
import type { AssignmentInfo, CheckState, Dist, GateResult, LiveEvent, SessionItem, VerificationRequest, WorkerInfo } from './contract';
import { SSEParser } from './client';
import type { CacheAnalytics, OrgPool, QuotaView } from './contract';
import type { KubeStatus, KubeWorkload } from './contract';
import type { SourceProvenance } from './contract';
import {
  checkProvenance,
  ciContextRows,
  ciContextSummary,
  ciProviderLabel,
  claimText,
  FRESH_LABEL,
  gatePolicyLabel,
  headClaim,
  provenanceBadges,
  sessionAgentLabel,
  sessionKindOf,
  shortCommit,
  shortId,
  sourceDifferences,
  sourceProvenance,
  sourceShort,
  isKubernetes,
  kubeBuilderText,
  kubeDelayText,
  kubeNotRunning,
  kubeStateSummary,
  kubeStateText,
  kubeStateTone,
  latencyText,
  withheldText,
  auditTone,
  poolAccessText,
  quotaTone,
  rejectionsText,
  scopeText,
  usedOf,
  assignmentActive,
  assignmentText,
  builderText,
  capacityText,
  transferText,
  workerTone,
  fleetCapacity,
  generationText,
  workerSlots,
  applicability,
  attention,
  cacheText,
  changeText,
  consumedText,
  completionState,
  countChecks,
  dispositionCounts,
  dispositionOf,
  formatBytes,
  formatMeasure,
  kindLabel,
  outputText,
  gateSummary,
  measured,
  mergeEvents,
  requestOutcome,
  reuseRate,
  sessionActivity,
  snapshotHistory,
  sourceText,
} from './logic';

const ev = (seq: number): LiveEvent => ({ seq, time: new Date(seq * 1000).toISOString(), type: 'verification.started' });

const check = (name: string, status: CheckState['status'], required = true): CheckState => ({
  check: name,
  required,
  cacheable: true,
  status,
  identity: 'id-' + name,
  image: 'img',
  image_id: 'sha256:x',
  exit_code: status === 'failed' ? 1 : 0,
});

const req = (over: Partial<VerificationRequest>): VerificationRequest => ({
  id: 'req_1',
  session_id: 'sess_1',
  project_id: 'p',
  snapshot: 'aaaa',
  snapshot_files: 3,
  snapshot_bytes: 100,
  policy_revision: 'pol_1',
  config_digest: 'd',
  state: 'completed',
  result: 'passed',
  created_at: '2026-11-26T10:00:00Z',
  checks: [check('build', 'passed')],
  ...over,
});

const item = (over: Omit<Partial<SessionItem>, 'session'> & { session?: Partial<SessionItem['session']> }): SessionItem => ({
  active_requests: 0,
  ...over,
  session: {
    id: 'sess_1',
    project_id: 'p',
    workspace: '/w',
    agent: 'a',
    developer: 'd',
    team: 't',
    state: 'active',
    created_at: '2026-11-26T10:00:00Z',
    blocking_instrumentation: 'integration',
    blocked_ms: 0,
    blocked_declared_ms: 0,
    blocked_integration_ms: 0,
    ...over.session,
  },
});

describe('mergeEvents', () => {
  it('never duplicates, keeps order and bounds memory', () => {
    const a = mergeEvents([], [ev(3), ev(1), ev(2)], 10);
    expect(a.map((e) => e.seq)).toEqual([1, 2, 3]);
    const b = mergeEvents(a, [ev(2), ev(3), ev(4)], 10); // reconnect replays overlap
    expect(b.map((e) => e.seq)).toEqual([1, 2, 3, 4]);
    expect(mergeEvents(b, [ev(2)], 10)).toBe(b); // nothing new: same array
    expect(mergeEvents(b, [ev(5), ev(6)], 3).map((e) => e.seq)).toEqual([4, 5, 6]);
  });
});

describe('requestOutcome keeps every distinction', () => {
  it('maps states without collapsing them', () => {
    expect(requestOutcome(req({ state: 'superseded', result: undefined }))).toBe('superseded');
    expect(requestOutcome(req({ state: 'interrupted', result: undefined }))).toBe('interrupted');
    expect(requestOutcome(req({ state: 'cancelled', result: undefined }))).toBe('cancelled');
    expect(requestOutcome(req({ result: 'incomplete' }))).toBe('incomplete');
    expect(requestOutcome(req({ result: 'failed' }))).toBe('failed');
    expect(requestOutcome(req({ state: 'active', result: undefined, checks: [check('build', 'running')] }))).toBe('running');
    expect(requestOutcome(req({ state: 'active', result: undefined, checks: [check('build', 'failed'), check('test', 'waiting')] }))).toBe('failing');
  });
  it('optional failures never fail a request', () => {
    expect(requestOutcome(req({ state: 'active', result: undefined, checks: [check('lint', 'failed', false), check('build', 'running')] }))).toBe('running');
    expect(countChecks([check('lint', 'failed', false), check('build', 'passed')])).toMatchObject({ total: 1, passed: 1, failed: 0 });
  });
});

describe('gates and applicability', () => {
  const g = (verdicts: GateResult['verdicts'], state: GateResult['state']): GateResult => ({ state, snapshot: 'aaaa', verdicts, session: 's', mode: 'workspace', advisory: '' });
  it('summarises verdicts and never counts a missing result as satisfied', () => {
    const s = gateSummary(
      g(
        [
          { check: 'build', status: 'passed', evidence: 'ev_1' },
          { check: 'it', status: 'missing', request: '', reason: 'no request' },
          { check: 'test', status: 'in_flight' },
        ],
        'unknown',
      ),
    );
    expect(s).toMatchObject({ required: 3, satisfied: 1, unknown: ['it'], pending: ['test'] });
    expect(gateSummary(g(null, 'unknown')).required).toBe(0);
  });
  it('names the evidence scope', () => {
    expect(applicability({ check: 'it', status: 'passed', evidence: 'ev_9', request: 'req_2', applied: 'executed' })).toBe('executed for request req_2; evidence ev_9');
    const reused = applicability({ check: 'b', status: 'passed', evidence: 'ev_1', request: 'req_3', applied: 'reused', origin_attempt: 'att_7' });
    expect(reused).toContain('reused result of execution att_7');
    expect(reused).not.toContain('executed for');
    expect(applicability({ check: 'b', status: 'invalid_evidence', reason: 'evidence was not produced for this verification request' })).toContain('fails closed');
  });
});

describe('snapshots', () => {
  it('derives distinct snapshots in order', () => {
    const h = snapshotHistory([
      req({ id: 'req_3', snapshot: 'bbbb', created_at: '2026-11-26T10:02:00Z' }),
      req({ id: 'req_1', snapshot: 'aaaa', created_at: '2026-11-26T10:00:00Z' }),
      req({ id: 'req_2', snapshot: 'aaaa', created_at: '2026-11-26T10:01:00Z' }),
    ]);
    expect(h.map((s) => [s.ordinal, s.hash, s.requests])).toEqual([
      [1, 'aaaa', ['req_1', 'req_2']],
      [2, 'bbbb', ['req_3']],
    ]);
    expect(h[0]?.latest.id).toBe('req_2');
  });
});

describe('sessions', () => {
  it('never invents agent activity', () => {
    expect(sessionActivity(item({}))).toBe('no-signal');
    expect(sessionActivity(item({ active_requests: 1 }))).toBe('verifying');
    expect(sessionActivity(item({ blocked_now: { session: 'sess_1', request: 'req_1', kind: 'integration', since: '2026-11-26T10:00:00Z' } }))).toBe('blocked');
    expect(sessionActivity(item({ session: { state: 'ended' } }))).toBe('ended');
  });
  it('an ended session is verified only by a passed completion gate', () => {
    expect(completionState(item({ session: { state: 'ended' } }).session).verified).toBe(false);
    const c = { at: '2026-11-26T10:00:00Z', mode: 'block' as const, decision: 'allow' as const, waited_ms: 0, why: '' };
    expect(completionState(item({ session: { state: 'ended', completion: { ...c, gate: 'failed' } } }).session)).toMatchObject({ verified: false, tone: 'fail' });
    expect(completionState(item({ session: { state: 'ended', completion: { ...c, gate: 'pending' } } }).session).verified).toBe(false);
    expect(completionState(item({ session: { state: 'ended', completion: { ...c, gate: 'not_evaluated' } } }).session).verified).toBe(false);
    expect(completionState(item({ session: { state: 'ended', completion: { ...c, gate: 'passed' } } }).session).verified).toBe(true);
  });
  it('lists sessions that need attention', () => {
    const a = attention([
      item({ session: { id: 'ok' }, last_request: req({}) }),
      item({ session: { id: 'fail' }, last_request: req({ result: 'failed', checks: [check('test', 'failed')] }) }),
      item({ session: { id: 'wait' }, blocked_now: { session: 'wait', request: 'req_1', kind: 'declared', since: '2026-11-26T10:00:00Z' } }),
    ]);
    expect(a.map((x) => [x.kind, x.session])).toEqual([
      ['blocked', 'wait'],
      ['failing', 'fail'],
    ]);
  });
});

describe('measurements', () => {
  it('unknown is not zero', () => {
    const empty: Dist = { count: 0, p50_ms: null, p90_ms: null, max_ms: null, sum_ms: null };
    expect(measured(empty, 'p50_ms', 'queue times')).toEqual({ kind: 'unavailable', reason: 'no queue times recorded yet' });
    expect(measured({ count: 2, p50_ms: 0, p90_ms: 5, max_ms: 5, sum_ms: 5 }, 'p50_ms', 'x')).toEqual({ kind: 'measured', ms: 0, count: 2 });
  });
});

describe('reuse, caches and incremental verification', () => {
  it('keeps reused results visually and textually distinct from executions', () => {
    const reused: CheckState = {
      ...check('build', 'passed'),
      disposition: 'reused',
      cache: { status: 'hit', lookup_ns: 1200, origin: { evidence: 'ev_1', attempt: 'att_1', finished_at: '2026-11-26T10:00:00Z', duration_ms: 4200 } },
    };
    const executed: CheckState = { ...check('test', 'passed'), disposition: 'executed', cache: { status: 'miss', reason: 'invalidated: source inputs changed', lookup_ns: 900 } };
    expect(dispositionOf(reused)).toEqual({ label: 'reused result', tone: 'reuse' });
    expect(dispositionOf(executed).tone).not.toBe('reuse');
    expect(cacheText(reused)).toContain('reused execution att_1');
    expect(cacheText(executed)).toBe('miss: invalidated: source inputs changed');
    expect(dispositionCounts([reused, executed, { ...check('x', 'running'), disposition: 'executed' }])).toBe('1 executed · 1 reused');
    expect(dispositionOf(check('old', 'passed')).label).toBe('—');
    expect(cacheText(check('old', 'passed'))).toContain('recorded by an earlier version');
  });
  it('describes input changes and identity sources without inventing them', () => {
    expect(changeText(check('a', 'passed'))).toBeNull();
    expect(changeText({ ...check('a', 'passed'), change: { since: 'req_1', unchanged: true } })).toBe('inputs unchanged since req_1');
    expect(changeText({ ...check('a', 'passed'), change: { since: 'req_1', unchanged: false, components: ['source inputs'], paths: ['svc/a/x.go'], more: 2 } })).toBe(
      'changed since req_1: source inputs: svc/a/x.go (+2 more)',
    );
    const inputs = { schema: 'v2', project: 'p', policy: 'pol', check: 'a', check_digest: 'd', source_digest: 's', environment: { executor: 'docker', image_ref: 'i', image_id: 'x' } };
    expect(sourceText({ ...check('a', 'passed'), inputs: { ...inputs, source: 'declared', source_files: 4 } })).toBe('declared inputs (4 files)');
    expect(sourceText({ ...check('a', 'passed'), inputs: { ...inputs, source: 'snapshot', source_files: 40 } })).toBe('whole snapshot (40 files)');
  });
  it('shows an unknown reuse rate as unknown, never as zero', () => {
    const none = { reuse_rate: null } as CacheAnalytics;
    expect(reuseRate(none)).toBe('—');
    expect(reuseRate({ reuse_rate: 0.6667 } as CacheAnalytics)).toBe('66.7%');
    expect(formatMeasure({ unit: 'us', count: 0, p50: null, p90: null, max: null }, 'p50')).toBe('—');
    expect(formatMeasure({ unit: 'us', count: 3, p50: 12.4, p90: 20, max: 1500 }, 'p50')).toBe('12 µs');
    expect(formatMeasure({ unit: 'us', count: 3, p50: 12.4, p90: 20, max: 1500 }, 'max')).toBe('1.5 ms');
  });
});

describe('byte formatting', () => {
  it('uses binary units up to GiB', () => {
    expect(formatBytes(20 * 1024 ** 3)).toBe('20.0 GiB');
    expect(formatBytes(1536)).toBe('1.5 KiB');
  });
});

describe('SSE parser (fetch-based stream)', () => {
  it('parses events across chunk boundaries and drops heartbeats', () => {
    const p = new SSEParser();
    expect(p.push(': heartbeat\n\nid: 7\nevent: aheadl')).toEqual([]);
    const out = p.push('oop\ndata: {"seq":7}\n\nevent: daemon\ndata: {"state":"down"}\r\n\r\n');
    expect(out).toEqual([
      { event: 'aheadloop', data: '{"seq":7}', id: '7' },
      { event: 'daemon', data: '{"state":"down"}' },
    ]);
    expect(p.push('data: a\ndata: b\n\n')).toEqual([{ event: 'message', data: 'a\nb' }]);
  });
});

describe('artifacts', () => {
  it('describes published and consumed artifacts by identity, never as a verdict', () => {
    expect(kindLabel({ ...check('img', 'passed'), kind: 'image' })).toBe('image build');
    expect(kindLabel({ ...check('deps', 'passed'), kind: 'dependencies' })).toBe('dependency preparation');
    expect(kindLabel(check('t', 'passed'))).toBeNull();
    expect(outputText({ name: 'vendor', kind: 'directory', digest: 'a'.repeat(64), artifact: 'art_1', size: 2048, files: 3 })).toBe('vendor: directory aaaaaaaaaaaa, 2.0 KiB, 3 files');
    expect(outputText({ name: 'image', kind: 'image', digest: 'sha256:' + 'b'.repeat(64), artifact: 'art_2', size: 0 })).toBe('image: image bbbbbbbbbbbb');
    expect(consumedText({ mount: '/workspace/vendor', producer: 'deps', output: 'vendor', artifact: 'art_1', kind: 'directory', digest: 'c'.repeat(64), size: 1 })).toBe(
      'deps.vendor cccccccccccc at /workspace/vendor (read-only)',
    );
    expect(consumedText({ mount: '(image)', producer: 'image', output: 'image', artifact: 'art_2', kind: 'image', digest: 'sha256:' + 'd'.repeat(64), size: 0 })).toBe(
      'runs in image image (dddddddddddd)',
    );
  });
});

describe('distributed operation', () => {
  const w = (id: string, state: WorkerInfo['state'], used: number, slots: number, extra: Partial<WorkerInfo['capabilities']> = {}): WorkerInfo => ({
    id,
    state,
    used_slots: used,
    used_cpus: used,
    used_memory_mb: 0,
    registered_at: '2026-01-01T00:00:00Z',
    completed: 0,
    lost: 0,
    stale_rejected: 0,
    capabilities: { os: 'linux', arch: 'arm64', environment: {}, slots, cpus: 4, memory_mb: 4096, run_limits: true, cache_max_bytes: 0, cache_bytes: 0, healthy: state === 'healthy', ...extra },
  });
  it('counts only healthy workers as available capacity', () => {
    expect(workerSlots(w('a', 'healthy', 1, 3)).free).toBe(2);
    expect(workerSlots(w('b', 'unhealthy', 0, 3)).free).toBe(0);
    expect(fleetCapacity([w('a', 'healthy', 1, 3), w('b', 'unhealthy', 0, 3), w('c', 'offline', 0, 2)])).toEqual({ healthy: 1, total: 3, freeSlots: 2, usedSlots: 1 });
  });
  const a = (state: AssignmentInfo['state'], outcome?: string, generation = 1): AssignmentInfo => ({
    id: 'asg_1',
    kind: 'run',
    attempt: 'att_1',
    project: 'p',
    check: 't',
    generation,
    state,
    retry_safe: true,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    epoch: 'ep_1',
    ...(outcome ? { outcome } : {}),
  });
  it('never presents a non-completed assignment as a verdict', () => {
    expect(assignmentText(a('completed', 'passed')).tone).toBe('ok');
    expect(assignmentText(a('completed', 'failed')).tone).toBe('fail');
    for (const s of ['lost', 'interrupted', 'failed', 'cancelled', 'running'] as const) {
      expect(assignmentText(a(s)).tone).not.toBe('ok');
    }
    expect(assignmentText(a('interrupted')).label).toContain('never passed');
    expect(assignmentActive(a('accepted'))).toBe(true);
    expect(assignmentActive(a('lost'))).toBe(false);
  });
  it('shows reassignment generations', () => {
    expect(generationText({ generation: 1 })).toBeNull();
    expect(generationText({ generation: 2 })).toContain('fenced off');
  });
  it('never claims unverified builder limits', () => {
    expect(builderText(w('a', 'healthy', 0, 1).capabilities)).toBe('no builder');
    expect(builderText(w('a', 'healthy', 0, 1, { build: { executor: 'docker' } }).capabilities)).toContain('not enforced');
    expect(builderText(w('a', 'healthy', 0, 1, { build: { executor: 'docker' }, builder_limits: { cpus: 2, memory_mb: 2048 } }).capabilities)).toContain('enforced');
  });
});

describe('workers and transfer', () => {
  const w = (state: WorkerInfo['state'], observed?: { load1: number; mem_available_mb: number }): WorkerInfo => ({
    id: 'w1',
    state,
    used_slots: 1,
    used_cpus: 1,
    used_memory_mb: 512,
    registered_at: '2026-01-01T00:00:00Z',
    completed: 0,
    lost: 0,
    stale_rejected: 0,
    capabilities: {
      os: 'linux',
      arch: 'arm64',
      environment: {},
      slots: 2,
      cpus: 2,
      memory_mb: 2048,
      run_limits: true,
      cache_max_bytes: 0,
      cache_bytes: 0,
      healthy: true,
      ...(observed ? { observed: { ...observed, measured_at: '2026-01-01T00:00:00Z' } } : {}),
    },
  });
  it('distinguishes reservations from measured utilization', () => {
    expect(capacityText(w('healthy')).observed).toBe('host utilization not measurable');
    expect(capacityText(w('healthy', { load1: 0.5, mem_available_mb: 900 })).observed).toContain('measured');
    expect(capacityText(w('healthy')).reserved).toContain('1.0/2 CPU');
  });
  it('lifecycle states never look healthy', () => {
    for (const s of ['draining', 'drained', 'disabled', 'revoked', 'unavailable', 'incompatible'] as const) {
      expect(workerTone(w(s))).not.toBe('ok');
    }
  });
  it('describes transfers as measured', () => {
    expect(transferText(undefined)).toBeNull();
    expect(transferText({ bytes_downloaded: 2048, objects_fetched: 2, objects_reused: 5, bytes_uploaded: 0, tree_reused: true, materialize_mode: 'reflink', materialize_ms: 3, fetch_ms: 1 })).toContain('input tree reused');
  });
});

describe('organization and governance', () => {
  const q = (over: Partial<QuotaView>): QuotaView => ({ scope: 'team/backend', limits: {}, running: { slots: 0, cpus: 0, memory_mb: 0 }, sessions: 0, pending_requests: 0, queued_executions: 0, ...over });
  it('never shows a missing limit as zero', () => {
    expect(usedOf(3, undefined)).toBe('3 / –');
    expect(usedOf(3, 0)).toBe('3 / –');
    expect(usedOf(2, 4)).toBe('2/4');
    expect(usedOf(1.5, 2, ' CPU')).toBe('1.5/2 CPU');
  });
  it('rates quota pressure from measured usage only', () => {
    expect(quotaTone(q({}))).toBe('muted'); // no limits: nothing to compare
    expect(quotaTone(q({ limits: { slots: 4 }, running: { slots: 1, cpus: 1, memory_mb: 256 } }))).toBe('ok');
    expect(quotaTone(q({ limits: { slots: 4 }, running: { slots: 4, cpus: 4, memory_mb: 1024 } }))).toBe('block');
    expect(quotaTone(q({ limits: { cpus: 10 }, running: { slots: 9, cpus: 8.5, memory_mb: 0 } }))).toBe('run');
    expect(quotaTone(q({ limits: { sessions: 2 }, sessions: 2 }))).toBe('block');
  });
  it('lists refusals without inventing zeros', () => {
    expect(rejectionsText(undefined)).toBe('—');
    expect(rejectionsText({ rate: 0 })).toBe('—');
    expect(rejectionsText({ pending_requests: 2, rate: 5 })).toBe('5 rate · 2 pending requests');
  });
  it('describes pool access and audit outcomes', () => {
    const p: OrgPool = { name: 'gpu', restricted: true, workers: ['w1'], teams: ['ml'], projects: null, capacity: { workers: 1, healthy: 1, slots: 2, used_slots: 0, cpus: 2, used_cpus: 0, memory_mb: 2048, used_memory_mb: 0, platforms: null, builders: 0 } };
    expect(poolAccessText(p)).toBe('restricted to teams ml');
    expect(poolAccessText({ ...p, restricted: false })).toContain('shared');
    expect(poolAccessText({ ...p, teams: null })).toContain('may not see');
    expect(auditTone('denied')).toBe('fail');
    expect(auditTone('allowed')).toBe('ok');
    expect(scopeText('team/backend')).toBe('team backend');
    expect(scopeText('org')).toBe('organization');
  });
});

describe('Kubernetes execution backend', () => {
  const kube = (extra: Partial<KubeStatus> = {}): KubeStatus => ({
    cluster: 'kind-dev',
    api_version: 'v1.31.0',
    namespace: 'aheadloop',
    states: {},
    max_jobs: 4,
    max_pending: 2,
    create_per_second: 5,
    created: 0,
    deleted: 0,
    api_errors: 0,
    api_requests: 0,
    measured_at: '2026-01-01T00:01:00Z',
    ...extra,
  });
  const worker = (caps: Partial<WorkerInfo['capabilities']>): WorkerInfo => ({
    id: 'w1',
    state: 'healthy',
    used_slots: 0,
    used_cpus: 0,
    used_memory_mb: 0,
    registered_at: '2026-01-01T00:00:00Z',
    completed: 0,
    lost: 0,
    stale_rejected: 0,
    capabilities: { os: 'linux', arch: 'amd64', environment: {}, slots: 4, cpus: 8, memory_mb: 8192, run_limits: true, cache_max_bytes: 0, cache_bytes: 0, healthy: true, ...caps },
  });
  const job = (extra: Partial<KubeWorkload>): KubeWorkload => ({
    job: 'al-1',
    assignment: 'asg_1',
    generation: 1,
    kind: 'run',
    state: 'pending',
    cpus: 1,
    memory_mb: 512,
    created: '2026-01-01T00:00:00Z',
    ...extra,
  });
  const now = Date.parse('2026-01-01T00:01:00Z');

  it('recognises Kubernetes workers by executor or reported status', () => {
    expect(isKubernetes(worker({}))).toBe(false);
    expect(isKubernetes(worker({ environment: { executor: 'docker' } }))).toBe(false);
    expect(isKubernetes(worker({ environment: { executor: 'kubernetes' } }))).toBe(true);
    expect(isKubernetes(worker({ kubernetes: kube() }))).toBe(true);
  });

  it('summarises Job states in lifecycle order without zeros', () => {
    expect(kubeStateSummary(undefined)).toEqual([]);
    expect(kubeStateSummary({})).toEqual([]);
    expect(kubeStateSummary({ running: 2, pending: 1, finished: 0, zeta: 1, unschedulable: 3, creating: 1 })).toEqual([
      { state: 'creating', count: 1 },
      { state: 'pending', count: 1 },
      { state: 'unschedulable', count: 3 },
      { state: 'running', count: 2 },
      { state: 'zeta', count: 1 },
    ]);
    expect(kubeStateText({})).toBe('no Jobs');
    expect(kubeStateText({ finished: 0 })).toBe('no Jobs');
    expect(kubeStateText({ running: 1, pending: 2 })).toBe('2 pending · 1 running');
  });

  it('never gives a workload state a verdict tone', () => {
    for (const s of ['creating', 'pending', 'unschedulable', 'starting', 'running', 'collecting', 'finished', 'other']) {
      expect(['ok', 'fail']).not.toContain(kubeStateTone(s));
    }
    expect(kubeStateTone('unschedulable')).toBe('block');
  });

  it('separates Kubernetes scheduling delay from container start', () => {
    const pending = kubeDelayText(job({ state: 'pending' }), now);
    expect(pending.scheduling).toBe('waiting for Kubernetes scheduling for 1m 00s');
    expect(pending.start).toBe('not started');
    const unsched = kubeDelayText(job({ state: 'unschedulable', reason: '0/3 nodes are available: insufficient cpu' }), now);
    expect(unsched.scheduling).toContain('unschedulable for 1m 00s: 0/3 nodes are available');
    expect(kubeDelayText(job({ state: 'unschedulable' }), now).scheduling).toContain('no reason reported');
    const starting = kubeDelayText(job({ state: 'starting', scheduled: '2026-01-01T00:00:02Z' }), now);
    expect(starting.scheduling).toBe('scheduled after 2.0 s');
    expect(starting.start).toContain('container starting for 58 s');
    const running = kubeDelayText(job({ state: 'running', scheduled: '2026-01-01T00:00:02Z', started: '2026-01-01T00:00:05Z' }), now);
    expect(running).toEqual({ scheduling: 'scheduled after 2.0 s', start: 'container started 3.0 s after scheduling' });
    expect(kubeDelayText(job({ state: 'creating' }), now).scheduling).toContain('being created');
  });

  it('says "not reported" for missing or invalid timestamps instead of zero', () => {
    const noSched = kubeDelayText(job({ state: 'running' }), now);
    expect(noSched.scheduling).toBe('scheduling time not reported');
    expect(noSched.start).not.toMatch(/\d/);
    expect(kubeDelayText(job({ state: 'pending', created: 'garbage' }), now).scheduling).toBe('waiting for Kubernetes scheduling');
    expect(kubeDelayText(job({ state: 'pending' }), Number.NaN).scheduling).toBe('waiting for Kubernetes scheduling');
    expect(kubeDelayText(job({ state: 'starting', scheduled: '2026-01-01T00:00:02Z' }), Number.NaN).start).toBe('container starting (images, inputs)');
    expect(kubeDelayText(job({ state: 'running', scheduled: 'garbage', started: '2026-01-01T00:00:05Z' }), now)).toEqual({
      scheduling: 'scheduling time not reported',
      start: 'container start time not reported',
    });
  });

  it('distinguishes measured latencies from not-yet-measured ones', () => {
    expect(latencyText(undefined)).toBe('not measured yet');
    expect(latencyText({ p50_ms: 0, p95_ms: 0, n: 0 })).toBe('not measured yet');
    expect(latencyText({ p50_ms: Number.NaN, p95_ms: 1, n: 3 })).toBe('not measured yet');
    expect(latencyText({ p50_ms: 120, p95_ms: 1500, n: 7 })).toBe('p50 120 ms · p95 1.5 s (n=7, measured)');
  });

  it('explains withheld slots as backpressure', () => {
    expect(withheldText(kube())).toBe('no slots withheld (0 of at most 2 Jobs waiting to run)');
    const k = kube({ withheld: 2, states: { pending: 1, unschedulable: 1, running: 0 } });
    expect(kubeNotRunning(k)).toBe(2);
    expect(withheldText(k)).toContain('2 of 4 slots withheld');
    expect(withheldText(k)).toContain('Aheadloop queue');
  });

  it('reports the BuildKit builder only when the worker advertises it', () => {
    expect(kubeBuilderText(worker({}).capabilities)).toContain('no image builder');
    expect(kubeBuilderText(worker({ build: { executor: 'kubernetes', profile: 'kubernetes-buildkit/v1;buildkit=sha256:ab;sandbox=process' } }).capabilities)).toBe(
      'BuildKit builder in Kubernetes (kubernetes-buildkit/v1; per-Pod limits)',
    );
    expect(kubeBuilderText(worker({ build: { executor: 'kubernetes', profile: 'other' } }).capabilities)).toContain('not a Kubernetes BuildKit builder');
  });
});

describe('CI-integrated verification: session kinds', () => {
  it('uses the engine classification when present', () => {
    expect(sessionKindOf(item({ session_kind: 'ci' }))).toBe('ci');
    expect(sessionKindOf(item({ session_kind: 'developer', session: { provider: 'claude-code' } }))).toBe('developer');
    expect(sessionKindOf(item({ session_kind: 'agent', session: { agent: 'manual' } }))).toBe('agent');
  });
  it('falls back to the engine rule without session_kind', () => {
    expect(sessionKindOf(item({ session: { kind: 'ci', provider: 'claude-code' } }))).toBe('ci');
    expect(sessionKindOf(item({ session: { provider: 'codex', agent: 'manual' } }))).toBe('agent');
    for (const a of ['manual', 'developer', 'human', 'cli', 'unknown', 'none', '', 'Manual', 'CLI']) expect(sessionKindOf(item({ session: { agent: a } }))).toBe('developer');
    expect(sessionKindOf(item({ session: { agent: 'e2e-a' } }))).toBe('agent');
  });
  it('names the CI system for CI sessions and the agent provider otherwise', () => {
    expect(sessionAgentLabel(item({ session_kind: 'ci', session: { ci: { provider: 'github-actions' } } }))).toBe('GitHub Actions');
    expect(sessionAgentLabel(item({ session_kind: 'ci' }))).toBe('CI');
    expect(sessionAgentLabel(item({ session: { provider: 'claude-code' } }))).toBe('Claude Code');
    expect(sessionAgentLabel(item({ session: { agent: 'manual' } }))).toBe('CLI (manual)');
    expect(ciProviderLabel('gitlab-ci')).toBe('GitLab CI');
    expect(ciProviderLabel('generic')).toBe('CI');
    expect(ciProviderLabel('buildkite')).toBe('buildkite');
  });
});

describe('CI-integrated verification: reported context is a claim', () => {
  const ctx = {
    provider: 'github-actions',
    repository: 'acme/shop',
    run_id: '42',
    run_attempt: '2',
    workflow: 'ci',
    job: 'verify',
    event: 'pull_request',
    ref: 'refs/pull/7/merge',
    head_ref: 'feature',
    base_ref: 'main',
    pull_request: '7',
    head_sha: 'a'.repeat(40),
    base_sha: 'b'.repeat(40),
  };
  it('lists every reported field, each marked as claimed', () => {
    const rows = ciContextRows(ctx);
    expect(rows.map((r) => [r.label, r.value])).toEqual([
      ['CI system', 'GitHub Actions'],
      ['Repository', 'acme/shop'],
      ['Run', '42 (attempt 2)'],
      ['Workflow / job', 'ci / verify'],
      ['Event', 'pull_request'],
      ['Ref', 'refs/pull/7/merge'],
      ['Pull request', '#7'],
      ['Head ref', 'feature'],
      ['Base ref', 'main'],
      ['Head SHA', 'a'.repeat(40)],
      ['Base SHA', 'b'.repeat(40)],
    ]);
    expect(rows.every((r) => r.claimed)).toBe(true);
    expect(ciContextRows(undefined)).toEqual([]);
    expect(ciContextRows({ job: 'verify' }).map((r) => r.value)).toEqual(['verify']);
  });
  it('summarises a run in one line, or says nothing was reported', () => {
    expect(ciContextSummary(ctx)).toBe('acme/shop · PR #7 · run 42 (attempt 2)');
    expect(ciContextSummary({ repository: 'acme/shop', ref: 'refs/heads/main' })).toBe('acme/shop · refs/heads/main');
    expect(ciContextSummary({ pull_request: '#9' })).toBe('PR #9');
    expect(ciContextSummary({})).toBeNull();
    expect(ciContextSummary(undefined)).toBeNull();
  });
  it('never shows a URL or credential from a claim', () => {
    expect(claimText('https://forge.example/acme/shop')).toContain('withheld');
    expect(claimText('user:token@forge.example/acme')).toContain('withheld');
    expect(claimText('acme/shop')).toBe('acme/shop');
    expect(ciContextRows({ repository: 'https://x.example/a/b' })[0]?.value).toContain('withheld');
    expect(ciContextSummary({ repository: 'ssh://git@x.example/a' })).toContain('withheld');
  });
});

describe('CI-integrated verification: source provenance', () => {
  const src = (over: Partial<SourceProvenance>): SourceProvenance => ({
    status: 'verified',
    object_format: 'sha1',
    commit: '0123456789abcdef0123456789abcdef01234567',
    tree: 'fedcba9876543210fedcba9876543210fedcba98',
    snapshot: 'snap',
    files: 120,
    verified_at: '2026-11-26T10:00:00Z',
    reported_by: 'ci-acme',
    ...over,
  });
  it('a verified binding names the commit and file count', () => {
    expect(sourceProvenance(src({}))).toEqual({ label: 'commit 0123456789ab verified: 120 files', tone: 'ok', verified: true });
    expect(sourceProvenance(src({ lfs_files: 3, excluded: 2 }))?.label).toBe('commit 0123456789ab verified: 120 files (3 Git LFS) · 2 excluded by snapshot rules');
    expect(sourceShort(src({}))).toEqual({ label: 'commit 0123456789 verified', verified: true });
    expect(sourceProvenance(undefined)).toBeNull();
    expect(sourceShort(undefined)).toBeNull();
  });
  it('any other status is rendered as not verified, with its problem', () => {
    const dirty = sourceProvenance(src({ status: 'dirty', differences: 4, problem: 'the checkout differs from the commit' }));
    expect(dirty).toMatchObject({ tone: 'fail', verified: false });
    expect(dirty?.label).toBe('checkout differs from commit 0123456789ab (4 differences); not verified: the checkout differs from the commit');
    expect(sourceProvenance(src({ status: 'mismatch' }))).toMatchObject({ label: 'snapshot does not match commit 0123456789ab; not verified', verified: false });
    expect(sourceProvenance(src({ status: 'unsupported', commit: undefined, problem: 'submodules' }))).toMatchObject({ label: 'source binding not verifiable: submodules', verified: false });
    expect(sourceProvenance(src({ status: 'weird' }))?.verified).toBe(false);
    expect(sourceShort(src({ status: 'dirty' }))).toEqual({ label: 'source dirty (not verified)', verified: false });
  });
  it('lists differences, bounded, and counts the unlisted ones', () => {
    expect(sourceDifferences(src({}))).toBeNull();
    expect(sourceDifferences(src({ status: 'dirty', modified: ['a', 'b', 'c'], untracked: ['x'], differences: 10 }), 2)).toBe('modified: a, b (+1) · untracked: x · 6 more not listed');
    expect(sourceDifferences(src({ status: 'unsupported', submodules: ['vendor/lib'] }))).toBe('submodules: vendor/lib');
  });
  it('only "commit" and "merge-parent" heads are verified; anything else is a claim', () => {
    const ctx = { head_sha: '9'.repeat(40) };
    expect(headClaim(src({ head: 'commit', context: ctx }))).toEqual({ label: 'reported PR head 999999999999 is the verified commit', verified: true });
    expect(headClaim(src({ head: 'merge-parent', context: ctx }))).toEqual({ label: 'reported PR head 999999999999 is a parent of the verified merge commit', verified: true });
    expect(headClaim(src({ head: 'unverified', context: ctx }))).toMatchObject({ verified: false });
    expect(headClaim(src({ head: 'unverified', context: ctx }))?.label).toContain('claimed, not verified');
    expect(headClaim(src({ status: 'dirty', head: 'commit', context: ctx }))).toMatchObject({ verified: false });
    expect(headClaim(src({}))).toBeNull();
  });
  it('names the gate policy', () => {
    expect(gatePolicyLabel({ gate: 'ci' })).toBe('CI merge policy');
    expect(gatePolicyLabel({})).toBe('standard');
  });
  it('shortens ids and commits without inventing them', () => {
    expect(shortCommit(undefined)).toBe('—');
    expect(shortCommit('abc')).toBe('abc');
    expect(shortId('att_0123456789abcdef')).toBe('att_01234567');
    expect(shortId('att_12')).toBe('att_12');
    expect(shortId(undefined)).toBe('?');
  });
});

describe('CI-integrated verification: fresh, reused and shared checks', () => {
  const origin = { evidence: 'ev_1', attempt: 'att_0123456789abcdef', finished_at: '2026-11-26T10:00:00Z', duration_ms: 4200 };
  it('labels each provenance, a reused result with its origin execution', () => {
    expect(checkProvenance({ ...check('a', 'passed'), disposition: 'executed' })).toEqual({ label: 'executed', tone: 'muted' });
    expect(checkProvenance({ ...check('a', 'passed'), disposition: 'shared' })).toEqual({ label: 'shared execution', tone: 'muted' });
    expect(checkProvenance({ ...check('a', 'passed'), disposition: 'reused', cache: { status: 'hit', lookup_ns: 1, origin } })).toEqual({
      label: 'reused from execution att_01234567',
      tone: 'reuse',
    });
    expect(checkProvenance({ ...check('a', 'queued'), fresh: true })).toEqual({ label: FRESH_LABEL, tone: 'muted' });
    expect(FRESH_LABEL).toBe('fresh execution required');
    expect(checkProvenance(check('a', 'queued'))).toBeNull();
  });
  it('never estimates time saved and never presents reuse as an execution', () => {
    const p = checkProvenance({ ...check('a', 'passed'), disposition: 'reused', cache: { status: 'hit', lookup_ns: 1, origin } });
    expect(p?.label).not.toMatch(/saved|executed$/);
    expect(p?.label).not.toContain('4.2');
  });
  it('shows an unmet fresh requirement as a contradiction, not as success', () => {
    expect(checkProvenance({ ...check('a', 'passed'), fresh: true, disposition: 'reused', cache: { status: 'hit', lookup_ns: 1, origin } })).toEqual({
      label: 'reused from execution att_01234567 although a fresh execution was required',
      tone: 'fail',
    });
    expect(checkProvenance({ ...check('a', 'passed'), fresh: true, disposition: 'shared' })?.tone).toBe('fail');
    expect(checkProvenance({ ...check('a', 'passed'), fresh: true, disposition: 'executed' })).toEqual({ label: 'executed', tone: 'muted' });
  });
  it('gives compact table markers', () => {
    expect(provenanceBadges({ ...check('a', 'passed'), disposition: 'executed' })).toEqual([]);
    expect(provenanceBadges({ ...check('a', 'passed'), disposition: 'reused', cache: { status: 'hit', lookup_ns: 1, origin } }).map((b) => [b.label, b.tone])).toEqual([['reused', 'reuse']]);
    expect(provenanceBadges({ ...check('a', 'passed'), disposition: 'shared' }).map((b) => b.label)).toEqual(['shared']);
    expect(provenanceBadges({ ...check('a', 'passed'), disposition: 'executed', fresh: true }).map((b) => [b.label, b.tone])).toEqual([['fresh', 'muted']]);
    expect(provenanceBadges({ ...check('a', 'passed'), disposition: 'shared', fresh: true }).map((b) => [b.label, b.tone])).toEqual([
      ['shared', 'fail'],
      ['fresh', 'fail'],
    ]);
  });
});
