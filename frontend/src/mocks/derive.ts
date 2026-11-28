import type { ActivityLane, SessionDetail, SessionSummary, SnapshotRef } from '@/domain';
import { evaluateGate, latestRunFor } from '@/logic/gate';
import { resolveValidity } from '@/logic/validity';
import { mergeIntervals } from '@/logic/timeline';

export function currentRef(d: SessionDetail): SnapshotRef {
  const s = d.snapshots[d.snapshots.length - 1];
  if (!s) throw new Error(`no snapshots for ${d.id}`);
  return { id: s.id, ordinal: s.ordinal, sha: s.sha };
}

/** Fill summary fields from the detail so every screen agrees. */
export function finalize(d: SessionDetail, now: Date): SessionDetail {
  const cur = currentRef(d);
  const progress = { passed: 0, reused: 0, failed: 0, running: 0, pending: 0 };
  let held = 0;
  for (const check of d.requiredChecks) {
    const run = latestRunFor(d.runs, check, cur);
    if (!run) {
      progress.pending += 1;
      continue;
    }
    const v = resolveValidity(run, cur);
    if (v.kind === 'reused') progress.reused += 1;
    else if (v.kind === 'valid' && run.status === 'passed') progress.passed += 1;
    else if (v.kind === 'valid' && run.status === 'failed') progress.failed += 1;
    else if (run.status === 'running') progress.running += 1;
    else {
      progress.pending += 1;
      if (d.activity === 'offline') held += 1;
    }
  }

  const blockedSegs = d.agentTimeline.filter((s) => s.kind === 'blocked');
  const end = d.endedAt ? Date.parse(d.endedAt) : now.getTime();
  const blockedTotal = Math.round(blockedSegs.reduce((acc, s) => acc + (Math.min(Date.parse(s.to), end) - Date.parse(s.from)) / 1000, 0));
  const lastSeg = d.agentTimeline[d.agentTimeline.length - 1];
  const blockedNow = d.activity === 'blocked' && lastSeg?.kind === 'blocked' ? Math.round((end - Date.parse(lastSeg.from)) / 1000) : 0;

  const delivered = d.runs.filter((r) => r.feedback && r.status !== 'reused').sort((a, b) => (a.feedback?.deliveredAt ?? '').localeCompare(b.feedback?.deliveredAt ?? ''));
  // "Meaningful" feedback: a failure on the current snapshot outranks later passes.
  const currentFailure = delivered.filter((r) => r.status === 'failed' && r.snapshot.id === cur.id).pop();
  const lf = currentFailure ?? delivered[delivered.length - 1];
  const lastFeedback = lf?.feedback
    ? { at: lf.feedback.deliveredAt, summary: lf.status === 'failed' ? `${lf.check} failed on s${lf.snapshot.ordinal}${lf.findings.length ? ` · ${lf.findings.length} finding${lf.findings.length > 1 ? 's' : ''}` : ''}` : `${lf.check} passed on s${lf.snapshot.ordinal}` }
    : null;

  return {
    ...d,
    progress,
    verifying: d.lifecycle === 'active' && progress.running + progress.pending > 0,
    heldRuns: held,
    blockedNow,
    blockedTotal,
    lastFeedback,
    // Gate presentation comes from evaluating the runs, never from lifecycle.
    gate: evaluateGate(d.requiredChecks, d.runs, cur),
  };
}

/** Overview lanes: agent state and merged verification activity in a window. */
export function toActivityLane(d: SessionDetail, now: Date): ActivityLane {
  const nowIso = now.toISOString();
  const verifying = mergeIntervals(
    d.runs
      .filter((r) => r.status !== 'reused' && (r.startedAt || r.queuedAt))
      .map((r) => ({ from: r.startedAt ?? r.queuedAt ?? nowIso, to: r.finishedAt ?? nowIso })),
  );
  return { sessionId: d.id, provider: d.provider, repository: d.repository, agent: d.agentTimeline, verifying, blockedNow: d.blockedNow, offline: d.activity === 'offline' };
}

/** Strip a detail down to the list-view summary. */
export function toSummary(d: SessionDetail): SessionSummary {
  return {
    id: d.id,
    provider: d.provider,
    ...(d.clientName ? { clientName: d.clientName } : {}),
    repository: d.repository,
    workspace: d.workspace,
    currentSnapshot: d.currentSnapshot,
    startedAt: d.startedAt,
    ...(d.endedAt ? { endedAt: d.endedAt } : {}),
    lifecycle: d.lifecycle,
    activity: d.activity,
    progress: d.progress,
    verifying: d.verifying,
    heldRuns: d.heldRuns,
    blockedNow: d.blockedNow,
    blockedTotal: d.blockedTotal,
    lastFeedback: d.lastFeedback,
    gate: d.gate,
  };
}
