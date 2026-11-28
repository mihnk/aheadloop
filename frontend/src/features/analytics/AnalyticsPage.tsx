import { Link } from 'react-router';
import { Bar, BarChart, CartesianGrid, Cell, Line, LineChart, ReferenceArea, ReferenceLine, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import type { AnalyticsReport, TrendSeries } from '@/domain';
import { DataState } from '@/components/data/DataState';
import { ProvenanceLegend, ProvenanceMark } from '@/components/data/Provenance';
import { EmptyState, LoadingRows } from '@/components/data/States';
import { PageHeader } from '@/components/layout/PageHeader';
import { Button } from '@/components/ui/button';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { useQueryState } from '@/hooks/useQueryState';
import { useResource } from '@/hooks/useResource';
import { formatDuration, formatPercent } from '@/logic/format';

const VIEWS = ['trends', 'compare', 'repositories', 'agents'] as const;
type View = (typeof VIEWS)[number];

function fmt(unit: TrendSeries['unit'], v: number): string {
  switch (unit) {
    case 'seconds':
      return formatDuration(v);
    case 'percent':
      return `${v.toFixed(1)}%`;
    case 'minutes':
      return v.toFixed(1);
    case 'count':
      return String(Math.round(v));
  }
}

const AXIS = { tickLine: false, tick: { fill: 'var(--fg-3)', fontSize: 11 } } as const;
const TOOLTIP = { contentStyle: { background: 'var(--canvas)', border: '1px solid var(--line-strong)', borderRadius: 4, fontSize: 12 }, labelStyle: { color: 'var(--fg-3)' } } as const;

function TrendCard({ series, adoptionIndex }: { series: TrendSeries; adoptionIndex: number }) {
  const pts = series.points;
  const before = pts.slice(Math.max(0, adoptionIndex - 2), adoptionIndex);
  const baseline = before.length ? before.reduce((a, p) => a + p.value, 0) / before.length : null;
  const last = pts[pts.length - 1]?.value ?? null;
  const firstAfter = pts[adoptionIndex]?.week;
  const lastBefore = pts[adoptionIndex - 1]?.week;
  const firstWeek = pts[0]?.week;
  const label = `${series.label}: ${pts.map((p) => `${p.week} ${fmt(series.unit, p.value)}`).join(', ')}`;

  return (
    <figure className="m-0 flex flex-col gap-2 border-b border-r border-line px-6 pb-3.5 pt-4">
      <figcaption className="flex flex-col gap-1">
        <span className="flex items-baseline gap-2">
          {series.label}
          <ProvenanceMark provenance={series.provenance} />
        </span>
        <span className="flex items-baseline gap-2.5">
          <span className="text-[22px] font-medium tracking-tight">{last === null ? '—' : fmt(series.unit, last)}</span>
          <span className="text-xs text-fg-3">{baseline ? `was ${fmt(series.unit, baseline)}` : 'new since adoption'}</span>
        </span>
      </figcaption>
      <div className="h-[140px]" role="img" aria-label={label}>
        <ResponsiveContainer width="100%" height="100%">
          {series.unit === 'count' ? (
            <BarChart data={pts} margin={{ top: 6, right: 4, bottom: 0, left: 0 }}>
              <CartesianGrid vertical={false} stroke="var(--line)" />
              <XAxis dataKey="week" {...AXIS} axisLine={{ stroke: 'var(--line-strong)' }} />
              <YAxis {...AXIS} axisLine={false} width={40} />
              <Tooltip {...TOOLTIP} cursor={{ fill: 'var(--hover)' }} formatter={(v) => fmt(series.unit, Number(v))} />
              <Bar dataKey="value" name={series.label} isAnimationActive={false}>
                {pts.map((p, i) => (
                  <Cell key={p.week} fill={i >= adoptionIndex ? 'var(--fg)' : 'var(--line-strong)'} />
                ))}
              </Bar>
            </BarChart>
          ) : (
            <LineChart data={pts} margin={{ top: 6, right: 8, bottom: 0, left: 0 }}>
              <CartesianGrid vertical={false} stroke="var(--line)" />
              {firstWeek && lastBefore ? <ReferenceArea x1={firstWeek} x2={lastBefore} fill="var(--sub)" fillOpacity={1} ifOverflow="extendDomain" /> : null}
              {firstAfter ? <ReferenceLine x={firstAfter} stroke="var(--fg-3)" strokeDasharray="3 3" /> : null}
              <XAxis dataKey="week" {...AXIS} axisLine={{ stroke: 'var(--line-strong)' }} />
              <YAxis {...AXIS} axisLine={false} width={40} tickFormatter={(v: number) => (series.unit === 'seconds' ? (v >= 60 ? `${Number((v / 60).toFixed(1))}m` : `${v}s`) : String(v))} />
              <Tooltip {...TOOLTIP} formatter={(v) => fmt(series.unit, Number(v))} />
              <Line type="linear" dataKey="value" name={series.label} stroke="var(--fg)" strokeWidth={1.75} dot={{ r: 2.75, fill: 'var(--canvas)', stroke: 'var(--fg)', strokeWidth: 1.5 }} isAnimationActive={false} />
            </LineChart>
          )}
        </ResponsiveContainer>
      </div>
    </figure>
  );
}

function Trends({ r }: { r: AnalyticsReport }) {
  return (
    <>
      <section aria-label="Trends" className="grid grid-cols-[repeat(auto-fill,minmax(360px,1fr))]">
        {r.trends.map((t) => (
          <TrendCard key={t.key} series={t} adoptionIndex={r.adoptionWeekIndex} />
        ))}
        <figure className="m-0 flex flex-col gap-2 border-b border-r border-line px-6 pb-3.5 pt-4">
          <figcaption className="flex items-baseline gap-2">
            Cost per verified task <ProvenanceMark provenance={r.costPerTask.provenance} />
          </figcaption>
          <span className="text-[22px] font-medium">—</span>
          <div className="flex h-[140px] flex-col justify-center gap-2.5 text-fg-3">
            <span>Runner rates aren’t configured, so Aheadloop shows no currency. It will not infer prices from cloud list rates.</span>
            <span>
              <Button asChild>
                <Link to="/policies">Set runner rates</Link>
              </Button>
            </span>
          </div>
        </figure>
      </section>
      <p className="m-0 px-6 py-3.5 text-xs text-fg-3">
        Shaded weeks are before adoption (Nov 11). Blocked time is agent wall-clock, not human working hours. Concurrent agents rose from {r.concurrentAgents.baseline} to {r.concurrentAgents.current} in the same period.
      </p>
    </>
  );
}

export function AnalyticsPage() {
  const report = useResource((s) => s.analytics.report(), ['analytics']);
  const [view, setView] = useQueryState<View>('view', 'trends', VIEWS);

  return (
    <>
      <PageHeader title="Analytics" meta={<span className="text-xs text-fg-3">Weekly · Oct 14 – Nov 24 · demo data</span>} />
      <DataState
        resource={report}
        loading={<LoadingRows rows={8} label="Loading analytics" />}
        isEmpty={(r) => r.trends.length === 0}
        empty={<EmptyState title="Not enough history yet">Analytics need at least one week of sessions. Before/after comparisons also need a 14-day pre-adoption baseline per repository.</EmptyState>}
      >
        {(r) => (
          <Tabs value={view} onValueChange={(v) => setView(v as View)}>
            <div className="flex flex-wrap items-center border-b border-line pr-6">
              <TabsList className="border-b-0">
                <TabsTrigger value="trends">Trends</TabsTrigger>
                <TabsTrigger value="compare">Before / after</TabsTrigger>
                <TabsTrigger value="repositories">Repositories</TabsTrigger>
                <TabsTrigger value="agents">Agents</TabsTrigger>
              </TabsList>
              <span className="ml-auto max-md:px-6 max-md:pb-2">
                <ProvenanceLegend />
              </span>
            </div>

            <TabsContent value="trends">
              <Trends r={r} />
            </TabsContent>

            <TabsContent value="compare">
              <Table className="min-w-[900px]">
                <TableHeader>
                  <TableRow>
                    <TableHead>Metric</TableHead>
                    <TableHead className="text-right">Oct 28 – Nov 10</TableHead>
                    <TableHead className="text-right">Nov 18 – 24</TableHead>
                    <TableHead className="text-right">Change</TableHead>
                    <TableHead>Method</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {r.comparisons.map((c) => (
                    <TableRow key={c.label}>
                      <TableCell>
                        <span className="inline-flex items-baseline gap-2">
                          {c.label}
                          <ProvenanceMark provenance={c.provenance} />
                        </span>
                      </TableCell>
                      <TableCell className="text-right font-mono text-xs text-fg-2">{c.baseline ?? '—'}</TableCell>
                      <TableCell className="text-right font-mono text-xs">{c.current ?? '—'}</TableCell>
                      <TableCell className="text-right font-mono text-xs text-fg-2">{c.change ?? '—'}</TableCell>
                      <TableCell className="whitespace-normal text-fg-3">{c.note}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </TabsContent>

            <TabsContent value="repositories">
              <Table className="min-w-[900px]">
                <TableHeader>
                  <TableRow>
                    <TableHead>Repository</TableHead>
                    <TableHead className="text-right">Verified tasks</TableHead>
                    <TableHead className="text-right">Blocked / task</TableHead>
                    <TableHead className="text-right">First feedback</TableHead>
                    <TableHead className="text-right">Shared</TableHead>
                    <TableHead className="text-right">Wasted</TableHead>
                    <TableHead>Baseline</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {r.repositories.map((x) => {
                    const ok = x.baselineDays >= x.baselineRequiredDays;
                    const pair = (b: number | null, c: number, f: (n: number) => string) => `${b === null ? '—' : f(b)} → ${f(c)}`;
                    return (
                      <TableRow key={x.repository}>
                        <TableCell className="font-mono text-xs">{x.repository.split('/')[1]}</TableCell>
                        <TableCell className="text-right font-mono text-xs">{pair(x.verifiedTasks.baseline, x.verifiedTasks.current, String)}</TableCell>
                        <TableCell className="text-right font-mono text-xs">{pair(x.blockedPerTaskSeconds.baseline, x.blockedPerTaskSeconds.current, formatDuration)}</TableCell>
                        <TableCell className="text-right font-mono text-xs">{pair(x.firstFeedbackSeconds.baseline, x.firstFeedbackSeconds.current, formatDuration)}</TableCell>
                        <TableCell className="text-right font-mono text-xs">{formatPercent(x.sharedRate)}</TableCell>
                        <TableCell className="text-right font-mono text-xs">{x.wastedRate === null ? '—' : formatPercent(x.wastedRate)}</TableCell>
                        <TableCell className={ok ? 'text-fg-2' : 'text-fg-3'}>{ok ? `${x.baselineDays} days` : `insufficient · ${x.baselineDays} of ${x.baselineRequiredDays} days`}</TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
              <p className="m-0 px-6 py-3 text-xs text-fg-3">Baseline → last 7 days. A repository shows no comparison until it has 14 days of pre-adoption history.</p>
            </TabsContent>

            <TabsContent value="agents">
              <Table className="min-w-[900px]">
                <TableHeader>
                  <TableRow>
                    <TableHead>Agent</TableHead>
                    <TableHead className="text-right">Sessions</TableHead>
                    <TableHead className="text-right">Verified tasks</TableHead>
                    <TableHead className="text-right">Blocked / task</TableHead>
                    <TableHead className="text-right">Gate first-pass</TableHead>
                    <TableHead className="text-right">Snapshots / task</TableHead>
                    <TableHead>Works mostly on</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {r.providers.map((p) => (
                    <TableRow key={p.provider}>
                      <TableCell>{p.label}</TableCell>
                      <TableCell className="text-right font-mono text-xs">{p.sessions}</TableCell>
                      <TableCell className="text-right font-mono text-xs">{p.verifiedTasks}</TableCell>
                      <TableCell className="text-right font-mono text-xs">{formatDuration(p.blockedPerTaskSeconds)}</TableCell>
                      <TableCell className="text-right font-mono text-xs">{formatPercent(p.gateFirstPassRate, 0)}</TableCell>
                      <TableCell className="text-right font-mono text-xs">{p.snapshotsPerTask.toFixed(1)}</TableCell>
                      <TableCell className="text-fg-2">{p.worksOn}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
              <p className="m-0 px-6 py-3 text-xs text-fg-3">Task mixes differ by repository. Use this to size verification capacity, not to rank agents.</p>
            </TabsContent>
          </Tabs>
        )}
      </DataState>
    </>
  );
}
