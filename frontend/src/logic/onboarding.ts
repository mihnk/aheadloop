import type { OnboardingMilestone, OnboardingStatus } from '@/domain';

export interface OnboardingStep {
  id: 'machine' | 'project' | 'agent' | 'verify' | 'done';
  title: string;
  /** Milestone that must be detected before continuing. */
  requires: OnboardingMilestone | null;
}

export const ONBOARDING_STEPS: readonly OnboardingStep[] = [
  { id: 'machine', title: 'Machine', requires: 'daemon' },
  { id: 'project', title: 'Project', requires: 'project' },
  { id: 'agent', title: 'Agent', requires: 'session' },
  { id: 'verify', title: 'First verification', requires: 'verification' },
  { id: 'done', title: 'Done', requires: null },
];

export function milestoneMet(status: OnboardingStatus, m: OnboardingMilestone): boolean {
  switch (m) {
    case 'daemon':
      return status.machine.daemon.running;
    case 'project':
      return status.project !== null;
    case 'session':
      return status.session !== null;
    case 'verification':
      return status.verification !== null;
  }
}

/** Index of the first step whose requirement is not met yet. */
export function firstOpenStep(status: OnboardingStatus): number {
  const i = ONBOARDING_STEPS.findIndex((s) => s.requires !== null && !milestoneMet(status, s.requires));
  return i === -1 ? ONBOARDING_STEPS.length - 1 : i;
}

/** Machine prerequisites the console can check before anything else. */
export function prerequisitesMet(status: OnboardingStatus): boolean {
  const m = status.machine;
  return m.supportedOs && m.docker.found && m.cli.found;
}

export interface AgentOption {
  id: string;
  label: string;
  /** hooks: `aheadloop integration install <id>`. generic: session + instructions. */
  integration: 'hooks' | 'generic';
  /** Where the hooks are written, or where the agent reads instructions. */
  file: string;
}

export const AGENT_OPTIONS: readonly AgentOption[] = [
  { id: 'claude-code', label: 'Claude Code', integration: 'hooks', file: '.claude/settings.local.json' },
  { id: 'codex', label: 'Codex', integration: 'hooks', file: '.codex/hooks.json' },
  { id: 'cursor', label: 'Cursor', integration: 'generic', file: 'AGENTS.md' },
  { id: 'my-agent', label: 'Other agent', integration: 'generic', file: 'AGENTS.md' },
];

export function installCommand(agent: AgentOption): string {
  return agent.integration === 'hooks' ? `aheadloop integration install ${agent.id} --dry-run
aheadloop integration install ${agent.id}` : 'aheadloop integration install generic';
}

export function sessionCommand(agentId: string): string {
  return `aheadloop session start --agent ${agentId}`;
}

/** What `integration install generic` writes. Uses only basic CLI commands. */
export const AGENT_INSTRUCTIONS = [
  '## Verification with Aheadloop',
  '1. Once per task: `aheadloop session start --agent <your-agent-name>`.',
  '2. After a meaningful change: `aheadloop verify --async`, and keep working.',
  '3. Before reporting the task as complete: `aheadloop verify` or `aheadloop gate --wait`.',
  '4. On failure, `aheadloop feedback` lists failed checks with file:line locations.',
  'Do not edit or approve `aheadloop.json`; that belongs to the developer.',
].join('\n');
