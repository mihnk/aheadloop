import type { AnalyticsReport, BlockedCause, OverviewMetrics, RepositoryId } from '@/domain';

const measured = { kind: 'measured' } as const;

/**
 * 7-day metrics per repository. "all" is the sum (counts) or the
 * all-session median (durations) — values were generated together so they
 * reconcile: 168 + 151 + 79 + 14 = 412 tasks, 197 + 165 + 100 + 10 = 472 avoided
 * (shared in flight + superseded; the demo never skips a run because an earlier one finished).
 */
type Scope = RepositoryId | 'all';

interface RepoWeek {
  blocked: [number | null, number];
  tasks: [number | null, number];
  ttff: [number | null, number];
  requested: number;
  /** Requests that joined an identical cacheable execution already in flight. */
  shared: number;
  /** Unwatched requests superseded by a newer one from the same session. */
  superseded: number;
}

const ALL_REPOS: RepoWeek = { blocked: [545, 220], tasks: [268, 412], ttff: [370, 48], requested: 5902, shared: 301, superseded: 171 };

const WEEK: Partial<Record<Scope, RepoWeek>> = {
  all: ALL_REPOS,
  'acme/payments-api': { blocked: [620, 250], tasks: [109, 168], ttff: [425, 52], requested: 2310, shared: 131, superseded: 66 },
  'acme/web-console': { blocked: [520, 185], tasks: [102, 151], ttff: [330, 39], requested: 2060, shared: 112, superseded: 53 },
  'acme/ingest-pipeline': { blocked: [495, 235], tasks: [57, 79], ttff: [360, 61], requested: 1302, shared: 52, superseded: 48 },
  'acme/mobile-sdk': { blocked: [null, 140], tasks: [null, 14], ttff: [null, 44], requested: 230, shared: 6, superseded: 4 },
};

export function emptyOverviewMetrics(): OverviewMetrics {
  const none = { kind: 'unavailable', reason: 'No sessions recorded yet' } as const;
  const nothing = { value: null, baseline: null, provenance: none, baselineMissingReason: 'No data yet' };
  return {
    blockedPerTaskSeconds: nothing,
    verifiedTasksPerWeek: nothing,
    firstFeedbackP50Seconds: nothing,
    activeSessions: { value: 0, provenance: measured },
    blockedSessions: 0,
    offlineSessions: 0,
    executionsRequested: { value: 0, provenance: measured },
    executionsAvoided: { value: 0, provenance: measured },
    avoidedBreakdown: { shared: 0, superseded: 0 },
    gatesOnFinalSnapshot: { bound: 0, total: 0 },
    gateOverrides: 0,
  };
}

const NO_BASELINE = 'Baseline needs 14 days of pre-adoption history; 2 collected.';

export function buildOverviewMetrics(scope: Scope, live: { active: number; blocked: number; offline: number }): OverviewMetrics {
  const w = WEEK[scope] ?? ALL_REPOS;
  const missing = w.tasks[0] === null ? { baselineMissingReason: NO_BASELINE } : {};
  return {
    blockedPerTaskSeconds: { value: w.blocked[1], baseline: w.blocked[0], provenance: measured, ...missing },
    verifiedTasksPerWeek: { value: w.tasks[1], baseline: w.tasks[0], provenance: measured, ...missing },
    firstFeedbackP50Seconds: { value: w.ttff[1], baseline: w.ttff[0], provenance: measured, ...missing },
    activeSessions: { value: live.active, provenance: measured },
    blockedSessions: live.blocked,
    offlineSessions: live.offline,
    executionsRequested: { value: w.requested, provenance: measured },
    executionsAvoided: { value: w.shared + w.superseded, provenance: measured },
    avoidedBreakdown: { shared: w.shared, superseded: w.superseded },
    gatesOnFinalSnapshot: { bound: w.tasks[1], total: w.tasks[1] },
    gateOverrides: 0,
  };
}

/** Where agent blocked time went (all repos, 7 days). Sums to 35.0 agent-hours. */
export const BLOCKED_CAUSES: BlockedCause[] = [
  { cause: 'Queue wait', agentHours: 13.3 },
  { cause: 'Integration tests', agentHours: 9.45 },
  { cause: 'Build', agentHours: 4.9 },
  { cause: 'Security scan', agentHours: 3.85 },
  { cause: 'Re-verification', agentHours: 2.1 },
  { cause: 'Other', agentHours: 1.4 },
];

const WEEKS = ['Oct 14', 'Oct 21', 'Oct 28', 'Nov 4', 'Nov 11', 'Nov 18'];
const series = (values: number[]) => values.map((value, i) => ({ week: WEEKS[i] ?? '', value }));

