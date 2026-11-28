import type { ReactNode } from 'react';
import type { SessionDetail, SnapshotRef, Validity, VerificationRun } from '@/domain';
import { formatClock } from '@/logic/format';
import { evaluateGate, gatePassedAt } from '@/logic/gate';
import { asPercent, ticks as makeTicks, timeScale } from '@/logic/timeline';
import { resolveValidity, validityLabel } from '@/logic/validity';
import { cn } from '@/lib/utils';

const LABEL_W = 170;
const GAP = 16;

/** Visual encoding: solid = true now, hatched = true for an older snapshot. */
function barClass(run: VerificationRun, v: Validity): string {
  switch (v.kind) {
    case 'valid':
      return run.status === 'failed' ? 'bg-fail' : 'bg-ok';
    case 'reused':
      return 'shadow-[inset_0_0_0_1.5px_var(--reuse)]';
    case 'stale':
      return run.status === 'failed' ? 'hatch-fail' : 'hatch-ok';
    case 'superseded':
      return 'hatch-muted';
    case 'pending':
      return run.status === 'running' ? 'bg-run' : 'queue-dashes';
    case 'unknown':
      return 'border border-dashed border-fg-3';
  }
}

interface Props {
  detail: SessionDetail;
  current: SnapshotRef;
  now: Date;
  selectedRunId: string | null;
  onSelect: (runId: string) => void;
}

