import { useState, type ReactNode } from 'react';
import { Link } from 'react-router';
import type { FirstVerification, ProjectConfig } from '@/domain';
import { useServices } from '@/app/services';
import { CommandBlock } from '@/components/data/CommandBlock';
import { Segmented } from '@/components/data/Filters';
import { Button } from '@/components/ui/button';
import { configToJson, formatLimits } from '@/logic/config';
import { formatDuration } from '@/logic/format';
import { AGENT_INSTRUCTIONS, AGENT_OPTIONS, installCommand, milestoneMet, ONBOARDING_STEPS, prerequisitesMet, sessionCommand } from '@/logic/onboarding';
import { isServiceError } from '@/services/errors';
import { cn, pct } from '@/lib/utils';
import type { StepProps } from './types';

/* ---------- shared pieces ---------- */

function StepHeader({ index, title, children }: { index: number; title: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-2">
      <span className="text-xs text-fg-3">
        Step {index + 1} of {ONBOARDING_STEPS.length}
      </span>
      <h1 className="m-0 text-2xl font-semibold tracking-tight">{title}</h1>
      <p className="m-0 max-w-[600px] text-sm text-fg-2">{children}</p>
    </div>
  );
}

function StepFooter({ index, canContinue, hint }: { index: number; canContinue: boolean; hint?: ReactNode }) {
  const next = ONBOARDING_STEPS[index + 1];
  const prev = ONBOARDING_STEPS[index - 1];
  return (
    <div className="flex flex-wrap items-center gap-2.5">
      {next ? (
        canContinue ? (
          <Button variant="primary" asChild>
            <Link to={`/welcome/${next.id}`}>Continue</Link>
          </Button>
        ) : (
          <Button variant="primary" disabled>
            Continue
          </Button>
        )
      ) : null}
      {prev ? (
        <Button variant="ghost" asChild>
          <Link to={`/welcome/${prev.id}`}>Back</Link>
        </Button>
      ) : null}
      {hint ? <span className="text-xs text-fg-3">{hint}</span> : null}
    </div>
  );
}

function Detected({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section aria-label={title} className="flex flex-col gap-1 border-l-2 border-ok pl-3">
      <span className="font-medium">{title}</span>
      <span className="font-mono text-xs text-fg-3">{children}</span>
    </section>
  );
}

function Waiting({ children, onCheck, refreshing }: { children: ReactNode; onCheck: () => void; refreshing: boolean }) {
  return (
    <div className="flex flex-wrap items-center gap-3" role="status" aria-live="polite">
      <Button onClick={onCheck} disabled={refreshing}>
        {refreshing ? 'Checking…' : 'Check now'}
      </Button>
      <span className="text-xs text-fg-3">{children}</span>
    </div>
  );
}

function Row({ label, value, state }: { label: string; value: string; state: 'ok' | 'missing' | 'optional' }) {
  return (
    <div className="grid min-h-11 grid-cols-[180px_minmax(0,1fr)_auto] items-center gap-4 border-t border-line">
      <span>{label}</span>
      <span className="text-fg-2">{value}</span>
      <span className={cn('inline-flex items-center gap-1.5', state === 'missing' ? 'text-fail' : 'text-fg-2')}>
        <span aria-hidden className={cn('size-1.5 rounded-full', state === 'missing' ? 'bg-fail' : state === 'ok' ? 'bg-ok' : 'shadow-[inset_0_0_0_1.5px_var(--line-strong)]')} />
        {state === 'missing' ? 'missing' : 'found'}
      </span>
    </div>
  );
}

/* ---------- 1 · machine ---------- */