export function buildAnalyticsReport(): AnalyticsReport {
  return {
    adoptionWeekIndex: 4,
    trends: [
      { key: 'blockedPerTask', label: 'Agent blocked time per task', unit: 'seconds', points: series([564, 528, 549, 540, 336, 220]), provenance: measured },
      { key: 'verifiedTasks', label: 'Verified tasks per week', unit: 'count', points: series([251, 262, 280, 256, 331, 412]), provenance: measured },
      { key: 'firstFeedbackP50', label: 'Time to first feedback, p50', unit: 'seconds', points: series([372, 365, 372, 368, 96, 48]), provenance: measured },
      { key: 'queueP50', label: 'Queue latency, p50', unit: 'seconds', points: series([140, 151, 149, 138, 72, 41]), provenance: measured },
      { key: 'wastedExecution', label: 'Wasted execution', unit: 'percent', points: series([19.1, 18.0, 18.7, 17.8, 9.8, 6.1]), provenance: measured },
      { key: 'sharedRate', label: 'Shared in flight', unit: 'percent', points: series([0, 0, 0, 0, 3.9, 5.1]), provenance: measured },
      { key: 'containerMinutesPerTask', label: 'Container-minutes per verified task', unit: 'minutes', points: series([38.9, 37.6, 38.0, 38.4, 31.2, 26.9]), provenance: measured },
    ],
    comparisons: [
      { label: 'Blocked time per task', baseline: '9m 05s', current: '3m 40s', change: '−60%', provenance: measured, note: 'Median over all sessions in the three baseline repositories' },
      { label: 'Verified tasks per week', baseline: '268', current: '412', change: '+54%', provenance: measured, note: 'Includes growth in concurrent agents' },
      { label: 'Verified tasks per concurrent agent', baseline: '43.6', current: '46.3', change: '+6%', provenance: { kind: 'estimated', method: 'Weekly verified tasks ÷ mean concurrent agents' }, note: 'Use this, not the raw total, to judge Aheadloop' },
      { label: 'Time to first feedback, p50', baseline: '6m 10s', current: '48s', change: '−87%', provenance: measured, note: 'Before: push → first CI job result. Now: snapshot → first check result' },
      { label: 'Queue latency, p50', baseline: '2m 24s', current: '41s', change: '−72%', provenance: measured, note: 'Same machines and --max-parallel; no capacity added' },
      { label: 'Wasted execution', baseline: '18.3%', current: '6.1%', change: '−12.2 pts', provenance: measured, note: 'Container time spent on results obsolete before anyone used them' },
      { label: 'Shared in flight', baseline: '0%', current: '5.1%', change: '+5.1 pts', provenance: measured, note: '301 of 5,902 requested checks joined an identical run' },
      { label: 'Container-minutes per verified task', baseline: '38.2', current: '26.9', change: '−30%', provenance: measured, note: 'All Docker executions on these machines' },
      { label: 'Agent wall-clock recovered', baseline: null, current: '≈37 h / week', change: null, provenance: { kind: 'estimated', method: '(baseline p50 − current p50) × verified tasks' }, note: 'An agent-hour is not a human working hour' },
      { label: 'Cost per verified task', baseline: null, current: null, change: null, provenance: { kind: 'unavailable', reason: 'No runner rates configured' }, note: 'Aheadloop does not infer prices from cloud list rates' },
    ],
    repositories: [
      { repository: 'acme/payments-api', verifiedTasks: { baseline: 109, current: 168 }, blockedPerTaskSeconds: { baseline: 620, current: 250 }, firstFeedbackSeconds: { baseline: 425, current: 52 }, sharedRate: 0.057, wastedRate: 0.068, baselineDays: 14, baselineRequiredDays: 14 },
      { repository: 'acme/web-console', verifiedTasks: { baseline: 102, current: 151 }, blockedPerTaskSeconds: { baseline: 520, current: 185 }, firstFeedbackSeconds: { baseline: 330, current: 39 }, sharedRate: 0.054, wastedRate: 0.052, baselineDays: 14, baselineRequiredDays: 14 },
      { repository: 'acme/ingest-pipeline', verifiedTasks: { baseline: 57, current: 79 }, blockedPerTaskSeconds: { baseline: 495, current: 235 }, firstFeedbackSeconds: { baseline: 360, current: 61 }, sharedRate: 0.04, wastedRate: 0.064, baselineDays: 14, baselineRequiredDays: 14 },
      { repository: 'acme/mobile-sdk', verifiedTasks: { baseline: null, current: 14 }, blockedPerTaskSeconds: { baseline: null, current: 140 }, firstFeedbackSeconds: { baseline: null, current: 44 }, sharedRate: 0.026, wastedRate: null, baselineDays: 2, baselineRequiredDays: 14 },
    ],
    providers: [
      { provider: 'claude-code', label: 'Claude Code', sessions: 61, verifiedTasks: 173, blockedPerTaskSeconds: 230, gateFirstPassRate: 0.71, snapshotsPerTask: 5.2, worksOn: 'payments-api, ingest-pipeline' },
      { provider: 'codex', label: 'Codex', sessions: 52, verifiedTasks: 148, blockedPerTaskSeconds: 210, gateFirstPassRate: 0.64, snapshotsPerTask: 4.1, worksOn: 'web-console' },
      { provider: 'cursor', label: 'Cursor', sessions: 27, verifiedTasks: 77, blockedPerTaskSeconds: 215, gateFirstPassRate: 0.69, snapshotsPerTask: 6.0, worksOn: 'payments-api, ingest-pipeline' },
      { provider: 'cli-api', label: 'CLI / API · release-bot', sessions: 9, verifiedTasks: 14, blockedPerTaskSeconds: 140, gateFirstPassRate: 0.86, snapshotsPerTask: 1.4, worksOn: 'mobile-sdk dependency bumps' },
    ],
    concurrentAgents: { baseline: 6.2, current: 8.9 },
    costPerTask: { value: null, provenance: { kind: 'unavailable', reason: 'No runner rates configured' } },
  };
}
