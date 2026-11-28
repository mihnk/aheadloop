import type { CheckCategory, ExecutionStatus, RepositoryId, SnapshotRef, Validity, ValidityKind, VerificationRun } from '@/domain';
import { resolveValidity } from './validity';

/** A run paired with the snapshot it must be judged against. */
export interface VerificationRow {
  run: VerificationRun;
  current: SnapshotRef;
  validity: Validity;
}

export function toRows(items: readonly { run: VerificationRun; current: SnapshotRef }[]): VerificationRow[] {
  return items.map(({ run, current }) => ({ run, current, validity: resolveValidity(run, current) }));
}

export interface VerificationFilter {
  text: string;
  repository: RepositoryId | 'all';
  categories: ReadonlySet<CheckCategory>;
  statuses: ReadonlySet<ExecutionStatus>;
  validity: ReadonlySet<ValidityKind>;
}

type Facet = 'category' | 'status' | 'validity';

export function matchesVerification(row: VerificationRow, f: VerificationFilter, skip?: Facet): boolean {
  const { run } = row;
  if (f.repository !== 'all' && run.repository !== f.repository) return false;
  const text = f.text.trim().toLowerCase();
  if (text) {
    const hay = [run.id, run.check, run.snapshot.sha, `s${run.snapshot.ordinal}`, ...run.sessions].join(' ').toLowerCase();
    if (!hay.includes(text)) return false;
  }
  if (skip !== 'category' && f.categories.size > 0 && !f.categories.has(run.category)) return false;
  if (skip !== 'status' && f.statuses.size > 0 && !f.statuses.has(run.status)) return false;
  if (skip !== 'validity' && f.validity.size > 0 && !f.validity.has(row.validity.kind)) return false;
  return true;
}

/** Count of rows per facet value, honouring every *other* active filter. */
export function facetCount<K extends string>(rows: readonly VerificationRow[], f: VerificationFilter, facet: Facet, key: (r: VerificationRow) => K): Map<K, number> {
  const out = new Map<K, number>();
  for (const r of rows) {
    if (!matchesVerification(r, f, facet)) continue;
    const k = key(r);
    out.set(k, (out.get(k) ?? 0) + 1);
  }
  return out;
}

export function runSortKey(run: VerificationRun): string {
  return run.startedAt ?? run.queuedAt ?? run.finishedAt ?? '';
}
