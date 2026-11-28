import { CommandBlock } from '@/components/data/CommandBlock';
import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { OrgIdentity, OrgPool, OrgView, QuotaView, SystemView } from '../contract';
import { LiveView, ToneLabel } from '../components';
import { poolAccessText, quotaTone, rejectionsText, scopeText, usedOf } from '../logic';
import { useLive } from '../useLive';

/** Standalone mode has no organization: said plainly, with the way in. */
function Standalone({ title }: { title: string }) {
  return (
    <>
      <PageHeader title={title} meta={<span className="text-xs text-fg-3">standalone mode</span>} />
      <section className="flex flex-col gap-3 px-6 py-5">
        <p className="m-0 max-w-2xl text-fg-2">
          Standalone mode has one implicit local owner: nothing to configure. Organizations, teams, memberships, quotas, worker pools and audit history exist on a central server; with a remote
          client configuration this page shows what your identity may see there.
        </p>
        <CommandBlock command="aheadloop remote status" />
      </section>
    </>
  );
}

export function PoolTable({ pools }: { pools: OrgPool[] }) {
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Pool</TableHead>
          <TableHead>Access</TableHead>
          <TableHead>Workers</TableHead>
          <TableHead>Reserved / configured</TableHead>
          <TableHead>Platforms · builders</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {pools.map((p) => (
          <TableRow key={p.name}>
            <TableCell className="font-mono text-xs">{p.name}</TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-2">{poolAccessText(p)}</TableCell>
            <TableCell className="whitespace-normal text-xs">
              {p.capacity.healthy}/{p.capacity.workers} available
              <div className="font-mono text-[11px] text-fg-3">{(p.workers ?? []).join(', ') || '—'}</div>
            </TableCell>
            <TableCell className="whitespace-normal text-xs">
              {usedOf(p.capacity.used_slots, p.capacity.slots)} slots · {usedOf(p.capacity.used_cpus, p.capacity.cpus)} CPUs · {usedOf(p.capacity.used_memory_mb, p.capacity.memory_mb, ' MB')}
            </TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-3">
              {(p.capacity.platforms ?? []).join(', ') || '—'} · {p.capacity.builders}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

export function QuotaTable({ quotas }: { quotas: QuotaView[] }) {
  if (quotas.length === 0) return <p className="m-0 px-6 py-3 text-xs text-fg-3">No limits are set and nothing is running in the scopes you may see.</p>;
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Scope</TableHead>
          <TableHead>Sessions</TableHead>
          <TableHead>Pending requests</TableHead>
          <TableHead>Executions</TableHead>
          <TableHead>CPUs</TableHead>
          <TableHead>Memory</TableHead>
          <TableHead>Rate / min</TableHead>
          <TableHead>Refused</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {quotas.map((q) => (
          <TableRow key={q.scope}>
            <TableCell>
              <ToneLabel tone={quotaTone(q)}>{scopeText(q.scope)}</ToneLabel>
            </TableCell>
            <TableCell className="text-xs">{usedOf(q.sessions, q.limits.sessions)}</TableCell>
            <TableCell className="text-xs">{usedOf(q.pending_requests, q.limits.pending_requests)}</TableCell>
            <TableCell className="text-xs">
              {usedOf(q.running.slots, q.limits.slots)}
              {q.queued_executions ? <span className="text-fg-3"> · {q.queued_executions} queued</span> : null}
            </TableCell>
            <TableCell className="text-xs">{usedOf(q.running.cpus, q.limits.cpus)}</TableCell>
            <TableCell className="text-xs">{usedOf(q.running.memory_mb, q.limits.memory_mb, ' MB')}</TableCell>
            <TableCell className="text-xs">{q.limits.rate_per_minute ?? '–'}</TableCell>
            <TableCell className="whitespace-normal text-xs text-fg-3">{rejectionsText(q.rejections)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

function IdentityTable({ ids }: { ids: OrgIdentity[] }) {
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Identity</TableHead>
          <TableHead>Role · kind</TableHead>
          <TableHead>Teams</TableHead>
          <TableHead>Projects (credential and teams)</TableHead>
          <TableHead>Credential</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {ids.map((i) => (
          <TableRow key={i.name + i.role}>
            <TableCell className="font-mono text-xs">{i.name}</TableCell>
            <TableCell className="text-xs">
              {i.role} · {i.kind}
            </TableCell>
            <TableCell className="whitespace-normal text-xs">
              {Object.entries(i.teams ?? {})
                .map(([t, r]) => `${t} (${r})`)
                .join(', ') || '—'}
            </TableCell>
            <TableCell className="whitespace-normal font-mono text-[11px] text-fg-2">{(i.projects ?? []).join(', ') || '—'}</TableCell>
            <TableCell className="text-xs">
              {i.active ? (
                <span className="text-fg-2">active · expires {i.not_after.slice(0, 10)}</span>
              ) : (
                <ToneLabel tone="fail">revoked or expired</ToneLabel>
              )}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

/** organization, teams, projects, identities, pools and quotas (read-only). */
export function OrganizationPage() {
  const sys = useLive<SystemView>('/api/v1/system');
  const remote = sys.data?.remote;
  const org = useLive<OrgView>(remote ? '/api/v1/org' : null);
  const quotas = useLive<QuotaView[]>(remote ? '/api/v1/org/quotas' : null);
  const ids = useLive<OrgIdentity[]>(remote ? '/api/v1/org/identities' : null, { live: false });
  if (sys.status === 'ready' && !remote) return <Standalone title="Organization" />;
  return (
    <>
      <PageHeader
        title="Organization"
        meta={
          <span className="text-xs text-fg-3">
            {remote ? `central server ${remote.server}` : '—'}
            {remote?.identity ? ` · signed in as ${remote.identity.name} (${remote.identity.role})` : ''} · read-only; changes are made with the CLI and audited
          </span>
        }
      />
      <LiveView r={org} loading={<LoadingRows rows={8} />}>
        {(o) => {
          const teams = o.teams ?? [];
          const projects = o.projects ?? [];
          const members = new Set(teams.flatMap((t) => (t.members ?? []).map((m) => m.identity)));
          return (
            <>
              <MetricStrip>
                <MetricCell label="Organization" value={o.name} sub={`revision ${o.revision} · ${o.scope === 'all' ? 'administrator view' : 'your teams only'}`} />
                <MetricCell label="Teams" value={teams.length} sub={o.scope === 'all' ? 'in the organization' : 'you belong to'} />
                <MetricCell label="Projects" value={projects.length} sub="you may access" />
                <MetricCell label="Members" value={members.size} sub="identities with team membership (agents are sessions of these identities)" />
                <MetricCell label="Worker pools" value={(o.pools ?? []).length} sub="you may use" />
              </MetricStrip>

              <section aria-label="Teams" className="border-b border-line pb-2">
                <SectionHeader title="Teams" meta="membership is server-owned; a client label never grants access" />
                {teams.length === 0 ? (
                  <p className="m-0 px-6 py-3 text-xs text-fg-3">No team you may see.</p>
                ) : (
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>Team</TableHead>
                        <TableHead>Fair-share weight</TableHead>
                        <TableHead>Members</TableHead>
                        <TableHead>Projects</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {teams.map((t) => (
                        <TableRow key={t.name}>
                          <TableCell className="font-mono text-xs">{t.name}</TableCell>
                          <TableCell className="text-xs">{t.weight}</TableCell>
                          <TableCell className="whitespace-normal text-xs">
                            {(t.members ?? []).map((m) => `${m.identity}${m.role === 'admin' ? ' (team admin)' : ''}${m.kind === 'service' ? ' [service]' : ''}`).join(', ') || '—'}
                          </TableCell>
                          <TableCell className="whitespace-normal font-mono text-[11px]">{(t.projects ?? []).join(', ') || '—'}</TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </section>

              <section aria-label="Projects" className="border-b border-line pb-2">
                <SectionHeader title="Projects" meta="owning team and worker pool placement" />
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Project</TableHead>
                      <TableHead>Team</TableHead>
                      <TableHead>Runs on</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {projects.map((p) => (
                      <TableRow key={p.id}>
                        <TableCell className="font-mono text-xs">{p.id}</TableCell>
                        <TableCell className="text-xs">{p.team}</TableCell>
                        <TableCell className="whitespace-normal text-xs text-fg-2">
                          {p.pool ? `only pool ${p.pool}${p.fallback ? ` (or the ${p.fallback} pool)` : ' (no fallback)'}` : 'any pool it may use'}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </section>

              <section aria-label="Quotas" className="border-b border-line pb-2">
                <SectionHeader title="Quotas and measured use" meta="hard limits (– = none); use is measured now: sessions, active requests and reservations of running executions" />
                <LiveView r={quotas} loading={<LoadingRows rows={3} />}>
                  {(qs) => <QuotaTable quotas={qs ?? []} />}
                </LiveView>
                <p className="m-0 px-6 py-2 text-xs text-fg-3">
                  Storage (snapshots, artifacts, dependency caches) is reported per server, not limited per scope in this version. A shared execution is charged once, to the request that created it.
                </p>
              </section>

              <section aria-label="Worker pools" className="border-b border-line pb-2">
                <SectionHeader title="Worker pools" meta="governance, not an isolation boundary between hostile tenants" />
                <PoolTable pools={o.pools ?? []} />
              </section>

              <section aria-label="Identities" className="pb-4">
                <SectionHeader title="Identities" meta={o.org_admin ? 'every registered client credential' : 'your own identity (administrators see all)'} />
                <LiveView r={ids} loading={<LoadingRows rows={3} />}>
                  {(is) => <IdentityTable ids={is ?? []} />}
                </LiveView>
              </section>
            </>
          );
        }}
      </LiveView>
    </>
  );
}
