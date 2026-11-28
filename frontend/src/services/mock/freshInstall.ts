import type { OnboardingMilestone } from '@/domain';

/**
 * Simulates a developer working through setup in a terminal while the
 * console watches. Each milestone becomes "detected" a few seconds after the
 * console first asks about it, in order. Purely a demo device.
 */
export interface FreshInstall {
  observe(): Record<OnboardingMilestone, boolean>;
  peek(): Record<OnboardingMilestone, boolean>;
  markVerified(): void;
}

export function createFreshInstall(opts: { daemonAlreadyRunning: boolean; delayMs?: number }): FreshInstall {
  const delay = opts.delayMs ?? 3000;
  const order: OnboardingMilestone[] = opts.daemonAlreadyRunning ? ['project', 'session'] : ['daemon', 'project', 'session'];
  const seen = new Map<OnboardingMilestone, number>();
  let verified = false;
  const ready = (m: OnboardingMilestone): boolean => {
    if (m === 'daemon' && opts.daemonAlreadyRunning) return true;
    if (m === 'verification') return verified;
    const t = seen.get(m);
    return t !== undefined && Date.now() - t >= delay;
  };
  const snapshot = () => ({ daemon: ready('daemon'), project: ready('project'), session: ready('session'), verification: ready('verification') });
  return {
    observe() {
      for (const m of order) {
        if (ready(m)) continue;
        if (!seen.has(m)) seen.set(m, Date.now());
        break;
      }
      return snapshot();
    },
    peek: snapshot,
    markVerified() {
      verified = true;
    },
  };
}