export function SessionTimeline({ detail, current, now, selectedRunId, onSelect }: Props) {
  const end = detail.endedAt ? new Date(detail.endedAt) : now;
  const span = end.getTime() - Date.parse(detail.startedAt);
  const scale = timeScale(detail.startedAt, new Date(end.getTime() + span * 0.06));
  const tickTimes = makeTicks(new Date(detail.startedAt), end, 9);
  const snaps = detail.snapshots;

  const grid = (
    <span aria-hidden>
      {snaps.map((s) => (
        <span key={s.id} className="absolute inset-y-0 w-px bg-line" style={{ left: asPercent(scale.x(s.capturedAt)) }} />
      ))}
    </span>
  );

  // Gate lane: per snapshot window, did the gate ever pass on that snapshot?
  const gateSegs = snaps.map((s, i) => {
    const ref = { id: s.id, ordinal: s.ordinal, sha: s.sha };
    const next = snaps[i + 1];
    const winEnd = next ? next.capturedAt : end.toISOString();
    const passedAt = gatePassedAt(detail.requiredChecks, detail.runs, ref);
    const isCurrent = s.id === current.id;
    const ev = isCurrent ? evaluateGate(detail.requiredChecks, detail.runs, ref) : null;
    return { s, ref, winEnd, passedAt: passedAt && passedAt <= winEnd ? passedAt : null, isCurrent, ev };
  });

  const feedback = detail.runs.filter((r) => r.feedback && r.status !== 'reused');

  return (
    <div className="overflow-x-auto px-6">
      <div className="relative min-w-[880px]">
        <Row label={<span className="text-xs text-fg-3">Snapshots</span>}>
          {snaps.map((s) => {
            const cur = s.id === current.id;
            return (
              <span key={s.id} className={cn('absolute top-2 whitespace-nowrap border-l-2 pl-1.5 font-mono text-[11px] leading-[14px]', cur ? 'border-fg text-fg' : 'border-line-strong text-fg-3')} style={{ left: asPercent(scale.x(s.capturedAt)) }} title={`${s.sha} · ${formatClock(s.capturedAt, true)} · ${s.changedPaths.join(', ')}`}>
                s{s.ordinal}
              </span>
            );
          })}
        </Row>

        <Row label="Agent" border>
          {grid}
          {detail.agentTimeline.map((seg, i) => (
            <span
              key={i}
              title={seg.reason ?? seg.kind}
              className={cn('absolute top-[13px] h-2 rounded-[1px]', { 'bg-dev': seg.kind === 'developing', 'bg-block': seg.kind === 'blocked', 'bg-line-strong': seg.kind === 'idle', 'hatch-muted': seg.kind === 'offline' })}
              style={{ left: asPercent(scale.x(seg.from)), width: asPercent(scale.w(seg.from, seg.to)) }}
            />
          ))}
          {feedback.map((r) => (
            <span
              key={r.id}
              title={`Feedback ${formatClock(r.feedback?.deliveredAt ?? '', true)} · ${r.check} ${r.status} on s${r.snapshot.ordinal}`}
              className={cn('absolute top-1 size-[5px] -translate-x-1/2 rounded-full', r.status === 'failed' ? 'bg-fail' : r.snapshot.id === current.id || r.snapshot.ordinal === snaps.length ? 'bg-ok' : 'bg-fg-3')}
              style={{ left: asPercent(scale.x(r.feedback?.deliveredAt ?? r.finishedAt ?? detail.startedAt)) }}
            />
          ))}
        </Row>

        {detail.requiredChecks.map((check) => (
          <Row key={check} label={<span className="truncate font-mono text-xs text-fg-2">{check}</span>} border>
            {grid}
            {detail.runs
              .filter((r) => r.check === check)
              .map((r) => {
                const v = resolveValidity(r, current);
                const startT = r.startedAt ?? r.queuedAt ?? detail.startedAt;
                const endT = r.finishedAt ?? (r.status === 'running' || r.status === 'pending' ? end.toISOString() : startT);
                const selected = r.id === selectedRunId;
                return (
                  <span key={r.id}>
                    {r.queuedAt && r.startedAt && r.startedAt > r.queuedAt ? <span aria-hidden className="queue-dashes absolute top-2.5 h-2.5" style={{ left: asPercent(scale.x(r.queuedAt)), width: asPercent(scale.w(r.queuedAt, r.startedAt)) }} /> : null}
                    <button
                      type="button"
                      onClick={() => onSelect(r.id)}
                      aria-label={`${r.check} on s${r.snapshot.ordinal}: ${r.status}, ${validityLabel(v, current)}`}
                      aria-pressed={selected}
                      title={`${r.check} · s${r.snapshot.ordinal} · ${r.status} · ${validityLabel(v, current)}`}
                      className={cn('absolute top-[9px] h-3 min-w-[5px] cursor-pointer rounded-[1px]', barClass(r, v), selected && 'outline outline-[1.5px] outline-offset-2 outline-fg')}
                      style={{ left: asPercent(scale.x(r.startedAt ?? startT)), width: asPercent(scale.w(r.startedAt ?? startT, endT)) }}
                    />
                  </span>
                );
              })}
          </Row>
        ))}

        <Row label={<span className="font-medium">Final gate</span>} border strong>
          {gateSegs.map(({ s, winEnd, passedAt, isCurrent, ev }) => (
            <span key={s.id}>
              {passedAt ? (
                <span title={`Gate passed on s${s.ordinal} at ${formatClock(passedAt, true)}${isCurrent ? '' : ' — superseded, does not apply to the current snapshot'}`} className={cn('absolute top-[9px] h-4 rounded-[2px]', isCurrent ? 'bg-ok' : 'hatch-ok')} style={{ left: asPercent(scale.x(passedAt)), width: asPercent(scale.w(passedAt, winEnd)) }} />
              ) : null}
              {isCurrent && ev && !ev.passed ? (
                <span className="absolute top-[9px] flex h-4 items-center overflow-hidden whitespace-nowrap rounded-[2px] bg-line px-1.5 text-[11px]" style={{ left: asPercent(scale.x(s.capturedAt)), width: asPercent(scale.w(s.capturedAt, winEnd)) }} title="Gate not satisfied on the current snapshot">
                  <span className={ev.failing.length ? 'text-fail' : 'text-fg-2'}>
                    s{s.ordinal} · {ev.satisfied}/{ev.required}
                  </span>
                </span>
              ) : null}
            </span>
          ))}
        </Row>

        <div className="grid h-[18px] items-end" style={{ gridTemplateColumns: `${LABEL_W}px minmax(0,1fr)`, columnGap: GAP }} aria-hidden>
          <span />
          <span className="relative block h-3.5">
            {tickTimes.map((t) => (
              <span key={t.toISOString()} className="absolute -translate-x-1/2 font-mono text-[10.5px] text-fg-3" style={{ left: asPercent(scale.x(t)) }}>
                {formatClock(t.toISOString())}
              </span>
            ))}
          </span>
        </div>

        {!detail.endedAt ? (
          <span aria-hidden className="absolute bottom-[18px] top-0 border-l border-dashed border-fg-3" style={{ left: `calc(${LABEL_W + GAP}px + (100% - ${LABEL_W + GAP}px) * ${scale.x(now).toFixed(4)})` }} />
        ) : null}
      </div>
    </div>
  );
}

function Row({ label, children, border, strong }: { label: ReactNode; children: ReactNode; border?: boolean; strong?: boolean }) {
  return (
    <div className={cn('grid h-[30px] items-center', border && 'border-t', strong ? 'border-line-strong' : 'border-line')} style={{ gridTemplateColumns: `${LABEL_W}px minmax(0,1fr)`, columnGap: GAP }}>
      <span className="flex min-w-0 items-center">{label}</span>
      <div className="relative h-[30px]">{children}</div>
    </div>
  );
}
