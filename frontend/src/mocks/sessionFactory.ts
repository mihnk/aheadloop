/**
 * Builds internally consistent mock sessions from compact specs.
 *
 * Summaries shown on list screens are *derived* from these details (see
 * `derive.ts`), so counts on Overview, Sessions and Session detail can never
 * disagree with each other.
 */
import type {
  AgentActivity,
  AgentProvider,
  AgentSegment,
  CheckDefinition,
  FeedbackDelivery,
  QueueBasis,
  RepositoryId,
  SessionDetail,
  SessionLifecycle,
  SessionId,
  Snapshot,
  SnapshotRef,
  StructuredFinding,
  VerificationRun,
} from '@/domain';
import { unevaluatedGate } from '@/logic/gate';
import { fakeHash, minutesAgo, plusMinutes } from './clock';
import { BACKEND_FOR_CATEGORY, CHECK_MINUTES, REPO_CHECKS } from './repositories';

export type PlannedOutcome = 'passed' | 'reused' | 'failed' | 'running' | 'pending' | 'unknown';

export interface SnapshotSpec {
  /** Minutes after session start. */
  at: number;
  paths: string[];
  add: number;
  del: number;
}

export interface SessionSpec {
  id: SessionId;
  provider: AgentProvider;
  clientName?: string;
  repository: RepositoryId;
  workspace: string;
  policyId: string;
  startedMinutesAgo: number;
  endedMinutesAgo?: number;
  lifecycle: SessionLifecycle;
  snapshots: SnapshotSpec[];
  /** Outcome per required check on the current (last) snapshot. */
  current: Record<string, PlannedOutcome>;
  /** Minutes after start; `to` omitted = still blocked. */
  blocked: { from: number; to?: number; reason: string }[];
  offlineFrom?: number;
  idleFrom?: number;
  findings?: Record<string, StructuredFinding[]>;
  /** Older-snapshot failures: [snapshotOrdinal, check]. */
  olderFailures?: [number, string][];
  /** Per-check overrides for current-snapshot runs. */
  overrides?: Record<string, Partial<VerificationRun>>;
  /** Cross-session reuse sources for current-snapshot checks. */
  reuseFrom?: Record<string, SnapshotRef>;
}

const CHANNEL: Record<AgentProvider, FeedbackDelivery['channel']> = { 'claude-code': 'hook', codex: 'hook', cursor: 'cli', 'cli-api': 'cli' };

const TOOLCHAIN = 'verify-runner@sha256:41c0e9a';

function demoLog(check: string, snap: SnapshotRef, outcome: string, findings: StructuredFinding[]): string {
  const head = `$ aheadloop exec ${check} --snapshot s${snap.ordinal} (${snap.sha})`;
  const body = findings.length
    ? findings.map((f) => `--- FAIL: ${f.title}\n    ${f.location ?? ''}: ${f.message}`).join('\n')
    : outcome === 'passed'
      ? 'ok'
      : outcome === 'running'
        ? '… running'
        : outcome;
  return `${head}\n${body}\n(demo log — synthetic output)`;
}

function basisAt(blocked: SessionSpec['blocked'], minute: number, total: number): QueueBasis {
  return blocked.some((b) => minute >= b.from && minute <= (b.to ?? total)) ? 'blocked' : 'fair-share';
}

