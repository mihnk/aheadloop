import type { ReactNode } from 'react';
import { useParams } from 'react-router';
import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { GateResult, SessionDetail } from '../contract';
import { CheckStatusLabel, CiGateTag, Claimed, CompletionLabel, Facts, GateStateLabel, Id, LiveView, OutcomeLabel, ProvenanceBadges, SessionKindBadge, ToneLabel, When } from '../components';
import {
  ACTIVITY_LABEL,
  applicability,
  ciContextRows,
  ciContextSummary,
  countChecks,
  dispositionCounts,
  eventDetail,
  eventLabel,
  formatBytes,
  formatMs,
  gateSummary,
  requestOutcome,
  SESSION_KIND_LABEL,
  sessionActivity,
  sessionAgentLabel,
  sessionKindOf,
  shortHash,
  snapshotHistory,
  sourceShort,
} from '../logic';
import { useLive } from '../useLive';

export function GateVerdicts({ gate }: { gate: GateResult }) {
  const v = gate.verdicts ?? [];
  return (
    <>
      {gate.problems?.length ? <p className="m-0 px-6 pb-2 text-xs text-fail">{gate.problems.join('; ')}</p> : null}
      {gate.observation ? (
        <p className="m-0 px-6 pb-2 text-xs text-fg-3">
          Observation, not the authoritative gate: the workspace was identified from file metadata ({gate.observation.basis}; {gate.observation.rehashed} of {gate.observation.files} files read at{' '}
          <When at={gate.observation.at} />
          ). `aheadloop gate` and the completion boundary read every file.
        </p>
      ) : null}
      {gate.policy_mismatch ? (
        <p className="m-0 px-6 pb-2 text-xs text-block">The workspace aheadloop.json differs from the approved policy; the approved policy was evaluated (`aheadloop policy diff`).</p>
      ) : null}
      {v.length === 0 ? (
        <p className="m-0 px-6 pb-3 text-fg-3">No required check was evaluated, so the gate cannot pass.</p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Required check</TableHead>
              <TableHead>Verdict</TableHead>
              <TableHead>Result source</TableHead>
              <TableHead>Evidence applicability</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {v.map((x) => (
              <TableRow key={x.check}>
                <TableCell className="font-mono text-xs">{x.check}</TableCell>
                <TableCell>
                  <ToneLabel tone={x.status === 'passed' ? 'ok' : x.status === 'failed' || x.status === 'timed_out' ? 'fail' : x.status === 'in_flight' ? 'run' : 'muted'}>{x.status.replace('_', ' ')}</ToneLabel>
                </TableCell>
                <TableCell>
                  {x.applied === 'reused' ? <ToneLabel tone="reuse">reused result</ToneLabel> : x.applied === 'executed' ? <span className="text-xs text-fg-2">executed</span> : <span className="text-xs text-fg-3">—</span>}
                </TableCell>
                <TableCell className="whitespace-normal text-xs text-fg-2">{applicability(x)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      <p className="m-0 px-6 py-2 text-xs text-fg-3">
        Snapshot {shortHash(gate.snapshot)} · policy {gate.policy_revision ?? '—'} · {gate.advisory}
      </p>
    </>
  );
}

export function SessionDetailPage() {
  const { sessionId = '' } = useParams();
  const r = useLive<SessionDetail>(`/api/v1/sessions/${encodeURIComponent(sessionId)}`);
  return (
    <>
      <PageHeader title={<span className="font-mono">{sessionId}</span>} parent={{ label: 'Agent Sessions', to: '/sessions' }} />
      <LiveView r={r} loading={<LoadingRows rows={10} />}>
        {(d) => {
          const s = d.session;
          const snaps = snapshotHistory(d.requests);
          const g = d.gate_now ? gateSummary(d.gate_now) : null;
          const act = sessionActivity(d);
          const kind = sessionKindOf(d);
          const ciRows = ciContextRows(s.ci);
          const reportedBy = d.requests.find((q) => q.source?.reported_by)?.source?.reported_by;
          return (
            <>
              <MetricStrip>
                <MetricCell
                  label={kind === 'ci' ? 'CI system' : 'Agent'}
                  value={<span className="text-[18px]">{sessionAgentLabel(d)}</span>}
                  sub={kind === 'ci' ? `${ciContextSummary(s.ci) ?? 'no CI context'} (reported)` : `${s.agent}${s.provider_session ? ` · ${s.provider_session}` : ''}`}
                />
                <MetricCell label="State" value={<span className="text-[18px]">{s.state}</span>} sub={<ToneLabel tone={act === 'blocked' ? 'block' : 'muted'}>{ACTIVITY_LABEL[act]}</ToneLabel>} />
                <MetricCell
                  label="Gate now"
                  value={<span className="text-[18px]">{d.gate_now ? <GateStateLabel state={d.gate_now.state} prefix="" /> : '—'}</span>}
                  sub={g ? `${g.satisfied}/${g.required} required satisfied` : s.state === 'ended' ? 'session ended: see completion' : (d.gate_now_error ?? 'not available')}
                />
                <MetricCell label="Declared waits" value={formatMs(s.blocked_declared_ms)} sub="aheadloop wait / synchronous verify" />
                <MetricCell
                  label="Integration-observed waits"
                  value={s.blocking_instrumentation === 'integration' ? formatMs(s.blocked_integration_ms) : '—'}
                  sub={s.blocking_instrumentation === 'integration' ? 'completion boundary waits' : 'not instrumented (declared waits only)'}
                />
              </MetricStrip>

              <section aria-label="Session" className="border-b border-line">
                <Facts
                  rows={[
                    [
                      'Kind',
                      <span className="inline-flex items-center gap-2">
                        <SessionKindBadge kind={kind} />
                        <span className="text-xs text-fg-3">{SESSION_KIND_LABEL[kind]} session</span>
                      </span>,
                    ],
                    ['Project', s.project_id],
                    ['Workspace', <span className="font-mono text-xs">{s.workspace}</span>],
                    ['Completion', <CompletionLabel session={s} />],
                    ['Completion detail', s.completion ? `${s.completion.why} (${s.completion.mode || 'block'} mode, waited ${formatMs(s.completion.waited_ms)})` : '—'],
                    ['Started', <When at={s.created_at} />],
                    ['Ended', s.ended_at ? <When at={s.ended_at} /> : '—'],
                    ['Blocked now', d.blocked_now ? `${d.blocked_now.kind} wait on ${d.blocked_now.request}` : 'no declared or observed wait open'],
                    ['Subagents', s.children?.length ? s.children.map((c) => `${c.type ?? 'agent'} ${c.id}`).join(', ') : 'none reported'],
                    ['Identity labels', s.remote ? `developer ${s.developer || '—'} (authenticated client ${s.client ?? '—'}) · team ${s.team || '—'} (self-declared)` : `developer ${s.developer || '—'} · team ${s.team || '—'} (self-declared, not authenticated)`],
                  ]}
                />
              </section>

              {kind === 'ci' || s.ci ? (
                <section aria-label="CI run" className="border-b border-line pb-1">
                  <SectionHeader title="CI run" meta={`reported by ${reportedBy ? `the CI identity ${reportedBy}` : 'the CI system'}; claims, not verified against the forge`} />
                  {ciRows.length === 0 ? (
                    <p className="m-0 px-6 pb-3 text-fg-3">No CI context reported.</p>
                  ) : (
                    <Facts rows={ciRows.map((x): [ReactNode, ReactNode] => [x.label, <Claimed by={reportedBy}>{x.value}</Claimed>])} />
                  )}
                  <p className="m-0 px-6 pb-2 text-xs text-fg-3">The commit each request verified is shown per request below; only that commit binding was checked by the server from content.</p>
                </section>
              ) : null}

              {d.gate_now ? (
                <section aria-label="Gate for the current workspace" className="border-b border-line pb-2">
                  <SectionHeader
                    title="Gate for the workspace as it is now"
                    meta={d.gate_now.mode === 'observed' ? 'observed (stat-validated), read-only; viewing never starts verification' : 'evaluated read-only; viewing never starts verification'}
                  />
                  <GateVerdicts gate={d.gate_now} />
                </section>
              ) : d.gate_now_error ? (
                <p className="m-0 border-b border-line px-6 py-3 text-xs text-fg-3">Gate for the current workspace is not available: {d.gate_now_error}</p>
              ) : null}

              <section aria-label="Snapshots" className="border-b border-line pb-2">
                <SectionHeader title="Snapshots" meta={`${snaps.length} distinct · content hashes of the verified workspace`} />
                {snaps.length === 0 ? (
                  <p className="m-0 px-6 pb-3 text-fg-3">No snapshot verified yet.</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>#</TableHead>
                        <TableHead>Snapshot</TableHead>
                        <TableHead>Files</TableHead>
                        <TableHead>First verified</TableHead>
                        <TableHead>Requests</TableHead>
                        <TableHead>Latest result</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {[...snaps].reverse().map((x) => (
                        <TableRow key={x.hash}>
                          <TableCell className="font-mono text-xs">s{x.ordinal}</TableCell>
                          <TableCell className="font-mono text-xs" title={x.hash}>
                            {shortHash(x.hash)}
                            {d.gate_now?.snapshot === x.hash ? <span className="pl-2 text-fg-3">current workspace</span> : null}
                          </TableCell>
                          <TableCell>
                            {x.files} · {formatBytes(x.bytes)}
                          </TableCell>
                          <TableCell>
                            <When at={x.firstSeen} />
                          </TableCell>
                          <TableCell>{x.requests.length}</TableCell>
                          <TableCell>
                            <OutcomeLabel outcome={requestOutcome(x.latest)} />
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </section>

              <section aria-label="Verification requests" className="border-b border-line pb-2">
                <SectionHeader title="Verification requests" meta={d.requests_total > d.requests.length ? `latest ${d.requests.length} of ${d.requests_total}` : `${d.requests_total}`} />
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Request</TableHead>
                      <TableHead>Trigger</TableHead>
                      <TableHead>Snapshot</TableHead>
                      <TableHead>Outcome</TableHead>
                      <TableHead>Required checks</TableHead>
                      <TableHead>Results</TableHead>
                      <TableHead>Notes</TableHead>
                      <TableHead>Created</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {d.requests.map((q) => {
                      const c = countChecks(q.checks);
                      return (
                        <TableRow key={q.id}>
                          <TableCell>
                            <Id id={q.id} to={`/verifications?request=${q.id}`} />
                          </TableCell>
                          <TableCell className="text-fg-2">{q.trigger ?? 'manual'}</TableCell>
                          <TableCell className="font-mono text-xs">
                            {shortHash(q.snapshot)}
                            {sourceShort(q.source) ? (
                              <div className={sourceShort(q.source)?.verified ? 'text-[11px] text-fg-3' : 'text-[11px] text-fail'} title={q.source?.commit}>
                                {sourceShort(q.source)?.label}
                              </div>
                            ) : null}
                          </TableCell>
                          <TableCell>
                            <span className="inline-flex items-center gap-2">
                              <OutcomeLabel outcome={requestOutcome(q)} />
                              {q.gate === 'ci' ? <CiGateTag /> : null}
                            </span>
                          </TableCell>
                          <TableCell className="text-xs">
                            <span className="inline-flex flex-wrap gap-x-3">
                              {q.checks
                                .filter((x) => x.required)
                                .map((x) => (
                                  <span key={x.check} className="inline-flex items-center gap-1">
                                    <span className="text-fg-3">{x.check}</span> <CheckStatusLabel status={x.status} />
                                    <ProvenanceBadges check={x} />
                                  </span>
                                ))}
                            </span>
                            <span className="sr-only">
                              {c.passed} passed, {c.failed} failed
                            </span>
                          </TableCell>
                          <TableCell className="text-xs text-fg-3">{dispositionCounts(q.checks)}</TableCell>
                          <TableCell className="whitespace-normal text-xs text-fg-3">
                            {[
                              q.mode === 'incremental' ? 'incremental' : '',
                              q.no_reuse ? 'fresh execution (no reuse)' : '',
                              q.superseded_by ? `superseded by ${q.superseded_by}` : '',
                              q.optional_failed?.length ? `optional failed: ${q.optional_failed.join(', ')}` : '',
                              q.policy_mismatch ? 'workspace policy differs (approved used)' : '',
                            ]
                              .filter(Boolean)
                              .join(' · ') || '—'}
                          </TableCell>
                          <TableCell>
                            <When at={q.created_at} />
                          </TableCell>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              </section>

              <section aria-label="Event timeline" className="pb-4">
                <SectionHeader title="Event timeline" meta={`latest ${d.events.length} events of this session`} />
                <ul className="m-0 list-none p-0">
                  {[...d.events].reverse().map((e) => (
                    <li key={e.seq} className="grid min-h-[32px] grid-cols-[72px_190px_minmax(0,1fr)] items-center gap-3 border-t border-line px-6 text-[13px]">
                      <span className="text-xs">
                        <When at={e.time} />
                      </span>
                      <span className="truncate text-fg-2">{eventLabel(e)}</span>
                      <span className="truncate text-xs text-fg-3">
                        {e.request ? <Id id={e.request} /> : null} {eventDetail(e)}
                      </span>
                    </li>
                  ))}
                </ul>
              </section>
            </>
          );
        }}
      </LiveView>
    </>
  );
}
