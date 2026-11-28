import { useEffect, useState, type ReactNode } from 'react';
import { Link, Outlet } from 'react-router';
import { CloudOff, RefreshCw, TriangleAlert } from 'lucide-react';
import { SidebarFrame } from '@/components/layout/Sidebar';
import { Dot, Label, type DotStyle, type LabelTone } from '@/components/status/Primitives';
import { CommandBlock } from '@/components/data/CommandBlock';
import { EmptyState, LoadingRows } from '@/components/data/States';
import { Button } from '@/components/ui/button';
import { TooltipProvider } from '@/components/ui/tooltip';
import { cn } from '@/lib/utils';
import { formatAgo, formatClock, formatDate } from '@/logic/format';
import { isLiveError } from './client';
import type { CheckState, CheckStatus, Completion, GateResult, SchedulerView, SessionItem, SessionKind } from './contract';
import { useLiveContext } from './context';
import { checkTone, completionState, gateTone, outcomeTone, provenanceBadges, REQUEST_OUTCOME_LABEL, SESSION_KIND_LABEL, type RequestOutcome, type Tone } from './logic';
import type { SystemView } from './contract';
import type { LiveResource } from './useLive';
import { useLive } from './useLive';

/* ---------- labels (dot + word, as in the design system) ---------- */

const TONE_DOT: Record<Tone, { color: string; style: DotStyle; tone: LabelTone }> = {
  ok: { color: 'var(--ok)', style: 'solid', tone: 'neutral' },
  fail: { color: 'var(--fail)', style: 'solid', tone: 'fail' },
  run: { color: 'var(--run)', style: 'solid', tone: 'neutral' },
  block: { color: 'var(--block)', style: 'solid', tone: 'block' },
  muted: { color: 'var(--fg-3)', style: 'ring', tone: 'muted' },
  reuse: { color: 'var(--reuse)', style: 'ring', tone: 'reuse' },
};

export function ToneLabel({ tone, children, title }: { tone: Tone; children: ReactNode; title?: string }) {
  const t = TONE_DOT[tone];
  return (
    <Label dot={<Dot color={t.color} style={t.style} />} tone={t.tone} {...(title ? { title } : {})}>
      {children}
    </Label>
  );
}

export function CheckStatusLabel({ status, title }: { status: CheckStatus; title?: string }) {
  return (
    <ToneLabel tone={checkTone(status)} {...(title ? { title } : {})}>
      {status.replace('_', ' ')}
    </ToneLabel>
  );
}

export function OutcomeLabel({ outcome }: { outcome: RequestOutcome }) {
  return <ToneLabel tone={outcomeTone(outcome)}>{REQUEST_OUTCOME_LABEL[outcome]}</ToneLabel>;
}

export function GateStateLabel({ state, prefix = 'gate ' }: { state: GateResult['state'] | Completion['gate']; prefix?: string }) {
  return (
    <ToneLabel tone={gateTone(state)}>
      {prefix}
      {state.replace('_', ' ')}
    </ToneLabel>
  );
}

export function CompletionLabel({ session }: { session: SessionItem['session'] }) {
  const c = completionState(session);
  return <ToneLabel tone={c.tone}>{c.label}</ToneLabel>;
}

/** A small bordered tag (kind of work, session kind, gate policy). */
export function Tag({ children, title }: { children: ReactNode; title?: string }) {
  return (
    <span className="whitespace-nowrap rounded-[3px] border border-line px-1.5 text-[11px] text-fg-2" {...(title ? { title } : {})}>
      {children}
    </span>
  );
}

const SESSION_KIND_TITLE: Record<SessionKind, string> = {
  developer: 'developer session (started from the CLI)',
  agent: 'coding-agent session',
  ci: 'CI session (aheadloop ci verify)',
};

export function SessionKindBadge({ kind }: { kind: SessionKind }) {
  return <Tag title={SESSION_KIND_TITLE[kind]}>{SESSION_KIND_LABEL[kind]}</Tag>;
}

/** The CI gate indicator of a request evaluated with the CI merge policy. */
export function CiGateTag() {
  return <Tag title="evaluated with the CI merge policy">CI gate</Tag>;
}

/** Reused / shared / fresh markers of one check, for tables. */
export function ProvenanceBadges({ check }: { check: CheckState }) {
  return (
    <>
      {provenanceBadges(check).map((b) => (
        <ToneLabel key={b.label} tone={b.tone} title={b.title}>
          {b.label}
        </ToneLabel>
      ))}
    </>
  );
}

/** A value reported by the CI system: shown as a claim, never as verified. */
export function Claimed({ children, by }: { children: ReactNode; by?: string }) {
  return (
    <span>
      <span className="font-mono text-xs">{children}</span>{' '}
      <span className="text-[11px] text-fg-3" title={`reported by ${by ?? 'the CI identity'}; not verified against the forge`}>
        reported
      </span>
    </span>
  );
}

