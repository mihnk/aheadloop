import { useMemo, useState } from 'react';
import { Link, useSearchParams } from 'react-router';
import { CHECK_CATEGORY_LABEL, EXECUTION_STATUSES, VALIDITY_KINDS, type CheckCategory, type ExecutionStatus, type RepositoryId, type ValidityKind } from '@/domain';
import { DataState } from '@/components/data/DataState';
import { RepositorySelect } from '@/components/data/Filters';
import { EmptyState } from '@/components/data/States';
import { PageHeader } from '@/components/layout/PageHeader';
import { ExecutionStatusLabel, ValidityLabel } from '@/components/status/Status';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useNow } from '@/hooks/useNow';
import { useQueryState } from '@/hooks/useQueryState';
import { useResource } from '@/hooks/useResource';
import { formatClock, formatDuration, secondsBetween } from '@/logic/format';
import { APPLICABILITY_FACET_LABEL } from '@/logic/validity';
import { facetCount, matchesVerification, toRows, type VerificationFilter } from '@/logic/verifications';
import { cn } from '@/lib/utils';
import { VerificationDrawer } from './VerificationDrawer';

const CATEGORIES = Object.keys(CHECK_CATEGORY_LABEL) as CheckCategory[];
const PAGE = 50;

function toggle<T>(set: ReadonlySet<T>, v: T): Set<T> {
  const n = new Set(set);
  if (n.has(v)) n.delete(v);
  else n.add(v);
  return n;
}

function FacetGroup<T extends string>({ title, values, selected, counts, label, onToggle }: { title: string; values: readonly T[]; selected: ReadonlySet<T>; counts: Map<T, number>; label: (v: T) => React.ReactNode; onToggle: (v: T) => void }) {
  return (
    <fieldset className="m-0 flex flex-col gap-px border-0 p-0">
      <legend className="px-2 pb-1.5 text-xs text-fg-3">{title}</legend>
      {values.map((v) => (
        <button key={v} type="button" aria-pressed={selected.has(v)} onClick={() => onToggle(v)} className={cn('flex h-7 items-center justify-between gap-2 rounded-md px-2 text-left text-fg-2 hover:bg-hover hover:text-fg', selected.has(v) && 'bg-hover text-fg')}>
          <span>{label(v)}</span>
          <span className="text-[11.5px] text-fg-3">{counts.get(v) ?? 0}</span>
        </button>
      ))}
    </fieldset>
  );
}

