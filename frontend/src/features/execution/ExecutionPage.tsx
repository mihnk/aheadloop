import { useState } from 'react';
import { Link } from 'react-router';
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import { QUEUE_BASIS_LABEL, type QueueBasis, type SchedulerDecisionKind } from '@/domain';
import { DataState } from '@/components/data/DataState';
import { Key, Segmented } from '@/components/data/Filters';
import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { EmptyState, LoadingRows, LoadingStrip } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useNow } from '@/hooks/useNow';
import { useResource } from '@/hooks/useResource';
import { formatClock, formatDuration, formatInt, secondsBetween } from '@/logic/format';
import { cn, pct } from '@/lib/utils';

const BASIS_CLASS: Record<QueueBasis, string> = {
  aged: 'text-fg',
  blocked: 'text-block',
  'fair-share': 'text-fg-2',
  dependency: 'text-fg-3',
};

const DECISION_FILTERS: { value: SchedulerDecisionKind | 'all'; label: string }[] = [
  { value: 'all', label: 'All' },
  { value: 'preferred', label: 'Preferred' },
  { value: 'shared', label: 'Shared' },
  { value: 'superseded', label: 'Superseded' },
  { value: 'aged', label: 'Aged' },
  { value: 'interrupted', label: 'Interrupted' },
];

/**
 * Execution (standalone): Docker on this machine, a global and per-project
 * parallelism limit, and the agent-aware queue. No remote runners.
 */
