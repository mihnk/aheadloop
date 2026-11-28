/**
 * In-memory implementation of every service port, backed by `src/mocks`.
 * Replace with a real adapter by providing another `AheadloopServices` to
 * <ServicesProvider>. Nothing here touches the network.
 */
import type { AttentionItem, ConnectionTestResult, SessionDetail, VerificationPolicy } from '@/domain';
import { buildAnalyticsReport, buildOverviewMetrics, BLOCKED_CAUSES, emptyOverviewMetrics } from '@/mocks/analytics';
import { DEMO_NOW } from '@/mocks/clock';
import { currentRef, toActivityLane, toSummary } from '@/mocks/derive';
import { buildExecution } from '@/mocks/execution';
import { CONNECTION_TESTS, INTEGRATIONS } from '@/mocks/integrations';
import { AGENTS, daemonInfo, daemonStatus, FIRST_VERIFICATION, INIT_TEMPLATE, machineStatus, PROJECTS } from '@/mocks/local';
import { BYPASS_ATTEMPTS, POLICIES } from '@/mocks/policies';
import { REPOSITORIES } from '@/mocks/repositories';
import { buildAllSessions } from '@/mocks/sessions';
import { formatDuration, formatSpan, secondsBetween } from '@/logic/format';
import { ServiceError } from '../errors';
import type { AheadloopServices } from '../types';
import { createFreshInstall } from './freshInstall';
import { simulate, type ScenarioSource } from './scenario';

const clone = <T>(v: T): T => structuredClone(v);

function attentionFor(sessions: SessionDetail[], now: Date): AttentionItem[] {
  const items: AttentionItem[] = [];
  for (const s of sessions) {
    const base = { sessionId: s.id, repository: s.repository, provider: s.provider };
    if (s.activity === 'blocked') {
      const waitingOn = s.agentTimeline[s.agentTimeline.length - 1]?.reason ?? 'Waiting on verification';
      items.push({ ...base, kind: 'blocked', summary: waitingOn, since: formatDuration(s.blockedNow) });
    } else if (s.activity === 'offline') {
      items.push({ ...base, kind: 'offline', summary: `Heartbeat lost · ${s.heldRuns} runs held`, since: formatSpan(secondsBetween(s.agentTimeline[s.agentTimeline.length - 1]?.from ?? s.startedAt, now)) });
    } else if (s.lifecycle === 'active' && s.progress.failed > 0) {
      items.push({ ...base, kind: 'failing', summary: s.lastFeedback?.summary ?? 'A required check is failing', since: s.lastFeedback ? formatSpan(secondsBetween(s.lastFeedback.at, now)) : '' });
    } else if (s.lifecycle === 'failed' && s.endedAt && secondsBetween(s.endedAt, now) < 3600) {
      items.push({ ...base, kind: 'failed', summary: s.lastFeedback?.summary ?? 'Final gate failed', since: formatSpan(secondsBetween(s.endedAt, now)) });
    }
  }
  const order = { blocked: 0, failing: 1, offline: 2, failed: 3 } as const;
  return items.sort((a, b) => order[a.kind] - order[b.kind]);
}