export function VerificationsPage() {
  const now = useNow();
  const [params, setParams] = useSearchParams();
  const [repository, setRepository] = useQueryState<RepositoryId | 'all'>('repo', 'all');
  const [text, setText] = useState(() => params.get('q') ?? '');
  const [categories, setCategories] = useState<ReadonlySet<CheckCategory>>(new Set());
  const [statuses, setStatuses] = useState<ReadonlySet<ExecutionStatus>>(new Set());
  const [validity, setValidity] = useState<ReadonlySet<ValidityKind>>(new Set());
  const [limit, setLimit] = useState(PAGE);
  const list = useResource((s) => s.verifications.list(), ['verifications']);
  const openId = params.get('run');

  const filter: VerificationFilter = { text, repository, categories, statuses, validity };
  const all = useMemo(() => (list.status === 'success' ? toRows(list.data) : []), [list]);
  const rows = all.filter((r) => matchesVerification(r, filter));
  const anyFilter = categories.size + statuses.size + validity.size > 0 || text !== '' || repository !== 'all';
  const open = openId ? all.find((r) => r.run.id === openId) : undefined;

  const setOpen = (id: string | null) =>
    setParams(
      (p) => {
        const n = new URLSearchParams(p);
        if (id) n.set('run', id);
        else n.delete('run');
        return n;
      },
      { replace: true },
    );

  const reset = () => {
    setCategories(new Set());
    setStatuses(new Set());
    setValidity(new Set());
    setText('');
    setRepository('all');
  };

  return (
    <>
      <PageHeader title="Verifications">
        <label className="mr-1.5">
          <span className="sr-only">Search verifications</span>
          <Input value={text} onChange={(e) => { setText(e.target.value); setLimit(PAGE); }} placeholder="Search check, snapshot, session, run id" className="w-[280px]" />
        </label>
        <RepositorySelect value={repository} onChange={setRepository} />
      </PageHeader>

      <DataState
        resource={list}
        isEmpty={(d) => d.length === 0}
        empty={
          <EmptyState title="No verifications yet" action={<Link to="/welcome" className="underline underline-offset-4">Open setup</Link>}>
            Verifications appear once a connected agent pushes a snapshot and a backend runs its checks.
          </EmptyState>
        }
      >
        {() => (
          <div className="flex flex-1 flex-wrap items-stretch">
            <aside aria-label="Filters" className="flex flex-col gap-5 border-line px-3 py-3.5 max-md:w-full max-md:border-b md:w-[220px] md:shrink-0 md:border-r">
              <FacetGroup title="Category" values={CATEGORIES} selected={categories} counts={facetCount(all, filter, 'category', (r) => r.run.category)} label={(v) => CHECK_CATEGORY_LABEL[v]} onToggle={(v) => setCategories((s) => toggle(s, v))} />
              <FacetGroup title="Execution" values={EXECUTION_STATUSES} selected={statuses} counts={facetCount(all, filter, 'status', (r) => r.run.status)} label={(v) => <ExecutionStatusLabel status={v} />} onToggle={(v) => setStatuses((s) => toggle(s, v))} />
              <FacetGroup title="Applicability" values={VALIDITY_KINDS} selected={validity} counts={facetCount(all, filter, 'validity', (r) => r.validity.kind)} label={(v) => APPLICABILITY_FACET_LABEL[v]} onToggle={(v) => setValidity((s) => toggle(s, v))} />
              {anyFilter ? (
                <Button variant="link" className="justify-start px-2" onClick={reset}>
                  Clear filters
                </Button>
              ) : null}
            </aside>

            <section aria-label="Verification results" className="min-w-0 flex-[999_1_640px]">
              {rows.length === 0 ? (
                <div className="flex items-center justify-center gap-3 px-6 py-10 text-fg-3">
                  No verifications match.
                  <Button onClick={reset}>Clear filters</Button>
                </div>
              ) : (
                <Table className="min-w-[820px]">
                  <TableHeader>
                    <TableRow>
                      <TableHead>Check</TableHead>
                      <TableHead>Repository · snapshot</TableHead>
                      <TableHead>Execution</TableHead>
                      <TableHead>Applies to</TableHead>
                      <TableHead>Sessions</TableHead>
                      <TableHead className="text-right">Duration</TableHead>
                      <TableHead className="text-right">Started</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {rows.slice(0, limit).map((r) => {
                      const run = r.run;
                      const t = run.startedAt ?? run.queuedAt;
                      return (
                        <TableRow key={run.id} data-state={run.id === openId ? 'selected' : undefined} className="cursor-pointer hover:bg-hover" onClick={() => setOpen(run.id)}>
                          <TableCell>
                            <button type="button" className="font-mono text-xs text-fg hover:underline" onClick={(e) => { e.stopPropagation(); setOpen(run.id); }}>
                              {run.check}
                            </button>
                          </TableCell>
                          <TableCell>
                            {run.repository.split('/')[1]}
                            <span className="ml-2 font-mono text-xs text-fg-2">
                              s{run.snapshot.ordinal} <span className="text-fg-3">{run.snapshot.sha}</span>
                            </span>
                          </TableCell>
                          <TableCell>
                            <ExecutionStatusLabel status={run.status} />
                          </TableCell>
                          <TableCell>
                            <ValidityLabel validity={r.validity} current={r.current} />
                          </TableCell>
                          <TableCell className="font-mono text-xs text-fg-2">
                            {run.sessions[0]}
                            {run.sessions.length > 1 ? <span className="text-fg-3"> +{run.sessions.length - 1}</span> : null}
                          </TableCell>
                          <TableCell className="text-right font-mono text-xs text-fg-2">{run.status === 'reused' || !run.startedAt ? '—' : formatDuration(secondsBetween(run.startedAt, run.finishedAt ?? now))}</TableCell>
                          <TableCell className="text-right font-mono text-xs text-fg-3">{t ? formatClock(t) : '—'}</TableCell>
                        </TableRow>
                      );
                    })}
                  </TableBody>
                </Table>
              )}
              <div className="flex items-center gap-4 px-6 py-3 text-xs text-fg-3">
                <span>
                  {Math.min(limit, rows.length)} of {rows.length} shown · {all.length} runs today
                </span>
                {rows.length > limit ? <Button onClick={() => setLimit((l) => l + PAGE)}>Show {Math.min(PAGE, rows.length - limit)} more</Button> : null}
              </div>
            </section>
          </div>
        )}
      </DataState>

      <VerificationDrawer row={open ?? null} now={now} onClose={() => setOpen(null)} />
    </>
  );
}
