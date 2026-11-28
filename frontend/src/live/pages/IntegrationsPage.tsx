import { CommandBlock } from '@/components/data/CommandBlock';
import { LoadingRows } from '@/components/data/States';
import { PageHeader, SectionHeader } from '@/components/layout/PageHeader';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { HookStatus, IntegrationsView } from '../contract';
import { LiveView, ToneLabel, Unsupported, When } from '../components';
import { providerLabel } from '../logic';
import { useLive } from '../useLive';

const INSTALLED: Record<HookStatus['installed'], { text: string; tone: 'ok' | 'block' | 'muted' | 'fail' }> = {
  yes: { text: 'installed', tone: 'ok' },
  partial: { text: 'partially installed', tone: 'block' },
  no: { text: 'not installed', tone: 'muted' },
  error: { text: 'unreadable', tone: 'fail' },
};

const NAME: Record<string, string> = { 'claude-code': 'Claude Code', codex: 'Codex', generic: 'Generic (AGENTS.md instructions)' };

export function IntegrationsPage() {
  const r = useLive<IntegrationsView>('/api/v1/integrations');
  return (
    <>
      <PageHeader title="Integrations" />
      <div className="border-b border-line px-6 py-2 text-xs text-fg-3">
        Installed configuration is not activity: a provider counts as observed only when its hooks created sessions in this daemon. Installing or removing hooks is done from the CLI.
      </div>
      <Unsupported title="Connection tests and installation from the browser">The browser API is read-only; use `aheadloop integration install|status|uninstall` and `aheadloop doctor`.</Unsupported>
      <LiveView r={r} loading={<LoadingRows rows={6} />}>
        {(v) => (
          <>
            {v.report.providers.map((p) => {
              const rt = v.runtime[p.provider];
              return (
                <section key={p.provider} aria-label={NAME[p.provider] ?? p.provider} className="border-b border-line pb-3">
                  <SectionHeader
                    title={NAME[p.provider] ?? p.provider}
                    meta={
                      p.provider === 'generic'
                        ? 'instructions only; waits are measured only when declared'
                        : p.detected.version
                          ? `${p.detected.binary ?? ''} · ${p.detected.version}`
                          : (p.detected.error ?? 'not found on PATH')
                    }
                  />
                  {rt ? (
                    <p className="m-0 px-6 pb-2 text-[13px]">
                      {rt.sessions ? (
                        <ToneLabel tone="ok">
                          observed: {rt.sessions} sessions ({rt.active} active), last <When at={rt.last_seen} />
                        </ToneLabel>
                      ) : (
                        <ToneLabel tone="muted">no session from {providerLabel(p.provider)} hooks recorded by this daemon</ToneLabel>
                      )}
                    </p>
                  ) : null}
                  {p.workspaces.length === 0 ? (
                    <p className="m-0 px-6 pb-2 text-fg-3">No project workspace is known yet (workspaces are learned from sessions).</p>
                  ) : (
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>Workspace</TableHead>
                          <TableHead>File</TableHead>
                          <TableHead>Configuration</TableHead>
                          <TableHead>Events</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {p.workspaces.flatMap((w) =>
                          w.status.map((st) => (
                            <TableRow key={w.workspace + st.file}>
                              <TableCell className="font-mono text-xs">{w.workspace}</TableCell>
                              <TableCell className="font-mono text-xs text-fg-2">{st.file.startsWith(w.workspace) ? st.file.slice(w.workspace.length + 1) : st.file}</TableCell>
                              <TableCell>
                                <ToneLabel tone={INSTALLED[st.installed].tone} {...(st.error ? { title: st.error } : {})}>
                                  {INSTALLED[st.installed].text}
                                  {st.stale_binary ? ' (points to another aheadloop binary)' : ''}
                                </ToneLabel>
                              </TableCell>
                              <TableCell className="whitespace-normal text-xs text-fg-3">{st.events?.join(', ') ?? '—'}</TableCell>
                            </TableRow>
                          )),
                        )}
                      </TableBody>
                    </Table>
                  )}
                  <div className="px-6 pt-2">
                    <CommandBlock command={`aheadloop integration install ${p.provider}`} size="sm" className="max-w-xl" />
                  </div>
                </section>
              );
            })}
            <p className="m-0 px-6 py-3 text-xs text-fg-3">
              What was verified with real agents is listed in docs/agent-integrations.md. Codex also needs project trust and hook review in Codex itself; Aheadloop never changes it.
            </p>
          </>
        )}
      </LiveView>
    </>
  );
}
