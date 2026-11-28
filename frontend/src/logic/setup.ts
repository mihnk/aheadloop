import type { AgentSetup, MachineStatus, ProjectConfig, Repository } from '@/domain';

export type SetupItemState = 'ready' | 'attention' | 'missing' | 'collecting';

export interface SetupItem {
  id: string;
  label: string;
  mono?: boolean;
  detail: string;
  command?: string;
  state: SetupItemState;
  progress?: number;
  link?: { label: string; to: string };
}

export interface SetupGroup {
  title: string;
  subtitle: string;
  items: SetupItem[];
}

/** Build the Settings › Setup checklist from what the console can observe. */
export function buildChecklist(machine: MachineStatus, projects: ProjectConfig[], agents: AgentSetup[], repositories: Repository[]): SetupGroup[] {
  const d = machine.daemon;
  const machineItems: SetupItem[] = [
    { id: 'docker', label: 'Docker Engine', detail: machine.docker.found ? `${machine.docker.version} · ${machine.docker.detail}` : 'Not found. Install Docker Engine or Docker Desktop and start it.', state: machine.docker.found ? 'ready' : 'missing' },
    { id: 'cli', label: 'aheadloop CLI', detail: machine.cli.found ? `v${machine.cli.version} · ${machine.cli.detail}` : 'Not found on PATH.', command: machine.cli.found ? undefined : 'make install', state: machine.cli.found ? 'ready' : 'missing' },
    d.running
      ? { id: 'daemon', label: 'Daemon', detail: `running · ${d.home}`, state: 'ready', link: { label: 'Daemon →', to: '/settings/daemon' } }
      : { id: 'daemon', label: 'Daemon', detail: 'Not running.', command: 'aheadloop daemon start', state: 'missing' },
  ];

  const projectItems: SetupItem[] = projects.length
    ? projects.map((p) => {
        const required = p.checks.filter((c) => c.required).length;
        if (p.drift) {
          return { id: `p-${p.id}`, label: p.id, mono: true, detail: `aheadloop.json changed on disk; ${p.drift.pinnedSessions.length} sessions still use the previous version. Re-pin from each session:`, command: 'aheadloop session update-config', state: 'attention', link: { label: 'Review →', to: `/settings/project/${p.id}` } };
        }
        if (p.status === 'invalid') return { id: `p-${p.id}`, label: p.id, mono: true, detail: 'aheadloop.json is invalid; nothing runs until it is fixed.', state: 'missing', link: { label: 'Review →', to: `/settings/project/${p.id}` } };
        return { id: `p-${p.id}`, label: p.id, mono: true, detail: [`valid · ${required} required checks`, ...p.warnings.map((w) => w.split('.')[0]?.toLowerCase() ?? w)].join(' · '), state: 'ready', link: { label: 'Configure →', to: `/settings/project/${p.id}` } };
      })
    : [{ id: 'p-none', label: 'No project yet', detail: 'Initialise the repository your agents work in.', command: 'aheadloop init', state: 'missing' }];

  const agentItems: SetupItem[] = agents.length
    ? agents.map((a): SetupItem => {
        const base = { id: `a-${a.agent}`, label: a.agent, mono: true };
        const count = `${a.sessions7d} session${a.sessions7d === 1 ? '' : 's'}`;
        if (a.kind === 'script') return { ...base, detail: `${count} · script using the CLI directly`, state: 'ready' };
        if (a.via === 'hooks') return { ...base, detail: `${count} · hooks in ${a.hooksFile ?? 'the project'}`, state: 'ready' };
        if (a.instructionsFile) return { ...base, detail: `${count} · instructions found in ${a.instructionsFile}`, state: 'ready' };
        return { ...base, detail: `${count} · no verification instructions found`, command: 'aheadloop integration install generic', state: 'attention', link: { label: 'Add instructions →', to: '/welcome/agent' } };
      })
    : [{ id: 'a-none', label: 'No agent yet', detail: 'Install the hooks for your agent, or start a session from its shell.', command: 'aheadloop integration install claude-code', state: 'missing' }];

  const baselineItems: SetupItem[] = repositories.map((r) => {
    const ready = r.baselineDays >= r.baselineRequiredDays;
    return { id: `b-${r.id}`, label: r.name, mono: true, detail: `${r.baselineDays} of ${r.baselineRequiredDays} days${ready ? '' : ' · comparisons hidden until ready'}`, state: ready ? 'ready' : 'collecting', progress: Math.min(1, r.baselineDays / r.baselineRequiredDays) };
  });

  return [
    { title: 'Machine', subtitle: 'required', items: machineItems },
    { title: 'Projects', subtitle: 'aheadloop.json per repository', items: projectItems },
    { title: 'Agents', subtitle: 'seen in the last 7 days', items: agentItems },
    ...(baselineItems.length ? [{ title: 'Baseline', subtitle: 'needed before savings are shown', items: baselineItems }] : []),
  ];
}

export function checklistSummary(groups: SetupGroup[]): { ready: number; total: number } {
  const items = groups.flatMap((g) => g.items);
  return { ready: items.filter((i) => i.state === 'ready').length, total: items.length };
}
