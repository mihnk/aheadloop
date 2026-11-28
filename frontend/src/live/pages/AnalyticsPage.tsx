import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { ProvenanceLegend, ProvenanceMark } from '@/components/data/Provenance';
import { LoadingStrip } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useState } from 'react';
import type { Analytics, CacheView, Dist, OrgAnalytics, OrgView, SystemView } from '../contract';
import { LiveView, When } from '../components';
import { formatBytes, formatMeasure, formatMs, measured, reuseRate, scopeText } from '../logic';
import { PoolTable, QuotaTable } from './OrganizationPage';
import { useLive } from '../useLive';

function DistRow({ label, d, what, note }: { label: string; d: Dist; what: string; note: string }) {
  const cells = (['p50_ms', 'p90_ms', 'max_ms'] as const).map((k) => measured(d, k, what));
  return (
    <TableRow>
      <TableCell>{label}</TableCell>
      <TableCell>{d.count}</TableCell>
      {cells.map((c, i) => (
        <TableCell key={i}>
          {c.kind === 'measured' ? (
            formatMs(c.ms)
          ) : (
            <span className="inline-flex items-center gap-2 text-fg-3">
              — <ProvenanceMark provenance={{ kind: 'unavailable', reason: c.reason }} />
            </span>
          )}
        </TableCell>
      ))}
      <TableCell className="whitespace-normal text-xs text-fg-3">{note}</TableCell>
    </TableRow>
  );
}

const counts = (m: Record<string, number>) =>
  Object.entries(m)
    .sort((a, b) => b[1] - a[1])
    .map(([k, v]) => `${v} ${k.replace('_', ' ')}`)
    .join(' · ') || '—';

function CacheSection({ a }: { a: Analytics }) {
  const c = a.cache;
  const store = useLive<CacheView>('/api/v1/cache', { live: false });
  const st = store.data?.storage;
  return (
    <section aria-label="Caches" className="border-b border-line pb-2">
      <SectionHeader title="Result reuse and incremental verification" meta="measured; reuse rate is “—” without eligible lookups" />
      <Table>
        <TableBody>
          <TableRow>
            <TableCell>Result-cache lookups</TableCell>
            <TableCell>{c.lookups}</TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-3">
              {c.hits} hits · {c.misses} misses · {c.rejected} rejected · reuse rate {reuseRate(c)} · {c.bypassed} bypassed (fresh execution) · {c.ineligible} not eligible · {c.not_applicable} never reused (reuse “none”)
            </TableCell>
          </TableRow>
          <TableRow>
            <TableCell>Miss reasons</TableCell>
            <TableCell>{c.misses + c.rejected}</TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-3">{counts(c.miss_reasons)}</TableCell>
          </TableRow>
          <TableRow>
            <TableCell>Check results by source</TableCell>
            <TableCell>{Object.values(c.dispositions).reduce((x, y) => x + y, 0)}</TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-3">{counts(c.dispositions)} · {c.invalidations} invalidated results</TableCell>
          </TableRow>
          <TableRow>
            <TableCell>Incremental verification</TableCell>
            <TableCell>{c.incremental_requests}</TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-3">
              requests with declared-input checks · {c.inputs_unchanged} check identities unchanged and {c.inputs_changed} changed since the session&apos;s previous request
            </TableCell>
          </TableRow>
          <TableRow>
            <TableCell>Lookup overhead</TableCell>
            <TableCell>{c.lookup_overhead.count}</TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-3">
              p50 {formatMeasure(c.lookup_overhead, 'p50')} · p90 {formatMeasure(c.lookup_overhead, 'p90')} · max {formatMeasure(c.lookup_overhead, 'max')} (on the daemon&apos;s loop, including validation)
            </TableCell>
          </TableRow>
          <TableRow>
            <TableCell>Snapshot capture overhead</TableCell>
            <TableCell>{c.capture_overhead.count}</TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-3">
              p50 {formatMeasure(c.capture_overhead, 'p50')} · p90 {formatMeasure(c.capture_overhead, 'p90')} · max {formatMeasure(c.capture_overhead, 'max')} · {formatBytes(c.captured_new_bytes)} new content stored
            </TableCell>
          </TableRow>
        </TableBody>
      </Table>
      <SectionHeader title="Cache storage" meta={st ? <>measured <When at={st.measured_at} /></> : 'measuring…'} />
      {st ? (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Layer</TableHead>
              <TableHead>Kind</TableHead>
              <TableHead>Count</TableHead>
              <TableHead>Size</TableHead>
              <TableHead>Bound</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            <TableRow>
              <TableCell>Snapshot objects</TableCell>
              <TableCell className="text-xs text-fg-3">immutable, content-addressed</TableCell>
              <TableCell>
                {st.objects.objects} objects · {st.snapshots} snapshots
              </TableCell>
              <TableCell>{formatBytes(st.objects.bytes)}</TableCell>
              <TableCell>{formatBytes(st.limits.objects_max_bytes)}</TableCell>
            </TableRow>
            <TableRow>
              <TableCell>Completed results</TableCell>
              <TableCell className="text-xs text-fg-3">index of passed, reuse-eligible evidence</TableCell>
              <TableCell>
                {st.results} entries · {st.result_hits} hits
              </TableCell>
              <TableCell>—</TableCell>
              <TableCell>{st.limits.max_results} entries</TableCell>
            </TableRow>
            <TableRow>
              <TableCell>Artifacts</TableCell>
              <TableCell className="text-xs text-fg-3">immutable outputs of passed executions (content in the object store)</TableCell>
              <TableCell>{st.artifacts ?? 0} artifacts</TableCell>
              <TableCell>{formatBytes(st.artifact_bytes ?? 0)} logical</TableCell>
              <TableCell>shares the object-store bound</TableCell>
            </TableRow>
            <TableRow>
              <TableCell>Dependency caches</TableCell>
              <TableCell className="text-xs text-fg-3">mutable, project-scoped, never evidence</TableCell>
              <TableCell>{st.dependency_instances} instances</TableCell>
              <TableCell>{formatBytes(st.dependency_bytes)}</TableCell>
              <TableCell>{formatBytes(st.limits.dependency_max_bytes)}</TableCell>
            </TableRow>
          </TableBody>
        </Table>
      ) : (
        <p className="m-0 px-6 pb-3 text-xs text-fg-3">{store.error ? 'Cache storage is not available.' : 'Measuring cache storage…'}</p>
      )}
      <p className="m-0 px-6 py-2 text-xs text-fg-3">Pruning is a CLI action: aheadloop cache prune --dry-run</p>
    </section>
  );
}

