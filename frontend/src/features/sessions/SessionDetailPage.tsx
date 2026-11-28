import { useState } from 'react';
import { Link, useParams, useSearchParams } from 'react-router';
import { AGENT_PROVIDER_LABEL, FEEDBACK_CHANNEL_LABEL, type SessionDetail, type SnapshotRef, type VerificationRun } from '@/domain';
import { DataState } from '@/components/data/DataState';
import { Key, Segmented } from '@/components/data/Filters';
import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { EmptyState, LoadingRows, LoadingStrip } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { ActivityLabel, ExecutionStatusLabel, GateLabel, ValidityLabel } from '@/components/status/Status';
import { SessionTimeline } from '@/components/timeline/SessionTimeline';
import { Button } from '@/components/ui/button';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useNow } from '@/hooks/useNow';
import { useResource } from '@/hooks/useResource';
import { isServiceError } from '@/services/errors';
import { formatClock, formatDuration, formatSpan, secondsBetween } from '@/logic/format';
import { evaluateGate, latestRunFor } from '@/logic/gate';
import { resolveValidity } from '@/logic/validity';
import { cn } from '@/lib/utils';
import { RunInspector } from './RunInspector';

function currentOf(d: SessionDetail): SnapshotRef {
  const s = d.snapshots[d.snapshots.length - 1];
  return s ? { id: s.id, ordinal: s.ordinal, sha: s.sha } : { id: '', ordinal: 0, sha: '' };
}

function runDuration(r: VerificationRun, now: Date): string {
  if (r.status === 'reused' || !r.startedAt) return '—';
  const secs = secondsBetween(r.startedAt, r.finishedAt ?? now);
  return r.finishedAt ? formatDuration(secs) : `${formatDuration(secs)}…`;
}

export function SessionDetailPage() {
  const { sessionId = '' } = useParams();
  const now = useNow();
  const detail = useResource((s) => s.sessions.get(sessionId), ['session', sessionId]);

  if (detail.status === 'error' && isServiceError(detail.error) && detail.error.code === 'not-found') return <SessionNotFound id={sessionId} />;

  return (
    <DataState
      resource={detail}
      loading={
        <>
          <PageHeader title={<span className="font-mono text-[13px]">{sessionId}</span>} parent={{ label: 'Agent Sessions', to: '/sessions' }} />
          <LoadingStrip />
          <LoadingRows rows={9} label="Loading timeline" />
        </>
      }
    >
      {(d) => <SessionDetailView d={d} now={now} />}
    </DataState>
  );
}

/** Shown by the router for unknown ids (the service rejects with not-found). */
export function SessionNotFound({ id }: { id: string }) {
  return (
    <>
      <PageHeader title={<span className="font-mono text-[13px]">{id}</span>} parent={{ label: 'Agent Sessions', to: '/sessions' }} />
      <EmptyState title="Session not found" action={<Link to="/sessions" className="underline underline-offset-4">Back to sessions</Link>}>
        It may belong to another workspace, or its history has expired.
      </EmptyState>
    </>
  );
}

