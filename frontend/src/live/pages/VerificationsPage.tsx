import { useState, type ReactNode } from 'react';
import { Segmented } from '@/components/data/Filters';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Button } from '@/components/ui/button';
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '@/components/ui/sheet';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useQueryState } from '@/hooks/useQueryState';
import type { LogView, PageMeta, RequestDetail, VerificationRequest } from '../contract';
import { CheckStatusLabel, CiGateTag, Claimed, EmptyState, Facts, Id, LiveView, OutcomeLabel, OutputBlock, ProvenanceBadges, ToneLabel, When } from '../components';
import {
  cacheText,
  changeText,
  checkProvenance,
  ciContextSummary,
  consumedText,
  dispositionCounts,
  formatBytes,
  formatMs,
  FRESH_LABEL,
  gatePolicyLabel,
  generationText,
  headClaim,
  kindLabel,
  outputText,
  requestOutcome,
  shortHash,
  sourceDifferences,
  sourceProvenance,
  sourceShort,
  sourceText,
  transferText,
} from '../logic';
import { useLive } from '../useLive';
import { GateVerdicts } from './SessionDetailPage';

const STATES = [
  { value: 'all', label: 'All' },
  { value: 'active', label: 'Active' },
  { value: 'completed', label: 'Completed' },
  { value: 'superseded', label: 'Superseded' },
  { value: 'cancelled', label: 'Cancelled' },
  { value: 'interrupted', label: 'Interrupted' },
] as const;
type StateFilter = (typeof STATES)[number]['value'];

function CheckLog({ request, check }: { request: string; check: string }) {
  const [open, setOpen] = useState(false);
  const r = useLive<LogView>(open ? `/api/v1/requests/${request}/log?check=${encodeURIComponent(check)}` : null, { live: false });
  if (!open)
    return (
      <Button variant="ghost" className="h-6 px-2 text-xs" onClick={() => setOpen(true)}>
        Show log
      </Button>
    );
  return (
    <div className="col-span-2 pb-3">
      <LiveView r={r} loading={<LoadingRows rows={2} />}>
        {(l) => <OutputBlock text={l.text} label={`${check} log${l.truncated ? ' (last 64 KiB)' : ''}${l.redactions ? ` · ${l.redactions} redaction(s)` : ''}`} />}
      </LiveView>
    </div>
  );
}