/** organization part of the analytics (central server). */
function OrganizationSection({ o }: { o: OrgAnalytics }) {
  return (
    <section aria-label="Organization" className="border-b border-line pb-2">
      <SectionHeader title="Organization" meta={`scope: ${o.scope === 'member' ? 'your teams and projects' : scopeText(o.scope)}`} />
      <MetricStrip>
        <MetricCell label="Active developers" value={o.active_developers ?? '—'} sub="identities with an active session in scope (a session is one agent run)" />
        <MetricCell label="Active agent sessions" value={o.active_sessions ?? '—'} sub="in scope" />
        <MetricCell label="Resource refusals" value={o.resource_rejections} sub="quota, pending-request and rate refusals since the server started (visible scopes)" />
      </MetricStrip>
      <QuotaTable quotas={o.quotas ?? []} />
      <SectionHeader title="Worker pool capacity" meta="configured and reserved, measured now" />
      <PoolTable pools={o.pools ?? []} />
    </section>
  );
}

export function AnalyticsPage() {
  const sys = useLive<SystemView>('/api/v1/system');
  const remote = sys.data?.remote;
  const org = useLive<OrgView>(remote ? '/api/v1/org' : null, { live: false });
  const [team, setTeam] = useState('');
  const r = useLive<Analytics>(team ? `/api/v1/analytics?team=${encodeURIComponent(team)}` : '/api/v1/analytics');
  const teams = org.data?.teams ?? [];
  return (
    <>
      <PageHeader title="Analytics">
        {remote && teams.length > 0 ? (
          <div role="group" aria-label="Scope" className="flex items-center gap-1 text-xs">
            {['', ...teams.map((t) => t.name)].map((t) => (
              <button
                key={t || 'all'}
                type="button"
                onClick={() => setTeam(t)}
                aria-pressed={team === t}
                className={`rounded border px-2 py-0.5 ${team === t ? 'border-line-strong bg-hover text-fg' : 'border-line text-fg-3 hover:text-fg-2'}`}
              >
                {t ? `team ${t}` : 'all you may see'}
              </button>
            ))}
          </div>
        ) : null}
        <ProvenanceLegend />
      </PageHeader>
      <LiveView r={r} loading={<LoadingStrip cells={6} />}>
        {(a) => (
          <>
            <div className="border-b border-line px-6 py-2 text-xs text-fg-3">
              Measured from the records this daemon retains: {a.since ? <>since <When at={a.since} /></> : 'no records yet'} (retention {a.retention_days} days, at most 5,000 requests). Every metric is defined in docs/architecture/METRIC_DEFINITIONS.md.
            </div>
            <MetricStrip>
              <MetricCell label="Verification requests" value={a.requests.total} sub={counts(a.requests.by_result)} />
              <MetricCell label="Executions" value={a.executions.total} sub={`${a.executions.finished} finished · ${a.executions.cancelled} cancelled · ${a.executions.interrupted} interrupted`} />
              <MetricCell label="Completed checks" value={a.checks.completed} sub={`${a.checks.failed} failed · ${a.checks.no_verdict} without verdict`} />
              <MetricCell label="Superseded requests" value={a.requests.superseded} sub="replaced by a newer snapshot before finishing" />
              <MetricCell label="Shared in flight" value={a.executions.deduplicated} sub="results delivered by an execution already running" />
              <MetricCell
                label="Worker occupancy now"
                value={a.scope === 'projects' ? a.occupancy.running : `${a.occupancy.running}/${a.occupancy.max_parallel}`}
                sub={a.scope === 'projects' ? 'running executions of your projects (server capacity is not shown to project-scoped identities)' : `${formatMs(a.occupancy.busy_ms_last_hour)} execution time in the last hour`}
              />
            </MetricStrip>
            {a.scope === 'projects' ? (
              <div className="border-b border-line px-6 py-2 text-xs text-fg-3">Project-scoped: only the projects this identity may read are counted; other projects and global infrastructure are excluded.</div>
            ) : null}
            {a.organization ? <OrganizationSection o={a.organization} /> : null}
            {a.transfer && a.transfer.assignments > 0 ? (
              <section aria-label="Content transfer" className="border-b border-line">
                <SectionHeader title="Remote content transfer" meta="measured by workers per execution; reused content was already on the worker" />
                <MetricStrip>
                  <MetricCell label="Remote executions" value={a.transfer.assignments} sub="with measured transfer" />
                  <MetricCell label="Downloaded" value={formatBytes(a.transfer.bytes_downloaded)} sub={`${a.transfer.objects_fetched} objects fetched`} />
                  <MetricCell label="Reused on workers" value={a.transfer.objects_reused} sub={`objects already present · ${a.transfer.trees_reused} input trees reused`} />
                  <MetricCell label="Uploaded" value={formatBytes(a.transfer.bytes_uploaded)} sub="outputs sent to the server" />
                  <MetricCell
                    label="Materialization"
                    value={<span className="text-[15px]">{Object.entries(a.transfer.materialize_modes).map(([k, n]) => `${k} ${n}`).join(' · ') || '—'}</span>}
                    sub="copy · reflink · readonly-shared"
                  />
                </MetricStrip>
              </section>
            ) : null}
            {a.remote && a.remote.assignments > 0 ? (
              <section aria-label="Remote assignments" className="border-b border-line">
                <SectionHeader title="Remote assignments" meta="retained assignments of the counted projects" />
                <MetricStrip>
                  <MetricCell label="Assignments" value={a.remote.assignments} sub={counts(a.remote.by_state)} />
                  <MetricCell label="Reassigned" value={a.remote.reassigned} sub={`${a.remote.lost_generations} lost generations`} />
                  <MetricCell label="Failures" value={a.remote.failures} sub="assignments without a verdict" />
                  <MetricCell label="Reserved now" value={`${a.remote.reserved_cpus} CPU`} sub={`${a.remote.reserved_memory_mb} MB memory`} />
                  <MetricCell label="Dispatch p50" value={a.remote.dispatch_p50_ms !== undefined ? formatMs(a.remote.dispatch_p50_ms) : '—'} sub="offered → accepted by the worker" />
                </MetricStrip>
              </section>
            ) : null}

            <section aria-label="Latency" className="border-b border-line pb-2">
              <SectionHeader title="Durations" meta="measured; “—” means no measurement, not zero" />
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>Metric</TableHead>
                    <TableHead>Samples</TableHead>
                    <TableHead>p50</TableHead>
                    <TableHead>p90</TableHead>
                    <TableHead>max</TableHead>
                    <TableHead>Definition</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  <DistRow label="Time to first feedback" d={a.time_to_first_feedback} what="request with a required verdict" note="request created → first required failure, or all required checks passed" />
                  <DistRow label="Queue latency" d={a.queue_latency} what="started execution" note="execution queued → started" />
                  <DistRow label="Execution duration" d={a.execution_duration} what="execution with a verdict" note="container run time of executions that produced passed / failed / timed out" />
                </TableBody>
              </Table>
            </section>

            <CacheSection a={a} />

            <section aria-label="Blocking" className="border-b border-line pb-2">
              <SectionHeader title="Blocked time" meta="only what was declared or observed; other blocked time is unknown" />
              <Table>
                <TableBody>
                  <TableRow>
                    <TableCell>Declared waits</TableCell>
                    <TableCell>{formatMs(a.declared_blocked.total_ms)}</TableCell>
                    <TableCell className="whitespace-normal text-xs text-fg-3">{a.declared_blocked.sessions} sessions explicitly waited (aheadloop wait, synchronous verify)</TableCell>
                  </TableRow>
                  <TableRow>
                    <TableCell>Integration-observed waits</TableCell>
                    <TableCell>{a.integration_blocked.sessions ? formatMs(a.integration_blocked.total_ms) : '—'}</TableCell>
                    <TableCell className="whitespace-normal text-xs text-fg-3">{a.integration_blocked.sessions} sessions instrumented by an agent integration (completion-boundary waits)</TableCell>
                  </TableRow>
                </TableBody>
              </Table>
            </section>

            <section aria-label="Gates" className="border-b border-line pb-2">
              <SectionHeader title="Gate outcomes" />
              <Table>
                <TableBody>
                  <TableRow>
                    <TableCell>Completion boundaries (latest per session)</TableCell>
                    <TableCell className="whitespace-normal">{counts(a.completions.by_gate)}</TableCell>
                    <TableCell className="whitespace-normal text-xs text-fg-3">
                      {a.completions.blocked} currently blocked · {a.completions.sessions_without_completion} sessions without a completion check
                    </TableCell>
                  </TableRow>
                  <TableRow>
                    <TableCell>Gate evaluations</TableCell>
                    <TableCell className="whitespace-normal">{counts(a.gate_evaluations.by_state)}</TableCell>
                    <TableCell className="whitespace-normal text-xs text-fg-3">
                      within the retained event window ({a.gate_evaluations.window_events} events{a.gate_evaluations.window_since ? <>, since <When at={a.gate_evaluations.window_since} /></> : null}); views in this UI are not counted
                    </TableCell>
                  </TableRow>
                  <TableRow>
                    <TableCell>Sessions</TableCell>
                    <TableCell className="whitespace-normal">{counts(a.sessions.by_provider)}</TableCell>
                    <TableCell className="whitespace-normal text-xs text-fg-3">{a.sessions.active} active; a session is one agent run, not a person</TableCell>
                  </TableRow>
                </TableBody>
              </Table>
            </section>

            <section aria-label="Not measured" className="pb-4">
              <SectionHeader title="Not measured" meta="shown so their absence is not mistaken for zero" />
              <ul className="m-0 list-none p-0">
                {a.unavailable.map((u) => (
                  <li key={u.metric} className="grid grid-cols-[220px_minmax(0,1fr)] gap-3 border-t border-line px-6 py-2 text-[13px]">
                    <span className="font-mono text-xs text-fg-2">{u.metric}</span>
                    <span className="text-fg-3">{u.reason}</span>
                  </li>
                ))}
              </ul>
            </section>
          </>
        )}
      </LiveView>
    </>
  );
}
