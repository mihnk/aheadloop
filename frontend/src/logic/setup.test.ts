import { describe, expect, it } from 'vitest';
import type { OnboardingStatus } from '@/domain';
import { AGENTS, INIT_TEMPLATE, machineStatus, PROJECTS } from '@/mocks/local';
import { REPOSITORIES } from '@/mocks/repositories';
import { createFreshInstall } from '@/services/mock/freshInstall';
import { configToJson } from './config';
import { firstOpenStep, ONBOARDING_STEPS } from './onboarding';
import { buildChecklist, checklistSummary } from './setup';

const status = (o: Partial<OnboardingStatus> = {}): OnboardingStatus => ({
  machine: machineStatus(true),
  project: null,
  session: null,
  verification: null,
  baseline: { days: 0, requiredDays: 14, tasks: 0, requiredTasks: 50 },
  ...o,
});

describe('onboarding', () => {
  it('opens on the first step whose milestone is not met', () => {
    expect(ONBOARDING_STEPS[firstOpenStep(status({ machine: machineStatus(false) }))]?.id).toBe('machine');
    expect(ONBOARDING_STEPS[firstOpenStep(status())]?.id).toBe('project');
    expect(ONBOARDING_STEPS[firstOpenStep(status({ project: INIT_TEMPLATE }))]?.id).toBe('agent');
  });

  it('detects milestones in order, one at a time', async () => {
    const sim = createFreshInstall({ daemonAlreadyRunning: false, delayMs: 10 });
    expect(sim.observe()).toMatchObject({ daemon: false, project: false });
    await new Promise((r) => setTimeout(r, 15));
    expect(sim.observe()).toMatchObject({ daemon: true, project: false });
    await new Promise((r) => setTimeout(r, 15));
    expect(sim.observe()).toMatchObject({ project: true, session: false, verification: false });
    sim.markVerified();
    expect(sim.peek().verification).toBe(true);
  });
});

describe('setup checklist', () => {
  it('flags config drift, missing agent instructions and incomplete baselines', () => {
    const groups = buildChecklist(machineStatus(true), PROJECTS, AGENTS, REPOSITORIES);
    const items = groups.flatMap((g) => g.items);
    expect(items.find((i) => i.id === 'p-web-console')?.state).toBe('attention');
    expect(items.find((i) => i.id === 'p-web-console')?.command).toBe('aheadloop session update-config');
    expect(items.find((i) => i.id === 'a-cursor')?.state).toBe('attention');
    expect(items.find((i) => i.id === 'b-acme/mobile-sdk')?.state).toBe('collecting');
    const { ready, total } = checklistSummary(groups);
    expect(ready).toBe(total - 3);
  });

  it('tells a fresh machine what to run', () => {
    const items = buildChecklist(machineStatus(false), [], [], []).flatMap((g) => g.items);
    expect(items.find((i) => i.id === 'daemon')?.command).toBe('aheadloop daemon start');
    expect(items.find((i) => i.id === 'p-none')?.command).toBe('aheadloop init');
  });
});

describe('configToJson', () => {
  it('writes the aheadloop.json shape with only non-default overrides', () => {
    const doc = JSON.parse(configToJson(INIT_TEMPLATE)) as { checks: Record<string, unknown>[]; concurrency: { max_parallel: number } };
    expect(doc.concurrency.max_parallel).toBe(4);
    expect(doc.checks[2]).toEqual({ name: 'test-uncached', run: ['go', 'test', '-count=1', './...'], depends_on: ['build'], required: false, cacheable: false });
    expect(doc.checks[0]).toEqual({ name: 'build', run: ['go', 'build', './...'] });
  });
});