export function ExecutionPage() {
  const now = useNow();
  const exec = useResource((s) => s.execution.snapshot(), ['execution']);
  const [kind, setKind] = useState<SchedulerDecisionKind | 'all'>('all');
  const [openDecision, setOpenDecision] = useState<string | null>(null);

  return (
    <>
      <PageHeader title="Execution" meta={<span className="text-xs text-fg-3">Docker on this machine · {formatClock(now.toISOString())}</span>} />
      <DataState
        resource={exec}
        loading={
          <>
            <LoadingStrip cells={6} />
            <LoadingRows rows={4} label="Loading execution" />
          </>
        }
        isEmpty={(d) => d.projects.length === 0}
        empty={
          <EmptyState title="Nothing to run yet" action={<Link to="/welcome/project" className="underline underline-offset-4">Initialise a project</Link>}>
            Checks run as Docker containers on this machine once a project has an <span className="font-mono">aheadloop.json</span> and an agent asks for verification.
          </EmptyState>
        }
      >
        {(d) => {
          const s = d.summary;
          const decisions = d.decisions.filter((x) => kind === 'all' || x.kind === kind);
          const totalMinutes = d.containerMinutes.reduce((a, h) => a + h.used + h.wasted, 0);
          const wastedMinutes = d.containerMinutes.reduce((a, h) => a + h.wasted, 0);
          return (
            <>
              <MetricStrip>
                <MetricCell label="Running" value={`${s.running} / ${s.maxParallel}`} sub="containers · machine limit" />
                <MetricCell label="Queued" value={s.queued} sub={`of ${d.executor.maxQueue} queue slots`} />
                <MetricCell label="Agents waiting" value={s.waitingAgents} sub={s.waitingAgents ? <span className="text-block">on queued or running checks</span> : 'none'} />
                <MetricCell label="Queue p50" value={formatDuration(s.queueP50)} sub={`p90 ${formatDuration(s.queueP90)}`} />
                <MetricCell label="Shared in flight" value={s.sharedToday} sub="today · identical input identity" />
                <MetricCell label="Superseded" value={s.supersededToday} sub={`${formatDuration(s.supersededSavedSeconds)} container time · today`} />
              </MetricStrip>

              <section aria-label="Executor and project limits" className="border-b border-line">
                <SectionHeader title="Executor" meta={`Docker Engine ${d.executor.engineVersion} · ${d.executor.reachable ? 'reachable' : 'unreachable'} · this machine`} />
                <Table className="min-w-[720px]">
                  <TableHeader>
                    <TableRow>
                      <TableHead>Project</TableHead>
                      <TableHead>Usage of concurrency.max_parallel</TableHead>
                      <TableHead className="text-right">Running</TableHead>
                      <TableHead className="text-right">Queued</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {d.projects.map((p) => (
                      <TableRow key={p.project}>
                        <TableCell className="font-mono text-xs">{p.project}</TableCell>
                        <TableCell>
                          <span className="flex h-1 w-[220px] overflow-hidden rounded-full bg-line" role="img" aria-label={`${p.running} of ${p.maxParallel} running`}>
                            <span className="bg-fg" style={{ width: pct(p.running, p.maxParallel) }} />
                          </span>
                        </TableCell>
                        <TableCell className="text-right font-mono text-xs">
                          {p.running}/{p.maxParallel}
                        </TableCell>
                        <TableCell className="text-right font-mono text-xs">{p.queued}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
                <p className="m-0 px-6 py-3 text-xs text-fg-3">
                  The machine-wide limit ({d.executor.maxParallel}) is reached, so projects below their own limit still queue. Remote runners and distributed workers are not part of this local demo view.
                </p>
              </section>

              <div className="flex flex-wrap items-stretch border-b border-line">
                <section aria-label="Queue" className="min-w-0 flex-[999_1_620px]">
                  <SectionHeader title="Queue" meta="in scheduling order: aged first, then work an agent waits on, then fair share" />
                  {d.queue.length === 0 ? <p className="m-0 border-t border-line px-6 py-3 text-fg-3">Nothing queued.</p> : null}
                  <Table className="min-w-[720px]">
                    <TableHeader>
                      <TableRow>
                        <TableHead>#</TableHead>
                        <TableHead>Check</TableHead>
                        <TableHead>Session</TableHead>
                        <TableHead>Basis</TableHead>
                        <TableHead>Reason</TableHead>
                        <TableHead className="text-right">Waiting</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {d.queue.map((q, i) => (
                        <TableRow key={q.runId}>
                          <TableCell className="font-mono text-xs text-fg-3">{q.basis === 'dependency' ? '—' : i + 1}</TableCell>
                          <TableCell className="font-mono text-xs">{q.check}</TableCell>
                          <TableCell>
                            <Link to={`/sessions/${q.sessionId}`} className="font-mono text-xs text-fg-2 hover:underline">
                              {q.sessionId}
                            </Link>
                          </TableCell>
                          <TableCell className={cn('whitespace-nowrap', BASIS_CLASS[q.basis])}>
                            {QUEUE_BASIS_LABEL[q.basis]}
                            {q.agentWaiting && q.basis !== 'blocked' ? <span className="ml-1.5 text-block">· agent waiting</span> : null}
                          </TableCell>
                          <TableCell className="whitespace-normal text-fg-2">{q.reason}</TableCell>
                          <TableCell className="text-right font-mono text-xs">{formatDuration(secondsBetween(q.queuedAt, now))}</TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                </section>
                <section aria-label="Running now" className="min-w-0 flex-[1_1_380px] border-line max-lg:border-t lg:border-l">
                  <SectionHeader title="Running" meta={`${d.active.length} containers`} />
                  <ul className="m-0 list-none p-0">
                    {d.active.map((a) => (
                      <li key={a.runId} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2.5 gap-y-1.5 border-t border-line px-6 py-2">
                        <span className="flex min-w-0 items-baseline gap-2">
                          <span className="shrink-0 whitespace-nowrap font-mono text-xs">{a.check}</span>
                          <span className="truncate text-xs text-fg-3">{a.consumers.join(' + ')}</span>
                        </span>
                        <span className="whitespace-nowrap text-right font-mono text-xs text-fg-3">
                          {formatDuration(a.elapsed)} / {formatDuration(a.expected)}
                        </span>
                        <span className="col-span-2 block h-1 overflow-hidden rounded-full bg-line">
                          <span className="block h-full bg-run" style={{ width: pct(a.elapsed, a.expected) }} />
                        </span>
                        {a.consumers.length > 1 || a.agentWaiting ? (
                          <span className="col-span-2 text-xs text-fg-3">
                            {a.consumers.length > 1 ? `shared in flight · ${a.consumers.length} requests` : ''}
                            {a.consumers.length > 1 && a.agentWaiting ? ' · ' : ''}
                            {a.agentWaiting ? <span className="text-block">agent waiting</span> : null}
                          </span>
                        ) : null}
                      </li>
                    ))}
                  </ul>
                </section>
              </div>

              <div className="flex flex-wrap items-stretch">
                <section aria-label="Scheduler decisions" className="min-w-0 flex-[999_1_620px]">
                  <SectionHeader title="Scheduler decisions">
                    <Segmented label="Decision type" options={DECISION_FILTERS} value={kind} onChange={setKind} />
                  </SectionHeader>
                  {decisions.length === 0 ? <p className="m-0 border-t border-line px-6 py-3 text-fg-3">No decisions of this type today.</p> : null}
                  <ul className="m-0 list-none p-0">
                    {decisions.map((x) => {
                      const id = x.at + x.subject;
                      const open = openDecision === id;
                      return (
                        <li key={id} className="border-t border-line">
                          <button type="button" aria-expanded={open} onClick={() => setOpenDecision(open ? null : id)} className="grid h-[38px] w-full grid-cols-[56px_96px_minmax(0,1fr)_130px] items-center gap-3 px-6 text-left hover:bg-hover">
                            <span className="font-mono text-xs text-fg-3">{formatClock(x.at)}</span>
                            <span className="capitalize text-fg-2">{x.kind}</span>
                            <span className="truncate font-mono text-xs">{x.subject}</span>
                            <span className="whitespace-nowrap text-right font-mono text-xs text-fg-3">{x.impact}</span>
                          </button>
                          {open ? <p className="m-0 max-w-3xl pb-3 pl-[192px] pr-6 text-fg-2">{x.explanation}</p> : null}
                        </li>
                      );
                    })}
                  </ul>
                </section>

                <section aria-label="Container minutes by outcome" className="min-w-0 flex-[1_1_380px] border-line pb-4 max-lg:border-t lg:border-l">
                  <SectionHeader title="Container-minutes today" meta={`${formatInt(totalMinutes)} · ${((wastedMinutes / Math.max(1, totalMinutes)) * 100).toFixed(1)}% obsolete before use`} />
                  <div className="h-[180px] px-4" role="img" aria-label="Container-minutes per hour today, split into used and obsolete">
                    <ResponsiveContainer width="100%" height="100%">
                      <BarChart data={d.containerMinutes} margin={{ top: 4, right: 8, bottom: 0, left: -18 }}>
                        <CartesianGrid vertical={false} stroke="var(--line)" />
                        <XAxis dataKey="hour" tickLine={false} axisLine={{ stroke: 'var(--line-strong)' }} tick={{ fill: 'var(--fg-3)', fontSize: 11 }} />
                        <YAxis tickLine={false} axisLine={false} tick={{ fill: 'var(--fg-3)', fontSize: 11 }} domain={[0, d.executor.maxParallel * 60]} />
                        <Tooltip cursor={{ fill: 'var(--hover)' }} contentStyle={{ background: 'var(--canvas)', border: '1px solid var(--line-strong)', borderRadius: 4, fontSize: 12 }} labelFormatter={(h) => `${String(h)}:00`} />
                        <Bar dataKey="used" name="result used" stackId="m" fill="var(--fg-2)" isAnimationActive={false} />
                        <Bar dataKey="wasted" name="obsolete before use" stackId="m" fill="var(--fail)" fillOpacity={0.55} isAnimationActive={false} />
                      </BarChart>
                    </ResponsiveContainer>
                  </div>
                  <div className="flex flex-wrap gap-4 px-6 pt-2">
                    <Key swatch="bg-fg-2" label="result used" />
                    <Key swatch="bg-fail opacity-55" label="obsolete before use" />
                    <span className="text-xs text-fg-3">ceiling {d.executor.maxParallel * 60}/h</span>
                  </div>
                </section>
              </div>
            </>
          );
        }}
      </DataState>
    </>
  );
}
