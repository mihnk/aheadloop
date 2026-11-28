import { Outlet } from 'react-router';
import { useServicesContext } from '@/app/services';
import { TooltipProvider } from '@/components/ui/tooltip';
import { SCENARIOS } from '@/services/mock/scenario';
import { Sidebar } from './Sidebar';

export function ScenarioBanner() {
  const { scenario, setScenario } = useServicesContext();
  if (scenario === 'normal') return null;
  const s = SCENARIOS.find((x) => x.id === scenario);
  const tone = scenario === 'unreachable' || scenario === 'error' ? 'text-fail' : 'text-block';
  return (
    <div role="status" className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-sub px-6 py-2 text-xs">
      <span className={tone}>Demo scenario: {s?.label}</span>
      <span className="text-fg-3">{s?.hint}</span>
      <button type="button" className="ml-auto text-fg-3 hover:text-fg" onClick={() => setScenario('normal')}>
        Back to normal
      </button>
    </div>
  );
}

/**
 * Always-visible prototype notice. Every number in this build is synthetic and
 * every integration, policy and setup action is simulated; the UI must never
 * let a screenshot be mistaken for a measurement of a real system.
 */
export function PrototypeNotice() {
  return (
    <div role="note" aria-label="Prototype notice" className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line px-6 py-1.5 text-xs text-fg-3">
      <span className="font-mono text-[10.5px] text-block">PROTOTYPE</span>
      <span>All data is synthetic. Integrations, policies and setup are simulated — nothing is contacted, measured or enforced.</span>
    </div>
  );
}

export function AppShell() {
  return (
    <TooltipProvider delayDuration={250}>
      <a href="#main" className="sr-only focus:not-sr-only focus:absolute focus:left-2 focus:top-2 focus:z-50 focus:bg-canvas focus:px-3 focus:py-2">
        Skip to content
      </a>
      <div className="flex min-h-screen flex-col md:flex-row">
        <Sidebar />
        <main id="main" className="flex min-w-0 flex-1 flex-col">
          <PrototypeNotice />
          <ScenarioBanner />
          <Outlet />
        </main>
      </div>
    </TooltipProvider>
  );
}
