import { Link } from 'react-router';
import { CHECK_CATEGORY_LABEL, FEEDBACK_CHANNEL_LABEL, QUEUE_BASIS_LABEL } from '@/domain';
import { ExecutionStatusLabel, ValidityLabel } from '@/components/status/Status';
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '@/components/ui/sheet';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { formatClock, formatDuration, secondsBetween } from '@/logic/format';
import type { VerificationRow } from '@/logic/verifications';
import { validityLabel } from '@/logic/validity';

function Field({ k, children, mono }: { k: string; children: React.ReactNode; mono?: boolean }) {
  return (
    <>
      <dt className="text-fg-3">{k}</dt>
      <dd className={mono ? 'm-0 break-all font-mono' : 'm-0'}>{children}</dd>
    </>
  );
}

function explainValidity(row: VerificationRow): string {
  const v = row.validity;
  const cur = `s${row.current.ordinal}`;
  switch (v.kind) {
    case 'valid':
      return `Ran on ${cur}, the session's ${row.run.snapshot.id === row.current.id ? 'current' : 'final'} snapshot. The result applies.`;
    case 'reused':
      return `Evidence from s${v.evidenceSnapshot.ordinal} reused for ${cur}: input set hash, toolchain digest and policy version all matched.`;
    case 'stale':
      return `Ran on s${v.ranOn.ordinal}; the session is now at ${cur}. Kept as history, never counted toward the gate.`;
    case 'superseded':
      return `Cancelled when s${v.by.ordinal} changed files in this check's input set. No result was produced.`;
    case 'pending':
      return `Will apply to ${cur} when it finishes.`;
    case 'unknown':
      return v.reason;
  }
}

export function VerificationDrawer({ row, now, onClose }: { row: VerificationRow | null; now: Date; onClose: () => void }) {
  return (
    <Sheet open={row !== null} onOpenChange={(o) => !o && onClose()}>
      {row ? (
        <SheetContent aria-describedby={undefined}>
          <SheetHeader>
            <SheetTitle>{row.run.check}</SheetTitle>
            <SheetDescription>
              <span className="font-mono">{row.run.id}</span> · {row.run.repository.split('/')[1]} · {CHECK_CATEGORY_LABEL[row.run.category]}
            </SheetDescription>
            <div className="flex flex-wrap gap-4 pt-1.5">
              <ExecutionStatusLabel status={row.run.status} />
              <ValidityLabel validity={row.validity} current={row.current} />
            </div>
          </SheetHeader>
          <Tabs defaultValue="summary" className="flex min-h-0 flex-1 flex-col">
            <TabsList>
              <TabsTrigger value="summary">Summary</TabsTrigger>
              <TabsTrigger value="inputs">Inputs</TabsTrigger>
              <TabsTrigger value="evidence">Evidence</TabsTrigger>
              <TabsTrigger value="feedback">Feedback</TabsTrigger>
              <TabsTrigger value="logs">Logs</TabsTrigger>
            </TabsList>
            <div className="min-h-0 flex-1 overflow-y-auto px-6 py-4 text-xs">
              <TabsContent value="summary">
                <p className="m-0 mb-4 text-[13px] text-fg-2">{explainValidity(row)}</p>
                <dl className="m-0 grid grid-cols-[120px_minmax(0,1fr)] gap-x-4 gap-y-2">
                  <Field k="Snapshot" mono>
                    s{row.run.snapshot.ordinal} {row.run.snapshot.sha} · judged against s{row.current.ordinal}
                  </Field>
                  <Field k="Backend" mono>
                    {row.run.backend ?? 'not executed'}
                  </Field>
                  <Field k="Queue">
                    {formatDuration(row.run.scheduler.queuedSeconds)} · {QUEUE_BASIS_LABEL[row.run.scheduler.basis]}
                  </Field>
                  <Field k="Duration" mono>
                    {row.run.startedAt && row.run.status !== 'reused' ? formatDuration(secondsBetween(row.run.startedAt, row.run.finishedAt ?? now)) : '—'}
                  </Field>
                  <Field k="Scheduler">{row.run.scheduler.decision}</Field>
                  <Field k="Sessions">
                    <span className="flex flex-wrap gap-2 font-mono">
                      {row.run.sessions.map((s) => (
                        <Link key={s} to={`/sessions/${s}?run=${encodeURIComponent(row.run.id)}`} className="hover:underline">
                          {s}
                        </Link>
                      ))}
                    </span>
                  </Field>
                </dl>
              </TabsContent>
              <TabsContent value="inputs">
                <dl className="m-0 grid grid-cols-[120px_minmax(0,1fr)] gap-x-4 gap-y-2">
                  <Field k="Input set" mono>
                    {row.run.inputHash}
                  </Field>
                  <Field k="Toolchain" mono>
                    {row.run.toolchainDigest}
                  </Field>
                  <Field k="Execution" mono>
                    {row.run.executionId ?? 'none (reused)'}
                  </Field>
                  <Field k="Reuse key">input-set hash + toolchain digest + policy version</Field>
                </dl>
              </TabsContent>
              <TabsContent value="evidence">
                <dl className="m-0 grid grid-cols-[120px_minmax(0,1fr)] gap-x-4 gap-y-2">
                  <Field k="Record" mono>
                    {row.run.evidenceId ?? 'none — no completed result'}
                  </Field>
                  <Field k="Bound to" mono>
                    {(row.run.evidenceSnapshot ?? row.run.snapshot).id}
                  </Field>
                  <Field k="Applies to">{validityLabel(row.validity, row.current)}</Field>
                  <Field k="Retention">30 days</Field>
                </dl>
              </TabsContent>
              <TabsContent value="feedback">
                {row.run.findings.length ? (
                  <div className="flex flex-col gap-3">
                    {row.run.findings.map((f) => (
                      <div key={f.title} className={f.severity === 'error' || f.severity === 'high' ? 'flex flex-col gap-0.5 border-l-2 border-fail pl-2.5' : 'flex flex-col gap-0.5 border-l-2 border-line-strong pl-2.5'}>
                        <span className="font-mono text-fg">
                          {f.severity} · {f.title}
                        </span>
                        <span className="text-[13px] text-fg-2">{f.message}</span>
                        <span className="font-mono text-fg-3">{[f.location, f.relatedChange].filter(Boolean).join(' · ')}</span>
                      </div>
                    ))}
                  </div>
                ) : (
                  <p className="m-0 text-fg-3">{row.run.status === 'passed' || row.run.status === 'reused' ? 'No findings.' : 'No structured findings yet.'}</p>
                )}
                <p className="m-0 mt-4 text-fg-3">{row.run.feedback ? `Delivered via ${FEEDBACK_CHANNEL_LABEL[row.run.feedback.channel]} at ${formatClock(row.run.feedback.deliveredAt, true)} (${(row.run.feedback.latencyMs / 1000).toFixed(1)}s after result).` : 'Not delivered yet.'}</p>
              </TabsContent>
              <TabsContent value="logs">
                <pre className="m-0 overflow-x-auto rounded-md border border-line bg-code px-3 py-2.5 font-mono text-[11px] leading-relaxed text-fg-2">{row.run.log}</pre>
              </TabsContent>
            </div>
          </Tabs>
        </SheetContent>
      ) : null}
    </Sheet>
  );
}