export function MachineStep({ status, index, refresh, refreshing }: StepProps) {
  const m = status.machine;
  const prereqs = prerequisitesMet(status);
  return (
    <>
      <StepHeader index={index} title="Check this machine">
        Aheadloop is a local daemon. It snapshots your workspace and runs checks in Docker, next to your coding agents. No account or CI migration is needed.
      </StepHeader>
      <div>
        <Row label="macOS or Linux" value={m.os} state={m.supportedOs ? 'ok' : 'missing'} />
        <Row label="Docker Engine" value={m.docker.found ? `${m.docker.version} · ${m.docker.detail}` : 'Install Docker Engine or Docker Desktop and start it'} state={m.docker.found ? 'ok' : 'missing'} />
        <Row label="git" value={m.git.found ? `${m.git.version} · optional, ${m.git.detail}` : 'optional — without it snapshots ignore nothing'} state={m.git.found ? 'ok' : 'optional'} />
        <Row label="aheadloop CLI" value={m.cli.found ? `v${m.cli.version} · ${m.cli.detail}` : 'Build it with make build && make install'} state={m.cli.found ? 'ok' : 'missing'} />
      </div>
      {m.daemon.running ? (
        <Detected title="Daemon running">
          pid {m.daemon.pid} · {m.daemon.socket}
        </Detected>
      ) : (
        <section aria-label="Start the daemon" className="flex flex-col gap-2.5">
          <h2 className="m-0 text-[13px] font-semibold">Start the daemon</h2>
          <p className="m-0 text-fg-2">Run this once. It keeps running in the background after the terminal closes.</p>
          <CommandBlock command="aheadloop daemon start" />
          <Waiting onCheck={refresh} refreshing={refreshing}>
            Not running yet — checking every 2 seconds. Exit code 3 from the CLI means the same thing.
          </Waiting>
        </section>
      )}
      <StepFooter index={index} canContinue={prereqs && m.daemon.running} hint="Windows is not supported." />
    </>
  );
}

/* ---------- 2 · project ---------- */

