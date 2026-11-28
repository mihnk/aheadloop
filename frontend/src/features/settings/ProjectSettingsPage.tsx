import { Link, useNavigate, useParams } from 'react-router';
import { DataState } from '@/components/data/DataState';
import { CommandBlock } from '@/components/data/CommandBlock';
import { EmptyState, LoadingRows } from '@/components/data/States';
import { SectionHeader } from '@/components/layout/PageHeader';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useResource } from '@/hooks/useResource';
import { formatLimits } from '@/logic/config';
import { cn } from '@/lib/utils';

const STATUS: Record<string, { label: string; cls: string; dot: string }> = {
  valid: { label: 'valid', cls: 'text-fg-2', dot: 'bg-ok' },
  warning: { label: 'valid · warning', cls: 'text-block', dot: 'bg-block' },
  changed: { label: 'changed on disk', cls: 'text-block', dot: 'bg-block' },
  invalid: { label: 'invalid', cls: 'text-fail', dot: 'bg-fail' },
};

/** Settings › Project: read-only view of a project's aheadloop.json. */
export function ProjectSettingsPage() {
  const { projectId } = useParams();
  const navigate = useNavigate();
  const projects = useResource((s) => s.local.projects(), ['projects']);

  return (
    <DataState
      resource={projects}
      loading={<LoadingRows rows={7} label="Loading project" />}
      isEmpty={(list) => list.length === 0}
      empty={
        <EmptyState title="No project initialised" action={<Link to="/welcome/project" className="underline underline-offset-4">Set up a project</Link>}>
          Run <span className="font-mono">aheadloop init</span> in a repository to create its <span className="font-mono">aheadloop.json</span>.
        </EmptyState>
      }
    >
      {(list) => {
        const p = list.find((x) => x.id === projectId) ?? list[0];
        if (!p) return null;
        const st = STATUS[p.status] ?? STATUS.valid;
        const required = p.checks.filter((c) => c.required).length;
        return (
          <div className="pb-7">
            <div className="flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-line px-6 py-3.5">
              <span className="text-xs text-fg-3">Project</span>
              <Select value={p.id} onValueChange={(v) => void navigate(`/settings/project/${v}`, { replace: true })}>
                <SelectTrigger aria-label="Project" className="border-line-strong font-mono">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {list.map((x) => (
                    <SelectItem key={x.id} value={x.id}>
                      {x.id}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <span className="font-mono text-xs text-fg-3">
                {p.path}/aheadloop.json · config {p.configHash}
              </span>
              <span className={cn('ml-auto inline-flex items-center gap-1.5', st?.cls)}>
                <span aria-hidden className={cn('size-1.5 rounded-full', st?.dot)} />
                {st?.label}
              </span>
            </div>

            {p.drift ? (
              <div role="status" className="flex flex-col gap-2 border-b border-line bg-sub px-6 py-3">
                <span className="font-medium text-block">Configuration changed on disk</span>
                <span className="text-fg-2">
                  {p.drift.pinnedSessions.map((s, i) => (
                    <span key={s}>
                      {i ? ' and ' : ''}
                      <Link to={`/sessions/${s}`} className="font-mono text-xs hover:underline">
                        {s}
                      </Link>
                    </span>
                  ))}{' '}
                  still use config {p.drift.previousHash}. Gates for changed checks stay <span className="font-mono">unknown</span> until each session is re-pinned:
                </span>
                <CommandBlock command="aheadloop session update-config" size="sm" className="max-w-[520px]" />
              </div>
            ) : null}
            {p.warnings.map((w) => (
              <div key={w} role="status" className="border-b border-line bg-sub px-6 py-2.5 text-block">
                {w}
              </div>
            ))}

            <section aria-label="Checks">
              <SectionHeader title="Checks" meta={`${required} required · ${p.checks.length - required} optional · validated before anything runs`} />
              <Table className="min-w-[980px]">
                <TableHeader>
                  <TableRow>
                    <TableHead>Check</TableHead>
                    <TableHead>Runs</TableHead>
                    <TableHead>After</TableHead>
                    <TableHead>Gate</TableHead>
                    <TableHead>Shared in flight</TableHead>
                    <TableHead>Limits</TableHead>
                    <TableHead>Network</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {p.checks.map((c) => (
                    <TableRow key={c.name}>
                      <TableCell className="font-mono text-xs">{c.name}</TableCell>
                      <TableCell className="font-mono text-xs text-fg-2">
                        {c.run.join(' ')}
                        {c.changedOnDisk ? <span className="ml-2 font-sans text-block">changed</span> : null}
                      </TableCell>
                      <TableCell className="font-mono text-xs text-fg-3">{c.dependsOn.join(', ') || '—'}</TableCell>
                      <TableCell className={c.required ? 'text-fg-2' : 'text-fg-3'}>{c.required ? 'required' : 'optional'}</TableCell>
                      <TableCell className="text-fg-2">{c.cacheable ? 'yes' : 'never'}</TableCell>
                      <TableCell className="font-mono text-xs text-fg-3">{formatLimits(c)}</TableCell>
                      <TableCell className="font-mono text-xs text-fg-3">{c.network}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </section>

            <div className="grid grid-cols-1 border-b border-line lg:grid-cols-2">
              <section aria-label="Defaults" className="border-line pb-3 lg:border-r">
                <SectionHeader title="Defaults" />
                <dl className="m-0">
                  {[
                    ['Image', p.image + (p.imagePinned ? '' : ' (tag — pin by digest)')],
                    ['User', 'your uid:gid'],
                    ['Root filesystem', 'read-only'],
                    ['Max parallel', String(p.maxParallel)],
                  ].map(([k, v]) => (
                    <div key={k} className="grid grid-cols-[160px_minmax(0,1fr)] gap-3 border-t border-line px-6 py-2">
                      <dt className="text-xs text-fg-3">{k}</dt>
                      <dd className="m-0 break-all font-mono text-xs">{v}</dd>
                    </div>
                  ))}
                </dl>
              </section>
              <section aria-label="Snapshots and caches" className="pb-3">
                <SectionHeader title="Snapshots and caches" />
                <dl className="m-0">
                  {[
                    ['Excludes', p.snapshot.excludes.join(', ')],
                    ['Max file', `${p.snapshot.maxFileMb} MB`],
                    ['Max total', `${p.snapshot.maxTotalMb >= 1024 ? `${p.snapshot.maxTotalMb / 1024} GB` : `${p.snapshot.maxTotalMb} MB`}`],
                    ['Caches', p.caches.map((c) => `${c.name} → ${c.path}`).join(', ') || '—'],
                  ].map(([k, v]) => (
                    <div key={k} className="grid grid-cols-[160px_minmax(0,1fr)] gap-3 border-t border-line px-6 py-2">
                      <dt className="text-xs text-fg-3">{k}</dt>
                      <dd className="m-0 font-mono text-xs">{v}</dd>
                    </div>
                  ))}
                </dl>
              </section>
            </div>
            <p className="m-0 px-6 pt-3 text-xs text-fg-3">
              Read-only here. Edit <span className="font-mono">aheadloop.json</span> in the repository; sessions pin the version they started with.
            </p>
          </div>
        );
      }}
    </DataState>
  );
}