export function buildSession(spec: SessionSpec): SessionDetail {
  const start = minutesAgo(spec.startedMinutesAgo);
  const length = spec.startedMinutesAgo - (spec.endedMinutesAgo ?? 0);
  const at = (m: number) => plusMinutes(start, m);
  const checks: CheckDefinition[] = REPO_CHECKS[spec.repository] ?? [];
  const short = spec.id.slice(4);

  const snapshots: Snapshot[] = spec.snapshots.map((s, i) => ({
    id: `${spec.id}:s${i + 1}`,
    ordinal: i + 1,
    sha: fakeHash(`${spec.id}/${i}`),
    sessionId: spec.id,
    capturedAt: at(s.at),
    filesChanged: s.paths.length,
    additions: s.add,
    deletions: s.del,
    changedPaths: s.paths,
  }));
  const ref = (i: number): SnapshotRef => {
    const s = snapshots[i];
    if (!s) throw new Error(`snapshot ${i} missing in ${spec.id}`);
    return { id: s.id, ordinal: s.ordinal, sha: s.sha };
  };

  const runs: VerificationRun[] = [];
  const lastIndex = snapshots.length - 1;

  snapshots.forEach((_snap, k) => {
    const t0 = spec.snapshots[k]?.at ?? 0;
    const tNext = k < lastIndex ? (spec.snapshots[k + 1]?.at ?? length) : Infinity;
    const isCurrent = k === lastIndex;
    const ends = new Map<string, number>();

    for (const check of checks) {
      const dur = CHECK_MINUTES[check.name] ?? 1;
      const depEnd = Math.max(t0, ...check.dependsOn.map((d) => ends.get(d) ?? t0));
      const queueMin = check.category === 'integration-test' ? 0.3 : 0.05;
      let queued = depEnd + 0.05;
      let started = queued + queueMin;
      let finished = started + dur;
      const base = {
        executionId: `ex_${fakeHash(`${spec.id}${k}${check.name}`, 5)}`,
        check: check.name,
        category: check.category,
        repository: spec.repository,
        snapshot: ref(k),
        backend: BACKEND_FOR_CATEGORY[check.category],
        sessions: [spec.id],
        expectedSeconds: Math.round(dur * 60),
        // Lockfile scans keep one input hash until a snapshot actually re-runs them.
        inputHash: `in:${fakeHash(`${spec.repository}${check.name}${check.category === 'security-scan' && !(isCurrent && spec.current[check.name] !== 'reused') ? '' : k}`, 10)}`,
        toolchainDigest: TOOLCHAIN,
      };
      const id = `run_${short}_s${k + 1}_${check.name.replace(/[^a-z0-9]/gi, '')}`;
      const feedbackAt = (m: number): FeedbackDelivery => ({ channel: CHANNEL[spec.provider], deliveredAt: plusMinutes(at(m), 0.015), latencyMs: 700 + ((k * 37 + check.name.length * 53) % 800) });

      if (!isCurrent) {
        // Older snapshot: lockfile scans are reused, slow suites get superseded.
        if (check.category === 'security-scan' && k > 0) {
          runs.push({ ...base, id, executionId: null, status: 'reused', evidenceSnapshot: ref(0), queuedAt: at(t0 + 0.02), startedAt: at(t0 + 0.02), finishedAt: at(t0 + 0.05), evidenceId: `ev_${short}_s1_scan`, scheduler: { basis: 'fair-share', queuedSeconds: 0, decision: 'Reused: lockfile unchanged since s1.' }, findings: [], feedback: feedbackAt(t0 + 0.05), log: 'reused evidence from s1' });
          ends.set(check.name, t0 + 0.05);
          continue;
        }
        if (finished > tNext) {
          const remaining = Math.round(((finished - tNext) / dur) * 100);
          const neverStarted = started >= tNext;
          runs.push({
            ...base,
            id,
            status: 'cancelled',
            supersededBy: ref(k + 1),
            queuedAt: at(queued),
            ...(neverStarted ? {} : { startedAt: at(started) }),
            finishedAt: at(tNext + 0.02),
            scheduler: { basis: basisAt(spec.blocked, started, length), queuedSeconds: Math.round((Math.min(started, tNext) - queued) * 60), decision: neverStarted ? `Superseded by the request for s${k + 2} before it started.` : `Superseded by the request for s${k + 2} with ${remaining}% remaining; nobody was waiting on it.` },
            findings: [],
            log: `cancelled by aheadloop-scheduler (superseded by s${k + 2})`,
          });
          ends.set(check.name, tNext);
          continue;
        }
        const failed = spec.olderFailures?.some(([o, c]) => o === k + 1 && c === check.name) ?? false;
        const findings: StructuredFinding[] = failed ? [{ severity: 'error', title: `${check.name} failure`, message: 'Fixed in a later snapshot', location: '—' }] : [];
        runs.push({ ...base, id, status: failed ? 'failed' : 'passed', queuedAt: at(queued), startedAt: at(started), finishedAt: at(finished), evidenceId: `ev_${short}_s${k + 1}_${check.name}`, scheduler: { basis: basisAt(spec.blocked, started, length), queuedSeconds: Math.round(queueMin * 60), decision: 'Scheduled on snapshot capture.' }, findings, feedback: feedbackAt(finished), log: demoLog(check.name, ref(k), failed ? 'failed' : 'passed', findings) });
        ends.set(check.name, finished);
        continue;
      }

      // Current snapshot: follow the planned outcome.
      const outcome = spec.current[check.name] ?? 'pending';
      const limit = length - 0.05;
      if ((outcome === 'passed' || outcome === 'failed' || outcome === 'unknown') && finished > limit) {
        finished = limit;
        started = Math.max(depEnd + 0.06, finished - dur);
        queued = Math.min(queued, started - 0.01);
      }
      const findings = spec.findings?.[check.name] ?? [];
      const override = spec.overrides?.[check.name] ?? {};
      const prio = basisAt(spec.blocked, Math.min(started, length), length);
      let run: VerificationRun;
      switch (outcome) {
        case 'passed':
        case 'failed':
          run = { ...base, id, status: outcome, queuedAt: at(queued), startedAt: at(started), finishedAt: at(finished), evidenceId: `ev_${short}_s${k + 1}_${check.name}`, scheduler: { basis: prio, queuedSeconds: Math.round((started - queued) * 60), decision: 'Scheduled on snapshot capture.' }, findings, feedback: feedbackAt(finished), log: demoLog(check.name, ref(k), outcome, findings) };
          break;
        case 'reused': {
          const from = spec.reuseFrom?.[check.name] ?? ref(0);
          run = { ...base, id, executionId: null, status: 'reused', evidenceSnapshot: from, queuedAt: at(t0 + 0.02), startedAt: at(t0 + 0.02), finishedAt: at(t0 + 0.05), evidenceId: `ev_${from.id.replace(/[^a-z0-9]/gi, '')}_${check.name}`, scheduler: { basis: 'fair-share', queuedSeconds: 0, decision: `Reused: input set identical to ${from.id.startsWith(spec.id) ? `s${from.ordinal}` : from.id.replace(':', ' ')}.` }, findings: [], feedback: feedbackAt(t0 + 0.05), log: `reused evidence ${from.id}` };
          ends.set(check.name, t0 + 0.05);
          break;
        }
        case 'running':
          started = Math.min(started, length - 0.3);
          queued = Math.min(queued, started - 0.01);
          run = { ...base, id, status: 'running', queuedAt: at(queued), startedAt: at(started), scheduler: { basis: prio, queuedSeconds: Math.round((started - queued) * 60), decision: prio === 'blocked' ? 'Preferred within the fair-share band: the agent is waiting on this result.' : 'Running; agent not blocked.' }, findings: [], log: demoLog(check.name, ref(k), 'running', []) };
          break;
        case 'pending':
          queued = Math.min(queued, length - 0.2);
          run = { ...base, id, status: 'pending', queuedAt: at(queued), scheduler: { basis: prio, queuedSeconds: Math.round((length - queued) * 60), decision: spec.offlineFrom !== undefined ? 'Held: agent offline (15 min grace).' : 'Queued.' }, findings: [], log: 'queued' };
          break;
        case 'unknown':
          run = { ...base, id, status: 'unknown', queuedAt: at(queued), startedAt: at(started), finishedAt: at(started + 0.6), unknownReason: 'Daemon restarted mid-run; the container was cleaned up without an exit status', scheduler: { basis: prio, queuedSeconds: 3, decision: 'Interrupted by crash recovery; verify again to re-run.' }, findings: [], log: 'interrupted: daemon recovered after an unclean stop — no exit status received' };
          break;
      }
      runs.push({ ...run, ...override });
      if (outcome !== 'reused') ends.set(check.name, outcome === 'running' || outcome === 'pending' ? Infinity : finished);
    }
  });

  // Agent lane: developing by default, carved by blocked / offline / idle windows.
  const cuts: { from: number; to: number; kind: AgentSegment['kind']; reason?: string }[] = [
    ...spec.blocked.map((b) => ({ from: b.from, to: b.to ?? length, kind: 'blocked' as const, reason: b.reason })),
    ...(spec.offlineFrom !== undefined ? [{ from: spec.offlineFrom, to: length, kind: 'offline' as const }] : []),
    ...(spec.idleFrom !== undefined ? [{ from: spec.idleFrom, to: length, kind: 'idle' as const }] : []),
  ].sort((a, b) => a.from - b.from);
  const agentTimeline: AgentSegment[] = [];
  let cursor = 0;
  for (const cut of cuts) {
    if (cut.from > cursor) agentTimeline.push({ kind: 'developing', from: at(cursor), to: at(cut.from) });
    agentTimeline.push({ kind: cut.kind, from: at(cut.from), to: at(cut.to), ...(cut.reason ? { reason: cut.reason } : {}) });
    cursor = cut.to;
  }
  if (cursor < length) agentTimeline.push({ kind: 'developing', from: at(cursor), to: at(length) });

  const last = snapshots[lastIndex];
  if (!last) throw new Error(`session ${spec.id} has no snapshots`);
  const activity: AgentActivity = spec.lifecycle !== 'active' ? 'ended' : (agentTimeline[agentTimeline.length - 1]?.kind ?? 'developing');

  return {
    id: spec.id,
    provider: spec.provider,
    ...(spec.clientName ? { clientName: spec.clientName } : {}),
    repository: spec.repository,
    workspace: spec.workspace,
    currentSnapshot: { ordinal: last.ordinal, sha: last.sha },
    startedAt: start,
    ...(spec.endedMinutesAgo !== undefined ? { endedAt: minutesAgo(spec.endedMinutesAgo) } : {}),
    lifecycle: spec.lifecycle,
    activity,
    // Filled in by derive.ts
    progress: { passed: 0, reused: 0, failed: 0, running: 0, pending: 0 },
    verifying: false,
    heldRuns: 0,
    blockedNow: 0,
    blockedTotal: 0,
    lastFeedback: null,
    gate: unevaluatedGate({ id: last.id, ordinal: last.ordinal, sha: last.sha }), // evaluated in derive.ts
    snapshots,
    checks,
    requiredChecks: checks.map((c) => c.name),
    runs,
    agentTimeline,
    policyId: spec.policyId,
  };
}
