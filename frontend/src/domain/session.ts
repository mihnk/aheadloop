import type { AgentProvider, IsoTimestamp, RepositoryId, Seconds, SessionId } from './common';
import type { CheckDefinition, GateEvaluation, Snapshot, VerificationRun } from './verification';

/**
 * What the agent itself is doing. Independent of verification: an agent can be
 * `developing` while its previous snapshot is still being verified.
 */
export type AgentActivity = 'developing' | 'blocked' | 'idle' | 'offline' | 'ended';

export type SessionLifecycle = 'active' | 'completed' | 'failed';

/** Facets a session can match; several can be true at once. */
export type SessionFacet = 'developing' | 'verifying' | 'blocked' | 'offline' | 'completed' | 'failed';

export const SESSION_FACETS: readonly SessionFacet[] = ['developing', 'verifying', 'blocked', 'offline', 'completed', 'failed'];

export interface VerificationProgress {
  /** Required checks for the current snapshot, by state. */
  passed: number;
  reused: number;
  failed: number;
  running: number;
  pending: number;
}

export interface SessionSummary {
  id: SessionId;
  provider: AgentProvider;
  /** Free-form client name for CLI/API agents ("release-bot"). */
  clientName?: string;
  repository: RepositoryId;
  workspace: string; // branch or worktree
  currentSnapshot: { ordinal: number; sha: string };
  startedAt: IsoTimestamp;
  endedAt?: IsoTimestamp;
  lifecycle: SessionLifecycle;
  activity: AgentActivity;
  progress: VerificationProgress;
  /** Verification work is in flight for the current snapshot. */
  verifying: boolean;
  /** Runs held while the agent is offline. */
  heldRuns: number;
  blockedNow: Seconds;
  blockedTotal: Seconds;
  lastFeedback: { at: IsoTimestamp; summary: string } | null;
  /**
   * Gate evaluated against the current (or, for ended sessions, final)
   * snapshot. Lifecycle never implies a gate result: a completed session can
   * have a failed, pending or unknown gate. Present it via `logic/gate`.
   */
  gate: GateEvaluation;
}

export type AgentSegmentKind = 'developing' | 'blocked' | 'idle' | 'offline';

export interface AgentSegment {
  kind: AgentSegmentKind;
  from: IsoTimestamp;
  to: IsoTimestamp;
  reason?: string;
}

export interface SessionDetail extends SessionSummary {
  snapshots: Snapshot[];
  checks: CheckDefinition[];
  requiredChecks: string[];
  runs: VerificationRun[];
  agentTimeline: AgentSegment[];
  policyId: string;
}

/** Compact per-session lanes for the Overview activity view. */
export interface ActivityLane {
  sessionId: SessionId;
  provider: AgentProvider;
  repository: RepositoryId;
  agent: AgentSegment[];
  verifying: { from: IsoTimestamp; to: IsoTimestamp }[];
  blockedNow: Seconds;
  offline: boolean;
}