function SessionDetailView({ d, now }: { d: SessionDetail; now: Date }) {
  const current = currentOf(d);
  const gate = evaluateGate(d.requiredChecks, d.runs, current);
  const [params, setParams] = useSearchParams();
  const [scope, setScope] = useState<'current' | 'all'>('current');

  const latest = d.requiredChecks.map((c) => latestRunFor(d.runs, c, current)).filter((r): r is VerificationRun => Boolean(r));
  const defaultRun = latest.find((r) => r.status === 'failed') ?? latest.find((r) => r.status === 'running') ?? latest[0];
  const selectedId = params.get('run') ?? defaultRun?.id ?? null;
  const selected = d.runs.find((r) => r.id === selectedId) ?? defaultRun ?? null;
  const select = (id: string) =>
    setParams(
      (p) => {
        const n = new URLSearchParams(p);
        n.set('run', id);
        return n;
      },
      { replace: true },
    );

  const rows = scope === 'current' ? latest : [...d.runs].sort((a, b) => (b.startedAt ?? b.queuedAt ?? '').localeCompare(a.startedAt ?? a.queuedAt ?? ''));
  const cur = d.snapshots[d.snapshots.length - 1];
  const sessionSeconds = secondsBetween(d.startedAt, d.endedAt ?? now);
  const waits = d.agentTimeline.filter((s) => s.kind === 'blocked').length;
  const reused = d.runs.filter((r) => r.status === 'reused').length;
  const cancelled = d.runs.filter((r) => r.status === 'cancelled').length;
  const firstOnCurrent = d.runs
    .filter((r) => r.snapshot.id === current.id && r.feedback && r.status !== 'reused')
    .sort((a, b) => (a.feedback?.deliveredAt ?? '').localeCompare(b.feedback?.deliveredAt ?? ''))[0];

  return (
    <>
      <PageHeader
        title={<span className="font-mono text-[13px]">{d.id}</span>}
        parent={{ label: 'Agent Sessions', to: '/sessions' }}
        meta={
          <span className="flex flex-wrap items-center gap-3">
            <ActivityLabel activity={d.activity} />
            {d.verifying ? (
              <span className="inline-flex items-center gap-1.5 text-fg-2">
                <span aria-hidden className="size-1.5 rounded-full bg-run" />
                verifying s{d.currentSnapshot.ordinal}
              </span>
            ) : null}
            <GateLabel gate={gate} />
            <span className="text-xs text-fg-3">
              {d.clientName ?? AGENT_PROVIDER_LABEL[d.provider]} · {d.repository.split('/')[1]} · <span className="font-mono">{d.workspace}</span> · {formatSpan(sessionSeconds)}
            </span>
          </span>
        }
      />

      <MetricStrip>
        <MetricCell
          label={d.lifecycle === 'active' ? 'Current snapshot' : 'Final snapshot'}
          mono
          value={
            <>
              s{current.ordinal} <span className="text-fg-3">{current.sha}</span>
            </>
          }
          sub={cur ? `${cur.filesChanged} files · +${cur.additions} −${cur.deletions}` : ''}
        />
        <MetricCell
          label="Final gate"
          value={`${gate.satisfied}/${gate.required}`}
          sub={
            gate.passed ? (
              'passed'
            ) : (
              <>
                {gate.failing.length ? <span className="text-fail">{gate.failing.join(', ')} failing</span> : null}
                {gate.failing.length && gate.running.length ? ' · ' : ''}
                {gate.running.length ? `${gate.running.length} running` : ''}
                {gate.missing.length ? `${gate.failing.length || gate.running.length ? ' · ' : ''}${gate.missing.length} not yet run` : ''}
                {gate.unknown.length ? `${gate.failing.length || gate.running.length || gate.missing.length ? ' · ' : ''}${gate.unknown.length} unknown` : ''}
              </>
            )
          }
        />
        <MetricCell label="Blocked" value={formatDuration(d.blockedTotal)} sub={`${Math.round((d.blockedTotal / Math.max(1, sessionSeconds)) * 100)}% of session · ${waits} wait${waits === 1 ? '' : 's'}`} />
        <MetricCell label={`First feedback on s${current.ordinal}`} value={firstOnCurrent?.feedback && cur ? formatDuration(secondsBetween(cur.capturedAt, firstOnCurrent.feedback.deliveredAt)) : '—'} sub={firstOnCurrent ? `${firstOnCurrent.check}${firstOnCurrent.feedback ? `, via ${FEEDBACK_CHANNEL_LABEL[firstOnCurrent.feedback.channel]}` : ''}` : 'no result yet'} />
        <MetricCell label="Runs avoided" value={reused + cancelled} sub={`${reused} reused · ${cancelled} cancelled`} />
      </MetricStrip>

      <section aria-label="Revision-aware timeline" className="border-b border-line pb-4">
        <SectionHeader title="Timeline">
          <Key swatch="bg-ok" label="passed on current" />
          <Key swatch="hatch-ok" label="passed on older snapshot" />
          <Key swatch="bg-fail" label="failed" />
          <Key swatch="shadow-[inset_0_0_0_1.5px_var(--reuse)]" label="reused" />
          <Key swatch="hatch-muted" label="superseded" />
          <Key swatch="bg-run" label="running" />
          <Key swatch="queue-dashes" label="queued" />
        </SectionHeader>
        <SessionTimeline detail={d} current={current} now={now} selectedRunId={selected?.id ?? null} onSelect={select} />
      </section>

      <div className="flex flex-1 flex-wrap items-stretch">
        <section aria-label="Verification state" className="min-w-0 flex-[999_1_620px]">
          <SectionHeader title="Verification state">
            <Segmented
              label="Scope"
              value={scope}
              onChange={setScope}
              options={[
                { value: 'current', label: `s${current.ordinal} only` },
                { value: 'all', label: `All runs · ${d.runs.length}` },
              ]}
            />
          </SectionHeader>
          <Table className="min-w-[640px]">
            <TableHeader>
              <TableRow>
                <TableHead>Check</TableHead>
                <TableHead>Ran on</TableHead>
                <TableHead>Execution</TableHead>
                <TableHead>Applies to</TableHead>
                <TableHead>Depends on</TableHead>
                <TableHead className="text-right">Duration</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => {
                const v = resolveValidity(r, current);
                const ranOn = r.evidenceSnapshot ?? r.snapshot;
                const def = d.checks.find((c) => c.name === r.check);
                return (
                  <TableRow key={r.id} data-state={r.id === selected?.id ? 'selected' : undefined} className="cursor-pointer hover:bg-hover" onClick={() => select(r.id)}>
                    <TableCell>
                      <button type="button" className="font-mono text-xs text-fg hover:underline" onClick={(e) => { e.stopPropagation(); select(r.id); }}>
                        {r.check}
                      </button>
                    </TableCell>
                    <TableCell className="font-mono text-xs">
                      s{ranOn.ordinal} <span className="text-fg-3">{ranOn.sha}</span>
                    </TableCell>
                    <TableCell>
                      <ExecutionStatusLabel status={r.status} />
                    </TableCell>
                    <TableCell>
                      <ValidityLabel validity={v} current={current} />
                    </TableCell>
                    <TableCell className="font-mono text-xs text-fg-3">{def?.dependsOn.join(', ') || '—'}</TableCell>
                    <TableCell className="text-right font-mono text-xs text-fg-2">{runDuration(r, now)}</TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
          <p className="m-0 px-6 py-3 text-xs text-fg-3">
            “Applies to” says which snapshot a result describes, not whether it passed. Only passed results that apply to s{current.ordinal} and reuse recorded for s{current.ordinal} count toward the gate. <span className="hatch rounded-[2px] px-1.5 py-0.5">stale</span> results never do.
          </p>
        </section>

        <aside aria-label="Run inspector" className={cn('flex min-w-[300px] flex-[1_1_360px] flex-col border-line max-lg:border-t lg:border-l')}>
          {selected ? <RunInspector key={selected.id} run={selected} current={current} now={now} dependsOn={d.checks.find((c) => c.name === selected.check)?.dependsOn ?? []} /> : <p className="px-6 py-4 text-fg-3">Select a run.</p>}
        </aside>
      </div>

      {d.lifecycle === 'active' && d.activity === 'offline' ? (
        <div role="status" className="border-t border-line bg-sub px-6 py-2.5 text-xs text-fg-2">
          Agent offline since {formatClock(d.agentTimeline[d.agentTimeline.length - 1]?.from ?? d.startedAt)}. {d.heldRuns} runs are held for a 15-minute grace period; results resume when it reconnects.
          <Button variant="link" className="ml-2" asChild>
            <Link to="/execution">See scheduler decisions</Link>
          </Button>
        </div>
      ) : null}
    </>
  );
}
