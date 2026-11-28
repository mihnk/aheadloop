import type { VerificationPolicy } from '@/domain';

/** Render a policy as the policy-as-code file it would be stored as. */
export function policyYaml(p: VerificationPolicy): string {
  const req = p.gate.checks.filter((c) => c.required).map((c) => c.check);
  return [
    `version: ${p.version}`,
    ...(p.extends ? [`extends: ${p.extends}`] : []),
    `scope: ${p.scope}`,
    '',
    'gate:',
    `  required: [${req.join(', ')}]`,
    '  same_snapshot: true',
    '',
    'scheduling:',
    '  priority: blocked-agent-first',
    `  concurrency: { repo: ${p.concurrency.perRepository}, session: ${p.concurrency.perSession}, large_pods: ${p.concurrency.largePods} }`,
    `  superseded: { finish_if_remaining_below: ${p.supersededFinishBelowPercent}% }`,
    '',
    'reuse:',
    `  max_age: ${p.reuse.maxEvidenceAgeHours}h`,
    `  require_toolchain_match: ${p.reuse.requireToolchainMatch}`,
    '  never: [flaky]',
    '',
    'budgets:',
    ...p.budgets.map((b) => `  - { name: "${b.label}", limit: ${b.limit} }`),
    '  on_exceed: defer-optional   # required checks always run',
  ].join('\n');
}
