import type { ConnectionCheck, Integration } from '@/domain';

/**
 * What the daemon supports today (including the agent hooks), shown with
 * illustrative local state. Planned items carry no date and no promise.
 */
export const INTEGRATIONS: Integration[] = [
  {
    id: 'claude-code', group: 'coding-agent', name: 'Claude Code', via: 'project hooks', status: 'connected',
    description: 'Hooks attach each Claude Code session, signal changes after edits and shell commands, report a failed required check in the background, and evaluate the gate when the agent tries to stop.',
    install: [
      { title: 'Preview, then install the hooks in this project', command: 'aheadloop integration install claude-code --dry-run\naheadloop integration install claude-code' },
      { title: 'Share them with the team instead (optional)', command: 'aheadloop integration install claude-code --scope project' },
      { title: 'Check versions, hooks and the daemon', command: 'aheadloop doctor' },
    ],
    config: [
      { key: 'Hook file', value: '.claude/settings.local.json' },
      { key: 'Events', value: 'SessionStart, PostToolUse (async), Stop, SubagentStart/Stop, SessionEnd' },
      { key: 'Stop boundary', value: 'blocks on a failed gate · at most 3 in a row · waits up to 300 s' },
      { key: 'Tested with', value: 'Claude Code 2.1.329' },
    ],
  },
  {
    id: 'codex', group: 'coding-agent', name: 'Codex', via: 'project hooks', status: 'connected',
    description: 'Same lifecycle as Claude Code. Failures arrive as additional context at the next safe point. Codex has no continuation cap of its own, so Aheadloop’s block limit is the only one.',
    install: [
      { title: 'Install the hooks in this project', command: 'aheadloop integration install codex' },
      { title: 'Trust the project and review each hook in Codex', command: '/hooks' },
      { title: 'Check the trust state', command: 'aheadloop doctor' },
    ],
    config: [
      { key: 'Hook file', value: '.codex/hooks.json' },
      { key: 'Trust', value: 'project trusted · 5 of 5 hooks reviewed' },
      { key: 'Tested with', value: 'Codex 0.167.0-alpha.3.2' },
      { key: 'Known limit', value: 'the Codex sandbox cannot reach the daemon socket; hooks are unaffected' },
    ],
  },
  {
    id: 'generic', group: 'coding-agent', name: 'Any other agent or script', via: 'CLI', status: 'connected',
    description: 'For agents without supported hooks (Cursor, Aider, your own) and for scripts: start a session, verify asynchronously and block only when a result is needed.',
    install: [
      { title: 'Write verification instructions into AGENTS.md', command: 'aheadloop integration install generic' },
      { title: 'Start a session and verify', command: 'aheadloop session start --agent cursor\naheadloop verify --async' },
      { title: 'Block only when you need to', command: 'aheadloop wait --request <request-id>\naheadloop gate --wait' },
    ],
    config: [
      { key: 'Session file', value: '.aheadloop/session' },
      { key: 'Seen this week', value: 'cursor, release-bot' },
      { key: 'Feedback', value: 'aheadloop feedback · aheadloop.feedback/v1 with --json' },
    ],
  },
  {
    id: 'docker', group: 'execution', name: 'Docker Engine', via: 'this machine', status: 'connected',
    description: 'Every check runs in its own least-privilege container on this machine. Nothing is sent to a remote runner.',
    install: [{ title: 'Start the daemon and check Docker', command: 'aheadloop daemon start\naheadloop doctor' }],
    config: [
      { key: 'Engine', value: 'Docker 27.4 · /var/run/docker.sock' },
      { key: 'Parallelism', value: '--max-parallel 5 · --max-queue 64' },
      { key: 'Default limits', value: '2 CPU · 2 GiB · 600 s · network none · read-only rootfs' },
      { key: 'Daemon socket', value: '~/.aheadloop/run/aheadloop.sock' },
    ],
  },
  { id: 'mcp', group: 'unavailable', name: 'MCP server', via: 'agent protocol', status: 'planned', description: 'Expose verification as MCP tools for agents without hooks.', install: [], config: [], availabilityNote: 'Not built. Hooks and the CLI cover Claude Code, Codex and other agents today.' },
  { id: 'github-actions', group: 'unavailable', name: 'GitHub Actions', via: 'CI', status: 'planned', description: 'Read CI history for a baseline, or dispatch checks to runners.', install: [], config: [], availabilityNote: 'Not built. No release date. The local gate is advisory and does not replace CI.' },
  { id: 'kubernetes', group: 'unavailable', name: 'Kubernetes', via: 'execution backend', status: 'unsupported', description: 'Run checks as pods in a cluster.', install: [], config: [], availabilityNote: 'Not supported. Distributed workers and multi-host scheduling are outside the current scope.' },
];

const ok = (name: string, detail: string, durationMs: number): ConnectionCheck => ({ name, ok: true, detail, durationMs });

/** Simulated `aheadloop doctor` outcomes. Nothing is actually run. */
export const CONNECTION_TESTS: Record<string, ConnectionCheck[]> = {
  'claude-code': [ok('Binary', 'claude 2.1.329', 140), ok('Hooks', '6 events · current binary path', 6), ok('Daemon', 'reachable · same version', 4), ok('Workspace', 'matches the approved policy', 31)],
  codex: [ok('Binary', 'codex 0.167.0-alpha.3.2', 210), ok('Hooks', '6 events · current binary path', 5), ok('Project trust', 'trusted · read from Codex config', 3), ok('Daemon', 'reachable · same version', 4)],
  generic: [ok('Daemon', 'reachable · same version', 4), ok('Session', '.aheadloop/session present', 1), ok('Instructions', 'block found in AGENTS.md', 2)],
  docker: [ok('Docker Engine', '27.4 · reachable', 35), ok('Run a container', 'read-only rootfs · network none', 1900), ok('Cleanup', 'no orphaned containers', 60)],
};
