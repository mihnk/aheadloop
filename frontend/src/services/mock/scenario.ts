import { ServiceError } from '../errors';

/**
 * Demo scenarios let reviewers see every UI state without a backend.
 * Selected from the sidebar ("Demo scenario") or `?scenario=` in the URL.
 */
export type Scenario = 'normal' | 'slow' | 'empty' | 'error' | 'unreachable';

export const SCENARIOS: { id: Scenario; label: string; hint: string }[] = [
  { id: 'normal', label: 'Normal', hint: 'Demo workspace with live sessions' },
  { id: 'slow', label: 'Slow network', hint: '2.5s latency on every request' },
  { id: 'empty', label: 'Empty workspace', hint: 'Freshly installed, nothing connected yet' },
  { id: 'error', label: 'API errors', hint: 'Every request fails with a 500' },
  { id: 'unreachable', label: 'Control plane unreachable', hint: 'Network path to the control plane is down' },
];

export function isScenario(v: string | null): v is Scenario {
  return v !== null && SCENARIOS.some((s) => s.id === v);
}

export interface ScenarioSource {
  current(): Scenario;
}

const wait = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

/**
 * Wrap a mock response with latency and scenario-driven failures.
 * `empty` is resolved by the caller, which knows what "empty" means.
 */
export async function simulate<T>(source: ScenarioSource, produce: (empty: boolean) => T): Promise<T> {
  const scenario = source.current();
  await wait(scenario === 'slow' ? 2500 : 180 + Math.round(Math.random() * 220));
  if (scenario === 'error') throw new ServiceError('internal', 'The control plane returned 500 Internal Server Error (simulated).');
  if (scenario === 'unreachable') throw new ServiceError('unreachable', 'Could not reach the Aheadloop control plane at aheadloop.acme.internal (simulated).');
  return produce(scenario === 'empty');
}

/** Mutable scenario holder shared by the React provider and the mock services. */
export function createScenarioStore(initial: Scenario): ScenarioSource & { set: (s: Scenario) => void } {
  let value = initial;
  return {
    current: () => value,
    set: (s) => {
      value = s;
    },
  };
}
