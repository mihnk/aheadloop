import { Link } from 'react-router';
import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { ProvenanceMark } from '@/components/data/Provenance';
import { LoadingStrip } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { cn } from '@/lib/utils';
import type { Analytics, SchedulerView, SessionItem, SystemView } from '../contract';
import { DaemonDown, EmptyState, Id, LiveView, When } from '../components';
import { useLiveContext } from '../context';
import { attention, eventDetail, eventLabel, formatMs, measured } from '../logic';
import { useLive } from '../useLive';

const ATTENTION: Record<string, { label: string; cls: string }> = {
  blocked: { label: 'Blocked', cls: 'text-block' },
  failing: { label: 'Failing', cls: 'text-fail' },
  'unverified-end': { label: 'Unverified', cls: 'text-fg-2' },
};

export function OverviewPage() {
  const system = useLive<SystemView>('/api/v1/system');
  const sessions = useLive<SessionItem[]>('/api/v1/sessions?limit=200');
  const sched = useLive<SchedulerView>('/api/v1/scheduler');
  const an = useLive<Analytics>('/api/v1/analytics');
  const { events } = useLiveContext();
  const recent = [...events].reverse().slice(0, 15);

  return (
    <>
      <PageHeader title="Overview" meta={system.data ? <span className="text-xs text-fg-3">daemon {system.data.daemon.status?.version ?? '—'} · UI {system.data.ui.version}</span> : null} />
      {system.data && system.data.daemon.state !== 'running' ? <DaemonDown {...(system.data.daemon.error ? { detail: system.data.daemon.error } : {})} /> : null}
      <LiveView r={an} loading={<LoadingStrip cells={6} />}>
        {(a) => {
          const ff = measured(a.time_to_first_feedback, 'p50_ms', 'request with a required verdict');
          const q = measured(a.queue_latency, 'p50_ms', 'started execution');
          const active = sessions.data?.filter((s) => s.session.state === 'active') ?? [];
          const blocked = active.filter((s) => s.blocked_now).length;
          return (
            <MetricStrip>
              <MetricCell label="Active sessions" to="/sessions" value={sessions.data ? active.length : '—'} sub={blocked ? <span className="text-block">{blocked} blocked now</span> : '0 blocked now'} />
              <MetricCell label="Executions now" to="/execution" value={sched.data ? `${sched.data.running}/${sched.data.max_parallel}` : '—'} sub={sched.data ? `${sched.data.queued} queued` : 'scheduler unavailable'} />
              <MetricCell
                label="First feedback, p50"
                value={ff.kind === 'measured' ? formatMs(ff.ms) : '—'}
                sub={ff.kind === 'measured' ? `${ff.count} requests` : 'not measured yet'}
                mark={ff.kind === 'unavailable' ? <ProvenanceMark provenance={{ kind: 'unavailable', reason: ff.reason }} /> : undefined}
              />
              <MetricCell
                label="Queue wait, p50"
                value={q.kind === 'measured' ? formatMs(q.ms) : '—'}
                sub={q.kind === 'measured' ? `${q.count} executions` : 'not measured yet'}
                mark={q.kind === 'unavailable' ? <ProvenanceMark provenance={{ kind: 'unavailable', reason: q.reason }} /> : undefined}
              />
              <MetricCell label="Requests" to="/verifications" value={a.requests.total} sub={`${a.requests.by_result.failed ?? 0} failed · ${a.requests.superseded} superseded`} />
              <MetricCell label="Shared in flight" value={a.executions.deduplicated} sub="check results from an execution already running" />
            </MetricStrip>
          );
        }}
      </LiveView>

      <div className="grid grid-cols-1 lg:grid-cols-2">
        <section aria-label="Needs attention" className="border-line pb-2 lg:border-r">
          <SectionHeader title="Needs attention">
            <Link to="/sessions" className="text-xs text-fg-3 hover:text-fg">
              All sessions
            </Link>
          </SectionHeader>
          <LiveView
            r={sessions}
            isEmpty={(d) => d.length === 0}
            empty={
              <EmptyState title="No sessions yet" action={<Link to="/settings/setup" className="text-fg underline underline-offset-4">Setup</Link>}>
                Install an agent integration (`aheadloop integration install claude-code`) and start the agent in the project, or run `aheadloop session start` and `aheadloop verify`.
              </EmptyState>
            }
          >
            {(d) => {
              const items = attention(d);
              if (items.length === 0) return <p className="m-0 border-t border-line px-6 py-3 text-fg-3">Nothing blocked, failing or finished unverified.</p>;
              return (
                <ul className="m-0 list-none p-0">
                  {items.slice(0, 12).map((a) => (
                    <li key={a.session}>
                      <Link to={`/sessions/${a.session}`} className="grid h-[38px] grid-cols-[84px_190px_minmax(0,1fr)_72px] items-center gap-3 border-t border-line px-6 hover:bg-hover">
                        <span className={cn('text-[13px]', ATTENTION[a.kind]?.cls)}>{ATTENTION[a.kind]?.label}</span>
                        <span className="truncate font-mono text-xs">{a.session}</span>
                        <span className="truncate text-fg-2" title={a.summary}>
                          {a.summary}
                        </span>
                        <span className="text-right text-xs">
                          <When at={a.since} />
                        </span>
                      </Link>
                    </li>
                  ))}
                </ul>
              );
            }}
          </LiveView>
        </section>

        <section aria-label="Recent activity" className="pb-2">
          <SectionHeader title="Live activity" meta="events received since this page opened" />
          {recent.length === 0 ? (
            <p className="m-0 border-t border-line px-6 py-3 text-fg-3">No events yet. Activity appears here as it happens (verification, gates, completion boundaries).</p>
          ) : (
            <ul className="m-0 list-none p-0">
              {recent.map((e) => (
                <li key={e.seq} className="grid min-h-[34px] grid-cols-[64px_170px_minmax(0,1fr)] items-center gap-3 border-t border-line px-6 text-[13px]">
                  <span className="text-xs">
                    <When at={e.time} />
                  </span>
                  <span className="truncate text-fg-2">{eventLabel(e)}</span>
                  <span className="truncate text-fg-3">
                    {e.session ? <Id id={e.session} to={`/sessions/${e.session}`} /> : null} {eventDetail(e)}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
      <footer className="mt-auto border-t border-line px-6 py-2.5 text-xs text-fg-3">
        Values are measured from records the daemon retains ({an.data ? `${an.data.retention_days} days` : 'retention window'}). Unknown values show “—” and are never counted as zero.{' '}
        <Link to="/analytics" className="text-fg hover:underline">
          Analytics →
        </Link>
      </footer>
    </>
  );
}