function ConfigPreview({ project }: { project: ProjectConfig }) {
  const [view, setView] = useState<'checks' | 'json'>('checks');
  const required = project.checks.filter((c) => c.required).length;
  return (
    <section aria-label="Generated configuration" className="flex flex-col gap-2.5">
      <div className="flex flex-wrap items-center gap-3">
        <h2 className="m-0 font-mono text-[13px] font-semibold">aheadloop.json</h2>
        <span className="inline-flex items-center gap-1.5 text-fg-2">
          <span aria-hidden className="size-1.5 rounded-full bg-ok" />
          {project.status === 'invalid' ? 'invalid' : 'valid'}
        </span>
        <span className="text-xs text-fg-3">
          {project.checks.length} checks · {required} required · no dependency cycles
        </span>
        <span className="ml-auto">
          <Segmented label="View" value={view} onChange={setView} options={[{ value: 'checks', label: 'Checks' }, { value: 'json', label: 'JSON' }]} />
        </span>
      </div>
      {view === 'checks' ? (
        <div className="overflow-x-auto">
          <table className="w-full min-w-[620px] border-collapse">
            <thead>
              <tr className="border-y border-line text-left text-xs text-fg-3">
                <th className="h-8 font-normal">Check</th>
                <th className="h-8 font-normal">Runs</th>
                <th className="h-8 font-normal">After</th>
                <th className="h-8 font-normal">Gate</th>
                <th className="h-8 font-normal">Shared in flight</th>
              </tr>
            </thead>
            <tbody>
              {project.checks.map((c) => (
                <tr key={c.name} className="border-b border-line">
                  <td className="h-10 pr-3 font-mono text-xs">{c.name}</td>
                  <td className="pr-3 font-mono text-xs text-fg-2">{c.run.join(' ')}</td>
                  <td className="pr-3 font-mono text-xs text-fg-3">{c.dependsOn.join(', ') || '—'}</td>
                  <td className={cn('pr-3', c.required ? 'text-fg-2' : 'text-fg-3')}>{c.required ? 'required' : 'optional'}</td>
                  <td className="text-fg-2">{c.cacheable ? 'yes' : 'never'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <pre className="m-0 max-h-[360px] overflow-auto rounded-md border border-line bg-code px-3 py-2.5 font-mono text-xs leading-relaxed text-fg-2">{configToJson(project)}</pre>
      )}
      <dl className="m-0 grid grid-cols-[repeat(auto-fit,minmax(140px,1fr))] border-y border-line">
        {[
          ['Image', project.imagePinned ? 'pinned by digest' : 'tag — pin by digest'],
          ['Limits', formatLimits(project.checks[0] ?? { cpus: 2, memoryMb: 2048, timeoutSeconds: 600 })],
          ['Network', 'none'],
          ['Parallel', `${project.maxParallel} checks`],
        ].map(([k, v]) => (
          <div key={k} className="flex flex-col gap-1 py-3 pr-4">
            <dt className="text-xs text-fg-3">{k}</dt>
            <dd className="m-0 font-mono text-xs">{v}</dd>
          </div>
        ))}
      </dl>
    </section>
  );
}

export function ProjectStep({ status, index, refresh, refreshing }: StepProps) {
  return (
    <>
      <StepHeader index={index} title="Initialise a project">
        Run <span className="font-mono">init</span> in the repository your agents work in. It writes <span className="font-mono">aheadloop.json</span> with the checks to run, and a self-ignoring <span className="font-mono">.aheadloop/</span> folder.
      </StepHeader>
      <CommandBlock command={`cd ${status.project?.path ?? '~/code/your-repository'}\naheadloop init`} />
      {status.project ? (
        <>
          <ConfigPreview project={status.project} />
          <p className="m-0 max-w-[620px] text-fg-2">
            Edit <span className="font-mono">aheadloop.json</span> in your editor. The daemon validates it before anything runs, and sessions pin the configuration they started with.
          </p>
        </>
      ) : (
        <Waiting onCheck={refresh} refreshing={refreshing}>
          Waiting for an aheadloop.json — checking every 2 seconds.
        </Waiting>
      )}
      <StepFooter index={index} canContinue={milestoneMet(status, 'project')} />
    </>
  );
}

/* ---------- 3 · agent ---------- */

export function AgentStep({ status, index, refresh, refreshing }: StepProps) {
  const [agentId, setAgentId] = useState(status.session?.agent ?? 'claude-code');
  const agent = AGENT_OPTIONS.find((a) => a.id === agentId) ?? AGENT_OPTIONS[0];
  return (
    <>
      <StepHeader index={index} title="Connect a coding agent">
        Each agent works in a session. The session ties snapshots, checks and blocked time to one agent, so several agents can share this machine fairly.
      </StepHeader>
      <fieldset className="m-0 flex flex-col gap-2 border-0 p-0">
        <legend className="pb-2 text-xs text-fg-3">Agent</legend>
        <div className="grid grid-cols-[repeat(auto-fit,minmax(150px,1fr))] gap-2" role="radiogroup" aria-label="Agent">
          {AGENT_OPTIONS.map((a) => (
            <button
              key={a.id}
              type="button"
              role="radio"
              aria-checked={a.id === agentId}
              onClick={() => setAgentId(a.id)}
              className={cn('flex flex-col items-start gap-0.5 rounded-md border px-3 py-2.5 text-left', a.id === agentId ? 'border-fg bg-hover' : 'border-line-strong hover:bg-hover')}
            >
              <span className="font-medium">{a.label}</span>
              <span className="text-xs text-fg-3">{a.integration === 'hooks' ? 'project hooks' : 'CLI'}</span>
            </button>
          ))}
        </div>
      </fieldset>
      {agent?.integration === 'hooks' ? (
        <>
          <section aria-label="Install the hooks" className="flex flex-col gap-2.5">
            <div className="flex items-baseline gap-2.5">
              <h2 className="m-0 text-[13px] font-semibold">1 · Install the hooks in the project</h2>
              <span className="text-xs text-fg-3">
                writes <span className="font-mono">{agent.file}</span> · backed up first
              </span>
            </div>
            <CommandBlock command={installCommand(agent)} />
            <span className="text-xs text-fg-3">{agent.id === 'codex' ? 'Then trust the project in Codex and review each hook with /hooks. Aheadloop never changes Codex trust settings.' : <>Add <span className="font-mono">--scope project</span> to share them with your team in <span className="font-mono">.claude/settings.json</span>.</>}</span>
          </section>
          <section aria-label="Start the agent" className="flex flex-col gap-2.5">
            <h2 className="m-0 text-[13px] font-semibold">2 · Start {agent.label} in this folder</h2>
            <span className="text-fg-2">
              The SessionStart hook creates the session. Edits and shell commands trigger verification, a failed required check is reported back in the background, and the Stop hook checks the gate before the agent finishes.
            </span>
          </section>
        </>
      ) : (
        <>
          <section aria-label="Start a session" className="flex flex-col gap-2.5">
            <h2 className="m-0 text-[13px] font-semibold">1 · Start a session in the project</h2>
            <CommandBlock command={sessionCommand(agent?.id ?? 'my-agent')} />
            <span className="text-xs text-fg-3">
              Stored in <span className="font-mono">.aheadloop/session</span>, so later commands in this folder use it.
            </span>
          </section>
          <section aria-label="Agent instructions" className="flex flex-col gap-2.5">
            <div className="flex items-baseline gap-2.5">
              <h2 className="m-0 text-[13px] font-semibold">2 · Tell the agent how to verify</h2>
              <span className="text-xs text-fg-3">
                <span className="font-mono">aheadloop integration install generic</span> writes this to <span className="font-mono">AGENTS.md</span>
              </span>
            </div>
            <CommandBlock command={AGENT_INSTRUCTIONS} size="sm" />
            <span className="text-xs text-fg-3">No hooks for this agent yet. Copy the block into its own instructions file if it does not read AGENTS.md.</span>
          </section>
        </>
      )}
      {status.session ? (
        <Detected title="Session detected">
          {status.session.id} · {status.session.agent} · {status.session.project}
        </Detected>
      ) : (
        <Waiting onCheck={refresh} refreshing={refreshing}>
          {agent?.integration === 'hooks' ? `Waiting for ${agent.label} to start a session — checking every 2 seconds.` : 'Waiting for a session — checking every 2 seconds.'}
        </Waiting>
      )}
      <StepFooter index={index} canContinue={milestoneMet(status, 'session')} />
    </>
  );
}

/* ---------- 4 · first verification ---------- */

type RunState = { phase: 'idle' } | { phase: 'running' } | { phase: 'error'; message: string };

function CheckRows({ result, running, project }: { result: FirstVerification | null; running: boolean; project: ProjectConfig | null }) {
  const names = result ? result.checks : (project?.checks ?? []).map((c) => ({ name: c.name, required: c.required, status: 'passed' as const, durationSeconds: 0 }));
  return (
    <div>
      {names.map((c, i) => {
        const state = running ? (i === 0 ? 'running' : 'waiting for build') : result ? (c.required ? c.status : `${c.status} · optional`) : 'not run';
        const done = !running && result;
        return (
          <div key={c.name} className="grid min-h-10 grid-cols-[150px_150px_minmax(0,1fr)_80px] items-center gap-3 border-t border-line">
            <span className="font-mono text-xs">{c.name}</span>
            <span className={cn('inline-flex items-center gap-1.5', done && c.status === 'failed' ? 'text-fail' : 'text-fg-2')}>
              <span aria-hidden className={cn('size-1.5 rounded-full', done ? (c.status === 'failed' ? 'bg-fail' : 'bg-ok') : running && i === 0 ? 'bg-run' : 'shadow-[inset_0_0_0_1.5px_var(--line-strong)]')} />
              {state}
            </span>
            <span className="block h-1 overflow-hidden rounded-full bg-line">
              <span className={cn('block h-full', done ? (c.status === 'failed' ? 'bg-fail' : 'bg-ok') : 'bg-run')} style={{ width: done ? '100%' : running && i === 0 ? '55%' : '0%' }} />
            </span>
            <span className="text-right font-mono text-xs text-fg-3">{done ? formatDuration(c.durationSeconds) : '—'}</span>
          </div>
        );
      })}
    </div>
  );
}

export function VerifyStep({ status, index, refresh }: StepProps) {
  const services = useServices();
  const [run, setRun] = useState<RunState>({ phase: 'idle' });
  const result = status.verification;
  const running = run.phase === 'running';

  const start = async () => {
    setRun({ phase: 'running' });
    try {
      await services.onboarding.runFirstVerification();
      setRun({ phase: 'idle' });
      refresh();
    } catch (e) {
      setRun({ phase: 'error', message: isServiceError(e) ? e.message : 'Verification failed to start' });
    }
  };

  const requiredCount = result ? result.checks.filter((c) => c.required).length : 0;
  return (
    <>
      <StepHeader index={index} title="Run the first verification">
        Ask for verification without waiting for it. The agent keeps working while the daemon snapshots the workspace and runs the checks.
      </StepHeader>
      <div className="flex flex-col gap-2.5">
        <CommandBlock command="aheadloop verify --async" output={result && !running ? <span className="text-fg-3">request {result.requestId} · snapshot {result.snapshot}</span> : null} />
        <div className="flex items-center gap-3">
          <Button onClick={start} disabled={running}>
            {running ? 'Running…' : result ? 'Run again' : 'Run it from here'}
          </Button>
          <span className="text-xs text-fg-3">Same as running the command in the project. Simulated in this prototype.</span>
        </div>
        {run.phase === 'error' ? (
          <p role="alert" className="m-0 text-fail">
            {run.message}
          </p>
        ) : null}
      </div>

      <section aria-label="Checks" className="flex flex-col gap-2" aria-busy={running}>
        <div className="flex items-baseline gap-2.5">
          <h2 className="m-0 text-[13px] font-semibold">Checks</h2>
          {result ? <span className="font-mono text-xs text-fg-3">snapshot {result.snapshot} · {result.filesInSnapshot} files · uncommitted changes included</span> : null}
        </div>
        <CheckRows result={result} running={running} project={status.project} />
      </section>

      {result && !running ? (
        <>
          <dl className="m-0 grid grid-cols-[repeat(auto-fit,minmax(170px,1fr))] border-y border-line">
            <div className="flex flex-col gap-1 py-3.5 pr-4">
              <dt className="text-xs text-fg-3">First feedback</dt>
              <dd className="m-0 text-[22px] font-medium">{formatDuration(result.firstFeedbackSeconds)}</dd>
              <dd className="m-0 text-xs text-fg-3">{result.checks[0]?.name}, after the snapshot</dd>
            </div>
            <div className="flex flex-col gap-1 border-l border-line px-4 py-3.5">
              <dt className="text-xs text-fg-3">Agent blocked</dt>
              <dd className="m-0 text-[22px] font-medium">{formatDuration(result.blockedSeconds)}</dd>
              <dd className="m-0 text-xs text-fg-3">{result.blockedSeconds ? 'waiting on results' : 'it never called wait'}</dd>
            </div>
            <div className="flex flex-col gap-1 border-l border-line px-4 py-3.5">
              <dt className="text-xs text-fg-3">Gate</dt>
              <dd className={cn('m-0 text-[22px] font-medium', result.gate.status === 'passed' ? 'text-ok' : result.gate.status === 'failed' ? 'text-fail' : '')}>{result.gate.status}</dd>
              <dd className="m-0 text-xs text-fg-3">
                {requiredCount} of {requiredCount} required checks
              </dd>
            </div>
          </dl>
          <section aria-label="Gate" className="flex flex-col gap-2">
            <CommandBlock
              command="aheadloop gate"
              output={
                <>
                  <span className={result.gate.status === 'passed' ? 'text-ok' : 'text-fail'}>{result.gate.status}</span>
                  <span className="text-fg-3">
                    {'  '}snapshot {result.gate.snapshot} · config {result.gate.config} · image {result.gate.image}
                  </span>
                </>
              }
            />
            <span className="text-xs text-fg-3">
              The gate is bound to this exact snapshot, configuration and environment. Change a file and it becomes <span className="font-mono">unknown</span> until checks run again.
            </span>
          </section>
        </>
      ) : null}
      <StepFooter index={index} canContinue={Boolean(result) && !running} />
    </>
  );
}

/* ---------- 5 · done ---------- */

export function DoneStep({ status, index }: StepProps) {
  const v = status.verification;
  const b = status.baseline;
  return (
    <>
      <StepHeader index={index} title={status.project ? `Aheadloop is verifying ${status.project.id}` : 'Almost there'}>
        From here the console fills in as your agents work. Nothing else needs to change in your repository or CI.
      </StepHeader>
      <dl className="m-0 border-t border-line">
        {[
          ['Daemon', status.machine.daemon.running ? `running on this machine · v${status.machine.daemon.version}` : 'not running', status.machine.daemon.running],
          ['Project', status.project ? `${status.project.id} · ${status.project.checks.filter((c) => c.required).length} required checks, ${status.project.checks.filter((c) => !c.required).length} optional` : 'not initialised', Boolean(status.project)],
          ['Agent', status.session ? `${status.session.agent} · session ${status.session.id}` : 'no session yet', Boolean(status.session)],
          ['First gate', v ? `${v.gate.status} on snapshot ${v.gate.snapshot} · first feedback in ${formatDuration(v.firstFeedbackSeconds)}` : 'not run yet', Boolean(v)],
        ].map(([k, val, ok]) => (
          <div key={String(k)} className="grid min-h-[42px] grid-cols-[180px_minmax(0,1fr)] items-center gap-4 border-b border-line">
            <dt className={cn('inline-flex items-center gap-1.5', ok ? 'text-fg' : 'text-fg-3')}>
              <span aria-hidden className={cn('size-1.5 rounded-full', ok ? 'bg-ok' : 'shadow-[inset_0_0_0_1.5px_var(--line-strong)]')} />
              {k}
            </dt>
            <dd className="m-0 text-fg-2">{val}</dd>
          </div>
        ))}
      </dl>
      <section aria-label="Baseline" className="flex flex-col gap-2.5">
        <h2 className="m-0 text-[13px] font-semibold">Before Aheadloop shows savings</h2>
        <p className="m-0 max-w-[620px] text-fg-2">
          Comparisons need a baseline: {b.requiredDays} days of sessions, or {b.requiredTasks} verified tasks. Until then the console shows what it measures and marks comparisons as unavailable instead of estimating them.
        </p>
        <div className="flex items-center gap-3.5">
          <span className="block h-1 w-[220px] overflow-hidden rounded-full bg-line">
            <span className="block h-full bg-fg-2" style={{ width: pct(Math.max(b.days / b.requiredDays, b.tasks / b.requiredTasks), 1) }} />
          </span>
          <span className="font-mono text-xs text-fg-3">
            {b.days} of {b.requiredDays} days · {b.tasks} of {b.requiredTasks} tasks
          </span>
        </div>
      </section>
      <section aria-label="Next" className="flex flex-col gap-2.5">
        <h2 className="m-0 text-[13px] font-semibold">Next</h2>
        <div className="grid grid-cols-[repeat(auto-fit,minmax(220px,1fr))] border-t border-line">
          {[
            ['/sessions', 'Watch your sessions', 'Snapshots, checks and waits per agent'],
            ['/welcome/agent', 'Add another agent', 'Each one gets its own session'],
            [`/settings/project/${status.project?.id ?? ''}`, 'Tune the checks', 'Required, shared, limits'],
          ].map(([to, t, d]) => (
            <Link key={to} to={to ?? '/'} className="flex flex-col gap-1 border-b border-line py-3.5 pr-4 hover:bg-hover">
              <span>{t}</span>
              <span className="text-xs text-fg-3">{d}</span>
            </Link>
          ))}
        </div>
      </section>
      <div className="flex items-center gap-2.5">
        <Button variant="primary" asChild>
          <Link to="/">Open the console</Link>
        </Button>
        <span className="text-xs text-fg-3">You can come back to this from Settings › Setup.</span>
      </div>
    </>
  );
}
