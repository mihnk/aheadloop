/**
 * ses_7f3a21 — the hand-authored reference session used in the design.
 * Every run here maps 1:1 to the Session detail artboard.
 */
import type { AgentSegment, CheckCategory, SessionDetail, Snapshot, SnapshotRef, StructuredFinding, VerificationRun } from '@/domain';
import { plusMinutes, minutesAgo } from './clock';
import { unevaluatedGate } from '@/logic/gate';
import { REPO_CHECKS } from './repositories';

const ID = 'ses_7f3a21';
const START = minutesAgo(48); // 14:02
const at = (m: number) => plusMinutes(START, m);

const SNAP: [string, number, string[], number, number][] = [
  ['9c02f1d', 0, ['refund/handler.go', 'refund/refund_test.go'], 64, 3],
  ['3e7b8aa', 7.7, ['refund/handler.go'], 18, 2],
  ['77d1c05', 15.2, ['refund/handler.go', 'refund/refund_test.go'], 22, 9],
  ['b18e9f3', 24.5, ['refund/handler.go', 'ledger/entry.go'], 31, 6],
  ['e5a0d47', 33.1, ['migrations/0042_refund_keys.sql'], 14, 0],
  ['a41c9e2', 41.8, ['refund/handler.go', 'refund/refund_test.go', 'ledger/entry.go'], 42, 7],
];

const snapshots: Snapshot[] = SNAP.map(([sha, m, paths, add, del], i) => ({
  id: `${ID}:s${i + 1}`,
  ordinal: i + 1,
  sha,
  sessionId: ID,
  capturedAt: at(m),
  filesChanged: paths.length,
  additions: add,
  deletions: del,
  changedPaths: paths,
}));

const ref = (n: number): SnapshotRef => {
  const s = snapshots[n - 1];
  if (!s) throw new Error(`s${n}`);
  return { id: s.id, ordinal: s.ordinal, sha: s.sha };
};

const CAT: Record<string, CheckCategory> = { build: 'build', lint: 'lint', 'unit-tests': 'unit-test', 'integration-tests': 'integration-test', 'security-scan': 'security-scan', 'policy:migration-review': 'policy-check' };
const BACKEND: Record<string, string> = { build: 'docker-local', lint: 'docker-local', 'unit-tests': 'docker-local', 'integration-tests': 'docker-local', 'security-scan': 'docker-local', 'policy:migration-review': 'docker-local' };
const EXPECTED: Record<string, number> = { build: 110, lint: 30, 'unit-tests': 175, 'integration-tests': 390, 'security-scan': 198, 'policy:migration-review': 18 };

const U6_FINDINGS: StructuredFinding[] = [
  { severity: 'error', title: 'TestRefund_IdempotentRetry', message: 'expected 1 ledger entry for idempotency key "rk_9f2", got 2', location: 'refund/refund_test.go:118', relatedChange: 'refund/handler.go (+31 −4) in s6' },
  { severity: 'error', title: 'TestRefund_PartialCapture', message: 'amount mismatch: want 1250, got 1200', location: 'refund/refund_test.go:164', relatedChange: 'ledger/entry.go (+9 −3) in s6' },
];
const U2_FINDINGS: StructuredFinding[] = [{ severity: 'error', title: 'TestRefund_Create', message: 'missing idempotency key header', location: 'refund/refund_test.go:41', relatedChange: 'fixed in s3' }];

type Kind = 'ok' | 'fail' | 'sup' | 'run' | 'reuse';
interface R {
  key: string;
  check: string;
  snap: number;
  q: number | null;
  s: number;
  e: number | null;
  kind: Kind;
  from?: number;
  decision?: string;
  basis?: VerificationRun['scheduler']['basis'];
  findings?: StructuredFinding[];
  log?: string;
}

const LOG_U6 = `$ go test ./refund/... ./ledger/... -count=1 -json | aheadloop report
=== RUN   TestRefund_IdempotentRetry
    refund_test.go:118: expected 1 ledger entry for idempotency key "rk_9f2", got 2
--- FAIL: TestRefund_IdempotentRetry (0.04s)
=== RUN   TestRefund_PartialCapture
    refund_test.go:164: amount mismatch: want 1250, got 1200
--- FAIL: TestRefund_PartialCapture (0.02s)
FAIL    github.com/acme/payments-api/refund   1.912s
ok      github.com/acme/payments-api/ledger   0.744s
386 passed, 2 failed
(demo log — synthetic output)`;

