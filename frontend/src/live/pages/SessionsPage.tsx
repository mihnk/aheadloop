import { Link } from 'react-router';
import { Segmented } from '@/components/data/Filters';
import { LoadingRows } from '@/components/data/States';
import { PageHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { useQueryState } from '@/hooks/useQueryState';
import type { PageMeta, SessionItem } from '../contract';
import { CompletionLabel, EmptyState, Id, LiveView, OutcomeLabel, SessionKindBadge, ToneLabel, When } from '../components';
import { ACTIVITY_LABEL, ciContextSummary, requestOutcome, sessionActivity, sessionAgentLabel, sessionKindOf } from '../logic';
import { useLive } from '../useLive';

const STATES = [
  { value: 'all', label: 'All' },
  { value: 'active', label: 'Active' },
  { value: 'ended', label: 'Ended' },
] as const;

const PROVIDERS = [
  { value: 'all', label: 'All agents' },
  { value: 'claude-code', label: 'Claude Code' },
  { value: 'codex', label: 'Codex' },
] as const;

export function SessionsPage() {
  const [state, setState] = useQueryState<'all' | 'active' | 'ended'>('state', 'all', ['all', 'active', 'ended']);
  const [provider, setProvider] = useQueryState<'all' | 'claude-code' | 'codex'>('agent', 'all', ['all', 'claude-code', 'codex']);
  const q = new URLSearchParams({ limit: '200' });
  if (state !== 'all') q.set('state', state);
  if (provider !== 'all') q.set('provider', provider);
  const r = useLive<SessionItem[]>(`/api/v1/sessions?${q.toString()}`);
  const total = (r.meta as PageMeta | undefined)?.total;

  return (
    <>
      <PageHeader title="Agent Sessions" meta={total !== undefined ? <span className="text-xs text-fg-3">{total} sessions</span> : null}>
        <Segmented label="Session state" options={STATES} value={state} onChange={setState} />
        <Segmented label="Agent" options={PROVIDERS} value={provider} onChange={setProvider} />
      </PageHeader>
      <div className="border-b border-line px-6 py-2 text-xs text-fg-3">
        One row per Aheadloop session. A session belongs to one agent run in one workspace; it does not identify a person. Agent activity is known only while it waits on verification. Kind: developer, coding agent or CI; CI run details are reported by the CI system.
      </div>
      <LiveView
        r={r}
        loading={<LoadingRows rows={8} />}
        isEmpty={(d) => d.length === 0}
        empty={
          <EmptyState title="No sessions match">
            Sessions are created automatically by agent hooks (`aheadloop integration install claude-code` or `codex`) or by `aheadloop session start`.
          </EmptyState>
        }
      >
        {(items) => (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Session</TableHead>
                <TableHead>Agent</TableHead>
                <TableHead>Project</TableHead>
                <TableHead>Activity</TableHead>
                <TableHead>Latest verification</TableHead>
                <TableHead>Completion</TableHead>
                <TableHead>Started</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((it) => {
                const s = it.session;
                const act = sessionActivity(it);
                const kind = sessionKindOf(it);
                const ci = kind === 'ci' ? ciContextSummary(s.ci) : null;
                return (
                  <TableRow key={s.id} className="hover:bg-hover">
                    <TableCell>
                      <Id id={s.id} to={`/sessions/${s.id}`} />
                    </TableCell>
                    <TableCell>
                      <span className="inline-flex items-center gap-1.5">
                        <SessionKindBadge kind={kind} />
                        <span className="text-fg">{sessionAgentLabel(it)}</span>
                      </span>{' '}
                      {kind === 'ci' ? (
                        <span className="text-xs text-fg-3" title="reported by the CI identity; not verified against the forge">
                          {ci ? `${ci} (reported)` : 'no CI context reported'}
                        </span>
                      ) : (
                        <span className="text-xs text-fg-3">{s.agent}</span>
                      )}
                    </TableCell>
                    <TableCell>
                      <span title={s.workspace}>{s.project_id}</span>
                    </TableCell>
                    <TableCell>
                      <ToneLabel tone={act === 'blocked' ? 'block' : act === 'verifying' ? 'run' : 'muted'}>{ACTIVITY_LABEL[act]}</ToneLabel>
                    </TableCell>
                    <TableCell>{it.last_request ? <OutcomeLabel outcome={requestOutcome(it.last_request)} /> : <span className="text-fg-3">none yet</span>}</TableCell>
                    <TableCell>
                      <CompletionLabel session={s} />
                    </TableCell>
                    <TableCell>
                      <When at={s.created_at} />
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        )}
      </LiveView>
      <footer className="border-t border-line px-6 py-2.5 text-xs text-fg-3">
        Completion is the latest completion boundary (the agent’s Stop hook). It is a workflow check, not a security control; an agent can end its session regardless, and then the session stays unverified.{' '}
        <Link to="/verifications" className="text-fg hover:underline">
          Verifications →
        </Link>
      </footer>
    </>
  );
}
