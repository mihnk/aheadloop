import type { IsoTimestamp, Seconds } from '@/domain';

/** Workspace display timezone. A real deployment would read this from settings. */
export const DISPLAY_TIME_ZONE = 'Europe/Istanbul';

const clockFmt = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', timeZone: DISPLAY_TIME_ZONE });
const clockSecFmt = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', second: '2-digit', timeZone: DISPLAY_TIME_ZONE });
const dateFmt = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short', timeZone: DISPLAY_TIME_ZONE });

export function formatDuration(seconds: Seconds | null | undefined): string {
  if (seconds == null || !Number.isFinite(seconds)) return '—';
  const s = Math.round(seconds);
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, '0')}s`;
  return `${Math.floor(s / 3600)}h ${String(Math.floor((s % 3600) / 60)).padStart(2, '0')}m`;
}

/** Coarse duration for long spans: "48m", "1h 12m". */
export function formatSpan(seconds: Seconds): string {
  const m = Math.round(seconds / 60);
  if (m < 60) return `${m}m`;
  if (m < 24 * 60) return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, '0')}m`;
  return `${Math.floor(m / 1440)}d ${Math.floor((m % 1440) / 60)}h`;
}

export function formatClock(iso: IsoTimestamp, withSeconds = false): string {
  return (withSeconds ? clockSecFmt : clockFmt).format(new Date(iso));
}

export function formatDate(iso: IsoTimestamp): string {
  return dateFmt.format(new Date(iso));
}

export function formatAgo(iso: IsoTimestamp, now: Date): string {
  const s = Math.max(0, Math.round((now.getTime() - Date.parse(iso)) / 1000));
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return formatDate(iso);
}

export function secondsBetween(from: IsoTimestamp, to: IsoTimestamp | Date): Seconds {
  const end = typeof to === 'string' ? Date.parse(to) : to.getTime();
  return Math.max(0, (end - Date.parse(from)) / 1000);
}

export function formatPercent(ratio: number, digits = 1): string {
  return `${(ratio * 100).toFixed(digits)}%`;
}

export function formatInt(n: number): string {
  return n.toLocaleString('en-US');
}

/** Relative change, "+54%" / "−60%". Uses a true minus sign. */
export function formatChange(current: number, baseline: number): string {
  if (baseline === 0) return '—';
  const delta = Math.round(((current - baseline) / baseline) * 100);
  return `${delta > 0 ? '+' : delta < 0 ? '−' : ''}${Math.abs(delta)}%`;
}
