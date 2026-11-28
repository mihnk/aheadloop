import { useState } from 'react';
import { Link } from 'react-router';
import { QUEUE_BASIS_LABEL, type SnapshotRef, type VerificationRun } from '@/domain';
import { ExecutionStatusLabel, ValidityLabel } from '@/components/status/Status';
import { Button } from '@/components/ui/button';
import { formatClock, formatDuration, secondsBetween } from '@/logic/format';
import { resolveValidity } from '@/logic/validity';

interface Props {
  run: VerificationRun;
  current: SnapshotRef;
  now: Date;
  dependsOn: string[];
}

/** Details for one run: structured findings first, raw log on demand. */
export function RunInspector({ run, current, now, dependsOn }: Props) {
  const [rawOpen, setRawOpen] = useState(false);
  const v = resolveValidity(run, current);
  const ranOn = run.evidenceSnapshot ?? run.snapshot;
  const window = run.startedAt ? `${formatClock(run.queuedAt ?? run.startedAt, true)} → ${run.finishedAt ? formatClock(run.finishedAt, true) : 'running'}` : run.queuedAt ? `queued ${formatClock(run.queuedAt, true)}` : '—';
  const eta = run.status === 'running' && run.startedAt && run.expectedSeconds ? Math.max(0, run.expectedSeconds - secondsBetween(run.startedAt, now)) : null;

  return (
    <>
      <div className="flex min-h-11 flex-wrap items-center gap-3 border-b border-line px-6">
        <h2 className="m-0 font-mono text-[13px] font-semibold">{run.check}</h2>
        <span className="font-mono text-xs text-fg-3">
          {run.status === 'reused' ? `s${run.snapshot.ordinal} ← evidence from s${ranOn.ordinal}` : `s${ranOn.ordinal} ${ranOn.sha}`}
        </span>
      </div>
      <div className="flex flex-col gap-4 px-6 py-3.5">
        <div className="flex flex-wrap gap-4">
          <ExecutionStatusLabel status={run.status} />
          <ValidityLabel validity={v} current={current} />
          {eta !== null ? <span className="text-xs text-fg-3">ETA ≈ {formatDuration(eta)}</span> : null}
        </div>

        {v.kind === 'stale' ? <p className="m-0 text-xs text-fg-2">This result describes s{v.ranOn.ordinal}, not s{current.ordinal}. It is kept as history and never counts toward the gate.</p> : null}
        {v.kind === 'unknown' ? <p className="m-0 text-xs text-fg-2">{v.reason}</p> : null}

        {run.findings.length ? (
          <div className="flex flex-col gap-2.5" aria-label="Structured findings">
            {run.findings.map((f) => (
              <div key={f.title + (f.location ?? '')} className={f.severity === 'error' || f.severity === 'high' ? 'flex flex-col gap-0.5 border-l-2 border-fail pl-2.5' : 'flex flex-col gap-0.5 border-l-2 border-line-strong pl-2.5'}>
                <span className="font-mono text-xs text-fg">{f.title}</span>
                <span className="text-fg-2">{f.message}</span>
                <span className="font-mono text-xs text-fg-3">
                  {[f.location, f.relatedChange].filter(Boolean).join(' · ')}
                </span>
              </div>
            ))}
          </div>
        ) : null}

        <dl className="m-0 grid grid-cols-[96px_minmax(0,1fr)] gap-x-3 gap-y-2 text-xs">
          <dt className="text-fg-3">Window</dt>
          <dd className="m-0 font-mono">{window}</dd>
          <dt className="text-fg-3">Executor</dt>
          <dd className="m-0">{run.backend ?? 'not executed (reused)'}</dd>
          <dt className="text-fg-3">Queue</dt>
          <dd className="m-0">
            {formatDuration(run.scheduler.queuedSeconds)} · {QUEUE_BASIS_LABEL[run.scheduler.basis]}
          </dd>
          <dt className="text-fg-3">Inputs</dt>
          <dd className="m-0 break-all font-mono">{run.inputHash}</dd>
          <dt className="text-fg-3">Depends on</dt>
          <dd className="m-0 font-mono">{dependsOn.join(', ') || '—'}</dd>
          <dt className="text-fg-3">Evidence</dt>
          <dd className="m-0 font-mono">{run.evidenceId ?? 'none'}</dd>
          <dt className="text-fg-3">Feedback</dt>
          <dd className="m-0">{run.feedback ? `${run.feedback.channel.toUpperCase()} at ${formatClock(run.feedback.deliveredAt, true)} · ${(run.feedback.latencyMs / 1000).toFixed(1)}s after result` : 'not delivered yet'}</dd>
          <dt className="text-fg-3">Scheduler</dt>
          <dd className="m-0 text-fg-2">{run.scheduler.decision}</dd>
          {run.sessions.length > 1 ? (
            <>
              <dt className="text-fg-3">Shared with</dt>
              <dd className="m-0 flex flex-wrap gap-2 font-mono">
                {run.sessions.map((s) => (
                  <Link key={s} to={`/sessions/${s}`} className="hover:underline">
                    {s}
                  </Link>
                ))}
              </dd>
            </>
          ) : null}
        </dl>

        <div>
          <Button onClick={() => setRawOpen((o) => !o)} aria-expanded={rawOpen}>
            {rawOpen ? 'Hide raw log' : 'Raw log'}
          </Button>
          {rawOpen ? <pre className="mt-2.5 overflow-x-auto rounded-md border border-line bg-code px-3 py-2.5 font-mono text-[11px] leading-relaxed text-fg-2">{run.log}</pre> : null}
        </div>
        <Link to={`/verifications?q=${encodeURIComponent(run.id)}`} className="text-xs text-fg-3 hover:text-fg">
          Open in Verifications →
        </Link>
      </div>
    </>
  );
}
