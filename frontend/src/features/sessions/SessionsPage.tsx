import { useMemo, useState } from 'react';
import { Link } from 'react-router';
import { AGENT_PROVIDER_LABEL, type AgentProvider, type RepositoryId, type SessionFacet, type SessionSummary } from '@/domain';
import { DataState } from '@/components/data/DataState';
import { Key, ProviderSelect, RepositorySelect } from '@/components/data/Filters';
import { EmptyState } from '@/components/data/States';
import { PageHeader } from '@/components/layout/PageHeader';
import { ActivityLabel, GateLabel } from '@/components/status/Status';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useQueryState } from '@/hooks/useQueryState';
import { useNow } from '@/hooks/useNow';
import { useResource } from '@/hooks/useResource';
import { formatAgo, formatDuration, formatSpan, secondsBetween } from '@/logic/format';
import { facetCounts, matchesFacet, matchesQuery, progressDone, progressTotal, sortSessions, type SessionSort } from '@/logic/sessions';
import { cn, pct } from '@/lib/utils';

const FACETS: { value: SessionFacet | 'all'; label: string }[] = [
  { value: 'all', label: 'All' },
  { value: 'developing', label: 'Developing' },
  { value: 'verifying', label: 'Verifying' },
  { value: 'blocked', label: 'Blocked' },
  { value: 'offline', label: 'Offline' },
  { value: 'completed', label: 'Completed' },
  { value: 'failed', label: 'Failed' },
];

const SORTS: { value: SessionSort; label: string }[] = [
  { value: 'blocked-now', label: 'Blocked now' },
  { value: 'blocked-total', label: 'Blocked total' },
  { value: 'duration', label: 'Duration' },
  { value: 'latest-feedback', label: 'Latest feedback' },
];

export function ProgressBar({ s }: { s: SessionSummary }) {
  const total = progressTotal(s);
  const p = s.progress;
  return (
    <span className="flex h-1 w-[72px] overflow-hidden rounded-full bg-line" role="img" aria-label={`${p.passed} passed, ${p.reused} reused, ${p.failed} failed, ${p.running} running, ${p.pending} pending`}>
      <span className="bg-ok" style={{ width: pct(p.passed, total) }} />
      <span className="bg-reuse" style={{ width: pct(p.reused, total) }} />
      <span className="bg-fail" style={{ width: pct(p.failed, total) }} />
      <span className="bg-run" style={{ width: pct(p.running, total) }} />
    </span>
  );
}