/** Relative time with the absolute time on hover. */
export function When({ at }: { at: string | undefined }) {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    const t = setInterval(() => setNow(new Date()), 15_000);
    return () => clearInterval(t);
  }, []);
  if (!at) return <span className="text-fg-3">—</span>;
  return (
    <time dateTime={at} title={`${formatDate(at)} ${formatClock(at, true)}`} className="text-fg-2">
      {formatAgo(at, now)}
    </time>
  );
}

export function Id({ id, to }: { id: string | undefined; to?: string }) {
  if (!id) return <span className="text-fg-3">—</span>;
  return to ? (
    <Link to={to} className="font-mono text-xs text-fg hover:underline">
      {id}
    </Link>
  ) : (
    <span className="font-mono text-xs">{id}</span>
  );
}

/** Untrusted engine output: rendered as text only, never as markup. */
export function OutputBlock({ text, label }: { text: string; label: string }) {
  return (
    <figure className="m-0">
      <figcaption className="pb-1 text-xs text-fg-3">{label} · untrusted check output, redacted, shown as text</figcaption>
      <pre className="m-0 max-h-[420px] overflow-auto whitespace-pre-wrap break-words rounded-md border border-line bg-code px-3 py-2.5 font-mono text-xs leading-relaxed">{text || '(no output)'}</pre>
    </figure>
  );
}

/* ---------- view states ---------- */

export function DaemonDown({ detail }: { detail?: string }) {
  return (
    <div role="alert" className="flex flex-col items-start gap-2 px-6 py-10">
      <p className="m-0 flex items-center gap-2 font-medium">
        <CloudOff className="size-4 text-fg-3" aria-hidden />
        The Aheadloop daemon is not running
      </p>
      <p className="m-0 max-w-xl text-fg-2">Nothing is being verified right now, and this view has no data to show. {detail}</p>
      <CommandBlock command="aheadloop daemon start" size="sm" className="w-full max-w-md" />
    </div>
  );
}

