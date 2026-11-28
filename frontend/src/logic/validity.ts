import type { SnapshotRef, Validity, VerificationRun } from '@/domain';

/**
 * Decide whether a run's result applies to `current` (normally the session's
 * current snapshot).
 *
 * This is the rule the whole product depends on: a passing result from an
 * older snapshot is never `valid` — it is `stale`, however green it was.
 * Reused evidence is only valid when the reuse was recorded *for* `current`
 * (the scheduler proved the input set identical at that time).
 */
export function resolveValidity(run: VerificationRun, current: SnapshotRef): Validity {
  if (run.status === 'cancelled') {
    return run.supersededBy
      ? { kind: 'superseded', by: run.supersededBy }
      : { kind: 'unknown', reason: 'Cancelled before producing a result' };
  }
  if (run.status === 'pending' || run.status === 'running') {
    return run.snapshot.id === current.id ? { kind: 'pending' } : { kind: 'stale', ranOn: run.snapshot };
  }
  if (run.status === 'unknown') {
    return { kind: 'unknown', reason: run.unknownReason ?? 'No result was recorded' };
  }
  if (run.snapshot.id !== current.id) {
    return { kind: 'stale', ranOn: run.snapshot };
  }
  if (run.status === 'reused') {
    // Fail closed: a reuse claim that does not name the snapshot whose
    // evidence it reuses cannot be audited, so it must not satisfy the gate.
    if (!run.evidenceSnapshot) return { kind: 'unknown', reason: 'Reuse recorded without a reference to its evidence snapshot' };
    return { kind: 'reused', evidenceSnapshot: run.evidenceSnapshot };
  }
  return { kind: 'valid' };
}

/** A run counts toward the final gate only if it passed and is valid now. */
export function satisfiesGate(run: VerificationRun, validity: Validity): boolean {
  if (validity.kind === 'reused') return true;
  return validity.kind === 'valid' && run.status === 'passed';
}

/** A failure blocks the gate only when it applies to the current snapshot. */
export function blocksGate(run: VerificationRun, validity: Validity): boolean {
  return validity.kind === 'valid' && run.status === 'failed';
}

/**
 * Label for *applicability* only: which snapshot a result describes. It never
 * says whether the check passed — that is the execution status — so a failed
 * result that applies to the current snapshot reads "failed · applies to s6",
 * not "failed · valid".
 */
export function validityLabel(validity: Validity, current?: SnapshotRef): string {
  switch (validity.kind) {
    case 'valid':
      return current ? `applies to s${current.ordinal}` : 'applies to current snapshot';
    case 'reused':
      return `reused from s${validity.evidenceSnapshot.ordinal}`;
    case 'stale':
      return `stale · s${validity.ranOn.ordinal}`;
    case 'superseded':
      return `superseded by s${validity.by.ordinal}`;
    case 'pending':
      return 'pending';
    case 'unknown':
      return 'applicability unknown';
  }
}

/**
 * Colour tone for an applicability label. Deliberately never a success or
 * failure tone: colour that signals pass/fail belongs to the execution status.
 */
export type ValidityTone = 'neutral' | 'reuse' | 'muted';

export function validityTone(validity: Validity): ValidityTone {
  switch (validity.kind) {
    case 'valid':
      return 'neutral';
    case 'reused':
      return 'reuse';
    case 'stale':
    case 'superseded':
    case 'pending':
    case 'unknown':
      return 'muted';
  }
}

/** Facet names for the Verifications filter (applicability, not outcome). */
export const APPLICABILITY_FACET_LABEL: Record<Validity['kind'], string> = {
  valid: 'applies to current',
  reused: 'reused',
  stale: 'stale',
  superseded: 'superseded',
  pending: 'pending',
  unknown: 'unknown',
};
