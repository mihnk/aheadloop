import { Link } from 'react-router';
import type { ActivityLane, AgentSegmentKind } from '@/domain';
import { formatDuration } from '@/logic/format';
import { asPercent, timeScale } from '@/logic/timeline';
import { cn } from '@/lib/utils';

const SEG: Record<AgentSegmentKind, { cls: string; label: string }> = {
  developing: { cls: 'bg-dev', label: 'Developing' },
  blocked: { cls: 'bg-block', label: 'Blocked on verification' },
  idle: { cls: 'bg-line-strong', label: 'Idle' },
  offline: { cls: 'hatch-muted', label: 'Offline' },
};

/**
 * Agent state (top bar) and verification activity (thin bar) drawn as two
 * parallel lanes — they are independent, not mutually exclusive states.
 */
export function ActivityLanes({ lanes, now, windowMinutes = 60 }: { lanes: ActivityLane[]; now: Date; windowMinutes?: number }) {
  const start = new Date(now.getTime() - windowMinutes * 60_000);
  const scale = timeScale(start, now);
  const tickCount = 7;
  const ticks = Array.from({ length: tickCount }, (_, i) => ({ x: i / (tickCount - 1), label: i === tickCount - 1 ? 'now' : `−${Math.round(windowMinutes - (i * windowMinutes) / (tickCount - 1))}m` }));
  const sorted = [...lanes].sort((a, b) => b.blockedNow - a.blockedNow || Number(b.offline) - Number(a.offline));

  return (
    <div className="overflow-x-auto px-6">
      <div className="min-w-[720px]" role="list" aria-label="Active sessions over the last hour">
        {sorted.map((lane) => (
          <Link key={lane.sessionId} to={`/sessions/${lane.sessionId}`} role="listitem" className="grid h-[34px] grid-cols-[200px_minmax(0,1fr)_72px] items-center gap-4 rounded-sm hover:bg-hover">
            <span className="flex min-w-0 items-baseline gap-2">
              <span className="font-mono text-xs">{lane.sessionId}</span>
              <span className="truncate text-xs text-fg-3">{lane.repository.split('/')[1]}</span>
            </span>
            <span className="relative block h-4" aria-hidden>
              {lane.agent
                .filter((s) => Date.parse(s.to) > scale.start)
                .map((s, i) => (
                  <span key={i} title={SEG[s.kind].label} className={cn('absolute top-0 h-2 rounded-[1px]', SEG[s.kind].cls)} style={{ left: asPercent(scale.x(s.from)), width: asPercent(scale.w(s.from, s.to)) }} />
                ))}
              {lane.verifying
                .filter((v) => Date.parse(v.to) > scale.start)
                .map((v, i) => (
                  <span key={`v${i}`} className="absolute top-[11px] h-[3px] rounded-[1px] bg-run opacity-80" style={{ left: asPercent(scale.x(v.from)), width: asPercent(scale.w(v.from, v.to)) }} />
                ))}
            </span>
            <span className={cn('text-right font-mono text-xs', lane.blockedNow ? 'text-block' : 'text-fg-3')}>{lane.blockedNow ? formatDuration(lane.blockedNow) : lane.offline ? 'offline' : ''}</span>
          </Link>
        ))}
        <div className="grid h-5 grid-cols-[200px_minmax(0,1fr)_72px] items-end gap-4" aria-hidden>
          <span />
          <span className="relative block h-3.5">
            {ticks.map((t) => (
              <span key={t.label} className="absolute -translate-x-1/2 font-mono text-[10.5px] text-fg-3" style={{ left: asPercent(t.x) }}>
                {t.label}
              </span>
            ))}
          </span>
          <span />
        </div>
      </div>
    </div>
  );
}
