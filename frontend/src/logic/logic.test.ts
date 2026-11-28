import { describe, expect, it } from 'vitest';
import type { GateEvaluation, SnapshotRef, Validity, VerificationRun } from '@/domain';
import { DEMO_NOW } from '@/mocks/clock';
import { currentRef } from '@/mocks/derive';
import { buildAllSessions } from '@/mocks/sessions';
import { evaluateGate, gateLabel, gateState, unevaluatedGate } from './gate';
import { facetCounts } from './sessions';
import { resolveValidity, validityLabel, validityTone } from './validity';
import { formatChange, formatDuration } from './format';

const s = (n: number): SnapshotRef => ({ id: `x:s${n}`, ordinal: n, sha: `sha${n}` });
const run = (over: Partial<VerificationRun>): VerificationRun => ({
  id: 'r', executionId: 'e', check: 'build', category: 'build', repository: 'acme/x', snapshot: s(1), status: 'passed', backend: 'b', sessions: ['x'],
  inputHash: 'h', toolchainDigest: 't', scheduler: { basis: 'fair-share', queuedSeconds: 0, decision: '' }, findings: [], log: '', ...over,
});

describe('resolveValidity', () => {
  it('never treats a pass on an older snapshot as valid', () => {
    expect(resolveValidity(run({ snapshot: s(5), status: 'passed' }), s(6))).toEqual({ kind: 'stale', ranOn: s(5) });
  });
  it('accepts reuse recorded for the current snapshot', () => {
    expect(resolveValidity(run({ snapshot: s(6), status: 'reused', evidenceSnapshot: s(1) }), s(6)).kind).toBe('reused');
  });
  it('marks reuse recorded for an older snapshot as stale', () => {
    expect(resolveValidity(run({ snapshot: s(5), status: 'reused', evidenceSnapshot: s(1) }), s(6)).kind).toBe('stale');
  });
  it('reports supersession separately from failure', () => {
    expect(resolveValidity(run({ snapshot: s(3), status: 'cancelled', supersededBy: s(4) }), s(6))).toEqual({ kind: 'superseded', by: s(4) });
  });
  it('treats in-flight work on the current snapshot as pending', () => {
    expect(resolveValidity(run({ snapshot: s(6), status: 'running' }), s(6)).kind).toBe('pending');
  });
  it('fails closed on a reuse record without an evidence snapshot', () => {
    expect(resolveValidity(run({ snapshot: s(6), status: 'reused' }), s(6)).kind).toBe('unknown');
  });
  it('never treats a failure on an older snapshot as blocking or valid', () => {
    expect(resolveValidity(run({ snapshot: s(5), status: 'failed' }), s(6))).toEqual({ kind: 'stale', ranOn: s(5) });
  });
});

describe('evaluateGate', () => {
  it('counts only results valid for the gated snapshot', () => {
    const runs = [run({ check: 'build', snapshot: s(6) }), run({ check: 'unit', snapshot: s(5) }), run({ check: 'scan', snapshot: s(6), status: 'reused', evidenceSnapshot: s(1) })];
    const g = evaluateGate(['build', 'unit', 'scan'], runs, s(6));
    expect(g.satisfied).toBe(2);
    expect(g.missing).toEqual(['unit']);
    expect(g.passed).toBe(false);
  });
  it('does not let an unproven reuse satisfy the gate', () => {
    const g = evaluateGate(['build', 'scan'], [run({ check: 'build', snapshot: s(6) }), run({ check: 'scan', snapshot: s(6), status: 'reused' })], s(6));
    expect(g.satisfied).toBe(1);
    expect(g.passed).toBe(false);
  });
  it('never passes a gate with no required checks', () => {
    expect(evaluateGate([], [run({ snapshot: s(6) })], s(6)).passed).toBe(false);
  });
});

describe('demo dataset consistency', () => {
  const sessions = buildAllSessions(DEMO_NOW);
  const now = DEMO_NOW.getTime();

  it('matches the numbers used across the design', () => {
    const active = sessions.filter((x) => x.lifecycle === 'active');
    expect(active).toHaveLength(7);
    expect(active.filter((x) => x.activity === 'blocked')).toHaveLength(2);
    expect(active.filter((x) => x.activity === 'offline')).toHaveLength(1);
    const blocked = Object.fromEntries(sessions.map((x) => [x.id, x.blockedTotal]));
    expect(blocked).toMatchObject({ ses_7f3a21: 372, ses_7f3b10: 520, ses_7f3a44: 350, ses_7f3a88: 540, ses_7f3a60: 730, ses_7f3a12: 630, ses_7f3a05: 200, ses_7f39f1: 245 });
    expect(sessions.find((x) => x.id === 'ses_7f3b10')?.blockedNow).toBe(460);
    expect(sessions.find((x) => x.id === 'ses_7f3a44')?.blockedNow).toBe(290);
  });

  it('gates the reference session at 4 of 6 on s6', () => {
    const ref = sessions.find((x) => x.id === 'ses_7f3a21');
    expect(ref).toBeDefined();
    if (!ref) return;
    const g = evaluateGate(ref.requiredChecks, ref.runs, currentRef(ref));
    expect(g.satisfied).toBe(4);
    expect(g.failing).toEqual(['unit-tests']);
    expect(g.running).toEqual(['integration-tests']);
  });

  it('has completed sessions with a passing gate and failed ones without', () => {
    for (const x of sessions.filter((y) => y.lifecycle !== 'active')) {
      const g = evaluateGate(x.requiredChecks, x.runs, currentRef(x));
      expect(g.passed, x.id).toBe(x.lifecycle === 'completed');
    }
  });

  it('never has a run finishing before it starts, or in the future', () => {
    for (const x of sessions) {
      for (const r of x.runs) {
        if (r.startedAt && r.finishedAt) expect(Date.parse(r.finishedAt), r.id).toBeGreaterThanOrEqual(Date.parse(r.startedAt));
        if (r.finishedAt) expect(Date.parse(r.finishedAt), r.id).toBeLessThanOrEqual(now);
        if (r.startedAt) expect(Date.parse(r.startedAt), r.id).toBeLessThanOrEqual(now);
      }
    }
  });

  it('counts facets that overlap', () => {
    const c = facetCounts(sessions);
    expect(c.all).toBe(12);
    expect(c.developing + c.blocked + c.offline).toBeLessThanOrEqual(7);
    expect(c.verifying).toBeGreaterThan(c.blocked);
  });
});

