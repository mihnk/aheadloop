import { CommandBlock } from '@/components/data/CommandBlock';
import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { AssignmentInfo, SystemView, WorkerInfo } from '../contract';
import { Facts, Id, LiveView, ToneLabel, When } from '../components';
import {
  assignmentActive,
  assignmentText,
  builderText,
  capacityText,
  fleetCapacity,
  generationText,
  isKubernetes,
  kubeBuilderText,
  kubeDelayText,
  kubeStateSummary,
  kubeStateTone,
  latencyText,
  transferText,
  withheldText,
  workerSlots,
  workerTone,
} from '../logic';
import { useLive } from '../useLive';

/** workers and assignments of the central server (remote mode). */
export function WorkersPage() {
  const sys = useLive<SystemView>('/api/v1/system');
  const remote = sys.data?.remote;
  const workers = useLive<WorkerInfo[]>('/api/v1/workers');
  const asg = useLive<AssignmentInfo[]>('/api/v1/assignments?limit=100');
  if (sys.status === 'ready' && !remote) {
    return (
      <>
        <PageHeader title="Workers" meta={<span className="text-xs text-fg-3">standalone mode</span>} />
        <section className="flex flex-col gap-3 px-6 py-5">
          <p className="m-0 max-w-2xl text-fg-2">
            This console reads the local daemon, which runs every check on this machine with Docker. There are no remote workers in standalone mode. With a central server, the
            client configuration selects remote mode and this page lists the server&apos;s registered workers and assignments.
          </p>
          <CommandBlock command="aheadloop remote status" />
        </section>
      </>
    );
  }
  return (
    <>
      <PageHeader
        title="Workers"
        meta={
          <span className="text-xs text-fg-3">
            {remote ? `central server ${remote.server}` : '—'}
            {remote?.identity ? ` · signed in as ${remote.identity.name} (${remote.identity.role})` : ''}
          </span>
        }
      />
      {remote && remote.state !== 'connected' ? (
        <p role="alert" className="m-0 border-b border-line px-6 py-3 text-xs text-fail">
          Server {remote.state}: {remote.error ?? 'no answer'}. Nothing shown here is current, and nothing is verified while the server cannot be reached.
        </p>
      ) : null}
      <LiveView r={workers} loading={<LoadingRows rows={6} />}>
        {(ws) => {
          const cap = fleetCapacity(ws);
          const all = asg.data ?? [];
          const active = all.filter(assignmentActive);
          const lost = ws.reduce((n, w) => n + w.lost, 0);
          const stale = ws.reduce((n, w) => n + w.stale_rejected, 0);
          return (
            <>
              <MetricStrip>
                <MetricCell label="Healthy workers" value={`${cap.healthy}/${cap.total}`} sub="heartbeat within three intervals" />
                <MetricCell label="Free slots" value={cap.freeSlots} sub={`${cap.usedSlots} occupied · healthy workers only`} />
                <MetricCell label="Active assignments" value={active.length} sub="queued, assigned, accepted or running" />
                <MetricCell label="Lost generations" value={lost} sub='lease expired or worker stopped; reassigned only when retry-eligible ("retry": "lost")' />
                <MetricCell label="Stale results rejected" value={stale} sub="fenced off by generation" />
              </MetricStrip>
              <section aria-label="Registered workers" className="border-b border-line pb-2">
                <SectionHeader title="Registered workers" meta="capabilities as each worker advertises them; work goes only to compatible workers" />
                {ws.length === 0 ? (
                  <p className="m-0 px-6 pb-3 text-fg-3">No worker has registered. Start one with: aheadloop worker start --config worker.json</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>Worker</TableHead>
                        <TableHead>State</TableHead>
                        <TableHead>Slots</TableHead>
                        <TableHead>Reserved / configured</TableHead>
                        <TableHead>Platform · runtime</TableHead>
                        <TableHead>Builder</TableHead>
                        <TableHead>Done · lost</TableHead>
                        <TableHead>Last heartbeat</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {ws.map((w) => {
                        const sl = workerSlots(w);
                        return (
                          <TableRow key={w.id}>
                            <TableCell className="font-mono text-xs">
                              {w.id}
                              <div className="text-[11px] text-fg-3">
                                {w.version ?? ''} · {w.protocol ?? 'no protocol'}
                              </div>
                            </TableCell>
                            <TableCell>
                              <ToneLabel tone={workerTone(w)} title={w.reason}>
                                {w.state}
                              </ToneLabel>
                              {w.reason ? <div className="max-w-[220px] whitespace-normal text-[11px] text-fg-3">{w.reason}</div> : null}
                              {w.locality_trees ? <div className="text-[11px] text-fg-3">{w.locality_trees} input trees cached (hint)</div> : null}
                            </TableCell>
                            <TableCell className="text-xs tabular-nums">
                              {sl.used}/{sl.total}
                              <div className="text-[11px] text-fg-3">{sl.free} free</div>
                            </TableCell>
                            <TableCell className="max-w-[230px] whitespace-normal text-xs tabular-nums">
                              {capacityText(w).reserved}
                              <div className="text-[11px] text-fg-3">
                                {capacityText(w).observed}
                                {w.capabilities.run_limits ? ' · container limits enforced' : ''}
                              </div>
                            </TableCell>
                            <TableCell className="text-xs">
                              {(w.capabilities.platforms ?? []).join(', ') || '—'}
                              <div className="font-mono text-[11px] text-fg-3" title={w.class}>
                                class {w.capabilities.environment.runtime ?? '—'}
                              </div>
                            </TableCell>
                            <TableCell className="max-w-[200px] whitespace-normal text-xs">{builderText(w.capabilities)}</TableCell>
                            <TableCell className="text-xs tabular-nums">
                              {w.completed} · {w.lost}
                              {w.stale_rejected ? <div className="text-[11px] text-fg-3">{w.stale_rejected} stale rejected</div> : null}
                            </TableCell>
                            <TableCell>
                              <When at={w.last_heartbeat} />
                            </TableCell>
                          </TableRow>
                        );
                      })}
                    </TableBody>
                  </Table>
                )}
              </section>
              {ws.filter(isKubernetes).map((w) => (
                <KubernetesSection key={`kube-${w.id}`} w={w} queued={all.filter((a) => a.state === 'queued').length} />
              ))}
              <AssignmentTable title="Active assignments" meta="the worker holding each generation renews its lease; a missed lease ends the generation" rows={active} empty="No assignment is active." />
              <AssignmentTable
                title="Assignment history"
                meta="newest first; only a completed generation can carry a verdict, and the server validates it before it becomes evidence"
                rows={all.filter((a) => !assignmentActive(a)).slice(0, 50)}
                empty="No finished assignment yet."
              />
            </>
          );
        }}
      </LiveView>
    </>
  );
}

