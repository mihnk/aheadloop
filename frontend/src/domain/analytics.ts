import type { AgentProvider, ComparedMetric, Metric, RepositoryId, SessionId } from './common';

export interface OverviewMetrics {
  blockedPerTaskSeconds: ComparedMetric;
  verifiedTasksPerWeek: ComparedMetric;
  firstFeedbackP50Seconds: ComparedMetric;
  activeSessions: Metric;
  blockedSessions: number;
  offlineSessions: number;
  executionsRequested: Metric;
  executionsAvoided: Metric;
  avoidedBreakdown: { shared: number; superseded: number };
  /** Gate decisions that were bound to the session's final snapshot. */
  gatesOnFinalSnapshot: { bound: number; total: number };
  gateOverrides: number;
}

export interface BlockedCause {
  cause: string;
  agentHours: number;
}

export interface AttentionItem {
  sessionId: SessionId;
  repository: RepositoryId;
  provider: AgentProvider;
  kind: 'blocked' | 'failing' | 'offline' | 'failed';
  summary: string;
  since: string;
}

export type TrendKey = 'blockedPerTask' | 'verifiedTasks' | 'firstFeedbackP50' | 'queueP50' | 'wastedExecution' | 'sharedRate' | 'containerMinutesPerTask';

export interface TrendSeries {
  key: TrendKey;
  label: string;
  unit: 'seconds' | 'count' | 'percent' | 'minutes';
  points: { week: string; value: number }[];
  provenance: Metric['provenance'];
}

export interface Comparison {
  label: string;
  baseline: string | null;
  current: string | null;
  change: string | null;
  provenance: Metric['provenance'];
  note: string;
}

export interface RepositoryComparison {
  repository: RepositoryId;
  verifiedTasks: { baseline: number | null; current: number };
  blockedPerTaskSeconds: { baseline: number | null; current: number };
  firstFeedbackSeconds: { baseline: number | null; current: number };
  /** Share of requested checks that joined an identical run in flight. */
  sharedRate: number;
  wastedRate: number | null;
  baselineDays: number;
  baselineRequiredDays: number;
}

export interface ProviderComparison {
  provider: AgentProvider;
  label: string;
  sessions: number;
  verifiedTasks: number;
  blockedPerTaskSeconds: number;
  gateFirstPassRate: number;
  snapshotsPerTask: number;
  worksOn: string;
}

export interface AnalyticsReport {
  adoptionWeekIndex: number; // first post-adoption point
  trends: TrendSeries[];
  comparisons: Comparison[];
  repositories: RepositoryComparison[];
  providers: ProviderComparison[];
  concurrentAgents: { baseline: number; current: number };
  costPerTask: Metric;
}