export function SessionsPage() {
  const now = useNow();
  const [facet, setFacet] = useQueryState<SessionFacet | 'all'>('state', 'all', FACETS.map((f) => f.value));
  const [repository, setRepository] = useQueryState<RepositoryId | 'all'>('repo', 'all');
  const [provider, setProvider] = useQueryState<AgentProvider | 'all'>('agent', 'all');
  const [sort, setSort] = useQueryState<SessionSort>('sort', 'blocked-now', SORTS.map((s) => s.value));
  const [text, setText] = useState('');
  const sessions = useResource((s) => s.sessions.list(), ['sessions']);

  const view = useMemo(() => {
    if (sessions.status !== 'success') return null;
    const base = sessions.data.filter((s) => matchesQuery(s, { text, repository, provider }));
    return { counts: facetCounts(base), rows: sortSessions(base.filter((s) => matchesFacet(s, facet)), sort, now), total: sessions.data.length };
  }, [sessions, text, repository, provider, facet, sort, now]);

  const reset = () => {
    setFacet('all');
    setRepository('all');
    setProvider('all');
    setText('');
  };

  return (
    <>
      <PageHeader title="Agent Sessions">
        <label className="mr-1.5">
          <span className="sr-only">Search sessions</span>
          <Input value={text} onChange={(e) => setText(e.target.value)} placeholder="Search id or branch" className="w-[200px]" />
        </label>
        <RepositorySelect value={repository} onChange={setRepository} />
        <ProviderSelect value={provider} onChange={setProvider} />
        <Select value={sort} onValueChange={(v) => setSort(v as SessionSort)}>
          <SelectTrigger aria-label="Sort">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {SORTS.map((s) => (
              <SelectItem key={s.value} value={s.value}>
                {s.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </PageHeader>

      <div role="tablist" aria-label="Session state" className="flex flex-wrap gap-x-5 border-b border-line px-6">
        {FACETS.map((f) => (
          <button
            key={f.value}
            role="tab"
            type="button"
            aria-selected={facet === f.value}
            onClick={() => setFacet(f.value)}
            className={cn('h-9 text-[12.5px] font-medium text-fg-3 hover:text-fg', facet === f.value && 'text-fg shadow-[inset_0_-2px_0_var(--fg)]')}
          >
            {f.label}
            <span className="ml-1.5 font-normal text-fg-3">{view ? view.counts[f.value] : ''}</span>
          </button>
        ))}
      </div>

      <DataState
        resource={sessions}
        isEmpty={(d) => d.length === 0}
        empty={
          <EmptyState title="No sessions yet" action={<Link to="/integrations" className="underline underline-offset-4">Connect a coding agent</Link>}>
            A session starts when a connected agent pushes its first snapshot.
          </EmptyState>
        }
      >
        {() =>
          view && view.rows.length === 0 ? (
            <div className="flex items-center justify-center gap-3 px-6 py-10 text-fg-3">
              No sessions match.
              <Button onClick={reset}>Clear filters</Button>
            </div>
          ) : (
            <>
              <Table className="min-w-[1040px]">
                <TableHeader>
                  <TableRow>
                    <TableHead>Session</TableHead>
                    <TableHead>Repository</TableHead>
                    <TableHead>Snapshot</TableHead>
                    <TableHead>Agent</TableHead>
                    <TableHead>Verification</TableHead>
                    <TableHead className="text-right">Blocked</TableHead>
                    <TableHead>Latest feedback</TableHead>
                    <TableHead className="text-right">Duration</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {view?.rows.map((s) => (
                    <TableRow key={s.id} className="hover:bg-hover">
                      <TableCell>
                        <Link to={`/sessions/${s.id}`} className="font-mono text-xs text-fg hover:underline">
                          {s.id}
                        </Link>
                        <span className="ml-2.5 text-xs text-fg-3">{s.clientName ?? AGENT_PROVIDER_LABEL[s.provider]}</span>
                      </TableCell>
                      <TableCell>
                        <div className="flex max-w-[300px] items-baseline gap-2">
                          {s.repository.split('/')[1]}
                          <span className="truncate font-mono text-xs text-fg-3" title={s.workspace}>
                            {s.workspace}
                          </span>
                        </div>
                      </TableCell>
                      <TableCell className="font-mono text-xs">
                        s{s.currentSnapshot.ordinal} <span className="text-fg-3">{s.currentSnapshot.sha}</span>
                      </TableCell>
                      <TableCell>
                        <ActivityLabel activity={s.activity} />
                      </TableCell>
                      <TableCell>
                        <span className="inline-flex items-center gap-2.5">
                          <ProgressBar s={s} />
                          <span className="font-mono text-xs text-fg-2">
                            {progressDone(s)}/{progressTotal(s)}
                          </span>
                          <GateLabel gate={s.gate} />
                          {s.heldRuns ? <span className="text-xs text-fg-3">{s.heldRuns} held</span> : null}
                        </span>
                      </TableCell>
                      <TableCell className={cn('text-right font-mono text-xs', s.blockedNow ? 'text-block' : 'text-fg-3')}>{s.blockedNow ? formatDuration(s.blockedNow) : s.blockedTotal ? formatDuration(s.blockedTotal) : '—'}</TableCell>
                      <TableCell className="text-fg-2" title={s.lastFeedback?.summary}>
                        <div className="max-w-[280px] truncate">
                          {s.lastFeedback ? (
                            <>
                              <span className="mr-2 font-mono text-xs text-fg-3">{formatAgo(s.lastFeedback.at, now).replace(' ago', '')}</span>
                              {s.lastFeedback.summary}
                            </>
                          ) : (
                            <span className="text-fg-3">waiting for first result</span>
                          )}
                        </div>
                      </TableCell>
                      <TableCell className="text-right font-mono text-xs text-fg-3">{formatSpan(secondsBetween(s.startedAt, s.endedAt ?? now))}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
              <div className="flex flex-wrap items-center gap-4 px-6 py-3">
                <span className="mr-auto text-xs text-fg-3">
                  {view?.rows.length} of {view?.total} today · Blocked shows the current wait, else the session total · States overlap
                </span>
                <Key swatch="bg-ok" label="passed" />
                <Key swatch="bg-reuse" label="reused" />
                <Key swatch="bg-fail" label="failed" />
                <Key swatch="bg-run" label="running" />
                <Key swatch="bg-line" label="pending" />
              </div>
            </>
          )
        }
      </DataState>
    </>
  );
}