function ErrorView({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  if (isLiveError(error) && error.code === 'ui_unreachable') {
    return (
      <div role="alert" className="flex flex-col items-start gap-2 px-6 py-10">
        <p className="m-0 flex items-center gap-2 font-medium">
          <CloudOff className="size-4 text-fg-3" aria-hidden />
          The UI server is not reachable
        </p>
        <p className="m-0 max-w-xl text-fg-2">This page is served by `aheadloop ui`. Start it again and use the new sign-in link.</p>
        <CommandBlock command="aheadloop ui" size="sm" className="w-full max-w-md" />
      </div>
    );
  }
  if (isLiveError(error) && error.disconnected) return <DaemonDown detail={error.message} />;
  return (
    <div role="alert" className="flex flex-col items-start gap-2 px-6 py-10">
      <p className="m-0 flex items-center gap-2 font-medium">
        <TriangleAlert className="size-4 text-fail" aria-hidden />
        Couldn’t load this view
      </p>
      <p className="m-0 max-w-lg text-fg-2">{error instanceof Error ? error.message : 'Unexpected error'}</p>
      <Button onClick={onRetry} className="mt-2">
        Try again
      </Button>
    </div>
  );
}

/** Shown above data that may no longer be current. */
export function StaleNotice({ r }: { r: LiveResource<unknown> }) {
  if (!r.stale) return null;
  const reason = r.error ? (isLiveError(r.error) && r.error.disconnected ? 'the daemon is not reachable' : r.error.message) : 'live updates are disconnected';
  return (
    <div role="status" className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-sub px-6 py-1.5 text-xs">
      <span className="text-block">Stale</span>
      <span className="text-fg-3">
        Showing data from {r.fetchedAt ? formatClock(r.fetchedAt, true) : 'earlier'}; {reason}. It may no longer describe the current state.
      </span>
      <button type="button" className="ml-auto inline-flex items-center gap-1 text-fg-3 hover:text-fg" onClick={r.reload}>
        <RefreshCw className="size-3" aria-hidden /> Retry
      </button>
    </div>
  );
}

/**
 * One place that turns a live resource into loading / error /
 * disconnected / empty / stale / content.
 */
export function LiveView<T>({ r, children, isEmpty, empty, loading }: { r: LiveResource<T>; children: (data: T) => ReactNode; isEmpty?: (d: T) => boolean; empty?: ReactNode; loading?: ReactNode }) {
  if (r.status === 'loading') return <>{loading ?? <LoadingRows />}</>;
  if (r.status === 'error' || r.data === undefined) return <ErrorView error={r.error} onRetry={r.reload} />;
  return (
    <>
      <StaleNotice r={r as LiveResource<unknown>} />
      {isEmpty?.(r.data) && empty ? empty : children(r.data)}
    </>
  );
}

/** A capability the live product does not have (yet): said plainly. */
export function Unsupported({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="border-b border-line px-6 py-3 text-xs">
      <span className="font-mono text-[10.5px] text-fg-3">NOT AVAILABLE</span> <span className="text-fg-2">{title}.</span> <span className="text-fg-3">{children}</span>
    </div>
  );
}

export { EmptyState };

/* ---------- shell ---------- */

function useLiveBadges() {
  const sessions = useLive<SessionItem[]>('/api/v1/sessions?state=active&limit=200');
  const sched = useLive<SchedulerView>('/api/v1/scheduler');
  if (!sessions.data && !sched.data) return null;
  return { sessions: sessions.data?.length ?? 0, queue: sched.data?.queued ?? 0 };
}

export function ConnectionLine() {
  const { stream, daemon, lastEventAt } = useLiveContext();
  const ok = stream === 'live' && daemon === 'up';
  const text =
    daemon === 'down' ? 'daemon not running' : daemon === 'unreachable' ? 'daemon unreachable' : stream === 'live' ? 'live' : stream === 'connecting' ? 'connecting…' : 'reconnecting…';
  return (
    <div className="flex items-center gap-2 text-xs text-fg-2" role="status" aria-live="polite">
      <span className={cn('size-1.5 rounded-full', ok ? 'bg-ok' : daemon === 'down' || daemon === 'unreachable' ? 'bg-fail' : 'bg-block')} aria-hidden />
      <span>{text}</span>
      <span className="ml-auto font-mono text-[10.5px] text-fg-3" title={lastEventAt ? `last event ${new Date(lastEventAt).toLocaleTimeString()}` : 'no live event received yet'}>
        LIVE
      </span>
    </div>
  );
}

/** Global connection banner: never let a disconnected console look current. */
export function ConnectionBanner() {
  const { stream, daemon } = useLiveContext();
  if (daemon === 'down' || daemon === 'unreachable') {
    return (
      <div role="alert" className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-sub px-6 py-2 text-xs">
        <span className="text-fail">Daemon {daemon === 'down' ? 'not running' : 'unreachable'}</span>
        <span className="text-fg-3">Verification is stopped. Data below is the last state seen and may be stale. Start it with `aheadloop daemon start`; this page reconnects by itself.</span>
      </div>
    );
  }
  if (stream === 'reconnecting') {
    return (
      <div role="status" className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-sub px-6 py-2 text-xs">
        <span className="text-block">Reconnecting</span>
        <span className="text-fg-3">Live updates are interrupted; missed events are recovered when the connection returns.</span>
      </div>
    );
  }
  return null;
}

export function LiveNotice() {
  const sys = useLive<SystemView>('/api/v1/system');
  const remote = sys.data?.remote;
  return (
    <div role="note" aria-label="Data source" className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line px-6 py-1.5 text-xs text-fg-3">
      <span className="font-mono text-[10.5px] text-fg-2">{remote ? 'REMOTE' : 'LOCAL'}</span>
      <span>
        {remote
          ? `Live data from the central server ${remote.server}${remote.identity ? `, as ${remote.identity.name} (${remote.identity.role})` : ''}; only projects this identity may read. Read-only: approvals and verification are started from the CLI or agent hooks.`
          : 'Live data from the Aheadloop daemon on this machine. Read-only: approvals and verification are started from the CLI or agent hooks.'}
      </span>
    </div>
  );
}

export function LiveShell() {
  const badges = useLiveBadges();
  return (
    <TooltipProvider delayDuration={250}>
      <a href="#main" className="sr-only focus:not-sr-only focus:absolute focus:left-2 focus:top-2 focus:z-50 focus:bg-canvas focus:px-3 focus:py-2">
        Skip to content
      </a>
      <div className="flex min-h-screen flex-col md:flex-row">
        <SidebarFrame badges={badges} footer={<ConnectionLine />} alertBadge="queue" live />
        <main id="main" className="flex min-w-0 flex-1 flex-col">
          <LiveNotice />
          <ConnectionBanner />
          <Outlet />
        </main>
      </div>
    </TooltipProvider>
  );
}

/** Small key/value grid used by detail views. */
export function Facts({ rows }: { rows: [ReactNode, ReactNode][] }) {
  return (
    <dl className="m-0 grid grid-cols-[minmax(140px,max-content)_minmax(0,1fr)] gap-x-6 gap-y-1.5 px-6 py-3 text-[13px]">
      {rows.map(([k, v], i) => (
        <div key={i} className="contents">
          <dt className="text-fg-3">{k}</dt>
          <dd className="m-0 min-w-0 break-words">{v}</dd>
        </div>
      ))}
    </dl>
  );
}
