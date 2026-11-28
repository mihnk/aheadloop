import { useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router';
import type { ConnectionTestResult, Integration, IntegrationGroup } from '@/domain';
import { useServices } from '@/app/services';
import { DataState } from '@/components/data/DataState';
import { LoadingRows } from '@/components/data/States';
import { PageHeader } from '@/components/layout/PageHeader';
import { ConnectionLabel } from '@/components/status/Status';
import { Button } from '@/components/ui/button';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { useResource } from '@/hooks/useResource';
import { formatClock } from '@/logic/format';
import { isServiceError } from '@/services/errors';
import { cn } from '@/lib/utils';

const GROUPS: { id: IntegrationGroup; label: string }[] = [
  { id: 'coding-agent', label: 'Coding agents' },
  { id: 'execution', label: 'Execution' },
  { id: 'unavailable', label: 'Not available' },
];

type TestState = { status: 'idle' } | { status: 'running' } | { status: 'done'; result: ConnectionTestResult } | { status: 'error'; message: string };

function ConnectionTest({ integration }: { integration: Integration }) {
  const services = useServices();
  const [state, setState] = useState<TestState>({ status: 'idle' });
  const run = async () => {
    setState({ status: 'running' });
    try {
      setState({ status: 'done', result: await services.integrations.test(integration.id) });
    } catch (e) {
      setState({ status: 'error', message: isServiceError(e) ? e.message : 'Test failed to run' });
    }
  };
  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-center gap-3">
        <Button variant="primary" onClick={run} disabled={state.status === 'running'}>
          {state.status === 'running' ? 'Running…' : state.status === 'done' ? 'Run again' : 'Run doctor'}
        </Button>
        <span className="text-xs text-fg-3">{state.status === 'done' ? `ran ${formatClock(state.result.ranAt, true)} · simulated` : 'Simulates aheadloop doctor — nothing is run'}</span>
      </div>
      {state.status === 'error' ? <p role="alert" className="m-0 text-fail">{state.message}</p> : null}
      {state.status === 'done' ? (
        <div aria-live="polite">
          <p className={cn('m-0 mb-2', state.result.ok ? 'text-fg-2' : 'text-fail')}>{state.result.ok ? 'All checks passed.' : `${state.result.checks.filter((c) => !c.ok).length} of ${state.result.checks.length} checks failed.`}</p>
          {state.result.checks.map((c) => (
            <div key={c.name} className="grid h-[34px] grid-cols-[200px_minmax(0,1fr)_64px] items-center gap-3 border-t border-line">
              <span className={cn('inline-flex items-center gap-1.5', c.ok ? 'text-fg-2' : 'text-fail')}>
                <span aria-hidden className={cn('size-1.5 rounded-full', c.ok ? 'bg-ok' : 'bg-fail')} />
                {c.name}
              </span>
              <span className="truncate text-fg-2">{c.detail}</span>
              <span className="text-right font-mono text-xs text-fg-3">{c.durationMs === null ? '—' : `${c.durationMs} ms`}</span>
            </div>
          ))}
        </div>
      ) : null}
    </div>
  );
}

function Detail({ i }: { i: Integration }) {
  const available = !i.availabilityNote;
  return (
    <section aria-label={`${i.name} integration`} className="flex min-w-0 flex-[999_1_560px] flex-col">
      <div className="flex flex-col gap-1.5 px-6 pt-5">
        <div className="flex flex-wrap items-center gap-3">
          <h2 className="m-0 text-lg font-semibold">{i.name}</h2>
          <ConnectionLabel status={i.status} />
          <span className="ml-auto text-xs text-fg-3">{i.via}</span>
        </div>
        <p className="m-0 max-w-2xl text-fg-2">{i.description}</p>
        <p className="m-0 max-w-2xl text-xs text-fg-3">Simulated: status and configuration are illustrative. The commands are the real CLI, but nothing here runs them and no release is published yet.</p>
      </div>
      {available ? (
        <Tabs defaultValue="install" key={i.id} className="mt-2">
          <TabsList>
            <TabsTrigger value="install">Install</TabsTrigger>
            <TabsTrigger value="config">Configuration</TabsTrigger>
            <TabsTrigger value="test">Doctor</TabsTrigger>
          </TabsList>
          <div className="max-w-3xl px-6 py-4">
            <TabsContent value="install" className="flex flex-col gap-4">
              {i.install.map((s, n) => (
                <div key={s.title} className="flex flex-col gap-2">
                  <span>
                    <span className="mr-2 font-mono text-xs text-fg-3">{n + 1}</span>
                    {s.title}
                  </span>
                  <pre className="m-0 overflow-x-auto rounded-md border border-line bg-code px-3 py-2.5 font-mono text-xs leading-relaxed text-fg-2">{s.command}</pre>
                </div>
              ))}
            </TabsContent>
            <TabsContent value="config">
              <dl className="m-0 grid grid-cols-[160px_minmax(0,1fr)] gap-x-4 gap-y-2.5">
                {i.config.map((c) => (
                  <div key={c.key} className="contents">
                    <dt className="text-xs text-fg-3">{c.key}</dt>
                    <dd className="m-0 font-mono text-xs">{c.value}</dd>
                  </div>
                ))}
              </dl>
            </TabsContent>
            <TabsContent value="test">
              <ConnectionTest key={i.id} integration={i} />
            </TabsContent>
          </div>
        </Tabs>
      ) : (
        <div className="flex flex-col items-start gap-3 px-6 py-5">
          <p className="m-0 text-fg-2">{i.availabilityNote}</p>
          <Button asChild>
            <a href="https://github.com/mihnk/aheadloop" target="_blank" rel="noreferrer">
              Follow mihnk/aheadloop
            </a>
          </Button>
        </div>
      )}
    </section>
  );
}

export function IntegrationsPage() {
  const { integrationId } = useParams();
  const navigate = useNavigate();
  const list = useResource((s) => s.integrations.list(), ['integrations']);

  return (
    <>
      <PageHeader title="Integrations" />
      <DataState resource={list} loading={<LoadingRows rows={8} label="Loading integrations" />}>
        {(items) => {
          const firstProblem = items.find((x) => x.status === 'disconnected') ?? items[0];
          const sel = items.find((x) => x.id === integrationId) ?? firstProblem;
          return (
            <div className="flex flex-1 flex-wrap items-stretch">
              <nav aria-label="Integrations" className="flex flex-col border-line pb-4 max-md:w-full max-md:border-b md:w-[320px] md:shrink-0 md:border-r">
                {GROUPS.map((g) => (
                  <div key={g.id}>
                    <div className="px-6 pb-1.5 pt-4 text-xs text-fg-3">{g.label}</div>
                    {items
                      .filter((x) => x.group === g.id)
                      .map((x) => (
                        <Link
                          key={x.id}
                          to={`/integrations/${x.id}`}
                          aria-current={x.id === sel?.id ? 'page' : undefined}
                          onClick={(e) => {
                            e.preventDefault();
                            void navigate(`/integrations/${x.id}`, { replace: true });
                          }}
                          className={cn('grid grid-cols-[minmax(0,1fr)_auto] gap-x-3 gap-y-0.5 px-6 py-2 hover:bg-hover', x.id === sel?.id && 'bg-hover')}
                        >
                          <span>{x.name}</span>
                          <ConnectionLabel status={x.status} />
                          <span className="text-xs text-fg-3">{x.via}</span>
                        </Link>
                      ))}
                  </div>
                ))}
              </nav>
              {sel ? <Detail i={sel} /> : null}
            </div>
          );
        }}
      </DataState>
    </>
  );
}