const RUNS: R[] = [
  ...[1, 2, 3, 4, 5, 6].map((n, i): R => ({ key: `b${n}`, check: 'build', snap: n, q: null, s: [0.3, 7.9, 15.4, 24.7, 33.3, 42.0][i] ?? 0, e: [2.1, 9.6, 17.0, 27.0, 34.6, 43.9][i] ?? 0, kind: 'ok' })),
  { key: 'l1', check: 'lint', snap: 1, q: null, s: 0.4, e: 0.9, kind: 'ok' },
  { key: 'l2', check: 'lint', snap: 2, q: null, s: 7.9, e: 8.4, kind: 'ok' },
  { key: 'l3', check: 'lint', snap: 3, q: null, s: 15.3, e: 15.8, kind: 'ok' },
  { key: 'l4', check: 'lint', snap: 4, q: null, s: 24.6, e: 25.1, kind: 'ok' },
  { key: 'l5', check: 'lint', snap: 5, q: null, s: 33.2, e: 33.25, kind: 'reuse', from: 4, decision: 'Reused: s5 changed only migrations/0042_refund_keys.sql, outside lint inputs.' },
  { key: 'l6', check: 'lint', snap: 6, q: null, s: 41.9, e: 42.4, kind: 'ok', decision: 'First feedback on s6 — 36s after capture.' },
  { key: 'u1', check: 'unit-tests', snap: 1, q: null, s: 2.2, e: 5.0, kind: 'ok' },
  { key: 'u2', check: 'unit-tests', snap: 2, q: null, s: 9.7, e: 11.4, kind: 'fail', findings: U2_FINDINGS, basis: 'blocked', decision: 'Preferred within the fair-share band: the agent called wait on s2.' },
  { key: 'u3', check: 'unit-tests', snap: 3, q: null, s: 17.1, e: 19.8, kind: 'ok' },
  { key: 'u4', check: 'unit-tests', snap: 4, q: null, s: 27.1, e: 30.0, kind: 'ok' },
  { key: 'u5', check: 'unit-tests', snap: 5, q: null, s: 34.7, e: 37.2, kind: 'ok' },
  { key: 'u6', check: 'unit-tests', snap: 6, q: null, s: 44.0, e: 47.0, kind: 'fail', findings: U6_FINDINGS, log: LOG_U6, decision: 'Started right after build@s6. Agent still developing, so ordered by fair share; it moves ahead if the agent calls wait.' },
  { key: 'i3', check: 'integration-tests', snap: 3, q: 17.1, s: 21.5, e: 24.6, kind: 'sup', decision: 'Superseded at 14:26:36 by the request for s4; nobody was waiting on it. 52% remaining (≈3m 20s container time saved).' },
  { key: 'i4', check: 'integration-tests', snap: 4, q: 27.1, s: 27.6, e: 33.6, kind: 'ok', decision: 'Kept after s5 arrived: the agent was waiting on this request, so it is not superseded.' },
  { key: 'i5', check: 'integration-tests', snap: 5, q: 34.7, s: 35.0, e: 41.0, kind: 'ok', decision: 'Completed. Evidence for s5 only — s6 changed 2 files in its input set.' },
  { key: 'i6', check: 'integration-tests', snap: 6, q: 44.0, s: 44.5, e: null, kind: 'run', decision: 'Queued 30s: --max-parallel reached; two checks that blocked agents wait on went first (ses_7f3b10, ses_7f3a44).' },
  { key: 'x1', check: 'security-scan', snap: 1, q: null, s: 0.5, e: 3.8, kind: 'ok', decision: 'Executed once on s1. Lockfiles never changed, so s2–s6 reuse this evidence.' },
  ...[2, 3, 4, 5, 6].map((n): R => ({ key: `x${n}`, check: 'security-scan', snap: n, q: null, s: [7.7, 15.2, 24.5, 33.1, 41.8][n - 2] ?? 0, e: ([7.7, 15.2, 24.5, 33.1, 41.8][n - 2] ?? 0) + 0.05, kind: 'reuse', from: 1, decision: 'Reused: go.mod/go.sum unchanged since s1; evidence within 24h; scanner DB unchanged.' })),
  { key: 'p5', check: 'policy:migration-review', snap: 5, q: null, s: 33.2, e: 33.5, kind: 'ok' },
  { key: 'p6', check: 'policy:migration-review', snap: 6, q: null, s: 41.9, e: 42.2, kind: 'ok' },
];

