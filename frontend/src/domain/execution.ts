import type { IsoTimestamp, RunId, Seconds, SessionId } from './common';

export type ConnectionStatus = 'connected' | 'disconnected' | 'experimental' | 'planned' | 'unsupported' | 'not-connected';

/**
 * Standalone mode runs every check as a Docker container on this machine. Concurrency is
 * bounded globally (`--max-parallel`) and per project (`concurrency.max_parallel`);
 * the queue is bounded (`--max-queue`).
 */
export interface ExecutorStatus {
  kind: 'docker';
  engineVersion: string;
  reachable: boolean;
  running: number;
  maxParallel: number;
  queued: number;
  maxQueue: number;
}

export interface ProjectCapacity {
  project: string;
  running: number;
  maxParallel: number;
  queued: number;
}

/**
 * Why an attempt sits where it does in the queue (scheduler.AgentAware):
 * aged = queued > 60 s (starvation guard), blocked = an agent is waiting on it,
 * fair-share = team → developer → FIFO, dependency = not runnable yet.
 */
export type QueueBasis = 'aged' | 'blocked' | 'fair-share' | 'dependency';

export const QUEUE_BASIS_LABEL: Record<QueueBasis, string> = {
  aged: 'aged > 60 s',
  blocked: 'agent waiting',
  'fair-share': 'fair share',
  dependency: 'needs dependency',
};

export interface QueueItem {
  runId: RunId;
  check: string;
  sessionId: SessionId;
  project: string;
  basis: QueueBasis;
  /** An agent is actively waiting on this attempt. */
  agentWaiting: boolean;
  reason: string;
  queuedAt: IsoTimestamp;
}

export interface ActiveExecution {
  runId: RunId;
  check: string;
  project: string;
  /** Requests consuming this attempt (more than one when shared in flight). */
  consumers: SessionId[];
  agentWaiting: boolean;
  elapsed: Seconds;
  expected: Seconds;
}

export type SchedulerDecisionKind = 'preferred' | 'shared' | 'superseded' | 'kept' | 'aged' | 'interrupted';

export interface SchedulerDecision {
  at: IsoTimestamp;
  kind: SchedulerDecisionKind;
  subject: string;
  explanation: string;
  impact: string;
}

export interface ExecutionSummary {
  running: number;
  maxParallel: number;
  queued: number;
  waitingAgents: number;
  queueP50: Seconds;
  queueP90: Seconds;
  sharedToday: number;
  supersededToday: number;
  supersededSavedSeconds: Seconds;
}

export interface HourlyRunnerMinutes {
  hour: string; // "08"
  used: number;
  wasted: number;
}

export interface ExecutionSnapshot {
  summary: ExecutionSummary;
  executor: ExecutorStatus;
  projects: ProjectCapacity[];
  queue: QueueItem[];
  active: ActiveExecution[];
  decisions: SchedulerDecision[];
  /** Container-minutes per hour, split by whether the result was used. */
  containerMinutes: HourlyRunnerMinutes[];
}