export function createMockServices(scenario: ScenarioSource): AheadloopServices {
  const now = () => new Date(DEMO_NOW);
  // Built once; policy edits mutate this in-memory copy for the session.
  const sessions = buildAllSessions(DEMO_NOW);
  const policies: VerificationPolicy[] = clone(POLICIES);
  // Onboarding simulators: a fresh machine (empty scenario) and a re-run of
  // setup on the demo workspace, which adds a new project (billing-worker).
  const fresh = createFreshInstall({ daemonAlreadyRunning: false });
  const rerun = createFreshInstall({ daemonAlreadyRunning: true });
  const install = (empty: boolean) => (empty ? fresh : rerun);
  const wait = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

  return {
    clock: { now },

    workspace: {
      repositories: () => simulate(scenario, (empty) => (empty ? [] : clone(REPOSITORIES))),
    },

    overview: {
      get: (scope) =>
        simulate(scenario, (empty) => {
          if (empty) return { metrics: emptyOverviewMetrics(), lanes: [], blockedCauses: [], attention: [] };
          const inScope = sessions.filter((s) => (scope.repository === 'all' || s.repository === scope.repository) && (scope.provider === 'all' || s.provider === scope.provider));
          const active = inScope.filter((s) => s.lifecycle === 'active');
          const metrics = buildOverviewMetrics(scope.repository, {
            active: active.length,
            blocked: active.filter((s) => s.activity === 'blocked').length,
            offline: active.filter((s) => s.activity === 'offline').length,
          });
          return {
            metrics: clone(metrics),
            lanes: active.map((s) => toActivityLane(s, DEMO_NOW)),
            blockedCauses: clone(BLOCKED_CAUSES),
            attention: attentionFor(inScope, DEMO_NOW),
          };
        }),
    },

    sessions: {
      list: () => simulate(scenario, (empty) => (empty ? [] : clone(sessions.map(toSummary)))),
      get: (id) =>
        simulate(scenario, (empty) => {
          const found = empty ? undefined : sessions.find((s) => s.id === id);
          if (!found) throw new ServiceError('not-found', `Session ${id} does not exist in this workspace.`);
          return clone(found);
        }),
    },

    verifications: {
      list: () =>
        simulate(scenario, (empty) => {
          if (empty) return [];
          const items = sessions.flatMap((s) => {
            const current = currentRef(s);
            return s.runs.map((run) => ({ run, current }));
          });
          return clone(items.sort((a, b) => (b.run.startedAt ?? b.run.queuedAt ?? '').localeCompare(a.run.startedAt ?? a.run.queuedAt ?? '')));
        }),
    },

    execution: {
      snapshot: () =>
        simulate(scenario, (empty) => {
          const snap = buildExecution();
          if (!empty) return snap;
          return { ...snap, queue: [], active: [], decisions: [], projects: [], containerMinutes: [], executor: { ...snap.executor, running: 0, queued: 0 }, summary: { ...snap.summary, running: 0, queued: 0, waitingAgents: 0, sharedToday: 0, supersededToday: 0, supersededSavedSeconds: 0 } };
        }),
    },

    analytics: {
      report: () => simulate(scenario, (empty) => {
        const r = buildAnalyticsReport();
        return empty ? { ...r, trends: [], repositories: [], providers: [], comparisons: [] } : r;
      }),
    },

    integrations: {
      list: () => simulate(scenario, (empty) => clone(empty ? INTEGRATIONS.map((i) => (i.status === 'connected' || i.status === 'disconnected' ? { ...i, status: 'not-connected' as const } : i)) : INTEGRATIONS)),
      test: (id) =>
        simulate(scenario, (): ConnectionTestResult => {
          const checks = CONNECTION_TESTS[id];
          if (!checks) throw new ServiceError('not-found', `No connection test for ${id}.`);
          return { integrationId: id, ranAt: now().toISOString(), checks: clone(checks), ok: checks.every((c) => c.ok) };
        }),
    },

    policies: {
      list: () => simulate(scenario, () => clone(policies)),
      bypassAttempts: () => simulate(scenario, (empty) => (empty ? [] : clone(BYPASS_ATTEMPTS))),
      save: (id, draft) =>
        simulate(scenario, () => {
          const p = policies.find((x) => x.id === id);
          if (!p) throw new ServiceError('not-found', `Policy ${id} not found.`);
          for (const rule of p.gate.checks) {
            const next = draft.requiredChecks[rule.check];
            if (next !== undefined && !rule.lockedBy) rule.required = next;
          }
          p.concurrency = { ...draft.concurrency };
          p.version += 1;
          p.editedAt = now().toISOString();
          p.editedBy = 'you (demo)';
          return clone(p);
        }),
    },

    local: {
      machine: () => simulate(scenario, (empty) => machineStatus(empty ? install(true).peek().daemon : true)),
      daemon: () =>
        simulate(scenario, (empty) => {
          const info = daemonInfo();
          if (!empty || install(true).peek().daemon) return empty ? { ...info, status: { ...daemonStatus(true), runningChecks: 0, queuedChecks: 0 }, events: info.events.slice(2) } : info;
          return { ...info, status: daemonStatus(false), storageBytes: { caches: 0, snapshots: 0, logs: 0, evidence: 0, events: 0 }, events: [] };
        }),
      projects: () => simulate(scenario, (empty) => (empty ? (install(true).peek().project ? [clone(INIT_TEMPLATE)] : []) : clone(PROJECTS))),
      agents: () => simulate(scenario, (empty) => (empty ? (install(true).peek().session ? [{ agent: 'claude-code', sessions7d: 1, instructionsFile: null, kind: 'coding-agent' as const, via: 'hooks' as const, hooksFile: '.claude/settings.local.json' }] : []) : clone(AGENTS))),
    },

    onboarding: {
      status: () =>
        simulate(scenario, (empty) => {
          const m = install(empty).observe();
          return {
            machine: machineStatus(m.daemon),
            project: m.project ? clone(INIT_TEMPLATE) : null,
            session: m.session ? { id: 'ses_8a21c0', agent: 'claude-code', project: INIT_TEMPLATE.id, startedAt: new Date(DEMO_NOW.getTime() - 12_000).toISOString() } : null,
            verification: m.verification ? clone(FIRST_VERIFICATION) : null,
            baseline: { days: 0, requiredDays: 14, tasks: m.verification ? 1 : 0, requiredTasks: 50 },
          };
        }),
      runFirstVerification: async () => {
        const result = await simulate(scenario, (empty) => {
          if (!install(empty).peek().session) throw new ServiceError('internal', 'No session in this project yet. Run aheadloop session start first.');
          return clone(FIRST_VERIFICATION);
        });
        await wait(2200); // checks "run"
        const empty = scenario.current() === 'empty';
        install(empty).markVerified();
        return result;
      },
    },
  };
}
