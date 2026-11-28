import type { ExecutionSnapshot } from '@/domain';
import { minutesAgo } from './clock';

/**
 * Execution state at DEMO_NOW, modelled on standalone mode: one Docker Engine on this
 * machine, a global limit of 5 parallel containers (all busy; at most 300
 * container-minutes per hour), per-project
 * limits, and the agent-aware queue (starvation guard → blocked → fair share).
 * Queue and running entries reference the demo sessions.
 */
export function buildExecution(): ExecutionSnapshot {
  return {
    summary: {
      running: 5,
      maxParallel: 5,
      queued: 9,
      waitingAgents: 2,
      queueP50: 41,
      queueP90: 190,
      sharedToday: 43,
      supersededToday: 27,
      supersededSavedSeconds: 6720,
    },
    executor: { kind: 'docker', engineVersion: '27.4', reachable: true, running: 5, maxParallel: 5, queued: 9, maxQueue: 64 },
    projects: [
      { project: 'payments-api', running: 1, maxParallel: 4, queued: 1 },
      { project: 'web-console', running: 2, maxParallel: 4, queued: 3 },
      { project: 'ingest-pipeline', running: 1, maxParallel: 4, queued: 3 },
      { project: 'mobile-sdk', running: 1, maxParallel: 2, queued: 2 },
    ],
    queue: [
      { runId: 'run_7f3ae7_s5_integrationtests', check: 'integration-tests', sessionId: 'ses_7f3ae7', project: 'ingest-pipeline', basis: 'aged', agentWaiting: false, reason: 'Queued over 60 s. The agent is offline; the request keeps running.', queuedAt: minutesAgo(10) },
      { runId: 'run_7f3ae7_s5_contracttests', check: 'contract-tests', sessionId: 'ses_7f3ae7', project: 'ingest-pipeline', basis: 'aged', agentWaiting: false, reason: 'Queued over 60 s.', queuedAt: minutesAgo(10) },
      { runId: 'run_7f3b10_s4_integrationtests', check: 'integration-tests', sessionId: 'ses_7f3b10', project: 'payments-api', basis: 'aged', agentWaiting: true, reason: 'Queued over 60 s, and the agent is waiting on it.', queuedAt: minutesAgo(6.17) },
      { runId: 'run_7f3b19_s1_securityscan', check: 'security-scan', sessionId: 'ses_7f3b19', project: 'mobile-sdk', basis: 'aged', agentWaiting: false, reason: 'Queued over 60 s.', queuedAt: minutesAgo(3.8) },
      { runId: 'run_7f3b19_s1_unittestsarm64', check: 'unit-tests-arm64', sessionId: 'ses_7f3b19', project: 'mobile-sdk', basis: 'aged', agentWaiting: false, reason: 'Queued over 60 s.', queuedAt: minutesAgo(2.33) },
      { runId: 'run_7f39d0_s9_contracttests', check: 'contract-tests', sessionId: 'ses_7f39d0', project: 'ingest-pipeline', basis: 'aged', agentWaiting: false, reason: 'Queued over 60 s.', queuedAt: minutesAgo(1.08) },
      { runId: 'run_7f3b02_s2_build', check: 'build', sessionId: 'ses_7f3b02', project: 'web-console', basis: 'fair-share', agentWaiting: false, reason: 'Team within its share; FIFO after older work.', queuedAt: minutesAgo(0.67) },
      { runId: 'run_7f3b02_s2_typecheck', check: 'typecheck', sessionId: 'ses_7f3b02', project: 'web-console', basis: 'fair-share', agentWaiting: false, reason: 'Team within its share; FIFO after older work.', queuedAt: minutesAgo(0.67) },
      { runId: 'run_7f3b02_s2_securityscan', check: 'security-scan', sessionId: 'ses_7f3b02', project: 'web-console', basis: 'fair-share', agentWaiting: false, reason: 'Team within its share; FIFO after older work.', queuedAt: minutesAgo(0.67) },
      { runId: 'run_7f3b02_s2_e2esmoke', check: 'e2e-smoke', sessionId: 'ses_7f3b02', project: 'web-console', basis: 'dependency', agentWaiting: false, reason: 'Not runnable until build passes in the same request.', queuedAt: minutesAgo(0.33) },
    ],
    active: [
      { runId: 'run_7f3a44_s3_e2esmoke', check: 'e2e-smoke', project: 'web-console', consumers: ['ses_7f3a44'], agentWaiting: true, elapsed: 100, expected: 210 },
      { runId: 'ex_5521', check: 'unit-tests', project: 'web-console', consumers: ['ses_7f3a44', 'ses_7f3b02'], agentWaiting: true, elapsed: 54, expected: 168 },
      { runId: 'run_7f3a21_i6', check: 'integration-tests', project: 'payments-api', consumers: ['ses_7f3a21'], agentWaiting: false, elapsed: 210, expected: 390 },
      { runId: 'run_7f3b19_s1_build', check: 'build', project: 'mobile-sdk', consumers: ['ses_7f3b19'], agentWaiting: false, elapsed: 126, expected: 180 },
      { runId: 'run_7f39d0_s9_policyschemacompat', check: 'policy:schema-compat', project: 'ingest-pipeline', consumers: ['ses_7f39d0'], agentWaiting: false, elapsed: 18, expected: 18 },
    ],
    decisions: [
      { at: minutesAgo(0.03), kind: 'preferred', subject: 'integration-tests · ses_7f3b10 s4', explanation: 'The agent is waiting on it (aheadloop wait) and its team is within the fairness band. It takes the next free slot after older queued work.', impact: 'next slot' },
      { at: minutesAgo(0.32), kind: 'shared', subject: 'unit-tests · ses_7f3b02 s2', explanation: 'Same input identity (8c1e…44) as the attempt already running for ses_7f3a44 s3. Added as a second consumer instead of starting a container.', impact: '≈2m 48s' },
      { at: minutesAgo(0.7), kind: 'aged', subject: 'contract-tests · ses_7f39d0 s9', explanation: 'Queued longer than 60 s; the starvation guard moves it ahead of fair-share order.', impact: '—' },
      { at: minutesAgo(5.5), kind: 'superseded', subject: 'integration-tests · ses_7f39d0 s8', explanation: 'A new verify for s9 superseded the s8 request. Nobody was waiting on it and no other request consumed the attempt, so its container was stopped.', impact: '≈4m 00s' },
      { at: minutesAgo(9.0), kind: 'interrupted', subject: 'lint · ses_7f3ae7 s5', explanation: 'The container stopped without an exit status when Docker Engine restarted. The attempt is interrupted, never passed; it needs a new verify.', impact: 'result unknown' },
      { at: minutesAgo(17.0), kind: 'kept', subject: 'integration-tests · ses_7f3a21 s4', explanation: 'Not superseded when s5 arrived: the agent was waiting on this request, and supersession never touches waited-on work.', impact: '—' },
    ],
    containerMinutes: [
      { hour: '08', used: 150, wasted: 12 },
      { hour: '09', used: 220, wasted: 18 },
      { hour: '10', used: 250, wasted: 20 },
      { hour: '11', used: 270, wasted: 16 },
      { hour: '12', used: 240, wasted: 15 },
      { hour: '13', used: 265, wasted: 17 },
      { hour: '14', used: 230, wasted: 12 },
    ],
  };
}