function toRun(r: R): VerificationRun {
  const status = ({ ok: 'passed', fail: 'failed', sup: 'cancelled', run: 'running', reuse: 'reused' } as const)[r.kind];
  const finished = r.e === null ? undefined : at(r.e);
  return {
    id: `run_7f3a21_${r.key}`,
    executionId: r.kind === 'reuse' ? null : `ex_7f3a21_${r.key}`,
    check: r.check,
    category: CAT[r.check] ?? 'build',
    repository: 'acme/payments-api',
    snapshot: ref(r.snap),
    ...(r.from ? { evidenceSnapshot: ref(r.from) } : {}),
    ...(r.kind === 'sup' ? { supersededBy: ref(r.snap + 1) } : {}),
    status,
    backend: r.kind === 'reuse' ? null : (BACKEND[r.check] ?? null),
    sessions: [ID],
    ...(r.q !== null ? { queuedAt: at(r.q) } : { queuedAt: at(r.s) }),
    startedAt: at(r.s),
    ...(finished ? { finishedAt: finished } : {}),
    expectedSeconds: EXPECTED[r.check] ?? 60,
    inputHash: r.check === 'security-scan' ? 'in:3f9a1c08b4 (go.mod, go.sum)' : `in:${r.key}${r.snap}e0c2`,
    toolchainDigest: 'verify-runner@sha256:41c0e9a',
    ...(r.kind === 'ok' || r.kind === 'fail' ? { evidenceId: `ev_${r.key}_${ref(r.snap).sha}` } : r.kind === 'reuse' ? { evidenceId: `ev_${r.check === 'lint' ? 'l4' : 'x1'}_${ref(r.from ?? 1).sha}` } : {}),
    scheduler: { basis: r.basis ?? 'fair-share', queuedSeconds: r.q !== null ? Math.round((r.s - r.q) * 60) : 0, decision: r.decision ?? 'Scheduled on snapshot capture.' },
    findings: r.findings ?? [],
    ...(finished && r.kind !== 'sup' ? { feedback: { channel: 'hook' as const, deliveredAt: plusMinutes(finished, 0.02), latencyMs: r.key === 'u6' ? 1200 : 900 } } : {}),
    log: r.log ?? (r.kind === 'reuse' ? `reused ${r.check} evidence from s${r.from}` : r.kind === 'sup' ? '14:26:36 SIGTERM by aheadloop-scheduler (superseded by s4)' : `$ make ${r.check}\nok (demo log — synthetic output)`),
  };
}

const AGENT: [number, number, AgentSegment['kind'], string?][] = [
  [0, 9, 'developing'],
  [9, 11.5, 'blocked', 'Waited for unit-tests on s2'],
  [11.5, 25, 'developing'],
  [25, 27.2, 'blocked', 'Waited for build on s4'],
  [27.2, 33.4, 'developing'],
  [33.4, 34.9, 'blocked', 'Waited for build on s5'],
  [34.9, 48, 'developing'],
];

export function buildSignatureSession(): SessionDetail {
  const checks = REPO_CHECKS['acme/payments-api'] ?? [];
  const last = snapshots[snapshots.length - 1];
  if (!last) throw new Error('no snapshots');
  return {
    id: ID,
    provider: 'claude-code',
    repository: 'acme/payments-api',
    workspace: 'agent/refund-idempotency',
    currentSnapshot: { ordinal: last.ordinal, sha: last.sha },
    startedAt: START,
    lifecycle: 'active',
    activity: 'developing',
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
    runs: RUNS.map(toRun),
    agentTimeline: AGENT.map(([a, b, kind, reason]) => ({ kind, from: at(a), to: at(b), ...(reason ? { reason } : {}) })),
    policyId: 'payments-default',
  };
}
