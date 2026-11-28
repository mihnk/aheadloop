import { CommandBlock } from '@/components/data/CommandBlock';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { AuditPage as AuditData, SystemView } from '../contract';
import { LiveView, ToneLabel, When } from '../components';
import { auditTone, scopeText } from '../logic';
import { useLive } from '../useLive';

/** administrative audit history (organization and team administrators). */
export function AuditPage() {
  const sys = useLive<SystemView>('/api/v1/system');
  const remote = sys.data?.remote;
  const admin = remote?.identity?.role === 'admin';
  const audit = useLive<AuditData>(remote ? `/api/v1/audit?limit=300${admin ? '&verify=1' : ''}` : null);
  if (sys.status === 'ready' && !remote) {
    return (
      <>
        <PageHeader title="Audit" meta={<span className="text-xs text-fg-3">standalone mode</span>} />
        <section className="flex flex-col gap-3 px-6 py-5">
          <p className="m-0 max-w-2xl text-fg-2">Administrative audit history is kept by a central server. Standalone mode has no organization administration to audit.</p>
          <CommandBlock command="aheadloop remote status" />
        </section>
      </>
    );
  }
  return (
    <>
      <PageHeader title="Audit" meta={<span className="text-xs text-fg-3">administrative changes and refused attempts · read-only</span>} />
      <LiveView r={audit} loading={<LoadingRows rows={10} />}>
        {(p) => (
          <section aria-label="Audit records" className="pb-4">
            <SectionHeader
              title="Records"
              meta={
                <span>
                  newest first · {p.retained} retained ·{' '}
                  {p.chain_verified === undefined ? (
                    'chain verification: administrators'
                  ) : p.chain_verified ? (
                    <ToneLabel tone="ok">hash chain verified</ToneLabel>
                  ) : (
                    <ToneLabel tone="fail">chain problem: {p.chain_problem}</ToneLabel>
                  )}
                </span>
              }
            />
            <p className="m-0 px-6 pb-2 text-xs text-fg-3">{p.note}</p>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>When</TableHead>
                  <TableHead>Outcome</TableHead>
                  <TableHead>Actor</TableHead>
                  <TableHead>Action</TableHead>
                  <TableHead>Target · scope</TableHead>
                  <TableHead>Detail</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(p.records ?? []).map((r) => (
                  <TableRow key={r.id}>
                    <TableCell className="text-xs">
                      <When at={r.time} />
                      <div className="font-mono text-[10.5px] text-fg-3">#{r.seq}</div>
                    </TableCell>
                    <TableCell>
                      <ToneLabel tone={auditTone(r.outcome)}>{r.outcome}</ToneLabel>
                    </TableCell>
                    <TableCell className="text-xs">
                      <span className="font-mono">{r.actor}</span> <span className="text-fg-3">({r.actor_role})</span>
                    </TableCell>
                    <TableCell className="font-mono text-xs">{r.action}</TableCell>
                    <TableCell className="whitespace-normal text-xs">
                      <span className="font-mono">{r.target}</span>
                      <div className="text-fg-3">{scopeText(r.scope)}</div>
                    </TableCell>
                    <TableCell className="whitespace-normal text-xs text-fg-2">
                      {r.detail || '—'}
                      <div className="font-mono text-[10.5px] text-fg-3">{r.correlation}</div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </section>
        )}
      </LiveView>
    </>
  );
}
