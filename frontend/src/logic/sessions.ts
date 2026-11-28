import type { AgentProvider, RepositoryId, SessionFacet, SessionSummary } from '@/domain';

export function matchesFacet(s: SessionSummary, facet: SessionFacet | 'all'): boolean {
  switch (facet) {
    case 'all':
      return true;
    case 'developing':
      return s.activity === 'developing';
    case 'verifying':
      return s.lifecycle === 'active' && s.verifying;
    case 'blocked':
      return s.activity === 'blocked';
    case 'offline':
      return s.activity === 'offline';
    case 'completed':
      return s.lifecycle === 'completed';
    case 'failed':
      return s.lifecycle === 'failed';
  }
}

export interface SessionQuery {
  text: string;
  repository: RepositoryId | 'all';
  provider: AgentProvider | 'all';
}

export function matchesQuery(s: SessionSummary, q: SessionQuery): boolean {
  if (q.repository !== 'all' && s.repository !== q.repository) return false;
  if (q.provider !== 'all' && s.provider !== q.provider) return false;
  const text = q.text.trim().toLowerCase();
  if (text && !s.id.includes(text) && !s.workspace.toLowerCase().includes(text) && !(s.clientName ?? '').toLowerCase().includes(text)) return false;
  return true;
}

export type SessionSort = 'blocked-now' | 'blocked-total' | 'duration' | 'latest-feedback';

export function sortSessions(list: readonly SessionSummary[], sort: SessionSort, now: Date): SessionSummary[] {
  const age = (s: SessionSummary) => (s.endedAt ? Date.parse(s.endedAt) : now.getTime()) - Date.parse(s.startedAt);
  const fb = (s: SessionSummary) => (s.lastFeedback ? Date.parse(s.lastFeedback.at) : 0);
  const copy = [...list];
  switch (sort) {
    case 'blocked-now':
      // Waiting agents first, then other active sessions, then ended ones.
      return copy.sort((a, b) => b.blockedNow - a.blockedNow || Number(b.lifecycle === 'active') - Number(a.lifecycle === 'active') || b.blockedTotal - a.blockedTotal);
    case 'blocked-total':
      return copy.sort((a, b) => b.blockedTotal - a.blockedTotal);
    case 'duration':
      return copy.sort((a, b) => age(b) - age(a));
    case 'latest-feedback':
      return copy.sort((a, b) => fb(b) - fb(a));
  }
}

export function facetCounts(list: readonly SessionSummary[]): Record<SessionFacet | 'all', number> {
  const facets: (SessionFacet | 'all')[] = ['all', 'developing', 'verifying', 'blocked', 'offline', 'completed', 'failed'];
  return Object.fromEntries(facets.map((f) => [f, list.filter((s) => matchesFacet(s, f)).length])) as Record<SessionFacet | 'all', number>;
}

export function progressDone(s: SessionSummary): number {
  return s.progress.passed + s.progress.reused;
}

export function progressTotal(s: SessionSummary): number {
  const p = s.progress;
  return p.passed + p.reused + p.failed + p.running + p.pending;
}