function RequestDrawer({ id, onClose }: { id: string; onClose: () => void }) {
  const r = useLive<RequestDetail>(`/api/v1/requests/${encodeURIComponent(id)}`);
  return (
    <Sheet open onOpenChange={(o) => !o && onClose()}>
      <SheetContent className="max-w-[720px] overflow-y-auto">
        <SheetHeader>
          <SheetTitle>{id}</SheetTitle>
          <SheetDescription>One verification request: the approved checks for one snapshot.</SheetDescription>
        </SheetHeader>
        <LiveView r={r} loading={<LoadingRows rows={6} />}>
          {(d) => {
            const q = d.request;
            const src = sourceProvenance(q.source);
            const head = headClaim(q.source);
            const diffs = sourceDifferences(q.source);
            const ciRun = ciContextSummary(q.source?.context);
            const fresh = q.checks.filter((c) => c.fresh).length;
            return (
              <>
                <Facts
                  rows={[
                    ['Outcome', <OutcomeLabel outcome={requestOutcome(q)} />],
                    ['Session', <Id id={q.session_id} to={`/sessions/${q.session_id}`} />],
                    ['Trigger', q.trigger ?? 'manual'],
                    ['Gate policy', q.gate === 'ci' ? <span className="inline-flex items-center gap-2"><CiGateTag /> {gatePolicyLabel(q)}</span> : gatePolicyLabel(q)],
                    ...(q.source
                      ? ([
                          [
                            'Source',
                            <span className="flex flex-col gap-0.5">
                              <ToneLabel tone={src?.tone ?? 'muted'} title={q.source.commit}>
                                {src?.label}
                              </ToneLabel>
                              {q.source.status === 'verified' ? (
                                <span className="text-xs text-fg-3">
                                  checked by the server from content
                                  {q.source.tree ? (
                                    <>
                                      {' '}
                                      · tree <span className="font-mono">{shortHash(q.source.tree)}</span>
                                    </>
                                  ) : null}
                                  {q.source.parents?.length ? (
                                    <>
                                      {' '}
                                      · parents <span className="font-mono">{q.source.parents.map((x) => shortHash(x)).join(', ')}</span>
                                    </>
                                  ) : null}
                                  {' '}
                                  · <When at={q.source.verified_at} />
                                </span>
                              ) : null}
                              {diffs ? <span className="text-xs text-fail">{diffs}</span> : null}
                            </span>,
                          ],
                          ...(head ? [['PR head', <ToneLabel tone={head.verified ? 'ok' : 'muted'}>{head.label}</ToneLabel>]] : []),
                          ['CI run', ciRun ? <Claimed by={q.source.reported_by}>{ciRun}</Claimed> : <span className="text-fg-3">none reported</span>],
                          ['Reported by', q.source.reported_by ? <span className="font-mono text-xs">{q.source.reported_by}</span> : <span className="text-fg-3">—</span>],
                        ] as [ReactNode, ReactNode][])
                      : []),
                    ['Snapshot', <span className="font-mono text-xs" title={q.snapshot}>{shortHash(q.snapshot, 16)} · {q.snapshot_files} files · {formatBytes(q.snapshot_bytes)}</span>],
                    ['Policy', <span className="font-mono text-xs">{q.policy_revision}</span>],
                    ['Mode', q.mode === 'incremental' ? 'incremental (some checks verify declared inputs only)' : 'whole snapshot'],
                    ['Results', dispositionCounts(q.checks)],
                    [
                      'Fresh execution',
                      q.no_reuse || q.fresh_caches || fresh
                        ? [q.no_reuse ? 'no result reuse' : '', q.fresh_caches ? 'empty dependency caches' : '', fresh ? `${fresh === 1 ? '1 check requires' : `${fresh} checks require`} this request's own execution (CI policy)` : '']
                            .filter(Boolean)
                            .join(' · ')
                        : '—',
                    ],
                    ['Snapshot capture', q.capture_ms !== undefined ? `${formatMs(q.capture_ms)} · ${q.new_objects ?? 0} new objects (${formatBytes(q.new_bytes ?? 0)})` : '—'],
                    ['Superseded by', q.superseded_by ? <Id id={q.superseded_by} /> : '—'],
                    ['Optional failed', q.optional_failed?.length ? q.optional_failed.join(', ') + ' (never fails the request)' : '—'],
                    ['Created', <When at={q.created_at} />],
                    ['Completed', q.completed_at ? <When at={q.completed_at} /> : '—'],
                  ]}
                />
                {q.policy_mismatch ? (
                  <p className="m-0 border-t border-line px-6 py-2 text-xs text-block">
                    The workspace aheadloop.json differed from the approved policy at submission; the approved policy ran. {q.policy_changes?.slice(0, 3).join('; ')}
                  </p>
                ) : null}
                <SectionHeader title="Checks" />
                {q.checks.map((c) => (
                  <div key={c.check} className="border-t border-line">
                    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-3 px-6 py-2">
                      <div className="flex flex-col gap-0.5">
                        <span className="flex items-center gap-3">
                          <span className="font-mono text-xs">{c.check}</span>
                          <CheckStatusLabel status={c.status} />
                          <ToneLabel tone={checkProvenance(c)?.tone ?? 'muted'} title={c.cache?.origin?.attempt}>
                            {checkProvenance(c)?.label ?? '—'}
                          </ToneLabel>
                          {c.fresh && c.disposition ? <ToneLabel tone={checkProvenance(c)?.tone === 'fail' ? 'fail' : 'muted'}>{FRESH_LABEL}</ToneLabel> : null}
                          {kindLabel(c) ? <span className="rounded-[3px] border border-line px-1.5 text-[11px] text-fg-2">{kindLabel(c)}</span> : null}
                          <span className="text-xs text-fg-3">
                            {c.required ? 'required' : 'optional'} · reuse {c.reuse ?? (c.cacheable ? 'in_flight' : 'none')}
                          </span>
                        </span>
                        {c.disposition === 'reused' && c.cache?.origin ? (
                          <span className="text-xs text-reuse">
                            Not executed for this request. Origin: execution <span className="font-mono">{c.cache.origin.attempt}</span>
                            {c.cache.origin.request ? (
                              <>
                                {' '}of request <Id id={c.cache.origin.request} />
                              </>
                            ) : null}{' '}
                            · finished <When at={c.cache.origin.finished_at} /> · ran {formatMs(c.cache.origin.duration_ms)} · evidence <span className="font-mono">{c.cache.origin.evidence}</span>
                          </span>
                        ) : null}
                        <span className="text-xs text-fg-3">
                          {sourceText(c)} · cache {cacheText(c)}
                        </span>
                        {changeText(c) ? <span className="text-xs text-fg-3">{changeText(c)}</span> : null}
                        {c.worker ? (
                          <span className="text-xs text-fg-3">
                            ran on worker <span className="font-mono">{c.worker}</span>
                            {generationText(c) ? ` · ${generationText(c)}` : ''}
                            {c.assignment ? (
                              <>
                                {' '}
                                · assignment <span className="font-mono">{c.assignment}</span>
                              </>
                            ) : null}
                          </span>
                        ) : null}
                        {c.scheduling && (c.status === 'queued' || c.status === 'waiting') ? <span className="text-xs text-fg-3">placement: {c.scheduling}</span> : null}
                        {c.scheduling && c.status === 'running' ? <span className="text-xs text-block">waiting for reassignment: {c.scheduling}</span> : null}
                        {c.placement ? <span className="text-xs text-fg-3">placed: {c.placement}</span> : null}
                        {transferText(c.transfer) ? <span className="text-xs text-fg-3">transfer: {transferText(c.transfer)}</span> : null}
                        {c.worker && c.inputs?.environment.runtime ? (
                          <span className="text-xs text-fg-3">
                            environment class {c.inputs.environment.runtime} · {c.inputs.environment.platform}
                          </span>
                        ) : null}
                        {c.consumes?.map((u) => (
                          <span key={u.artifact + u.mount} className="text-xs text-fg-2">
                            consumes {consumedText(u)}
                          </span>
                        ))}
                        {c.outputs?.map((o) => (
                          <span key={o.artifact} className="text-xs text-fg-2">
                            published artifact {outputText(o)} · <span className="font-mono">{o.artifact}</span>
                            {c.disposition === 'reused' ? ' (published by the origin execution)' : ''}
                          </span>
                        ))}
                        {c.mounts
                          ?.filter((m) => m.degraded)
                          .map((m) => (
                            <span key={m.name} className="text-xs text-block">
                              cache {m.name}: {m.degraded}
                            </span>
                          ))}
                        <span className="text-xs text-fg-3">
                          {c.duration_ms ? formatMs(c.duration_ms) : ''}
                          {c.exit_code >= 0 && c.status !== 'waiting' && c.status !== 'queued' && c.status !== 'running' ? ` · exit ${c.exit_code}` : ''}
                          {c.reason ? ` · ${c.reason}` : ''}
                          {c.evidence_id ? ` · evidence ${c.evidence_id}` : ''}
                        </span>
                      </div>
                      {c.attempt_id && c.status !== 'waiting' && c.status !== 'queued' ? <CheckLog request={q.id} check={c.check} /> : null}
                    </div>
                    {c.tail && (c.status === 'failed' || c.status === 'timed_out' || c.status === 'error') ? (
                      <div className="px-6 pb-3">
                        <OutputBlock text={c.tail} label="output tail" />
                      </div>
                    ) : null}
                  </div>
                ))}
                <SectionHeader title="Gate for this request" meta="its snapshot; only results executed for it or reused through eligible cache hits" />
                {d.gate ? <GateVerdicts gate={d.gate} /> : <p className="m-0 px-6 pb-3 text-xs text-fg-3">Not available: {d.gate_error}</p>}
              </>
            );
          }}
        </LiveView>
      </SheetContent>
    </Sheet>
  );
}

