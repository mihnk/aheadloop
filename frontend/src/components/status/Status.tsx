import type { ReactNode } from 'react';
import type { AgentActivity, ConnectionStatus, ExecutionStatus, GateEvaluation, SnapshotRef, Validity } from '@/domain';
import { gateLabel, gateState } from '@/logic/gate';
import { validityLabel } from '@/logic/validity';
import { cn } from '@/lib/utils';
import { Dot, Label as SharedLabel, type DotStyle } from './Primitives';

/**
 * Status semantics (see Design system): dot + word. Colour only escalates
 * the text for failed and blocked; everything else stays neutral.
 */
function Label({ dot, text, tone = 'neutral', className }: { dot: ReactNode; text: string; tone?: 'neutral' | 'fail' | 'block' | 'muted'; className?: string }) {
  return (
    <SharedLabel dot={dot} tone={tone} {...(className ? { className } : {})}>
      {text}
    </SharedLabel>
  );
}

const EXEC: Record<ExecutionStatus, { color: string; style: DotStyle; tone: 'neutral' | 'fail' | 'muted' }> = {
  pending: { color: 'var(--line-strong)', style: 'ring', tone: 'muted' },
  running: { color: 'var(--run)', style: 'solid', tone: 'neutral' },
  passed: { color: 'var(--ok)', style: 'solid', tone: 'neutral' },
  failed: { color: 'var(--fail)', style: 'solid', tone: 'fail' },
  reused: { color: 'var(--reuse)', style: 'ring', tone: 'neutral' },
  cancelled: { color: 'var(--fg-3)', style: 'solid', tone: 'muted' },
  unknown: { color: 'var(--fg-3)', style: 'square', tone: 'muted' },
};

export function ExecutionStatusLabel({ status, className }: { status: ExecutionStatus; className?: string }) {
  const s = EXEC[status];
  return <Label dot={<Dot color={s.color} style={s.style} />} text={status} tone={s.tone} {...(className ? { className } : {})} />;
}

/**
 * Applicability ("which snapshot does this result describe"), always
 * text-first and never in a pass/fail colour, so it cannot be mistaken for
 * the execution outcome. Pass `current` to name the snapshot.
 */
export function ValidityLabel({ validity, current, className }: { validity: Validity; current?: SnapshotRef; className?: string }) {
  const text = validityLabel(validity, current);
  switch (validity.kind) {
    case 'valid':
      return <span className={cn('text-fg-2', className)}>{text}</span>;
    case 'reused':
      return <span className={cn('text-reuse', className)}>{text}</span>;
    case 'stale':
      return <span className={cn('hatch rounded-[2px] px-1.5 py-0.5 text-fg-3', className)} title="Ran on an older snapshot — never counts toward the gate">{text}</span>;
    case 'superseded':
      return <Label dot={<Dot color="var(--fg-3)" style="ring" />} text={text} tone="muted" {...(className ? { className } : {})} />;
    case 'pending':
      return <span className={cn('text-fg-3', className)}>{text}</span>;
    case 'unknown':
      return <span className={cn('text-fg-3', className)} title={validity.reason}>{text}</span>;
  }
}

const ACT: Record<AgentActivity, { color: string; style: DotStyle; tone: 'neutral' | 'block' | 'muted' }> = {
  developing: { color: 'var(--dev)', style: 'solid', tone: 'neutral' },
  blocked: { color: 'var(--block)', style: 'solid', tone: 'block' },
  idle: { color: 'var(--line-strong)', style: 'ring', tone: 'muted' },
  offline: { color: 'var(--fg-3)', style: 'solid', tone: 'muted' },
  ended: { color: 'var(--line-strong)', style: 'ring', tone: 'muted' },
};

export function ActivityLabel({ activity }: { activity: AgentActivity }) {
  const a = ACT[activity];
  return <Label dot={<Dot color={a.color} style={a.style} />} text={activity} tone={a.tone} />;
}

const CONN: Record<ConnectionStatus, { color: string; style: DotStyle; tone: 'neutral' | 'fail' | 'muted'; text: string }> = {
  connected: { color: 'var(--ok)', style: 'solid', tone: 'neutral', text: 'connected' },
  disconnected: { color: 'var(--fail)', style: 'solid', tone: 'fail', text: 'disconnected' },
  experimental: { color: 'var(--reuse)', style: 'ring', tone: 'neutral', text: 'experimental' },
  planned: { color: 'var(--line-strong)', style: 'ring', tone: 'muted', text: 'planned' },
  unsupported: { color: 'var(--fg-3)', style: 'solid', tone: 'muted', text: 'unsupported' },
  'not-connected': { color: 'var(--line-strong)', style: 'ring', tone: 'muted', text: 'not connected' },
};

export function ConnectionLabel({ status }: { status: ConnectionStatus }) {
  const c = CONN[status];
  return <Label dot={<Dot color={c.color} style={c.style} />} text={c.text} tone={c.tone} />;
}

/** Gate state derived from the evaluation (never from session lifecycle). */
export function GateLabel({ gate }: { gate: GateEvaluation }) {
  const state = gateState(gate);
  const text = gateLabel(gate);
  const detail = [
    gate.failing.length ? `failing: ${gate.failing.join(', ')}` : '',
    gate.unknown.length ? `unknown: ${gate.unknown.join(', ')}` : '',
    gate.running.length ? `running: ${gate.running.join(', ')}` : '',
    gate.missing.length ? `no result: ${gate.missing.join(', ')}` : '',
    gate.required === 0 ? 'no required checks evaluated' : '',
  ]
    .filter(Boolean)
    .join(' · ');
  const title = `${gate.satisfied}/${gate.required} required checks satisfied on s${gate.snapshot.ordinal}${detail ? ` · ${detail}` : ''}`;
  switch (state) {
    case 'passed':
      return <span title={title}><Label dot={<Dot color="var(--ok)" />} text={text} /></span>;
    case 'failed':
      return <span title={title}><Label dot={<Dot color="var(--fail)" />} text={text} tone="fail" /></span>;
    case 'pending':
      return <span title={title}><Label dot={<Dot color="var(--line-strong)" style="ring" />} text={text} tone="muted" /></span>;
    case 'unknown':
      return <span title={title}><Label dot={<Dot color="var(--fg-3)" style="square" />} text={text} tone="muted" /></span>;
  }
}
