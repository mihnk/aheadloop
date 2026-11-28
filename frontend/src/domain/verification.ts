import type { QueueBasis } from './execution';
import type { BackendId, IsoTimestamp, RepositoryId, RunId, Seconds, SessionId, SnapshotId } from './common';

export type CheckCategory = 'build' | 'unit-test' | 'integration-test' | 'lint' | 'security-scan' | 'policy-check';

export const CHECK_CATEGORY_LABEL: Record<CheckCategory, string> = {
  build: 'Build',
  'unit-test': 'Unit test',
  'integration-test': 'Integration test',
  lint: 'Lint',
  'security-scan': 'Security scan',
  'policy-check': 'Policy check',
};

/**
 * What happened to the execution. Says nothing about whether the result still
 * describes the code — that is {@link Validity}.
 */
export type ExecutionStatus = 'pending' | 'running' | 'passed' | 'failed' | 'reused' | 'cancelled' | 'unknown';

export const EXECUTION_STATUSES: readonly ExecutionStatus[] = ['pending', 'running', 'passed', 'failed', 'reused', 'cancelled', 'unknown'];

/**
 * Whether a run's result applies to a given snapshot (normally the session's
 * current one). Computed by `logic/validity.ts`, never stored.
 */
export type Validity =
  | { kind: 'valid' }
  | { kind: 'reused'; evidenceSnapshot: SnapshotRef }
  | { kind: 'stale'; ranOn: SnapshotRef }
  | { kind: 'superseded'; by: SnapshotRef }
  | { kind: 'pending' }
  | { kind: 'unknown'; reason: string };

export type ValidityKind = Validity['kind'];

export const VALIDITY_KINDS: readonly ValidityKind[] = ['valid', 'reused', 'stale', 'superseded', 'pending', 'unknown'];

export interface SnapshotRef {
  id: SnapshotId;
  /** Ordinal within the session: 1 for s1. */
  ordinal: number;
  sha: string;
}

export interface Snapshot extends SnapshotRef {
  sessionId: SessionId;
  capturedAt: IsoTimestamp;
  filesChanged: number;
  additions: number;
  deletions: number;
  changedPaths: string[];
}

export interface CheckDefinition {
  name: string; // "unit-tests"
  category: CheckCategory;
  dependsOn: string[];
  /** Glob-ish description of the input set used for reuse and supersession. */
  inputs: string;
}

export type Priority = 'P0' | 'P1' | 'P2' | 'P3';

export interface StructuredFinding {
  severity: 'error' | 'high' | 'medium' | 'low' | 'info';
  title: string;
  message: string;
  location?: string;
  relatedChange?: string;
}

export const FEEDBACK_CHANNEL_LABEL: Record<FeedbackDelivery['channel'], string> = { hook: 'agent hook', cli: 'CLI' };

export interface FeedbackDelivery {
  /** hook: async PostToolUse / Stop hook; cli: `aheadloop wait` or `feedback`. */
  channel: 'hook' | 'cli';
  deliveredAt: IsoTimestamp;
  latencyMs: number;
}

export interface SchedulerNote {
  /** Why the agent-aware scheduler ordered this run where it did (there are no numeric priorities). */
  basis: QueueBasis;
  queuedSeconds: Seconds;
  decision: string;
}

/** One execution (or reuse) of a check for one snapshot. */
export interface VerificationRun {
  id: RunId;
  /**
   * The physical execution. Deduplicated runs in different sessions share one
   * executionId; reused runs have none of their own.
   */
  executionId: string | null;
  check: string;
  category: CheckCategory;
  repository: RepositoryId;
  /** Snapshot the run was requested for. */
  snapshot: SnapshotRef;
  /** For reused runs: the snapshot whose evidence was reused. */
  evidenceSnapshot?: SnapshotRef;
  /** For cancelled-superseded runs: the snapshot that made it obsolete. */
  supersededBy?: SnapshotRef;
  status: ExecutionStatus;
  backend: BackendId | null;
  /** Sessions subscribed to this run (more than one when deduplicated or shared). */
  sessions: SessionId[];
  queuedAt?: IsoTimestamp;
  startedAt?: IsoTimestamp;
  finishedAt?: IsoTimestamp;
  /** Expected duration (p50 of recent runs), used for running ETA. */
  expectedSeconds?: Seconds;
  inputHash: string;
  toolchainDigest: string;
  evidenceId?: string;
  scheduler: SchedulerNote;
  findings: StructuredFinding[];
  feedback?: FeedbackDelivery;
  unknownReason?: string;
  log: string;
}

/**
 * Result of evaluating the gate's required checks against one snapshot.
 * Provisional frontend model; see
 * docs/architecture/decisions for the proposed semantics.
 */
export interface GateEvaluation {
  snapshot: SnapshotRef;
  required: number;
  satisfied: number;
  /** Required checks whose result applies to this snapshot and failed. */
  failing: string[];
  /** Required checks queued or running for this snapshot. */
  running: string[];
  /** Required checks with no result recorded for this snapshot. */
  missing: string[];
  /** Required checks whose outcome for this snapshot cannot be established (lost result, unproven reuse). */
  unknown: string[];
  passed: boolean;
}

/**
 * Presentation state of a gate, derived only from a {@link GateEvaluation}
 * (never from session lifecycle). `pending` = not yet verified; `unknown` =
 * evidence is missing or could not be established.
 */
export type GateState = 'passed' | 'failed' | 'pending' | 'unknown';