function AssignmentTable({ title, meta, rows, empty }: { title: string; meta: string; rows: AssignmentInfo[]; empty: string }) {
  return (
    <section aria-label={title} className="border-b border-line pb-2">
      <SectionHeader title={title} meta={meta} />
      {rows.length === 0 ? (
        <p className="m-0 px-6 pb-3 text-fg-3">{empty}</p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Assignment</TableHead>
              <TableHead>Check</TableHead>
              <TableHead>Worker · generation</TableHead>
              <TableHead>State</TableHead>
              <TableHead>History</TableHead>
              <TableHead>Updated</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((a) => {
              const st = assignmentText(a);
              const gen = generationText(a);
              return (
                <TableRow key={a.id}>
                  <TableCell className="font-mono text-xs">
                    {a.id}
                    <div className="text-[11px] text-fg-3">{a.kind === 'build' ? 'image build' : 'check'}</div>
                  </TableCell>
                  <TableCell className="text-xs">
                    {a.project} · <span className="font-mono">{a.check}</span>
                    <div className="text-[11px] text-fg-3">
                      session <Id id={a.session} {...(a.session ? { to: `/sessions/${a.session}` } : {})} />
                    </div>
                  </TableCell>
                  <TableCell className="text-xs">
                    <span className="font-mono">{a.worker ?? '—'}</span>
                    <div className="text-[11px] text-fg-3">{gen ?? `generation ${a.generation}`}</div>
                    {a.reserved_cpus || a.reserved_memory_mb ? (
                      <div className="text-[11px] text-fg-3">
                        reserved {a.reserved_cpus ?? 0} CPU · {a.reserved_memory_mb ?? 0} MB
                      </div>
                    ) : null}
                  </TableCell>
                  <TableCell className="max-w-[300px] whitespace-normal">
                    <ToneLabel tone={st.tone}>{st.label}</ToneLabel>
                    {a.reason ? <div className="text-[11px] text-fg-3">{a.reason}</div> : null}
                    {a.placement ? <div className="text-[11px] text-fg-2">placement: {a.placement}</div> : null}
                    {transferText(a.transfer) ? <div className="text-[11px] text-fg-3">{transferText(a.transfer)}</div> : null}
                  </TableCell>
                  <TableCell className="max-w-[320px] whitespace-normal break-words text-[11px] text-fg-3">
                    {(a.history ?? [])
                      .slice(-6)
                      .map((h) => `${h.state}${h.worker ? `@${h.worker}` : ''}#${h.generation}`)
                      .join(' → ')}
                  </TableCell>
                  <TableCell>
                    <When at={a.updated_at} />
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
    </section>
  );
}

const LATENCY_ROWS: [key: string, label: string][] = [
  ['create', 'Job create (API call)'],
  ['schedule', 'Scheduling (Job created → Pod scheduled)'],
  ['start', 'Start (Job created → check container running)'],
  ['cleanup', 'Cleanup (delete call)'],
];

/**
 * a Kubernetes executor as the worker reads it from the Kubernetes API.
 * Read-only observability; nothing here is evidence or a verdict.
 */
function KubernetesSection({ w, queued }: { w: WorkerInfo; queued: number }) {
  const k = w.capabilities.kubernetes;
  const title = `Kubernetes · ${w.id}`;
  if (!k) {
    return (
      <section aria-label={title} className="border-b border-line pb-2">
        <SectionHeader title={title} meta="execution backend: Kubernetes Jobs" />
        <p className="m-0 px-6 pb-3 text-fg-3">This worker has not reported its Kubernetes status yet. Nothing about its cluster is shown until it does.</p>
      </section>
    );
  }
  const states = kubeStateSummary(k.states);
  const workloads = k.workloads ?? [];
  // Delays are computed at the measurement instant; an unparsable instant yields "not reported" durations (never a guess).
  const measuredAt = Date.parse(k.measured_at);
  return (
    <section aria-label={title} className="border-b border-line pb-2">
      <SectionHeader
        title={title}
        meta={
          <>
            read from the Kubernetes API by the worker, measured <When at={k.measured_at} /> · observability only, never evidence
          </>
        }
      />
      <p className="m-0 max-w-3xl px-6 pb-1 text-xs text-fg-3">
        Two different waits: the <span className="text-fg-2">Aheadloop queue</span> holds assignments waiting for a worker slot or quota ({queued} queued now; see
        the assignment tables below), while <span className="text-fg-2">Kubernetes scheduling</span> is the time a created Job&apos;s Pod waits for the cluster to place it
        (pending or unschedulable).
      </p>
      <Facts
        rows={[
          ['Execution backend', <span key="b">{w.capabilities.environment.executor ?? 'kubernetes'} (each check runs as a Kubernetes Job)</span>],
          ['Cluster', <span key="c" className="font-mono text-xs">{k.cluster || '—'}</span>],
          ['API server version', <span key="v" className="font-mono text-xs">{k.api_version || 'not reported'}</span>],
          [
            'Namespaces',
            <span key="n" className="font-mono text-xs">
              {k.namespace} (checks){k.build_namespace ? ` · ${k.build_namespace} (builds)` : ''}
            </span>,
          ],
          [
            'Slots',
            <span key="s" className="tabular-nums">
              {k.max_jobs} configured (max concurrent Jobs) · {w.capabilities.slots} advertised · {w.used_slots} in use
              <span className="block text-xs text-fg-3">{withheldText(k)}</span>
            </span>,
          ],
          [
            'Job states',
            states.length === 0 ? (
              <span key="j" className="text-fg-3">no Jobs</span>
            ) : (
              <span key="j" className="flex flex-wrap gap-x-4 gap-y-1">
                {states.map((st) => (
                  <ToneLabel key={st.state} tone={kubeStateTone(st.state)}>
                    <span className="tabular-nums">{st.count}</span> {st.state}
                  </ToneLabel>
                ))}
              </span>
            ),
          ],
          [
            'Kubernetes API',
            <span key="a" className="tabular-nums">
              {k.api_requests} requests · {k.api_errors} errors · Jobs {k.created} created / {k.deleted} deleted
              <span className="block text-xs text-fg-3">Job creation limited to {k.create_per_second}/s (configured); counted by this worker instance</span>
            </span>,
          ],
          ['Image builds', <span key="i">{kubeBuilderText(w.capabilities)}</span>],
          [
            'Node utilization',
            <span key="u" className="text-fg-3">
              not measured (Aheadloop does not read Kubernetes node usage)
            </span>,
          ],
        ]}
      />
      <SectionHeader title="Measured latencies" meta="most recent ≤ 512 Jobs of this worker; absent until a Job reached that point" />
      <Facts rows={LATENCY_ROWS.map(([key, label]) => [label, <span key={key} className="tabular-nums">{latencyText(k.latency?.[key])}</span>])} />
      <SectionHeader title="Current Kubernetes workloads" meta="Jobs this worker holds; the delay columns use Kubernetes' own timestamps" />
      {workloads.length === 0 ? (
        <p className="m-0 px-6 pb-3 text-fg-3">No Job is running or waiting in Kubernetes for this worker.</p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Job</TableHead>
              <TableHead>Kind</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Node</TableHead>
              <TableHead>Requested</TableHead>
              <TableHead>Kubernetes scheduling</TableHead>
              <TableHead>Container start</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {workloads.map((j) => {
              const d = kubeDelayText(j, measuredAt);
              return (
                <TableRow key={j.job}>
                  <TableCell className="font-mono text-xs">
                    {j.job}
                    <div className="text-[11px] text-fg-3">
                      {j.assignment} · generation {j.generation}
                    </div>
                  </TableCell>
                  <TableCell className="text-xs">{j.kind === 'build' ? 'image build' : j.kind === 'run' ? 'check' : j.kind}</TableCell>
                  <TableCell className="max-w-[260px] whitespace-normal">
                    <ToneLabel tone={kubeStateTone(j.state)}>{j.state}</ToneLabel>
                    {j.reason ? <div className="text-[11px] text-fg-3">{j.reason}</div> : null}
                  </TableCell>
                  <TableCell className="font-mono text-xs">{j.node ?? <span className="text-fg-3">not scheduled</span>}</TableCell>
                  <TableCell className="text-xs tabular-nums">
                    {j.cpus} CPU · {j.memory_mb} MB
                  </TableCell>
                  <TableCell className="max-w-[280px] whitespace-normal text-xs">{d.scheduling}</TableCell>
                  <TableCell className="max-w-[240px] whitespace-normal text-xs">{d.start}</TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
    </section>
  );
}
