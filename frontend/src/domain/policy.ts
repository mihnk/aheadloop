import type { IsoTimestamp, PolicyId, RepositoryId, SessionId } from './common';
import type { CheckCategory, Priority } from './verification';

export interface RequiredCheckRule {
  check: string;
  category: CheckCategory;
  runsWhen: string;
  required: boolean;
  /** Required by an inherited policy; cannot be relaxed here. */
  lockedBy?: PolicyId;
  reuse: { allowed: boolean; note?: string };
}

export interface PriorityRule {
  priority: Priority;
  description: string;
}

export interface ConcurrencyLimits {
  perRepository: number;
  perSession: number;
  largePods: number;
}

export interface ReuseConstraints {
  maxEvidenceAgeHours: number;
  requireToolchainMatch: boolean;
  securityScansRequireUnchangedDatabase: boolean;
  neverReuseFlaky: boolean;
  crossSession: 'same-repository' | 'never';
}

export interface ExecutionBudget {
  label: string;
  used: number;
  limit: number;
  unit: 'runner-minutes' | 'pod-minutes';
}

export interface VerificationPolicy {
  id: PolicyId;
  name: string;
  version: number;
  scope: RepositoryId | 'all';
  extends?: PolicyId;
  editedAt: IsoTimestamp;
  editedBy: string;
  gate: { sameSnapshot: true; checks: RequiredCheckRule[] };
  priorities: PriorityRule[];
  concurrency: ConcurrencyLimits;
  supersededFinishBelowPercent: number;
  reuse: ReuseConstraints;
  budgets: ExecutionBudget[];
  onBudgetExceeded: 'defer-optional';
}

export interface BypassAttempt {
  sessionId: SessionId;
  at: IsoTimestamp;
  attempted: string;
  outcome: 'denied';
}

/** Editable subset of a policy. Agents never get a token that can submit this. */
export interface PolicyDraft {
  requiredChecks: Record<string, boolean>;
  concurrency: ConcurrencyLimits;
}