describe('format', () => {
  it('formats durations and changes', () => {
    expect(formatDuration(220)).toBe('3m 40s');
    expect(formatDuration(48)).toBe('48s');
    expect(formatChange(412, 268)).toBe('+54%');
    expect(formatChange(220, 545)).toBe('−60%');
  });
});

describe('gate presentation (R1: derived from evaluation, never from lifecycle)', () => {
  const sixRuns = (over: Partial<VerificationRun>[]) => over.map((o, i) => run({ id: `r${i}`, snapshot: s(6), ...o }));

  it('shows a failed gate when a required check failed on the gated snapshot', () => {
    const g = evaluateGate(['build', 'unit'], sixRuns([{ check: 'build' }, { check: 'unit', status: 'failed' }]), s(6));
    expect(gateState(g)).toBe('failed');
    expect(gateLabel(g)).toBe('gate failed · s6');
  });
  it('shows pending, not passed, when a required check has no result', () => {
    const g = evaluateGate(['build', 'unit'], sixRuns([{ check: 'build' }]), s(6));
    expect(gateState(g)).toBe('pending');
  });
  it('shows pending while a required check is still running', () => {
    expect(gateState(evaluateGate(['build'], sixRuns([{ check: 'build', status: 'running' }]), s(6)))).toBe('pending');
  });
  it('shows unknown when a required result was lost', () => {
    const g = evaluateGate(['build', 'lint'], sixRuns([{ check: 'build' }, { check: 'lint', status: 'unknown' }]), s(6));
    expect(g.unknown).toEqual(['lint']);
    expect(gateState(g)).toBe('unknown');
  });
  it('shows unknown when reuse has no evidence reference', () => {
    expect(gateState(evaluateGate(['scan'], sixRuns([{ check: 'scan', status: 'reused' }]), s(6)))).toBe('unknown');
  });
  it('shows unknown for an unevaluated gate or one with no required checks', () => {
    expect(gateState(unevaluatedGate(s(6)))).toBe('unknown');
    expect(gateState(evaluateGate([], sixRuns([{ check: 'build' }]), s(6)))).toBe('unknown');
  });
  it('fails closed on an inconsistent evaluation that claims passed with missing evidence', () => {
    const bogus: GateEvaluation = { snapshot: s(6), required: 2, satisfied: 1, failing: [], running: [], missing: ['unit'], unknown: [], passed: true };
    expect(gateState(bogus)).not.toBe('passed');
  });
  it('does not let a pass on an older snapshot make the current gate pass', () => {
    const runs = [run({ id: 'a', check: 'build', snapshot: s(5) })];
    expect(gateState(evaluateGate(['build'], runs, s(6)))).toBe('pending');
  });
  it('derives every demo session gate from its runs, independent of lifecycle', () => {
    for (const x of buildAllSessions(DEMO_NOW)) {
      expect(x.gate, x.id).toEqual(evaluateGate(x.requiredChecks, x.runs, currentRef(x)));
    }
  });
  it('lets a completed session carry a failed, pending or unknown gate', () => {
    const ended = buildAllSessions(DEMO_NOW).find((x) => x.lifecycle === 'completed');
    expect(ended).toBeDefined();
    if (!ended) return;
    const failedRuns = ended.runs.map((r) => (r.check === ended.requiredChecks[0] && r.snapshot.id === currentRef(ended).id ? { ...r, status: 'failed' as const } : r));
    expect(gateState(evaluateGate(ended.requiredChecks, failedRuns, currentRef(ended)))).toBe('failed');
    const lostRuns = ended.runs.filter((r) => !(r.check === ended.requiredChecks[0] && r.snapshot.id === currentRef(ended).id));
    expect(gateState(evaluateGate(ended.requiredChecks, lostRuns, currentRef(ended)))).toBe('pending');
  });
});

describe('applicability presentation (R6: separate from execution outcome)', () => {
  const kinds: Validity[] = [
    { kind: 'valid' },
    { kind: 'reused', evidenceSnapshot: s(1) },
    { kind: 'stale', ranOn: s(5) },
    { kind: 'superseded', by: s(6) },
    { kind: 'pending' },
    { kind: 'unknown', reason: 'x' },
  ];
  it('labels a result that applies to the current snapshot without implying success', () => {
    const failed = run({ snapshot: s(6), status: 'failed' });
    const v = resolveValidity(failed, s(6));
    expect(validityLabel(v, s(6))).toBe('applies to s6');
    expect(validityTone(v)).toBe('neutral');
  });
  it('never uses pass/fail wording or tones for applicability', () => {
    for (const v of kinds) {
      expect(validityLabel(v, s(6))).not.toMatch(/\b(valid|pass|passed|ok|success|fail|failed)\b/i);
      expect(['neutral', 'reuse', 'muted']).toContain(validityTone(v));
    }
  });
});
