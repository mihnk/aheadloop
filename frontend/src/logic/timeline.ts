import type { IsoTimestamp } from '@/domain';

/** Maps timestamps onto a [0,1] horizontal track. */
export interface TimeScale {
  start: number;
  end: number;
  /** Fraction of the track, clamped. */
  x: (iso: IsoTimestamp | Date) => number;
  /** Width fraction between two instants, clamped to the window. */
  w: (from: IsoTimestamp | Date, to: IsoTimestamp | Date) => number;
}

const toMs = (t: IsoTimestamp | Date) => (typeof t === 'string' ? Date.parse(t) : t.getTime());

export function timeScale(start: IsoTimestamp | Date, end: IsoTimestamp | Date): TimeScale {
  const s = toMs(start);
  const e = toMs(end);
  const span = Math.max(1, e - s);
  const clamp = (v: number) => Math.max(0, Math.min(1, v));
  return {
    start: s,
    end: e,
    x: (t) => clamp((toMs(t) - s) / span),
    w: (a, b) => Math.max(0, clamp((toMs(b) - s) / span) - clamp((toMs(a) - s) / span)),
  };
}

export function asPercent(fraction: number): string {
  return `${(fraction * 100).toFixed(3)}%`;
}

/** Evenly spaced ticks across a window. */
export function ticks(start: Date, end: Date, count: number): Date[] {
  const s = start.getTime();
  const step = (end.getTime() - s) / (count - 1);
  return Array.from({ length: count }, (_, i) => new Date(s + i * step));
}

/** Merge overlapping intervals (used to draw a single "verifying" lane). */
export function mergeIntervals(intervals: { from: IsoTimestamp; to: IsoTimestamp }[]): { from: IsoTimestamp; to: IsoTimestamp }[] {
  const sorted = [...intervals].sort((a, b) => a.from.localeCompare(b.from));
  const out: { from: IsoTimestamp; to: IsoTimestamp }[] = [];
  for (const iv of sorted) {
    const last = out[out.length - 1];
    if (last && Date.parse(iv.from) <= Date.parse(last.to)) {
      if (Date.parse(iv.to) > Date.parse(last.to)) last.to = iv.to;
    } else out.push({ ...iv });
  }
  return out;
}
