import type { OnboardingStatus } from '@/domain';
import { cn } from '@/lib/utils';

type RowState = 'ok' | 'missing' | 'pending';

function Row({ k, v, state }: { k: string; v: string; state: RowState }) {
  return (
    <div className="grid min-h-[34px] grid-cols-[116px_minmax(0,1fr)] items-center gap-3 border-t border-line">
      <dt className="text-xs text-fg-3">{k}</dt>
      <dd className={cn('m-0 inline-flex items-center gap-1.5', state === 'missing' ? 'text-fail' : state === 'pending' ? 'text-fg-3' : 'text-fg-2')}>
        <span aria-hidden className={cn('size-1.5 shrink-0 rounded-full', state === 'ok' ? 'bg-ok' : state === 'missing' ? 'bg-fail' : 'shadow-[inset_0_0_0_1.5px_var(--line-strong)]')} />
        {v}
      </dd>
    </div>
  );
}

/** What the console can see on this machine; fills in as setup progresses. */
export function MachinePanel({ status }: { status: OnboardingStatus }) {
  const m = status.machine;
  return (
    <aside aria-label="This machine" className="flex flex-[1_1_320px] flex-col gap-3.5 border-line px-7 py-7 max-lg:border-t lg:max-w-[400px] lg:border-l">
      <div className="flex items-baseline gap-2">
        <h2 className="m-0 text-[13px] font-semibold">This machine</h2>
        <span className="text-xs text-fg-3">detected by the console</span>
      </div>
      <dl className="m-0" aria-live="polite">
        <Row k="System" v={m.os} state={m.supportedOs ? 'ok' : 'missing'} />
        <Row k="Docker Engine" v={m.docker.found ? `${m.docker.version} · reachable` : 'not found'} state={m.docker.found ? 'ok' : 'missing'} />
        <Row k="git" v={m.git.found ? `${m.git.version} · optional` : 'not found · optional'} state={m.git.found ? 'ok' : 'pending'} />
        <Row k="aheadloop CLI" v={m.cli.found ? `v${m.cli.version}` : 'not found'} state={m.cli.found ? 'ok' : 'missing'} />
        <Row k="Daemon" v={m.daemon.running ? `running · ${m.daemon.home}` : 'not running'} state={m.daemon.running ? 'ok' : 'missing'} />
        <Row k="Project" v={status.project ? `${status.project.id} · ${status.project.checks.length} checks` : 'none yet'} state={status.project ? 'ok' : 'pending'} />
        <Row k="Agent session" v={status.session ? `${status.session.id} · ${status.session.agent}` : 'none yet'} state={status.session ? 'ok' : 'pending'} />
        <Row k="Gate" v={status.verification ? `${status.verification.gate.status} on ${status.verification.gate.snapshot}` : 'unknown'} state={status.verification ? 'ok' : 'pending'} />
      </dl>
      <p className="m-0 text-xs text-fg-3">Everything runs locally. Checks execute in Docker on this machine; no code leaves it. Demo data.</p>
    </aside>
  );
}
