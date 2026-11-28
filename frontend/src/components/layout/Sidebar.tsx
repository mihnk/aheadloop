import type { ReactNode } from 'react';
import { NavLink } from 'react-router';
import { Building2, ChartColumn, Check, LayoutGrid, Network, Plug, ScrollText, Server, Settings, Shield, SquareTerminal, type LucideIcon } from 'lucide-react';
import { useServicesContext } from '@/app/services';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { useResource } from '@/hooks/useResource';
import { cn } from '@/lib/utils';
import { SCENARIOS, type Scenario } from '@/services/mock/scenario';
import { Wordmark } from './Logo';

interface NavItem {
  to: string;
  label: string;
  icon: LucideIcon;
  badge?: 'sessions' | 'queue' | 'integrations';
  end?: boolean;
  liveOnly?: boolean; // shown by the live console only (no demo data)
}

const NAV: { group: string; items: NavItem[] }[] = [
  {
    group: 'Observe',
    items: [
      { to: '/', label: 'Overview', icon: LayoutGrid, end: true },
      { to: '/sessions', label: 'Agent Sessions', icon: SquareTerminal, badge: 'sessions' },
      { to: '/verifications', label: 'Verifications', icon: Check },
      { to: '/analytics', label: 'Analytics', icon: ChartColumn },
    ],
  },
  {
    group: 'Operate',
    items: [
      { to: '/execution', label: 'Execution', icon: Server, badge: 'queue' },
      { to: '/workers', label: 'Workers', icon: Network, liveOnly: true },
      { to: '/organization', label: 'Organization', icon: Building2, liveOnly: true },
      { to: '/policies', label: 'Policies', icon: Shield },
      { to: '/audit', label: 'Audit', icon: ScrollText, liveOnly: true },
    ],
  },
  {
    group: 'Configure',
    items: [
      { to: '/integrations', label: 'Integrations', icon: Plug, badge: 'integrations' },
      { to: '/settings', label: 'Settings', icon: Settings },
    ],
  },
];

function useBadges() {
  const r = useResource(
    async (s) => {
      const [sessions, exec, integrations] = await Promise.all([s.sessions.list(), s.execution.snapshot(), s.integrations.list()]);
      return {
        sessions: sessions.filter((x) => x.lifecycle === 'active').length,
        queue: exec.summary.queued,
        integrations: integrations.filter((i) => i.status === 'disconnected').length,
      };
    },
    ['badges'],
  );
  return r.status === 'success' ? r.data : null;
}

export type SidebarBadges = Partial<Record<NonNullable<NavItem['badge']>, number>>;

/** The navigation frame shared by the live and the demo console. */
export function SidebarFrame({
  badges,
  footer,
  alertBadge = 'integrations',
  live = false,
}: {
  badges: SidebarBadges | null;
  footer: ReactNode;
  alertBadge?: NavItem['badge'];
  live?: boolean;
}) {
  return (
    <aside className="flex shrink-0 flex-col border-line max-md:border-b md:sticky md:top-0 md:h-screen md:w-[216px] md:border-r">
      <div className="flex items-center gap-2 px-[18px] pb-2 pt-4 max-md:pb-3">
        <NavLink to="/" aria-label="Aheadloop home">
          <Wordmark />
        </NavLink>
      </div>
      <nav aria-label="Primary" className="flex gap-5 overflow-x-auto px-2.5 pt-3 max-md:pb-2 md:flex-col">
        {NAV.map((g) => (
          <div key={g.group} className="flex shrink-0 gap-px max-md:flex-row md:flex-col">
            <div className="px-2 pb-1.5 text-[11.5px] text-fg-3 max-md:hidden">{g.group}</div>
            {g.items.filter((it) => live || !it.liveOnly).map((it) => {
              const count = it.badge && badges ? badges[it.badge] : 0;
              return (
                <NavLink
                  key={it.to}
                  to={it.to}
                  end={it.end ?? false}
                  className={({ isActive }) => cn('flex h-7 items-center gap-2.5 whitespace-nowrap rounded-md px-2 text-fg-2 hover:bg-hover hover:text-fg', isActive && 'bg-hover text-fg')}
                >
                  <it.icon className="size-[15px]" strokeWidth={1.5} aria-hidden />
                  <span>{it.label}</span>
                  {count ? <span className={cn('ml-auto pl-2 text-[11.5px]', it.badge === alertBadge ? 'text-block' : 'text-fg-3')}>{count}</span> : null}
                </NavLink>
              );
            })}
          </div>
        ))}
      </nav>
      <div className="mt-auto flex flex-col gap-2 border-t border-line px-[18px] py-3 max-md:hidden">{footer}</div>
    </aside>
  );
}

export function Sidebar() {
  const badges = useBadges();
  const { scenario, setScenario } = useServicesContext();
  const healthy = scenario !== 'unreachable' && scenario !== 'error';

  return (
    <SidebarFrame
      badges={badges}
      footer={
        <>
          <label className="flex flex-col gap-1">
            <span className="text-[11px] text-fg-3">Demo scenario</span>
            <Select value={scenario} onValueChange={(v) => setScenario(v as Scenario)}>
              <SelectTrigger className="-mx-2 justify-between border-line-strong" aria-label="Demo scenario">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {SCENARIOS.map((s) => (
                  <SelectItem key={s.id} value={s.id}>
                    {s.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </label>
          <div className="flex items-center gap-2 text-xs text-fg-2">
            <span className={cn('size-1.5 rounded-full', healthy ? 'bg-ok' : 'bg-fail')} aria-hidden />
            acme-eng
            <span className="ml-auto font-mono text-[10.5px] text-block" title="All data is synthetic demonstration data">
              DEMO
            </span>
          </div>
        </>
      }
    />
  );
}
