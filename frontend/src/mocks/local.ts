/**
 * Local-install demo data: the developer machine the console runs on.
 * Values follow the standalone defaults (paths, default limits, 7-day retention).
 */
import type { AgentSetup, DaemonInfo, DaemonStatus, FirstVerification, MachineStatus, ProjectCheck, ProjectConfig } from '@/domain';
import { minutesAgo } from './clock';

const DAY = 24 * 60;

export function daemonStatus(running: boolean): DaemonStatus {
  return running
    ? { running: true, version: '1.0.0', pid: 48211, home: '~/.aheadloop', socket: '~/.aheadloop/run/aheadloop.sock', startedAt: minutesAgo(3 * DAY + 4 * 60), lastStart: 'clean', runningChecks: 4, queuedChecks: 3, maxParallel: 4 }
    : { running: false, version: null, pid: null, home: '~/.aheadloop', socket: '~/.aheadloop/run/aheadloop.sock', startedAt: null, lastStart: null, runningChecks: 0, queuedChecks: 0, maxParallel: 4 };
}

export function machineStatus(daemonRunning: boolean): MachineStatus {
  return {
    os: 'macOS 15.3 · arm64',
    supportedOs: true,
    docker: { found: true, version: '27.4', detail: 'reachable at /var/run/docker.sock' },
    git: { found: true, version: '2.47', detail: 'snapshots respect .gitignore' },
    cli: { found: true, version: '1.0.0', detail: '~/.local/bin/aheadloop' },
    daemon: daemonStatus(daemonRunning),
  };
}

const chk = (name: string, run: string, o: Partial<ProjectCheck> = {}): ProjectCheck => ({
  name,
  run: run.split(' '),
  dependsOn: [],
  required: true,
  cacheable: true,
  cpus: 2,
  memoryMb: 2048,
  timeoutSeconds: 600,
  network: 'none',
  ...o,
});

export const PROJECTS: ProjectConfig[] = [
  {
    id: 'payments-api', repository: 'acme/payments-api', path: '~/code/payments-api', configHash: 'a19f3c2', status: 'valid', warnings: [], drift: null,
    image: 'golang:1.27-alpine@sha256:70bd7ddea8b6', imagePinned: true, maxParallel: 4,
    checks: [
      chk('build', 'go build ./...'),
      chk('lint', 'golangci-lint run', { cpus: 1, memoryMb: 1024, timeoutSeconds: 300 }),
      chk('unit-tests', 'go test ./refund/... ./ledger/...', { dependsOn: ['build'] }),
      chk('integration-tests', 'go test -tags integration ./...', { dependsOn: ['build'], cpus: 4, memoryMb: 4096, timeoutSeconds: 900, network: 'bridge' }),
      chk('security-scan', 'govulncheck ./...'),
      chk('policy:migration-review', 'aheadloop-policy migrations', { cpus: 1, memoryMb: 512, timeoutSeconds: 60 }),
      chk('e2e-payments', 'make e2e', { dependsOn: ['build'], required: false, cacheable: false, cpus: 4, memoryMb: 4096, timeoutSeconds: 1200, network: 'bridge' }),
    ],
    snapshot: { excludes: ['tmp/', '*.log', '.env*'], maxFileMb: 50, maxTotalMb: 1024 },
    caches: [{ name: 'go-build', path: '/cache/go-build' }],
  },
  {
    id: 'web-console', repository: 'acme/web-console', path: '~/code/web-console', configHash: 'c07e5d1', status: 'changed', warnings: [],
    drift: { previousHash: '9b21aa4', pinnedSessions: ['ses_7f3a44', 'ses_7f3b02'] },
    image: 'node:22-bookworm@sha256:3f1a08c9d2e1', imagePinned: true, maxParallel: 4,
    checks: [
      chk('build', 'pnpm build'),
      chk('lint', 'pnpm lint'),
      chk('typecheck', 'pnpm typecheck'),
      chk('unit-tests', 'pnpm test --run', { memoryMb: 3072, changedOnDisk: true }),
      chk('e2e-smoke', 'pnpm e2e --grep @smoke', { dependsOn: ['build'], cacheable: false, cpus: 4, memoryMb: 4096, timeoutSeconds: 900, network: 'bridge' }),
      chk('security-scan', 'osv-scanner package-lock.json'),
    ],
    snapshot: { excludes: ['node_modules/', 'dist/', 'coverage/'], maxFileMb: 50, maxTotalMb: 1024 },
    caches: [{ name: 'pnpm-store', path: '/cache/pnpm' }],
  },
  {
    id: 'ingest-pipeline', repository: 'acme/ingest-pipeline', path: '~/code/ingest-pipeline', configHash: '5e88b10', status: 'valid', warnings: [], drift: null,
    image: 'python:3.13-slim@sha256:c2d7e9f0a4b3', imagePinned: true, maxParallel: 4,
    checks: [
      chk('build', 'uv build'),
      chk('lint', 'ruff check .'),
      chk('typecheck', 'mypy src'),
      chk('unit-tests', 'pytest tests/unit', { dependsOn: ['build'] }),
      chk('integration-tests', 'pytest tests/integration', { dependsOn: ['build'], cpus: 4, memoryMb: 4096, timeoutSeconds: 900, network: 'bridge' }),
      chk('contract-tests', 'pytest tests/contract', { dependsOn: ['build'] }),
      chk('security-scan', 'pip-audit'),
      chk('policy:schema-compat', 'aheadloop-policy schemas', { cpus: 1, memoryMb: 512, timeoutSeconds: 60 }),
    ],
    snapshot: { excludes: ['.venv/', '__pycache__/', '*.parquet'], maxFileMb: 50, maxTotalMb: 1024 },
    caches: [{ name: 'uv', path: '/cache/uv' }],
  },
  {
    id: 'mobile-sdk', repository: 'acme/mobile-sdk', path: '~/code/mobile-sdk', configHash: 'e41c0d7', status: 'warning', warnings: ['Image uses a tag, not a digest. Pin it so gates stay reproducible.'], drift: null,
    image: 'gradle:8-jdk21', imagePinned: false, maxParallel: 2,
    checks: [
      chk('build', './gradlew assemble', { cpus: 4, memoryMb: 6144, timeoutSeconds: 900 }),
      chk('lint', './gradlew detekt'),
      chk('unit-tests-arm64', './gradlew test', { dependsOn: ['build'], cpus: 4, memoryMb: 6144, timeoutSeconds: 900 }),
      chk('security-scan', 'osv-scanner gradle.lockfile'),
    ],
    snapshot: { excludes: ['build/', '.gradle/'], maxFileMb: 50, maxTotalMb: 1024 },
    caches: [{ name: 'gradle', path: '/cache/gradle' }],
  },
];

