import type { SessionDetail, SnapshotRef } from '@/domain';
import { fakeHash, minutesAgo } from './clock';
import { finalize } from './derive';
import { buildSession, type SessionSpec } from './sessionFactory';
import { buildSignatureSession } from './signatureSession';

const snap = (at: number, paths: string[], add = 12, del = 3) => ({ at, paths, add, del });
/** Reference to another session's snapshot (same id scheme as the factory). */
const refOf = (sessionId: string, ordinal: number): SnapshotRef => ({ id: `${sessionId}:s${ordinal}`, ordinal, sha: fakeHash(`${sessionId}/${ordinal - 1}`) });

export const SESSION_SPECS: SessionSpec[] = [
  {
    id: 'ses_7f3b10', provider: 'codex', repository: 'acme/payments-api', workspace: 'agent/ledger-migration-v4', policyId: 'payments-default',
    startedMinutesAgo: 31, lifecycle: 'active',
    snapshots: [snap(0, ['ledger/migrate_v4.go']), snap(8, ['ledger/migrate_v4.go', 'ledger/entry.go']), snap(16, ['ledger/migrate_v4.go']), snap(23, ['migrations/0043_ledger_v4.sql', 'ledger/migrate_v4.go'], 40, 6)],
    blocked: [{ from: 12, to: 13, reason: 'Waited for build on s2' }, { from: 23.333, reason: 'Waiting for integration-tests on s4' }],
    current: { build: 'passed', lint: 'passed', 'unit-tests': 'passed', 'policy:migration-review': 'passed', 'security-scan': 'reused', 'integration-tests': 'pending' },
    overrides: { 'integration-tests': { queuedAt: minutesAgo(6.17), scheduler: { basis: 'blocked', queuedSeconds: 370, decision: 'Agent blocked 7m 40s on its last required check. Preferred within the fair-share band since 14:49:58; aged past 60 s, so it starts at the next free slot.' } } },
  },
  {
    id: 'ses_7f3a44', provider: 'codex', repository: 'acme/web-console', workspace: 'agent/billing-table-virtualize', policyId: 'web-default',
    startedMinutesAgo: 22, lifecycle: 'active',
    snapshots: [snap(0, ['src/billing/Table.tsx']), snap(9, ['src/billing/Table.tsx', 'src/billing/useRows.ts']), snap(15.5, ['src/billing/Table.tsx', 'e2e/billing.spec.ts'], 28, 11)],
    blocked: [{ from: 7, to: 8, reason: 'Waited for unit-tests on s1' }, { from: 17.167, reason: 'Waiting for e2e-smoke and unit-tests on s3' }],
    current: { build: 'passed', lint: 'passed', typecheck: 'passed', 'unit-tests': 'running', 'e2e-smoke': 'running', 'security-scan': 'reused' },
    overrides: {
      'unit-tests': { executionId: 'ex_5521', sessions: ['ses_7f3a44', 'ses_7f3b02'], startedAt: minutesAgo(0.9), queuedAt: minutesAgo(1.0), scheduler: { basis: 'blocked', queuedSeconds: 6, decision: 'Shared in flight: ses_7f3b02 s2 has an identical identity (snapshot, check definition, image) and joined ex_5521.' } },
      'e2e-smoke': { queuedAt: minutesAgo(4.6), startedAt: minutesAgo(1.67), scheduler: { basis: 'blocked', queuedSeconds: 176, decision: 'Agent blocked; last slow check for the gate. Waited 2m 56s for a free slot (--max-parallel 5).' } },
    },
  },
  {
    id: 'ses_7f3b02', provider: 'claude-code', repository: 'acme/web-console', workspace: 'fix/a11y-focus-trap', policyId: 'web-default',
    startedMinutesAgo: 9, lifecycle: 'active',
    snapshots: [snap(0, ['src/ui/Dialog.tsx']), snap(6.5, ['src/ui/Dialog.tsx', 'src/ui/useFocusTrap.ts'], 19, 4)],
    blocked: [],
    current: { lint: 'reused', 'unit-tests': 'running', build: 'pending', typecheck: 'pending', 'e2e-smoke': 'pending', 'security-scan': 'pending' },
    reuseFrom: { lint: refOf('ses_7f3a44', 3) },
    overrides: {
      'unit-tests': { executionId: 'ex_5521', sessions: ['ses_7f3b02', 'ses_7f3a44'], startedAt: minutesAgo(0.9), queuedAt: minutesAgo(0.95), scheduler: { basis: 'fair-share', queuedSeconds: 0, decision: 'Shared in flight: identical identity to ex_5521, already running for ses_7f3a44 s3. Joined it instead of starting a second container.' } },
      build: { scheduler: { basis: 'fair-share', queuedSeconds: 40, decision: 'Queued: the machine limit (--max-parallel 5) is reached; ordered by fair share across teams and developers.' } },
      typecheck: { scheduler: { basis: 'fair-share', queuedSeconds: 40, decision: 'Queued: the machine limit (--max-parallel 5) is reached; ordered by fair share across teams and developers.' } },
    },
  },
  {
    id: 'ses_7f39d0', provider: 'cursor', repository: 'acme/ingest-pipeline', workspace: 'feat/parquet-writer', policyId: 'ingest-default',
    startedMinutesAgo: 72, lifecycle: 'active',
    snapshots: [0, 7, 14, 21, 29, 37, 45, 58.5, 63].map((m, i) => snap(m, i % 3 === 2 ? ['src/writer/parquet.py', 'tests/unit/test_parquet.py'] : ['src/writer/parquet.py'])),
    blocked: [{ from: 20, to: 22, reason: 'Waited for unit-tests on s3' }],
    olderFailures: [[3, 'unit-tests']],
    current: { build: 'passed', lint: 'passed', typecheck: 'passed', 'unit-tests': 'passed', 'integration-tests': 'passed', 'security-scan': 'reused', 'policy:schema-compat': 'running', 'contract-tests': 'pending' },
    overrides: {
      'policy:schema-compat': { startedAt: minutesAgo(0.3) },
      'contract-tests': { scheduler: { basis: 'aged', queuedSeconds: 65, decision: 'Queued 65 s; past the 60 s starvation guard, so it is next regardless of fair share.' }, queuedAt: minutesAgo(1.08) },
    },
  },
  {
    id: 'ses_7f3ae7', provider: 'claude-code', repository: 'acme/ingest-pipeline', workspace: 'agent/retry-backoff', policyId: 'ingest-default',
    startedMinutesAgo: 40, lifecycle: 'active',
    snapshots: [snap(0, ['src/client/retry.py']), snap(8, ['src/client/retry.py']), snap(16, ['src/client/retry.py', 'tests/unit/test_retry.py']), snap(24, ['src/client/retry.py']), snap(28, ['src/client/backoff.py', 'src/client/retry.py'], 33, 12)],
    blocked: [{ from: 14, to: 16, reason: 'Waited for integration-tests on s2' }],
    offlineFrom: 34,
    current: { build: 'passed', typecheck: 'passed', 'unit-tests': 'passed', 'policy:schema-compat': 'passed', 'security-scan': 'reused', lint: 'unknown', 'integration-tests': 'pending', 'contract-tests': 'pending' },
    overrides: { lint: { backend: 'docker-local', startedAt: minutesAgo(9.5), finishedAt: minutesAgo(9.0), unknownReason: 'Docker Engine restarted at 14:41 mid-run; no exit status was recorded' } },
  },
  {
    id: 'ses_7f3b19', provider: 'cli-api', clientName: 'release-bot', repository: 'acme/mobile-sdk', workspace: 'chore/bump-okhttp', policyId: 'org-baseline',
    startedMinutesAgo: 5, lifecycle: 'active',
    snapshots: [snap(0.3, ['gradle/libs.versions.toml', 'gradle.lockfile'], 2, 2)],
    blocked: [],
    idleFrom: 1.5,
    current: { lint: 'passed', build: 'running', 'unit-tests-arm64': 'pending', 'security-scan': 'pending' },
    overrides: {
      build: { startedAt: minutesAgo(2.1), expectedSeconds: 180, scheduler: { basis: 'fair-share', queuedSeconds: 4, decision: 'First build on this repository today — cold go-build cache.' } },
      'unit-tests-arm64': { scheduler: { basis: 'aged', queuedSeconds: 140, decision: 'release-bot is a script and is not blocked, so waiting work went first; aged past 60 s and starts at the next free slot.' } },
      'security-scan': { scheduler: { basis: 'aged', queuedSeconds: 228, decision: 'Nobody is waiting on it, so other work went first; aged past 60 s and starts at the next free slot.' } },
    },
  },
  {
    id: 'ses_7f3a88', provider: 'cursor', repository: 'acme/payments-api', workspace: 'fix/currency-rounding', policyId: 'payments-default',
    startedMinutesAgo: 75, endedMinutesAgo: 12, lifecycle: 'completed',
    snapshots: [0, 9, 18, 27, 36, 45, 52].map((m) => snap(m, ['money/round.go', 'money/round_test.go'])),
    blocked: [{ from: 20, to: 25, reason: 'Waited for integration-tests on s3' }, { from: 54, to: 58, reason: 'Waited for final gate on s7' }],
    current: { build: 'passed', 'unit-tests': 'passed', 'integration-tests': 'passed', 'policy:migration-review': 'passed', lint: 'reused', 'security-scan': 'reused' },
    reuseFrom: { lint: refOf('ses_7f3a88', 6) },
  },
  {
    id: 'ses_7f3a60', provider: 'codex', repository: 'acme/web-console', workspace: 'agent/date-picker-i18n', policyId: 'web-default',
    startedMinutesAgo: 74, endedMinutesAgo: 19, lifecycle: 'failed',
    snapshots: [snap(0, ['src/ui/DatePicker.tsx']), snap(11, ['src/ui/DatePicker.tsx']), snap(22, ['src/i18n/dates.ts']), snap(33, ['src/ui/DatePicker.tsx']), snap(44, ['package.json', 'package-lock.json', 'src/i18n/dates.ts'], 120, 8)],
    blocked: [{ from: 24, to: 30, reason: 'Waited for e2e-smoke on s3' }, { from: 44.2, to: 50.367, reason: 'Waited for final gate on s5' }],
    current: { build: 'passed', typecheck: 'passed', 'unit-tests': 'passed', 'e2e-smoke': 'passed', lint: 'reused', 'security-scan': 'failed' },
    reuseFrom: { lint: refOf('ses_7f3a60', 4) },
    findings: { 'security-scan': [{ severity: 'high', title: 'High-severity advisory', message: 'Transitive date/time dependency added in s5 has a known high-severity advisory (demo data).', location: 'package-lock.json', relatedChange: 'package.json (+1 dependency) in s5' }] },
  },
  {
    id: 'ses_7f3a12', provider: 'claude-code', repository: 'acme/payments-api', workspace: 'agent/webhook-signing', policyId: 'payments-default',
    startedMinutesAgo: 205, endedMinutesAgo: 124, lifecycle: 'failed',
    snapshots: [0, 10, 20, 30, 40, 50, 60, 68].map((m) => snap(m, ['webhooks/sign.go', 'webhooks/verify.go'])),
    blocked: [{ from: 40, to: 46, reason: 'Waited for integration-tests on s5' }, { from: 76.5, to: 81, reason: 'Waited for final gate on s8' }],
    current: { build: 'passed', lint: 'passed', 'unit-tests': 'passed', 'policy:migration-review': 'passed', 'security-scan': 'reused', 'integration-tests': 'failed' },
    findings: { 'integration-tests': [{ severity: 'error', title: 'TestLedgerSuite timed out', message: 'ledger suite exceeded 600s; last step: waiting for webhook retry queue to drain', location: 'integration/ledger_test.go:212', relatedChange: 'webhooks/verify.go in s8' }] },
  },
  {
    id: 'ses_7f3a05', provider: 'codex', repository: 'acme/ingest-pipeline', workspace: 'agent/schema-registry-cache', policyId: 'ingest-default',
    startedMinutesAgo: 169, endedMinutesAgo: 131, lifecycle: 'completed',
    snapshots: [0, 10, 20, 27].map((m) => snap(m, ['src/registry/cache.py'])),
    blocked: [{ from: 34.667, to: 38, reason: 'Waited for final gate on s4' }],
    current: { build: 'passed', typecheck: 'passed', 'unit-tests': 'passed', 'integration-tests': 'passed', 'contract-tests': 'passed', 'policy:schema-compat': 'passed', lint: 'reused', 'security-scan': 'reused' },
    reuseFrom: { lint: refOf('ses_7f3a05', 3) },
  },
  {
    id: 'ses_7f39f1', provider: 'claude-code', repository: 'acme/web-console', workspace: 'agent/settings-form-zod', policyId: 'web-default',
    startedMinutesAgo: 233, endedMinutesAgo: 186, lifecycle: 'completed',
    snapshots: [0, 8, 16, 24, 32, 38].map((m) => snap(m, ['src/settings/Form.tsx'])),
    blocked: [{ from: 42.917, to: 47, reason: 'Waited for final gate on s6' }],
    current: { build: 'passed', typecheck: 'passed', 'unit-tests': 'passed', 'e2e-smoke': 'passed', lint: 'reused', 'security-scan': 'reused' },
    reuseFrom: { lint: refOf('ses_7f39f1', 5) },
  },
];

/** All demo sessions, with summary fields derived from their details. */
export function buildAllSessions(now: Date): SessionDetail[] {
  return [buildSignatureSession(), ...SESSION_SPECS.map(buildSession)].map((d) => finalize(d, now));
}
