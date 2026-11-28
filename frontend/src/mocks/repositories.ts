import type { CheckDefinition, Repository, RepositoryId } from '@/domain';
import { minutesAgo } from './clock';

const DAY = 24 * 60;

export const REPOSITORIES: Repository[] = [
  { id: 'acme/payments-api', name: 'payments-api', language: 'Go', connectedAt: minutesAgo(14 * DAY + 230), baselineDays: 14, baselineRequiredDays: 14 },
  { id: 'acme/web-console', name: 'web-console', language: 'TypeScript', connectedAt: minutesAgo(14 * DAY + 225), baselineDays: 14, baselineRequiredDays: 14 },
  { id: 'acme/ingest-pipeline', name: 'ingest-pipeline', language: 'Python', connectedAt: minutesAgo(14 * DAY + 220), baselineDays: 14, baselineRequiredDays: 14 },
  { id: 'acme/mobile-sdk', name: 'mobile-sdk', language: 'Kotlin', connectedAt: minutesAgo(2 * DAY + 95), baselineDays: 2, baselineRequiredDays: 14 },
];

const c = (name: string, category: CheckDefinition['category'], inputs: string, dependsOn: string[] = []): CheckDefinition => ({ name, category, inputs, dependsOn });

/** Required checks per repository, in gate order. Mirrors each repo's policy. */
export const REPO_CHECKS: Record<RepositoryId, CheckDefinition[]> = {
  'acme/payments-api': [
    c('build', 'build', '**/*.go, go.mod'),
    c('lint', 'lint', 'changed *.go, .golangci.yml'),
    c('unit-tests', 'unit-test', 'refund/**, ledger/**, *_test.go', ['build']),
    c('integration-tests', 'integration-test', '**/*.go, migrations/**', ['build']),
    c('security-scan', 'security-scan', 'go.mod, go.sum'),
    c('policy:migration-review', 'policy-check', 'migrations/**'),
  ],
  'acme/web-console': [
    c('build', 'build', 'src/**, package.json'),
    c('lint', 'lint', 'changed *.ts(x), eslint config'),
    c('typecheck', 'build', 'src/**, tsconfig.json'),
    c('unit-tests', 'unit-test', 'src/**, packages/ui/**'),
    c('e2e-smoke', 'integration-test', 'src/**, e2e/**', ['build']),
    c('security-scan', 'security-scan', 'package-lock.json'),
  ],
  'acme/ingest-pipeline': [
    c('build', 'build', 'pyproject.toml, src/**'),
    c('lint', 'lint', 'changed *.py, ruff.toml'),
    c('typecheck', 'build', 'src/**, mypy.ini'),
    c('unit-tests', 'unit-test', 'src/**, tests/unit/**', ['build']),
    c('integration-tests', 'integration-test', 'src/**, tests/integration/**', ['build']),
    c('contract-tests', 'integration-test', 'schemas/**, src/writer/**', ['build']),
    c('security-scan', 'security-scan', 'poetry.lock'),
    c('policy:schema-compat', 'policy-check', 'schemas/**'),
  ],
  'acme/mobile-sdk': [
    c('build', 'build', 'build.gradle.kts, src/**'),
    c('lint', 'lint', 'changed *.kt, detekt.yml'),
    c('unit-tests-arm64', 'unit-test', 'src/**', ['build']),
    c('security-scan', 'security-scan', 'gradle.lockfile'),
  ],
};

/** Typical durations in minutes (p50 of recent runs), used to lay out mock runs. */
export const CHECK_MINUTES: Record<string, number> = {
  build: 1.8,
  lint: 0.5,
  typecheck: 1.0,
  'unit-tests': 2.8,
  'unit-tests-arm64': 3.4,
  'integration-tests': 6.2,
  'contract-tests': 4.0,
  'e2e-smoke': 3.5,
  'security-scan': 3.2,
  'policy:migration-review': 0.3,
  'policy:schema-compat': 0.3,
};

/** The demo data has one executor: Docker on the developer's machine. */
export const BACKEND_FOR_CATEGORY: Record<CheckDefinition['category'], string> = {
  build: 'docker-local',
  lint: 'docker-local',
  'unit-test': 'docker-local',
  'integration-test': 'docker-local',
  'security-scan': 'docker-local',
  'policy-check': 'docker-local',
};
