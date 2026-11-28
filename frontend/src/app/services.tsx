import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from 'react';
import { createMockServices } from '@/services/mock';
import { createScenarioStore, isScenario, type Scenario } from '@/services/mock/scenario';
import type { AheadloopServices } from '@/services/types';

interface ServicesContextValue {
  services: AheadloopServices;
  scenario: Scenario;
  setScenario: (s: Scenario) => void;
}

const ServicesContext = createContext<ServicesContextValue | null>(null);

function scenarioFromUrl(): Scenario {
  if (typeof window === 'undefined') return 'normal';
  const v = new URLSearchParams(window.location.search).get('scenario');
  return isScenario(v) ? v : 'normal';
}

/**
 * Provides the service implementation to the app. Pass `services` to inject
 * a real adapter; by default the in-memory mock is used.
 */
export function ServicesProvider({ children, services }: { children: ReactNode; services?: AheadloopServices }) {
  const [scenario, setScenarioState] = useState<Scenario>(scenarioFromUrl);
  // Store read by the mock on every call; updated synchronously in the
  // setter so refetches triggered by the state change see the new scenario.
  const [store] = useState(() => createScenarioStore(scenario));
  const [mock] = useState(() => createMockServices(store));
  const setScenario = useCallback(
    (s: Scenario) => {
      store.set(s);
      setScenarioState(s);
    },
    [store],
  );
  const value = useMemo(() => ({ services: services ?? mock, scenario, setScenario }), [services, mock, scenario, setScenario]);
  return <ServicesContext.Provider value={value}>{children}</ServicesContext.Provider>;
}

export function useServicesContext(): ServicesContextValue {
  const ctx = useContext(ServicesContext);
  if (!ctx) throw new Error('useServicesContext must be used inside <ServicesProvider>');
  return ctx;
}

export function useServices(): AheadloopServices {
  return useServicesContext().services;
}
