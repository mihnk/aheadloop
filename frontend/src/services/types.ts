/**
 * Service contracts the UI depends on.
 *
 * These are *frontend* ports, shaped by what the screens need. They are not a
 * backend API design: a real adapter may map them onto REST, gRPC, a GraphQL
 * gateway or a local agent daemon. Keep them small, async and serialisable.
 */
import type {
  ActivityLane,
  AgentSetup,
  DaemonInfo,
  FirstVerification,
  MachineStatus,
  OnboardingStatus,
  ProjectConfig,
  AnalyticsReport,
  AttentionItem,
  BlockedCause,
  BypassAttempt,
  ConnectionTestResult,
  ExecutionSnapshot,
  Integration,
  IntegrationId,
  OverviewMetrics,
  PolicyDraft,
  PolicyId,
  Repository,
  RepositoryId,
  AgentProvider,
  SessionDetail,
  SessionId,
  SessionSummary,
  SnapshotRef,
  VerificationPolicy,
  VerificationRun,
} from '@/domain';

export interface Clock {
  now(): Date;
}

export interface WorkspaceService {
  repositories(): Promise<Repository[]>;
}

export interface OverviewScope {
  repository: RepositoryId | 'all';
  provider: AgentProvider | 'all';
}

export interface OverviewData {
  metrics: OverviewMetrics;
  lanes: ActivityLane[];
  blockedCauses: BlockedCause[];
  attention: AttentionItem[];
}

export interface OverviewService {
  get(scope: OverviewScope): Promise<OverviewData>;
}

export interface SessionService {
  list(): Promise<SessionSummary[]>;
  /** Rejects with `ServiceError('not-found')` for unknown ids. */
  get(id: SessionId): Promise<SessionDetail>;
}

/** A run plus the snapshot its validity must be judged against. */
export interface VerificationListItem {
  run: VerificationRun;
  current: SnapshotRef;
}

export interface VerificationService {
  list(): Promise<VerificationListItem[]>;
}

export interface ExecutionService {
  snapshot(): Promise<ExecutionSnapshot>;
}

export interface AnalyticsService {
  report(): Promise<AnalyticsReport>;
}

export interface IntegrationService {
  list(): Promise<Integration[]>;
  test(id: IntegrationId): Promise<ConnectionTestResult>;
}

export interface PolicyService {
  list(): Promise<VerificationPolicy[]>;
  bypassAttempts(): Promise<BypassAttempt[]>;
  /** Saves a new version. Human-only: agent tokens are rejected server-side. */
  save(id: PolicyId, draft: PolicyDraft): Promise<VerificationPolicy>;
}

/** The machine the console runs on: tools, daemon, projects, agents. */
export interface LocalService {
  machine(): Promise<MachineStatus>;
  daemon(): Promise<DaemonInfo>;
  projects(): Promise<ProjectConfig[]>;
  agents(): Promise<AgentSetup[]>;
}

/**
 * First-run detection. The console never runs commands on the user's behalf;
 * it observes what the CLI did and reports progress.
 */
export interface OnboardingService {
  status(): Promise<OnboardingStatus>;
  /** Ask the daemon for a verification of the detected session's workspace. */
  runFirstVerification(): Promise<FirstVerification>;
}

export interface AheadloopServices {
  clock: Clock;
  workspace: WorkspaceService;
  overview: OverviewService;
  sessions: SessionService;
  verifications: VerificationService;
  execution: ExecutionService;
  analytics: AnalyticsService;
  integrations: IntegrationService;
  policies: PolicyService;
  local: LocalService;
  onboarding: OnboardingService;
}