/** What `aheadloop init` writes for a new Go repository (the README template). Used by onboarding. */
export const INIT_TEMPLATE: ProjectConfig = {
  id: 'billing-worker', repository: 'acme/billing-worker', path: '~/code/billing-worker', configHash: 'd4e81b0', status: 'valid', warnings: [], drift: null,
  image: 'golang:1.27-alpine@sha256:70bd7ddea8b6', imagePinned: true, maxParallel: 4,
  checks: [
    chk('build', 'go build ./...'),
    chk('test', 'go test ./...', { dependsOn: ['build'] }),
    chk('test-uncached', 'go test -count=1 ./...', { dependsOn: ['build'], required: false, cacheable: false }),
  ],
  snapshot: { excludes: ['tmp/', '*.log'], maxFileMb: 50, maxTotalMb: 1024 },
  caches: [{ name: 'go-build', path: '/cache/go-build' }],
};

export const AGENTS: AgentSetup[] = [
  { agent: 'claude-code', sessions7d: 61, instructionsFile: null, kind: 'coding-agent', via: 'hooks', hooksFile: '.claude/settings.local.json' },
  { agent: 'codex', sessions7d: 52, instructionsFile: null, kind: 'coding-agent', via: 'hooks', hooksFile: '.codex/hooks.json' },
  { agent: 'cursor', sessions7d: 27, instructionsFile: null, kind: 'coding-agent', via: 'cli' },
  { agent: 'release-bot', sessions7d: 9, instructionsFile: null, kind: 'script', via: 'cli' },
];

export function daemonInfo(): DaemonInfo {
  const GB = 1_000_000_000;
  return {
    status: daemonStatus(true),
    paths: [
      { label: 'Home', value: '~/.aheadloop (0700)' },
      { label: 'Socket', value: 'run/aheadloop.sock (0600)' },
      { label: 'Log', value: 'daemon.log' },
      { label: 'Events', value: 'events/events.jsonl · 5 × 10 MiB rotated' },
    ],
    storageBytes: { caches: 4.2 * GB, snapshots: 1.8 * GB, logs: 0.31 * GB, evidence: 0.042 * GB, events: 0.05 * GB },
    retentionDays: 7,
    defaultLimits: { cpus: 2, memoryMb: 2048, timeoutSeconds: 600, network: 'none', readOnlyRootfs: true, logCapMb: 8 },
    events: [
      { at: minutesAgo(0.3), name: 'verification.shared', detail: 'unit-tests: ses_7f3b02 joined the run already in flight for ses_7f3a44' },
      { at: minutesAgo(338), name: 'retention.pruned', detail: '214 snapshots, 1.1 GB freed' },
      { at: minutesAgo(3 * DAY + 4 * 60), name: 'daemon.started', detail: 'Clean start · lock acquired · Docker reachable' },
      { at: minutesAgo(3 * DAY + 4 * 60), name: 'daemon.recovered', detail: '0 interrupted requests · 0 orphaned containers' },
    ],
  };
}

export const FIRST_VERIFICATION: FirstVerification = {
  requestId: 'req_5d0e2b',
  snapshot: '7c2e19a',
  filesInSnapshot: 214,
  checks: [
    { name: 'build', required: true, status: 'passed', durationSeconds: 41 },
    { name: 'test', required: true, status: 'passed', durationSeconds: 72 },
    { name: 'test-uncached', required: false, status: 'passed', durationSeconds: 90 },
  ],
  firstFeedbackSeconds: 41,
  blockedSeconds: 0,
  gate: { status: 'passed', snapshot: '7c2e19a', config: 'd4e81b0', image: 'golang:1.27-alpine@70bd7dd' },
};
