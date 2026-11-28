import { useEffect } from 'react';
import { Link, Navigate, useParams } from 'react-router';
import { Check, Moon, Sun } from 'lucide-react';
import { useTheme } from '@/app/theme';
import { ErrorState, LoadingRows } from '@/components/data/States';
import { PrototypeNotice, ScenarioBanner } from '@/components/layout/AppShell';
import { Wordmark } from '@/components/layout/Logo';
import { Button } from '@/components/ui/button';
import { useResource } from '@/hooks/useResource';
import { firstOpenStep, milestoneMet, ONBOARDING_STEPS } from '@/logic/onboarding';
import { cn } from '@/lib/utils';
import { MachinePanel } from './MachinePanel';
import { AgentStep, DoneStep, MachineStep, ProjectStep, VerifyStep } from './Steps';
import type { StepProps } from './types';

const POLL_MS = 2000;


function StepBody(props: StepProps) {
  switch (props.step.id) {
    case 'machine':
      return <MachineStep {...props} />;
    case 'project':
      return <ProjectStep {...props} />;
    case 'agent':
      return <AgentStep {...props} />;
    case 'verify':
      return <VerifyStep {...props} />;
    case 'done':
      return <DoneStep {...props} />;
  }
}

/**
 * First-run onboarding (/welcome/:step). Full-screen, outside the app shell.
 * The console only observes: each step shows the command to run and waits
 * until the daemon reports the result.
 */
export function OnboardingPage() {
  const { step: stepParam } = useParams();
  const { theme, toggle } = useTheme();
  const status = useResource((s) => s.onboarding.status(), ['onboarding']);
  const data = status.status === 'success' ? status.data : null;
  const index = stepParam ? ONBOARDING_STEPS.findIndex((s) => s.id === stepParam) : -1;
  const step = ONBOARDING_STEPS[index];
  const waiting = Boolean(data && step?.requires && step.requires !== 'verification' && !milestoneMet(data, step.requires));
  const { reload } = status;

  // Poll while the current step waits for something to happen in the terminal.
  useEffect(() => {
    if (!waiting) return;
    const t = setInterval(reload, POLL_MS);
    return () => clearInterval(t);
  }, [waiting, reload]);

  if (data && !step) {
    const next = ONBOARDING_STEPS[firstOpenStep(data)];
    return <Navigate to={`/welcome/${next?.id ?? 'machine'}`} replace />;
  }

  return (
    <div className="flex min-h-screen flex-col">
      <header className="flex min-h-14 flex-wrap items-center gap-x-7 gap-y-2 border-b border-line px-8 py-2">
        <Link to="/" aria-label="Aheadloop console">
          <Wordmark />
        </Link>
        <nav aria-label="Setup steps">
          <ol className="m-0 flex list-none flex-wrap items-center gap-1 p-0">
            {ONBOARDING_STEPS.map((s, i) => {
              const done = Boolean(data && s.requires && milestoneMet(data, s.requires));
              const current = i === index;
              return (
                <li key={s.id}>
                  <Link to={`/welcome/${s.id}`} aria-current={current ? 'step' : undefined} className={cn('flex h-7 items-center gap-2 rounded-md px-2.5', current ? 'bg-hover text-fg' : done ? 'text-fg hover:bg-hover' : 'text-fg-3 hover:bg-hover hover:text-fg')}>
                    <span className={cn('grid size-4 place-items-center rounded-full font-mono text-[10px]', done ? 'shadow-[inset_0_0_0_1.5px_var(--fg-3)]' : current ? 'shadow-[inset_0_0_0_1.5px_var(--fg)]' : 'shadow-[inset_0_0_0_1.5px_var(--line-strong)]')}>
                      {done ? <Check className="size-2.5" strokeWidth={3} aria-label="done" /> : i + 1}
                    </span>
                    {s.title}
                  </Link>
                </li>
              );
            })}
          </ol>
        </nav>
        <div className="ml-auto flex items-center gap-1">
          <Button variant="ghost" asChild>
            <Link to="/">Skip to console</Link>
          </Button>
          <Button variant="ghost" size="icon" onClick={toggle} aria-label={theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'}>
            {theme === 'dark' ? <Sun aria-hidden /> : <Moon aria-hidden />}
          </Button>
        </div>
      </header>
      <PrototypeNotice />
      <ScenarioBanner />

      <div className="flex flex-1 flex-wrap items-stretch">
        <main id="main" className="flex min-w-0 max-w-[820px] flex-[999_1_560px] flex-col gap-7 px-12 py-10 max-md:px-6">
          {status.status === 'loading' ? <LoadingRows rows={5} label="Checking this machine" /> : null}
          {status.status === 'error' ? <ErrorState error={status.error} onRetry={status.reload} /> : null}
          {data && step ? <StepBody status={data} step={step} index={index} refresh={status.reload} refreshing={status.status === 'success' && status.refreshing} /> : null}
        </main>
        {data ? <MachinePanel status={data} /> : null}
      </div>
    </div>
  );
}
