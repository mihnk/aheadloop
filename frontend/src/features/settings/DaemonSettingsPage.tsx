import { DataState } from '@/components/data/DataState';
import { CommandBlock } from '@/components/data/CommandBlock';
import { MetricCell, MetricStrip } from '@/components/data/MetricStrip';
import { LoadingRows, LoadingStrip } from '@/components/data/States';
import { SectionHeader } from '@/components/layout/PageHeader';
import { useNow } from '@/hooks/useNow';
import { useResource } from '@/hooks/useResource';
import { formatMemory } from '@/logic/config';
import { formatClock, formatDate, formatSpan, secondsBetween } from '@/logic/format';
import { pct } from '@/lib/utils';

function bytes(n: number): string {
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)} GB`;
  if (n >= 1e6) return `${Math.round(n / 1e6)} MB`;
  return `${Math.round(n / 1e3)} KB`;
}

/** Settings › Daemon: status, storage and defaults of the local daemon. */
export function DaemonSettingsPage() {
  const now = useNow();
  const info = useResource((s) => s.local.daemon(), ['daemon']);

  return (
    <DataState
      resource={info}
      loading={
        <>
          <LoadingStrip cells={5} />
          <LoadingRows rows={6} label="Loading daemon" />
        </>
      }
    >
      {(d) => {
        const s = d.status;
        const storage = Object.entries(d.storageBytes) as [keyof typeof d.storageBytes, number][];
        const total = storage.reduce((a, [, v]) => a + v, 0);
        return (
          <div className="pb-7">
            {!s.running ? (
              <section aria-label="Daemon not running" className="flex max-w-[640px] flex-col gap-2.5 border-b border-line px-6 py-5">
                <span className="inline-flex items-center gap-1.5 font-medium text-fail">
                  <span aria-hidden className="size-1.5 rounded-full bg-fail" />
                  Daemon not running
                </span>
                <span className="text-fg-2">Sessions, verifications and gates are unavailable until it starts.</span>
                <CommandBlock command="aheadloop daemon start" />
              </section>
            ) : (
              <MetricStrip>
                <MetricCell label="Daemon" value="running" sub={`v${s.version} · pid ${s.pid}`} />
                <MetricCell label="Uptime" value={s.startedAt ? formatSpan(secondsBetween(s.startedAt, now)) : '—'} sub={`last start: ${s.lastStart ?? '—'}`} />
                <MetricCell label="Running checks" value={`${s.runningChecks} / ${s.maxParallel}`} sub={`${s.queuedChecks} queued`} />
                <MetricCell label="Disk used" value={bytes(total)} sub={s.home} />
              </MetricStrip>
            )}

            <div className="grid grid-cols-1 border-b border-line lg:grid-cols-2">
              <section aria-label="Location" className="border-line pb-3 lg:border-r">
                <SectionHeader title="Location" meta="$AHEADLOOP_HOME" />
                <dl className="m-0">
                  {d.paths.map((p) => (
                    <div key={p.label} className="grid grid-cols-[150px_minmax(0,1fr)] gap-3 border-t border-line px-6 py-2">
                      <dt className="text-xs text-fg-3">{p.label}</dt>
                      <dd className="m-0 font-mono text-xs">{p.value}</dd>
                    </div>
                  ))}
                </dl>
              </section>
              <section aria-label="Storage" className="pb-3">
                <SectionHeader title="Storage" meta={`retention ${d.retentionDays} days`} />
                <dl className="m-0">
                  {storage.map(([k, v]) => (
                    <div key={k} className="grid grid-cols-[150px_minmax(0,1fr)_80px] items-center gap-3 border-t border-line px-6 py-2">
                      <dt className="text-xs capitalize text-fg-3">{k}</dt>
                      <dd className="m-0 block h-1 overflow-hidden rounded-full bg-line">
                        <span className="block h-full bg-fg-2" style={{ width: pct(v, total || 1) }} />
                      </dd>
                      <dd className="m-0 text-right font-mono text-xs">{bytes(v)}</dd>
                    </div>
                  ))}
                </dl>
              </section>
            </div>

            <section aria-label="Default limits" className="border-b border-line">
              <SectionHeader title="Default check limits" meta="applied when aheadloop.json does not set them" />
              <dl className="m-0 grid grid-cols-[repeat(auto-fit,minmax(150px,1fr))] border-t border-line">
                {[
                  ['CPU', String(d.defaultLimits.cpus)],
                  ['Memory', formatMemory(d.defaultLimits.memoryMb)],
                  ['Timeout', `${d.defaultLimits.timeoutSeconds}s`],
                  ['Network', d.defaultLimits.network],
                  ['Root filesystem', d.defaultLimits.readOnlyRootfs ? 'read-only' : 'writable'],
                  ['Log cap', `${d.defaultLimits.logCapMb} MiB`],
                ].map(([k, v]) => (
                  <div key={k} className="flex flex-col gap-1 border-r border-line px-6 py-3">
                    <dt className="text-xs text-fg-3">{k}</dt>
                    <dd className="m-0 font-mono text-xs">{v}</dd>
                  </div>
                ))}
              </dl>
            </section>

            <section aria-label="Recent daemon events" className="border-b border-line">
              <SectionHeader title="Recent daemon events" meta="events.jsonl" />
              {d.events.length === 0 ? <p className="m-0 border-t border-line px-6 py-3 text-fg-3">No events yet.</p> : null}
              <ul className="m-0 list-none p-0">
                {d.events.map((e) => (
                  <li key={e.at + e.name} className="grid min-h-9 grid-cols-[110px_200px_minmax(0,1fr)] items-center gap-3 border-t border-line px-6">
                    <span className="font-mono text-xs text-fg-3">{secondsBetween(e.at, now) < 86400 ? formatClock(e.at, true) : formatDate(e.at)}</span>
                    <span className="font-mono text-xs">{e.name}</span>
                    <span className="text-fg-2">{e.detail}</span>
                  </li>
                ))}
              </ul>
            </section>

            <section aria-label="Stop or restart" className="flex max-w-[680px] flex-col gap-2 px-6 pt-4">
              <h2 className="m-0 text-[13px] font-semibold">Stop or restart</h2>
              <p className="m-0 text-fg-2">
                The console doesn’t stop the daemon. Stopping interrupts every running check — results become <span className="font-mono">interrupted</span>, never passed — so it stays a deliberate CLI action.
              </p>
              <CommandBlock command={'aheadloop daemon stop\naheadloop daemon start'} />
            </section>
          </div>
        );
      }}
    </DataState>
  );
}
