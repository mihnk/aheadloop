import { useState } from 'react';
import { Link } from 'react-router';
import type { AgentProvider, AttentionItem, ComparedMetric, RepositoryId, TimeRange } from '@/domain';
import { DataState } from '@/components/data/DataState';
import { Key, ProviderSelect, RepositorySelect, Segmented } from '@/components/data/Filters';
import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { ProvenanceMark } from '@/components/data/Provenance';
import { EmptyState, LoadingRows, LoadingStrip } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { ActivityLanes } from '@/components/timeline/ActivityLanes';
import { useQueryState } from '@/hooks/useQueryState';
import { useNow } from '@/hooks/useNow';
import { useResource } from '@/hooks/useResource';
import { formatDuration, formatInt, formatPercent } from '@/logic/format';
import { cn, pct } from '@/lib/utils';

const RANGES = [
  { value: '24h', label: '24h' },
  { value: '7d', label: '7d' },
  { value: '30d', label: '30d' },
] as const satisfies readonly { value: TimeRange; label: string }[];

function was(m: ComparedMetric, fmt: (n: number) => string, suffix = ''): string {
  if (m.baseline === null) return m.baselineMissingReason ? 'no baseline yet' : '—';
  return `was ${fmt(m.baseline)}${suffix}`;
}

const ATTENTION_TONE: Record<AttentionItem['kind'], { label: string; cls: string }> = {
  blocked: { label: 'Blocked', cls: 'text-block' },
  failing: { label: 'Failing', cls: 'text-fail' },
  offline: { label: 'Offline', cls: 'text-fg-3' },
  failed: { label: 'Failed', cls: 'text-fail' },
};

