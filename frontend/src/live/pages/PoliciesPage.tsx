import { Link, useParams } from 'react-router';
import { CommandBlock } from '@/components/data/CommandBlock';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { ProjectDetailView, ProjectView } from '../contract';
import { EmptyState, Facts, LiveView, ToneLabel, Unsupported, When } from '../components';
import { useLive } from '../useLive';

function ProjectPolicy({ id }: { id: string }) {
  const r = useLive<ProjectDetailView>(`/api/v1/projects/${encodeURIComponent(id)}`);
  return (
    <LiveView r={r} loading={<LoadingRows rows={6} />}>
      {(d) => {
        const p = d.project;
        const pending = d.pending;
        const changes = pending?.diff?.changes ?? [];
        return (
          <>
            <Facts
              rows={[
                ['Approved revision', p.approved ? <span className="font-mono text-xs">{p.approved}</span> : <ToneLabel tone="fail">none: nothing is verified for this project</ToneLabel>],
                ['Approved', p.approved_at ? <When at={p.approved_at} /> : '—'],
                ['Workspace compared', d.workspace ? <span className="font-mono text-xs">{d.workspace}</span> : 'no workspace known'],
                [
                  'Workspace aheadloop.json',
                  pending ? (
                    pending.observed_error ? (
                      <ToneLabel tone="fail">invalid: {pending.observed_error}</ToneLabel>
                    ) : pending.matches ? (
                      <ToneLabel tone="ok">matches the approved policy</ToneLabel>
                    ) : (
                      <ToneLabel tone="block">differs from the approved policy (not in effect until approved)</ToneLabel>
                    )
                  ) : (
                    (d.pending_error ?? '—')
                  ),
                ],
              ]}
            />
            {changes.length ? (
              <section aria-label="Pending changes" className="border-t border-line pb-2">
                <SectionHeader title="Pending changes" meta="workspace file vs approved revision" />
                <Table>
                  <TableBody>
                    {changes.map((c, i) => (
                      <TableRow key={i}>
                        <TableCell className="text-fg-2">{c.kind.replace('_', ' ')}</TableCell>
                        <TableCell className="font-mono text-xs">{[c.check, c.field].filter(Boolean).join('.') || '—'}</TableCell>
                        <TableCell className="whitespace-normal text-xs">{c.from !== undefined || c.to !== undefined ? `${c.from ?? '∅'} → ${c.to ?? '∅'}` : (c.note ?? '')}</TableCell>
                        <TableCell>{c.weakening ? <ToneLabel tone="fail">weakening</ToneLabel> : null}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
                <div className="flex flex-col gap-2 px-6 pt-2">
                  <span className="text-xs text-fg-3">Approval is the developer’s decision, from a terminal (never from the browser or an agent hook):</span>
                  <CommandBlock command={`cd ${d.workspace ?? '<workspace>'} && aheadloop policy diff && aheadloop policy approve`} size="sm" className="max-w-2xl" />
                </div>
              </section>
            ) : null}
            <section aria-label="Approved checks" className="border-t border-line pb-2">
              <SectionHeader title="Approved checks" meta={p.revision ? `revision ${p.revision.id} · digest ${p.revision.digest.slice(0, 12)}` : 'no approved revision'} />
              {p.checks.length === 0 ? (
                <p className="m-0 px-6 pb-2 text-fg-3">No approved checks.</p>
              ) : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Check</TableHead>
                      <TableHead>Gate</TableHead>
                      <TableHead>Reuse</TableHead>
                      <TableHead>Inputs</TableHead>
                      <TableHead>Command</TableHead>
                      <TableHead>Depends on</TableHead>
                      <TableHead>Limits</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {p.checks.map((c) => (
                      <TableRow key={c.name}>
                        <TableCell className="font-mono text-xs">{c.name}</TableCell>
                        <TableCell>{c.required ? 'required' : <span className="text-fg-3">optional (never fails the gate)</span>}</TableCell>
                        <TableCell className="whitespace-normal text-xs text-fg-2">{reuseLabel(c.reuse ?? (c.cacheable ? 'in_flight' : 'none'))}</TableCell>
                        <TableCell className="whitespace-normal text-xs text-fg-2">
                          {c.inputs?.length ? <span className="font-mono">{c.inputs.join(' ')}</span> : 'whole snapshot'}
                          {c.caches?.length ? <span className="block text-fg-3">caches: {c.caches.map((k) => `${k.name} (${k.scope}${k.read_only ? ', read-only' : ''})`).join(', ')}</span> : null}
                        </TableCell>
                        <TableCell className="max-w-[320px] truncate font-mono text-xs" title={c.run.join(' ')}>
                          {c.run.join(' ')}
                        </TableCell>
                        <TableCell className="text-fg-2">{c.depends_on?.join(', ') || '—'}</TableCell>
                        <TableCell className="text-xs text-fg-3">
                          {c.cpus} cpu · {c.memory_mb} MB · {c.timeout_seconds}s · net {c.network}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
            </section>
            <section aria-label="Approval history" className="border-t border-line pb-4">
              <SectionHeader title="Approval history" meta="newest first · actors are self-declared" />
              <Table>
                <TableBody>
                  {(p.history ?? []).map((a, i) => (
                    <TableRow key={i}>
                      <TableCell>
                        <When at={a.at} />
                      </TableCell>
                      <TableCell className="font-mono text-xs">{a.revision}</TableCell>
                      <TableCell className="text-fg-2">
                        {a.source}
                        {a.actor ? ` · ${a.actor}` : ''}
                      </TableCell>
                      <TableCell className="whitespace-normal text-xs">
                        {a.weakening?.length ? <span className="text-fail">acknowledged weakening: {a.weakening.join('; ')}</span> : (a.note ?? '')}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </section>
          </>
        );
      }}
    </LiveView>
  );
}

function reuseLabel(r: 'none' | 'in_flight' | 'result'): string {
  switch (r) {
    case 'none':
      return 'none: executes for every request';
    case 'result':
      return 'result: completed passed results reused for an identical identity';
    default:
      return 'in flight: identical running executions shared';
  }
}

export function PoliciesPage() {
  const { policyId } = useParams();
  const r = useLive<ProjectView[]>('/api/v1/projects');
  return (
    <>
      <PageHeader title="Policies" parent={policyId ? { label: 'Policies', to: '/policies' } : undefined} meta={policyId ? <span className="font-mono text-xs">{policyId}</span> : null} />
      <Unsupported title="Editing or approving policies in the browser">A policy is the project’s approved aheadloop.json revision; it changes only through `aheadloop policy approve` in a terminal. Same-user agents can run that command too (a known local trust limitation).</Unsupported>
      {policyId ? (
        <ProjectPolicy id={policyId} />
      ) : (
        <LiveView
          r={r}
          loading={<LoadingRows rows={4} />}
          isEmpty={(d) => d.length === 0}
          empty={<EmptyState title="No projects yet">A project appears once `aheadloop init --approve` (or `aheadloop policy approve`) ran in it, or a session started there.</EmptyState>}
        >
          {(ps) => (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Project</TableHead>
                  <TableHead>Approved revision</TableHead>
                  <TableHead>Approvals</TableHead>
                  <TableHead>Sessions</TableHead>
                  <TableHead>Last activity</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {ps.map((p) => (
                  <TableRow key={p.id} className="hover:bg-hover">
                    <TableCell>
                      <Link to={`/policies/${encodeURIComponent(p.id)}`} className="text-fg hover:underline">
                        {p.id}
                      </Link>
                    </TableCell>
                    <TableCell className="font-mono text-xs">{p.approved ?? <span className="text-fail">none</span>}</TableCell>
                    <TableCell>{p.approvals}</TableCell>
                    <TableCell>
                      {p.sessions} ({p.active_sessions} active)
                    </TableCell>
                    <TableCell>
                      <When at={p.last_activity} />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </LiveView>
      )}
    </>
  );
}
