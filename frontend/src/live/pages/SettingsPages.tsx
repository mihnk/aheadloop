import { NavLink, Outlet } from 'react-router';
import { CommandBlock } from '@/components/data/CommandBlock';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { cn } from '@/lib/utils';
import type { SystemView } from '../contract';
import { Facts, LiveView, ToneLabel, When } from '../components';
import { useLiveContext } from '../context';
import { useLive } from '../useLive';

export function SettingsLayout() {
  const tab = ({ isActive }: { isActive: boolean }) => cn('flex h-8 items-center border-b-2 border-transparent px-1 text-fg-3 hover:text-fg', isActive && 'border-fg text-fg');
  return (
    <>
      <PageHeader title="Settings" />
      <nav aria-label="Settings" className="flex gap-5 border-b border-line px-6">
        <NavLink to="/settings/setup" className={tab}>
          Setup
        </NavLink>
        <NavLink to="/settings/daemon" className={tab}>
          Daemon
        </NavLink>
      </nav>
      <Outlet />
    </>
  );
}

function Step({ ok, title, children, command }: { ok: boolean | null; title: string; children?: React.ReactNode; command?: string }) {
  return (
    <li className="flex flex-col gap-2 border-t border-line px-6 py-3">
      <span className="flex items-center gap-3">
        <ToneLabel tone={ok === null ? 'muted' : ok ? 'ok' : 'fail'}>{ok === null ? 'unknown' : ok ? 'ok' : 'needed'}</ToneLabel>
        <span className="font-medium">{title}</span>
      </span>
      {children ? <span className="text-fg-2">{children}</span> : null}
      {command && !ok ? <CommandBlock command={command} size="sm" className="max-w-2xl" /> : null}
    </li>
  );
}

export function SetupPage() {
  const sys = useLive<SystemView>('/api/v1/system');
  const projects = useLive<unknown[]>('/api/v1/projects');
  const sessions = useLive<unknown[]>('/api/v1/sessions?limit=1');
  return (
    <LiveView r={sys} loading={<LoadingRows rows={6} />}>
      {(s) => {
        const daemonUp = s.daemon.state === 'running';
        return (
          <>
            <div className="border-b border-line px-6 py-2 text-xs text-fg-3">
              What this machine has right now. The console never runs setup for you; each missing step shows the command to run in a terminal.
            </div>
            <ol className="m-0 list-none p-0">
              <Step ok={s.host.os === 'darwin' || s.host.os === 'linux'} title={`Operating system: ${s.host.os}/${s.host.arch}`}>
                macOS and Linux are supported.
              </Step>
              {s.remote ? (
                <Step ok={s.remote.state === 'connected'} title={`Central server ${s.remote.server}`} command="aheadloop remote status">
                  {s.remote.state === 'connected'
                    ? `Remote mode: checks run on the server's workers; this machine needs no Docker. Signed in as ${s.remote.identity?.name ?? '—'} (${s.remote.identity?.role ?? '—'}).`
                    : s.remote.error}
                </Step>
              ) : (
                <Step ok={s.docker.state === 'available'} title={s.docker.state === 'available' ? `Docker ${s.docker.version}` : 'Docker'} command="open -a Docker   # or: sudo systemctl start docker">
                  {s.docker.state === 'available' ? 'Checks run in hardened containers.' : s.docker.error}
                </Step>
              )}
              <Step ok={daemonUp} title={daemonUp ? `${s.remote ? 'Server engine' : 'Daemon'} ${s.daemon.status?.version} (pid ${s.daemon.status?.pid})` : 'Daemon'} command={s.remote ? 'aheadloop remote status' : 'aheadloop daemon start'}>
                {daemonUp ? <>running since <When at={s.daemon.status?.started_at} /></> : s.daemon.error}
                {s.daemon.status?.executor_error ? <span className="text-fail"> Executor: {s.daemon.status.executor_error}</span> : null}
              </Step>
              <Step ok={projects.data ? projects.data.length > 0 : daemonUp ? null : false} title="A project with an approved policy" command="cd your-project && aheadloop init --approve">
                {projects.data?.length ? `${projects.data.length} project(s) known.` : 'Run init in a repository, review the checks, approve them.'}
              </Step>
              <Step ok={sessions.data ? sessions.data.length > 0 : daemonUp ? null : false} title="An agent integration (or a manual session)" command="aheadloop integration install claude-code   # or: codex, generic">
                {sessions.data?.length ? 'Sessions have been recorded.' : 'Start your agent in the project after installing the hooks; its session appears automatically.'}
              </Step>
            </ol>
            <SectionHeader title="This console" />
            <Facts
              rows={[
                ['UI server', <>{s.ui.version} · API v{s.ui.api} · started <When at={s.ui.started_at} /></>],
                ['Binary', <span className="font-mono text-xs">{s.binary || '—'}</span>],
                ['Mode', 'live (local engine data, read-only)'],
              ]}
            />
          </>
        );
      }}
    </LiveView>
  );
}

export function DaemonPage() {
  const sys = useLive<SystemView>('/api/v1/system');
  const { stream } = useLiveContext();
  return (
    <LiveView r={sys} loading={<LoadingRows rows={6} />}>
      {(s) => {
        const st = s.daemon.status;
        if (!st)
          return (
            <div className="flex flex-col gap-2 px-6 py-6">
              <ToneLabel tone="fail">daemon {s.daemon.state.replace('_', ' ')}</ToneLabel>
              <CommandBlock command="aheadloop daemon start" size="sm" className="max-w-md" />
            </div>
          );
        return (
          <>
            <Facts
              rows={[
                ['Version', `${st.version} (local API v${st.api})`],
                ['PID', st.pid],
                ['Started', <When at={st.started_at} />],
                ['Home', <span className="font-mono text-xs">{st.home}</span>],
                ['Executions', `${st.running}/${st.max_parallel} running · ${st.queued}/${st.max_queue} queued`],
                ['Sessions and requests', `${st.active_sessions} active sessions · ${st.active_requests} active requests`],
                ['Limits', `${st.limits.max_active_sessions} sessions · ${st.limits.max_active_requests} active requests (${st.limits.max_session_active_requests} per session) · ${st.limits.max_snapshots} snapshots · ${st.limits.max_retained_requests} retained requests`],
                ['Scheduler cost', st.scheduler_ns_per_decision ? `${(st.scheduler_ns_per_decision / 1000).toFixed(1)} µs per decision` : '—'],
                ['Draining', st.draining ? 'yes (no new requests)' : 'no'],
                ['Live updates', stream],
              ]}
            />
            <SectionHeader title="Lifecycle (CLI only)" />
            <div className="flex flex-col gap-2 px-6 pb-4">
              <CommandBlock command="aheadloop daemon stop --drain --timeout 2m" size="sm" className="max-w-xl" />
              <span className="text-xs text-fg-3">The browser cannot stop, drain or configure the daemon.</span>
            </div>
          </>
        );
      }}
    </LiveView>
  );
}