export function VerificationsPage() {
  const [state, setState] = useQueryState<StateFilter>('state', 'all', STATES.map((s) => s.value));
  const [selected, setSelected] = useQueryState<string>('request', '');
  const q = new URLSearchParams({ limit: '100' });
  if (state !== 'all') q.set('state', state);
  const r = useLive<VerificationRequest[]>(`/api/v1/requests?${q.toString()}`);
  const total = (r.meta as PageMeta | undefined)?.total;
  return (
    <>
      <PageHeader title="Verifications" meta={total !== undefined ? <span className="text-xs text-fg-3">{total} requests</span> : null}>
        <Segmented label="Request state" options={STATES} value={state} onChange={setState} />
      </PageHeader>
      <div className="border-b border-line px-6 py-2 text-xs text-fg-3">
        A request verifies one snapshot with the approved policy. Its outcome covers required checks only. Superseded, cancelled and interrupted requests produced no verdict; they are not failures.
      </div>
      <LiveView
        r={r}
        loading={<LoadingRows rows={8} />}
        isEmpty={(d) => d.length === 0}
        empty={<EmptyState title="No verification requests">Requests appear when an agent changes files (hooks), at a completion boundary, or with `aheadloop verify`.</EmptyState>}
      >
        {(items) => (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Request</TableHead>
                <TableHead>Session</TableHead>
                <TableHead>Project</TableHead>
                <TableHead>Snapshot</TableHead>
                <TableHead>Outcome</TableHead>
                <TableHead>Checks</TableHead>
                <TableHead>Results</TableHead>
                <TableHead>Created</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((x) => (
                <TableRow key={x.id} className="cursor-pointer hover:bg-hover" onClick={() => setSelected(x.id)}>
                  <TableCell>
                    <button type="button" className="font-mono text-xs text-fg hover:underline" onClick={() => setSelected(x.id)}>
                      {x.id}
                    </button>
                    {x.gate === 'ci' ? (
                      <span className="pl-2">
                        <CiGateTag />
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <span className="font-mono text-xs text-fg-2">{x.session_id}</span>
                  </TableCell>
                  <TableCell>{x.project_id}</TableCell>
                  <TableCell className="font-mono text-xs">
                    {shortHash(x.snapshot)}
                    {sourceShort(x.source) ? (
                      <div className={sourceShort(x.source)?.verified ? 'text-[11px] text-fg-3' : 'text-[11px] text-fail'} title={x.source?.commit}>
                        {sourceShort(x.source)?.label}
                      </div>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <OutcomeLabel outcome={requestOutcome(x)} />
                  </TableCell>
                  <TableCell className="text-xs">
                    <span className="inline-flex flex-wrap gap-x-3">
                      {x.checks.map((c) => (
                        <span key={c.check} className="inline-flex items-center gap-1" title={c.required ? 'required' : 'optional'}>
                          <span className={c.required ? 'text-fg-3' : 'text-fg-3 italic'}>{c.check}</span>
                          <CheckStatusLabel status={c.status} />
                          <ProvenanceBadges check={c} />
                        </span>
                      ))}
                    </span>
                  </TableCell>
                  <TableCell className="text-xs text-fg-3">{dispositionCounts(x.checks)}</TableCell>
                  <TableCell>
                    <When at={x.created_at} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </LiveView>
      {selected ? <RequestDrawer id={selected} onClose={() => setSelected('')} /> : null}
    </>
  );
}
