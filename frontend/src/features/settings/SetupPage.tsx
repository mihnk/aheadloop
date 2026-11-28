import { Link } from 'react-router';
import { DataState } from '@/components/data/DataState';
import { LoadingRows } from '@/components/data/States';
import { SectionHeader } from '@/components/layout/PageHeader';
import { Button } from '@/components/ui/button';
import { useResource } from '@/hooks/useResource';
import { buildChecklist, checklistSummary, type SetupItemState } from '@/logic/setup';
import { cn, pct } from '@/lib/utils';

const STATE: Record<SetupItemState, { label: string; dot: string; text: string }> = {
  ready: { label: 'ready', dot: 'bg-ok', text: 'text-fg-2' },
  attention: { label: 'needs attention', dot: 'bg-block', text: 'text-block' },
  missing: { label: 'missing', dot: 'bg-fail', text: 'text-fail' },
  collecting: { label: 'collecting', dot: 'shadow-[inset_0_0_0_1.5px_var(--line-strong)]', text: 'text-fg-3' },
};

/** Settings › Setup: a living checklist derived from what the daemon reports. */
export function SetupPage() {
  const data = useResource(
    async (s) => {
      const [machine, projects, agents, repositories] = await Promise.all([s.local.machine(), s.local.projects(), s.local.agents(), s.workspace.repositories()]);
      return buildChecklist(machine, projects, agents, repositories);
    },
    ['setup-checklist'],
  );

  return (
    <DataState resource={data} loading={<LoadingRows rows={8} label="Loading setup" />}>
      {(groups) => {
        const { ready, total } = checklistSummary(groups);
        return (
          <div className="pb-7">
            <div className="flex flex-wrap items-baseline gap-x-4 gap-y-2 px-6 pb-2 pt-5">
              <h2 className="m-0 text-lg font-semibold">Setup</h2>
              <span className="text-xs text-fg-3">
                {ready} of {total} items ready · this machine
              </span>
              <Button asChild className="ml-auto">
                <Link to="/welcome">Run setup again</Link>
              </Button>
            </div>
            {groups.map((g) => (
              <section key={g.title} aria-label={g.title} className="pt-3.5">
                <SectionHeader title={g.title} meta={g.subtitle} />
                <ul className="m-0 list-none p-0">
                  {g.items.map((i) => (
                    <li key={i.id} className="grid min-h-[42px] grid-cols-[220px_minmax(0,1fr)_150px_120px] items-center gap-4 border-t border-line px-6 py-1.5 max-md:grid-cols-1 max-md:gap-1">
                      <span className={i.mono ? 'font-mono text-xs' : ''}>{i.label}</span>
                      <span className="min-w-0 text-fg-2">
                        {i.detail}
                        {i.command ? <span className="block pt-0.5 font-mono text-xs text-fg">{i.command}</span> : null}
                      </span>
                      <span className="flex items-center gap-2">
                        {i.progress !== undefined ? (
                          <span className="block h-1 w-20 overflow-hidden rounded-full bg-line">
                            <span className="block h-full bg-fg-2" style={{ width: pct(i.progress, 1) }} />
                          </span>
                        ) : null}
                        <span className={cn('inline-flex items-center gap-1.5', STATE[i.state].text)}>
                          <span aria-hidden className={cn('size-1.5 rounded-full', STATE[i.state].dot)} />
                          {STATE[i.state].label}
                        </span>
                      </span>
                      <span className="text-right">
                        {i.link ? (
                          <Link to={i.link.to} className="text-xs text-fg-3 hover:text-fg">
                            {i.link.label}
                          </Link>
                        ) : null}
                      </span>
                    </li>
                  ))}
                </ul>
              </section>
            ))}
            <p className="m-0 px-6 pt-5 text-xs text-fg-3">Checks run in Docker on this machine. Claude Code and Codex connect through project hooks; any other agent uses the CLI. Remote execution backends and an MCP server are not available.</p>
          </div>
        );
      }}
    </DataState>
  );
}
