import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { Analytics, ArtifactRecord, SchedulerView, SystemView } from '../contract';
import { Id, LiveView, ToneLabel, When } from '../components';
import { formatBytes, formatMeasure, formatMs, reuseRate } from '../logic';
import { useLive } from '../useLive';

const BASIS: Record<string, string> = {
  only_candidate: 'only runnable item',
  aged: 'aged past the starvation guard',
  agent_waiting: 'an agent is waiting on it',
  fair_share: 'fair share (team, developer, FIFO)',
  fifo: 'FIFO',
  fallback: 'fallback',
};

const HELD: Record<string, string> = { project_limit: 'project concurrency limit', capacity: 'all workers busy', worker: 'no compatible worker free' };

export function ExecutionPage() {
  const r = useLive<SchedulerView>('/api/v1/scheduler');
  const sys = useLive<SystemView>('/api/v1/system');
  const an = useLive<Analytics>('/api/v1/analytics');
  const ca = an.data?.cache;
  const arts = useLive<ArtifactRecord[]>('/api/v1/artifacts?limit=20');
  return (
    <>
      <PageHeader
        title="Execution"
        meta={<span className="text-xs text-fg-3">{sys.data?.remote ? `central server ${sys.data.remote.server} · remote workers` : 'local Docker executor · one machine'}</span>}
      />
      <LiveView r={r} loading={<LoadingRows rows={8} />}>
        {(v) => {
          const queue = v.queue ?? [];
          const running = v.running_executions ?? [];
          const decisions = v.decisions ?? [];
          const deps = v.dependency_waits ?? [];
          const waiters = v.waiters ?? [];
          return (
            <>
              <MetricStrip>
                <MetricCell label="Running" value={`${v.running}/${v.max_parallel}`} sub="concurrent executions (daemon --max-parallel)" />
                <MetricCell label="Queued" value={v.queued} sub={`limit ${v.max_queue}`} />
                <MetricCell label="Agents waiting" value={waiters.length} sub="declared or integration-observed waits" />
                <MetricCell label="Waiting on dependencies" value={deps.length} sub="checks not yet runnable" />
                <MetricCell
                  label="Docker"
                  value={<span className="text-[18px]">{sys.data?.docker.state ?? '—'}</span>}
                  sub={sys.data?.docker.version ? `engine ${sys.data.docker.version}` : (sys.data?.docker.error ?? '')}
                />
              </MetricStrip>
              <section aria-label="Work not executed" className="border-b border-line">
                <SectionHeader title="Work not executed" meta="measured over retained requests; a reused result is not a new execution and its avoided time is not estimated" />
                <MetricStrip>
                  <MetricCell label="Executions" value={an.data ? an.data.executions.total : '—'} sub="physical executions (attempt records)" />
                  <MetricCell label="Reused results" value={ca ? ca.hits : '—'} sub="check results satisfied from an earlier execution" />
                  <MetricCell label="Shared in flight" value={an.data ? an.data.executions.deduplicated : '—'} sub="joined an identical running execution" />
                  <MetricCell label="Invalidated" value={ca ? ca.invalidations : '—'} sub="stored results whose inputs changed" />
                  <MetricCell
                    label="Result-cache lookups"
                    value={ca ? ca.lookups : '—'}
                    sub={ca ? `reuse rate ${reuseRate(ca)} · p50 ${formatMeasure(ca.lookup_overhead, 'p50')} · ${ca.bypassed} bypassed` : ''}
                  />
                </MetricStrip>
              </section>
              <section aria-label="Artifacts" className="border-b border-line pb-2">
                <SectionHeader title="Recent artifacts" meta="outputs of passed executions, identified by content; an artifact is not a verdict" />
                {(arts.data ?? []).length === 0 ? (
                  <p className="m-0 px-6 pb-3 text-fg-3">No artifacts yet. Checks publish their declared outputs when they pass.</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>Artifact</TableHead>
                        <TableHead>Produced by</TableHead>
                        <TableHead>Kind</TableHead>
                        <TableHead>Identity</TableHead>
                        <TableHead>Size</TableHead>
                        <TableHead>Execution</TableHead>
                        <TableHead>Created</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {(arts.data ?? []).map((x) => (
                        <TableRow key={x.id}>
                          <TableCell className="font-mono text-xs">{x.id}</TableCell>
                          <TableCell className="text-xs">
                            {x.project_id} · <span className="font-mono">{x.check}.{x.name}</span>
                          </TableCell>
                          <TableCell className="text-xs">{x.kind === 'image' ? `image ${x.image ?? ''}` : x.kind}</TableCell>
                          <TableCell className="font-mono text-xs" title={x.digest}>
                            {x.digest.replace(/^sha256:/, '').slice(0, 12)}
                          </TableCell>
                          <TableCell className="text-xs">{x.kind === 'image' ? '—' : `${formatBytes(x.size)}${x.files ? ` · ${x.files} files` : ''}`}</TableCell>
                          <TableCell className="font-mono text-xs">{x.attempt}</TableCell>
                          <TableCell>
                            <When at={x.created_at} />
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </section>
              {v.draining ? <p className="m-0 border-b border-line px-6 py-2 text-xs text-block">The daemon is draining: no new requests are accepted.</p> : null}

              <section aria-label="Running" className="border-b border-line pb-2">
                <SectionHeader title="Running executions" meta="workers are local container slots, not machines" />
                {running.length === 0 ? (
                  <p className="m-0 px-6 pb-3 text-fg-3">Nothing is running.</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>Execution</TableHead>
                        <TableHead>Check</TableHead>
                        <TableHead>Project</TableHead>
                        <TableHead>Session</TableHead>
                        <TableHead>Elapsed</TableHead>
                        <TableHead>Typical</TableHead>
                        <TableHead>Consumers</TableHead>
                        <TableHead>Agent waiting</TableHead>
                        {sys.data?.remote ? <TableHead>Worker</TableHead> : null}
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {running.map((x) => (
                        <TableRow key={x.attempt}>
                          <TableCell className="font-mono text-xs">{x.attempt}</TableCell>
                          <TableCell className="font-mono text-xs">{x.check}</TableCell>
                          <TableCell>{x.project}</TableCell>
                          <TableCell>
                            <Id id={x.session} to={`/sessions/${x.session}`} />
                          </TableCell>
                          <TableCell>{formatMs(x.elapsed_ms)}</TableCell>
                          <TableCell title="moving average of completed runs of this check">{x.expected_ms ? formatMs(x.expected_ms) : '—'}</TableCell>
                          <TableCell>{x.requests.length}{x.cacheable ? '' : ' (non-cacheable)'}</TableCell>
                          <TableCell>{x.agent_waiting ? <ToneLabel tone="block">yes</ToneLabel> : <span className="text-fg-3">no</span>}</TableCell>
                          {sys.data?.remote ? <TableCell className="font-mono text-xs">{x.worker ?? '—'}</TableCell> : null}
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </section>

              <section aria-label="Queue" className="border-b border-line pb-2">
                <SectionHeader title="Queue" meta={`starvation guard ${formatMs(v.max_queue_age_ms)} · policy ${v.policy}`} />
                {queue.length === 0 ? (
                  <p className="m-0 px-6 pb-3 text-fg-3">The queue is empty.</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>Execution</TableHead>
                        <TableHead>Check</TableHead>
                        <TableHead>Session</TableHead>
                        <TableHead>Team / developer</TableHead>
                        <TableHead>Queued</TableHead>
                        <TableHead>Agent waiting</TableHead>
                        <TableHead>Held by</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {queue.map((x) => (
                        <TableRow key={x.attempt}>
                          <TableCell className="font-mono text-xs">{x.attempt}</TableCell>
                          <TableCell className="font-mono text-xs">{x.check}</TableCell>
                          <TableCell>
                            <Id id={x.session} to={`/sessions/${x.session}`} />
                          </TableCell>
                          <TableCell className="text-fg-2">
                            {x.team || '—'} / {x.developer || '—'}
                          </TableCell>
                          <TableCell>
                            {formatMs(x.age_ms)}
                            {x.aged ? <span className="pl-2 text-block">aged</span> : null}
                          </TableCell>
                          <TableCell>{x.agent_waiting ? <ToneLabel tone="block">{x.wait_kind ?? 'yes'}</ToneLabel> : <span className="text-fg-3">no</span>}</TableCell>
                          <TableCell className="text-fg-2" title={x.placement}>
                            {x.held_by ? HELD[x.held_by] : '—'}
                            {x.placement ? <div className="max-w-[260px] text-[11px] text-fg-3">{x.placement}</div> : null}
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </section>

              {deps.length ? (
                <section aria-label="Dependencies" className="border-b border-line pb-2">
                  <SectionHeader title="Waiting on dependencies" />
                  <Table>
                    <TableBody>
                      {deps.map((x) => (
                        <TableRow key={x.request + x.check}>
                          <TableCell className="font-mono text-xs">{x.check}</TableCell>
                          <TableCell className="text-fg-2">needs {x.depends_on.join(', ')}</TableCell>
                          <TableCell className="font-mono text-xs">{x.request}</TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                </section>
              ) : null}

              <section aria-label="Scheduling decisions" className="pb-4">
                <SectionHeader title="Recorded scheduling decisions" meta={<>one per started execution, newest first · since daemon start <When at={v.decisions_since} /></>} />
                {decisions.length === 0 ? (
                  <p className="m-0 px-6 pb-3 text-fg-3">No execution has started since the daemon started.</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>When</TableHead>
                        <TableHead>Check</TableHead>
                        <TableHead>Session</TableHead>
                        <TableHead>Basis</TableHead>
                        <TableHead>Candidates</TableHead>
                        <TableHead>Held back</TableHead>
                        <TableHead>Queued for</TableHead>
                        {sys.data?.remote ? <TableHead>Placed on</TableHead> : null}
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {decisions.map((x) => (
                        <TableRow key={x.attempt}>
                          <TableCell>
                            <When at={x.at} />
                          </TableCell>
                          <TableCell className="font-mono text-xs">{x.check}</TableCell>
                          <TableCell>
                            <Id id={x.session} to={`/sessions/${x.session}`} />
                          </TableCell>
                          <TableCell className="text-fg-2">{BASIS[x.basis] ?? x.basis}</TableCell>
                          <TableCell>{x.candidates}</TableCell>
                          <TableCell>{x.held}</TableCell>
                          <TableCell>{formatMs(x.queue_ms)}</TableCell>
                          {sys.data?.remote ? <TableCell className="font-mono text-xs">{x.worker ?? '—'}</TableCell> : null}
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
                <p className="m-0 px-6 pt-2 text-xs text-fg-3">The basis is what the scheduler recorded when it started the execution; nothing else about its reasoning is inferred.</p>
              </section>
            </>
          );
        }}
      </LiveView>
    </>
  );
}