export function OverviewPage() {
  const now = useNow();
  const [range, setRange] = useQueryState<TimeRange>('range', '7d', ['24h', '7d', '30d']);
  const [repository, setRepository] = useQueryState<RepositoryId | 'all'>('repo', 'all');
  const [provider, setProvider] = useQueryState<AgentProvider | 'all'>('agent', 'all');
  const [methodOpen, setMethodOpen] = useState(false);
  const overview = useResource((s) => s.overview.get({ repository, provider }), ['overview', repository, provider]);

  return (
    <>
      <PageHeader title="Overview">
        <Segmented label="Time range" options={RANGES} value={range} onChange={setRange} />
        <RepositorySelect value={repository} onChange={setRepository} />
        <ProviderSelect value={provider} onChange={setProvider} />
      </PageHeader>

      {range !== '7d' ? <div className="border-b border-line px-6 py-2 text-xs text-fg-3">The demo dataset covers the last 7 days only; showing 7-day values.</div> : null}
      {provider !== 'all' ? <div className="border-b border-line px-6 py-2 text-xs text-fg-3">The demo dataset does not split headline metrics by agent; they show the repository scope. Active sessions, activity and attention are filtered by agent.</div> : null}

      <DataState
        resource={overview}
        loading={
          <>
            <LoadingStrip cells={6} />
            <LoadingRows rows={7} label="Loading activity" />
          </>
        }
        isEmpty={(d) => d.metrics.activeSessions.value === 0 && d.lanes.length === 0 && d.attention.length === 0}
        empty={
          <EmptyState title="No agent sessions yet" action={<Link to="/welcome" className="text-fg underline underline-offset-4">Open setup</Link>}>
            Initialise a project, start the daemon and connect a coding agent. The first session appears here as soon as the agent asks for verification.
          </EmptyState>
        }
      >
        {(d) => {
          const m = d.metrics;
          const avoided = m.executionsAvoided.value ?? 0;
          const requested = m.executionsRequested.value ?? 0;
          const totalHours = d.blockedCauses.reduce((a, c) => a + c.agentHours, 0);
          const maxHours = Math.max(1, ...d.blockedCauses.map((c) => c.agentHours));
          return (
            <>
              <MetricStrip>
                <MetricCell label="Blocked time per task" value={formatDuration(m.blockedPerTaskSeconds.value)} sub={was(m.blockedPerTaskSeconds, formatDuration)} mark={<ProvenanceMark provenance={m.blockedPerTaskSeconds.provenance} />} />
                <MetricCell label="Verified tasks" value={m.verifiedTasksPerWeek.value ?? '—'} sub={was(m.verifiedTasksPerWeek, String, ' / week')} mark={<ProvenanceMark provenance={m.verifiedTasksPerWeek.provenance} />} />
                <MetricCell label="First feedback, p50" value={formatDuration(m.firstFeedbackP50Seconds.value)} sub={was(m.firstFeedbackP50Seconds, formatDuration)} />
                <MetricCell
                  label="Active sessions"
                  to="/sessions"
                  value={m.activeSessions.value ?? 0}
                  sub={
                    <>
                      {m.blockedSessions ? <span className="text-block">{m.blockedSessions} blocked</span> : '0 blocked'}
                      {m.offlineSessions ? ` · ${m.offlineSessions} offline` : ''}
                    </>
                  }
                />
                <MetricCell label="Executions avoided" value={requested ? formatPercent(avoided / requested) : '—'} sub={`${formatInt(m.avoidedBreakdown.shared)} shared · ${formatInt(m.avoidedBreakdown.superseded)} superseded`} />
                <MetricCell label="Gates on final snapshot" value={`${m.gatesOnFinalSnapshot.bound}/${m.gatesOnFinalSnapshot.total}`} sub={`${m.gateOverrides} overrides`} />
              </MetricStrip>

              <section aria-label="Live agent activity" className="border-b border-line pb-3.5">
                <SectionHeader title="Activity" meta="last 60 min">
                  <Key swatch="bg-dev" label="developing" />
                  <Key swatch="bg-block" label="blocked" />
                  <Key swatch="hatch-muted" label="offline" />
                  <Key swatch="bg-run h-[3px]" label="verifying" />
                </SectionHeader>
                {d.lanes.length ? <ActivityLanes lanes={d.lanes} now={now} /> : <p className="m-0 px-6 py-3 text-fg-3">No active sessions for these filters.</p>}
              </section>

              <div className="grid grid-cols-1 lg:grid-cols-2">
                <section aria-label="Blocked time by cause" className="border-line pb-4 lg:border-r">
                  <SectionHeader title="Blocked time by cause" meta={`${totalHours.toFixed(1)} agent-hours · 7 days · all repositories`} />
                  <div className="flex flex-col gap-3 px-6 pt-1">
                    {d.blockedCauses.map((c) => (
                      <div key={c.cause} className="grid grid-cols-[160px_minmax(0,1fr)_40px] items-center gap-3.5">
                        <span className="text-fg-2">{c.cause}</span>
                        <span className="block h-1.5">
                          <span className="block h-full rounded-[1px] bg-fg-3" style={{ width: pct(c.agentHours, maxHours) }} />
                        </span>
                        <span className="text-right font-mono text-xs">{Math.round((c.agentHours / totalHours) * 100)}%</span>
                      </div>
                    ))}
                  </div>
                  <p className="m-0 flex flex-wrap gap-1.5 px-6 pt-4 text-xs text-fg-3">
                    Biggest lever: integration queue on payments-api.
                    <Link to="/execution" className="text-fg hover:underline">
                      Execution →
                    </Link>
                  </p>
                </section>

                <section aria-label="Needs attention" className="pb-2">
                  <SectionHeader title="Needs attention">
                    <Link to="/sessions" className="text-xs text-fg-3 hover:text-fg">
                      All sessions
                    </Link>
                  </SectionHeader>
                  {d.attention.length === 0 ? <p className="m-0 border-t border-line px-6 py-3 text-fg-3">Nothing blocked or failing.</p> : null}
                  <ul className="m-0 list-none p-0">
                    {d.attention.map((a) => (
                      <li key={a.sessionId}>
                        <Link to={`/sessions/${a.sessionId}`} className="grid h-[38px] grid-cols-[84px_92px_minmax(0,1fr)_56px] items-center gap-3 border-t border-line px-6 hover:bg-hover">
                          <span className={cn('text-[13px]', ATTENTION_TONE[a.kind].cls)}>{ATTENTION_TONE[a.kind].label}</span>
                          <span className="font-mono text-xs">{a.sessionId}</span>
                          <span className="truncate text-fg-2" title={a.summary}>
                            {a.summary}
                          </span>
                          <span className="text-right font-mono text-xs text-fg-3">{a.since}</span>
                        </Link>
                      </li>
                    ))}
                  </ul>
                </section>
              </div>

              <footer className="mt-auto border-t border-line px-6 py-2.5 text-xs text-fg-3">
                <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
                  <span>{repository === 'acme/mobile-sdk' ? 'No comparison yet — baseline needs 14 days (2 collected)' : 'Compared with the 14 days before adoption (Oct 28 – Nov 10)'}</span>
                  <button type="button" className="hover:text-fg" aria-expanded={methodOpen} onClick={() => setMethodOpen((o) => !o)}>
                    How these are measured
                  </button>
                </div>
                {methodOpen ? (
                  <div className="grid max-w-5xl grid-cols-1 gap-x-6 gap-y-2 pt-2.5 text-fg-2 md:grid-cols-3">
                    <span>Baseline: the 14 days before adoption. How it is collected is still open (Q3); no CI history is imported.</span>
                    <span>Blocked time is agent wall-clock while it explicitly waits on verification — not human working hours.</span>
                    <span>Executions avoided counts runs shared in flight and superseded requests. Finished results are never reused to skip a run. Every value on this page is demo data.</span>
                  </div>
                ) : null}
              </footer>
            </>
          );
        }}
      </DataState>
    </>
  );
}
