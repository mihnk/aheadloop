import type { GateEvaluation, GateState, SnapshotRef, VerificationRun } from '@/domain';
import { blocksGate, resolveValidity, satisfiesGate } from './validity';

/** Latest run of `check` requested for `snapshot`, if any. */
export function latestRunFor(runs: readonly VerificationRun[], check: string, snapshot: SnapshotRef): VerificationRun | undefined {
  let latest: VerificationRun | undefined;
  for (const run of runs) {
    if (run.check !== check || run.snapshot.id !== snapshot.id) continue;
    const t = run.startedAt ?? run.queuedAt ?? '';
    const lt = latest ? (latest.startedAt ?? latest.queuedAt ?? '') : '';
    if (!latest || t >= lt) latest = run;
  }
  return latest;
}

/**
 * The final gate passes only when every required check has a result that is
 * valid for the *same* snapshot. Results from other snapshots never count.
 */
export function evaluateGate(required: readonly string[], runs: readonly VerificationRun[], snapshot: SnapshotRef): GateEvaluation {
  const failing: string[] = [];
  const running: string[] = [];
  const missing: string[] = [];
  const unknown: string[] = [];
  let satisfied = 0;

  for (const check of required) {
    const run = latestRunFor(runs, check, snapshot);
    if (!run) {
      missing.push(check);
      continue;
    }
    const validity = resolveValidity(run, snapshot);
    if (satisfiesGate(run, validity)) satisfied += 1;
    else if (blocksGate(run, validity)) failing.push(check);
    else if (run.status === 'running' || run.status === 'pending') running.push(check);
    else if (validity.kind === 'unknown') unknown.push(check);
    else missing.push(check);
  }

  return { snapshot, required: required.length, satisfied, failing, running, missing, unknown, passed: satisfied === required.length && required.length > 0 };
}

/** Placeholder for a gate that has not been evaluated; presents as `unknown`. */
export function unevaluatedGate(snapshot: SnapshotRef): GateEvaluation {
  return { snapshot, required: 0, satisfied: 0, failing: [], running: [], missing: [], unknown: [], passed: false };
}

/**
 * Presentation state of a gate. Derived only from the evaluation — never from
 * session lifecycle — and fails closed: a gate is shown as passed only when
 * every required check is satisfied and nothing is missing, running or unknown,
 * even if an inconsistent evaluation claims `passed`.
 */
export function gateState(g: GateEvaluation): GateState {
  if (g.failing.length > 0) return 'failed';
  if (g.required === 0 || g.unknown.length > 0) return 'unknown';
  const complete = g.satisfied === g.required && g.missing.length === 0 && g.running.length === 0;
  if (g.passed && complete) return 'passed';
  return 'pending';
}

/** Short, revision-bound label: "gate failed · s6". */
export function gateLabel(g: GateEvaluation): string {
  return `gate ${gateState(g)} · s${g.snapshot.ordinal}`;
}

/**
 * When (if ever) the gate became satisfied for `snapshot`: the latest finish
 * among the runs that satisfied it. Null if it never was.
 */
export function gatePassedAt(required: readonly string[], runs: readonly VerificationRun[], snapshot: SnapshotRef): string | null {
  let latest = '';
  for (const check of required) {
    const run = latestRunFor(runs, check, snapshot);
    if (!run || !satisfiesGate(run, resolveValidity(run, snapshot))) return null;
    const t = run.finishedAt ?? run.startedAt ?? '';
    if (t > latest) latest = t;
  }
  return required.length ? latest : null;
}
