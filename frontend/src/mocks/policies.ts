import type { BypassAttempt, PriorityRule, RequiredCheckRule, VerificationPolicy } from '@/domain';
import { minutesAgo } from './clock';

const DAY = 24 * 60;

const PRIORITIES: PriorityRule[] = [
  { priority: 'P0', description: 'An agent is waiting on this result and the check is required for its next step' },
  { priority: 'P1', description: 'Required for the gate; the agent is still working' },
  { priority: 'P2', description: 'Optional, or the agent is asynchronous' },
  { priority: 'P3', description: 'Prefetch for a likely next snapshot' },
];

const REUSE = { maxEvidenceAgeHours: 24, requireToolchainMatch: true, securityScansRequireUnchangedDatabase: true, neverReuseFlaky: true, crossSession: 'same-repository' as const };

const rule = (check: string, category: RequiredCheckRule['category'], runsWhen: string, reuse: boolean, extra: Partial<RequiredCheckRule> = {}): RequiredCheckRule => ({ check, category, runsWhen, required: true, reuse: { allowed: reuse }, ...extra });
const securityRule = rule('security-scan', 'security-scan', 'lockfile changes', true, { lockedBy: 'org-baseline', reuse: { allowed: true, note: '≤ 24h, scanner DB unchanged' } });

export const POLICIES: VerificationPolicy[] = [
  {
    id: 'payments-default', name: 'payments-default', version: 7, scope: 'acme/payments-api', extends: 'org-baseline', editedAt: minutesAgo(5 * DAY + 120), editedBy: 'platform-team',
    gate: { sameSnapshot: true, checks: [rule('build', 'build', 'every snapshot', true), rule('lint', 'lint', 'changed *.go', true), rule('unit-tests', 'unit-test', 'after build', true), rule('integration-tests', 'integration-test', 'after build', false, { reuse: { allowed: false, note: 'uses services' } }), securityRule, rule('policy:migration-review', 'policy-check', 'migrations/**', true), { ...rule('e2e-payments', 'integration-test', 'before merge only', false), required: false }] },
    priorities: PRIORITIES, concurrency: { perRepository: 12, perSession: 4, largePods: 6 }, supersededFinishBelowPercent: 15, reuse: REUSE,
    budgets: [{ label: 'Runner-minutes today · this repository', used: 980, limit: 1500, unit: 'runner-minutes' }, { label: 'Runner-minutes per session', used: 64, limit: 120, unit: 'runner-minutes' }, { label: 'Large-pod minutes today', used: 410, limit: 600, unit: 'pod-minutes' }],
    onBudgetExceeded: 'defer-optional',
  },
  {
    id: 'web-default', name: 'web-default', version: 3, scope: 'acme/web-console', extends: 'org-baseline', editedAt: minutesAgo(11 * DAY), editedBy: 'platform-team',
    gate: { sameSnapshot: true, checks: [rule('build', 'build', 'every snapshot', true), rule('lint', 'lint', 'changed *.ts(x)', true), rule('typecheck', 'build', 'every snapshot', true), rule('unit-tests', 'unit-test', 'every snapshot', true), rule('e2e-smoke', 'integration-test', 'after build', false, { reuse: { allowed: false, note: 'browser state' } }), securityRule] },
    priorities: PRIORITIES, concurrency: { perRepository: 10, perSession: 4, largePods: 4 }, supersededFinishBelowPercent: 15, reuse: REUSE,
    budgets: [{ label: 'Runner-minutes today · this repository', used: 760, limit: 1200, unit: 'runner-minutes' }, { label: 'Runner-minutes per session', used: 38, limit: 90, unit: 'runner-minutes' }],
    onBudgetExceeded: 'defer-optional',
  },
  {
    id: 'ingest-default', name: 'ingest-default', version: 2, scope: 'acme/ingest-pipeline', extends: 'org-baseline', editedAt: minutesAgo(13 * DAY), editedBy: 'platform-team',
    gate: { sameSnapshot: true, checks: [rule('build', 'build', 'every snapshot', true), rule('lint', 'lint', 'changed *.py', true), rule('typecheck', 'build', 'every snapshot', true), rule('unit-tests', 'unit-test', 'after build', true), rule('integration-tests', 'integration-test', 'after build', false), rule('contract-tests', 'integration-test', 'schemas/**, writer/**', false), securityRule, rule('policy:schema-compat', 'policy-check', 'schemas/**', true)] },
    priorities: PRIORITIES, concurrency: { perRepository: 10, perSession: 4, largePods: 4 }, supersededFinishBelowPercent: 15, reuse: REUSE,
    budgets: [{ label: 'Runner-minutes today · this repository', used: 690, limit: 1200, unit: 'runner-minutes' }],
    onBudgetExceeded: 'defer-optional',
  },
  {
    id: 'org-baseline', name: 'org-baseline', version: 2, scope: 'all', editedAt: minutesAgo(14 * DAY), editedBy: 'platform-team',
    gate: { sameSnapshot: true, checks: [rule('build', 'build', 'every snapshot', true), rule('lint', 'lint', 'changed files', true), { ...securityRule, lockedBy: undefined }] },
    priorities: PRIORITIES, concurrency: { perRepository: 8, perSession: 4, largePods: 4 }, supersededFinishBelowPercent: 15, reuse: REUSE,
    budgets: [{ label: 'Runner-minutes today · organisation', used: 2140, limit: 4000, unit: 'runner-minutes' }],
    onBudgetExceeded: 'defer-optional',
  },
];

export const BYPASS_ATTEMPTS: BypassAttempt[] = [
  { sessionId: 'ses_7f3a60', at: minutesAgo(21), attempted: 'Called wait --gate --skip security-scan', outcome: 'denied' },
  { sessionId: 'ses_7f3a12', at: minutesAgo(DAY + 1368), attempted: 'Tried to write .aheadloop/policy.yaml with an agent token', outcome: 'denied' },
  { sessionId: 'ses_7f37c1', at: minutesAgo(4 * DAY + 243), attempted: 'Requested merge on a stale snapshot', outcome: 'denied' },
];
