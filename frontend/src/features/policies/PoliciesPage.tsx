import { useState } from 'react';
import { Link, useParams } from 'react-router';
import { Lock } from 'lucide-react';
import { CHECK_CATEGORY_LABEL, type BypassAttempt, type ConcurrencyLimits, type VerificationPolicy } from '@/domain';
import { useServices } from '@/app/services';
import { DataState } from '@/components/data/DataState';
import { LoadingRows } from '@/components/data/States';
import { PageHeader } from '@/components/layout/PageHeader';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { useResource } from '@/hooks/useResource';
import { formatDate, formatInt } from '@/logic/format';
import { policyYaml } from '@/logic/policy';
import { isServiceError } from '@/services/errors';
import { cn, pct } from '@/lib/utils';

const LIMITS: { key: keyof ConcurrencyLimits; label: string; hint: string }[] = [
  { key: 'perRepository', label: 'Concurrent runs for this repository', hint: 'shared with other repositories on the same backends' },
  { key: 'perSession', label: 'Concurrent runs per session', hint: 'stops one agent from starving the others' },
  { key: 'largePods', label: 'Large pods (integration suites)', hint: 'k8s-verify-eu1 has 8' },
];

function validLimit(v: string): boolean {
  const n = Number(v);
  return Number.isInteger(n) && n >= 1 && n <= 64;
}

function Editor({ policy, onSaved }: { policy: VerificationPolicy; onSaved: () => void }) {
  const services = useServices();
  const [required, setRequired] = useState<Record<string, boolean>>({});
  const [limits, setLimits] = useState<Record<keyof ConcurrencyLimits, string>>(() => ({ perRepository: String(policy.concurrency.perRepository), perSession: String(policy.concurrency.perSession), largePods: String(policy.concurrency.largePods) }));
  const [saving, setSaving] = useState<'idle' | 'saving' | { error: string }>('idle');

  const limitsChanged = LIMITS.some((l) => limits[l.key] !== String(policy.concurrency[l.key]));
  const dirty = Object.keys(required).length > 0 || limitsChanged;
  const invalid = LIMITS.some((l) => !validLimit(limits[l.key]));

  const save = async () => {
    setSaving('saving');
    try {
      await services.policies.save(policy.id, {
        requiredChecks: required,
        concurrency: { perRepository: Number(limits.perRepository), perSession: Number(limits.perSession), largePods: Number(limits.largePods) },
      });
      setSaving('idle');
      onSaved();
    } catch (e) {
      setSaving({ error: isServiceError(e) ? e.message : 'Save failed' });
    }
  };

  const discard = () => {
    setRequired({});
    setLimits({ perRepository: String(policy.concurrency.perRepository), perSession: String(policy.concurrency.perSession), largePods: String(policy.concurrency.largePods) });
  };

  return (
    <section aria-label="Policy editor" className="flex min-w-0 flex-[999_1_560px] flex-col">
      <div className="flex flex-wrap items-center gap-3 px-6 pt-5">
        <h2 className="m-0 font-mono text-base font-medium">{policy.name}</h2>
        <span className="text-xs text-fg-3">
          {policy.scope === 'all' ? 'all repositories' : policy.scope} · v{policy.version} · edited {formatDate(policy.editedAt)} by {policy.editedBy}
          {policy.extends ? ` · extends ${policy.extends}` : ''}
        </span>
        <span className="ml-auto flex items-center gap-2">
          {typeof saving === 'object' ? <span role="alert" className="text-xs text-fail">{saving.error}</span> : null}
          {dirty ? (
            <Button variant="ghost" onClick={discard}>
              Discard
            </Button>
          ) : null}
          <Button variant={dirty ? 'primary' : 'default'} disabled={!dirty || invalid || saving === 'saving'} onClick={save}>
            {saving === 'saving' ? 'Saving…' : `Save as v${policy.version + 1}`}
          </Button>
        </span>
      </div>

      <Tabs defaultValue="gate" className="mt-2">
        <TabsList>
          <TabsTrigger value="gate">Gate</TabsTrigger>
          <TabsTrigger value="scheduling">Scheduling</TabsTrigger>
          <TabsTrigger value="reuse">Reuse</TabsTrigger>
          <TabsTrigger value="budgets">Budgets</TabsTrigger>
          <TabsTrigger value="yaml">YAML</TabsTrigger>
        </TabsList>

        <TabsContent value="gate">
          <Table className="min-w-[680px]">
            <TableHeader>
              <TableRow>
                <TableHead>Check</TableHead>
                <TableHead>Category</TableHead>
                <TableHead>Runs when</TableHead>
                <TableHead>Required for gate</TableHead>
                <TableHead>Reuse</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {policy.gate.checks.map((c) => {
                const value = required[c.check] ?? c.required;
                const id = `req-${c.check}`;
                return (
                  <TableRow key={c.check}>
                    <TableCell className="font-mono text-xs">{c.check}</TableCell>
                    <TableCell className="text-fg-2">{CHECK_CATEGORY_LABEL[c.category]}</TableCell>
                    <TableCell className="font-mono text-xs text-fg-3">{c.runsWhen}</TableCell>
                    <TableCell>
                      <span className="inline-flex items-center gap-2">
                        <Checkbox
                          id={id}
                          checked={value}
                          disabled={Boolean(c.lockedBy)}
                          onCheckedChange={(v) =>
                            setRequired((r) => {
                              const rest = Object.fromEntries(Object.entries(r).filter(([k]) => k !== c.check));
                              return v === c.required ? rest : { ...rest, [c.check]: v === true };
                            })
                          }
                        />
                        <label htmlFor={id} className="text-fg-2">
                          {c.lockedBy ? (
                            <span className="inline-flex items-center gap-1">
                              <Lock className="size-3" aria-hidden />
                              required by {c.lockedBy}
                            </span>
                          ) : value ? (
                            'required'
                          ) : (
                            'optional'
                          )}
                        </label>
                      </span>
                    </TableCell>
                    <TableCell className="text-fg-2">{c.reuse.allowed ? `yes${c.reuse.note ? ` · ${c.reuse.note}` : ''}` : `no${c.reuse.note ? ` · ${c.reuse.note}` : ''}`}</TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
          <p className="m-0 max-w-3xl px-6 py-3.5">
            The gate passes only when every required check has a passed result, or reuse recorded, for the <em className="not-italic underline decoration-line-strong underline-offset-4">same</em> snapshot.
          </p>
        </TabsContent>

        <TabsContent value="scheduling">
          <div className="px-6 pb-1.5 pt-3 text-xs text-fg-3">Priority</div>
          {policy.priorities.map((p) => (
            <div key={p.priority} className="grid grid-cols-[60px_minmax(0,1fr)] gap-3 border-t border-line px-6 py-2.5">
              <span className={cn('font-mono text-xs', p.priority === 'P0' ? 'text-block' : p.priority === 'P1' ? 'text-fg' : 'text-fg-3')}>{p.priority}</span>
              <span className="text-fg-2">{p.description}</span>
            </div>
          ))}
          <div className="px-6 pb-1.5 pt-5 text-xs text-fg-3">Concurrency</div>
          {LIMITS.map((l) => {
            const id = `lim-${l.key}`;
            const bad = !validLimit(limits[l.key]);
            return (
              <div key={l.key} className="grid grid-cols-[280px_100px_minmax(0,1fr)] items-center gap-3 border-t border-line px-6 py-1.5">
                <label htmlFor={id}>{l.label}</label>
                <Input id={id} inputMode="numeric" aria-invalid={bad} value={limits[l.key]} onChange={(e) => setLimits((x) => ({ ...x, [l.key]: e.target.value }))} className={cn('w-20 font-mono', bad && 'border-fail')} />
                <span className={cn('text-xs', bad ? 'text-fail' : 'text-fg-3')}>{bad ? 'Whole number from 1 to 64' : l.hint}</span>
              </div>
            );
          })}
          <div className="px-6 pb-1.5 pt-5 text-xs text-fg-3">Superseded work</div>
          <p className="m-0 border-t border-line px-6 py-2.5 text-fg-2">
            When a newer snapshot changes a check’s inputs, cancel it — unless less than <span className="font-mono text-fg">{policy.supersededFinishBelowPercent}%</span> remains, in which case it finishes as an early signal.
          </p>
        </TabsContent>

        <TabsContent value="reuse">
          {[
            ['Maximum evidence age', `${policy.reuse.maxEvidenceAgeHours}h`],
            ['Toolchain digest must match', policy.reuse.requireToolchainMatch ? 'yes' : 'no'],
            ['Security scans', policy.reuse.securityScansRequireUnchangedDatabase ? 'only if the scanner database is unchanged' : 'by input set only'],
            ['Checks marked flaky', policy.reuse.neverReuseFlaky ? 'never reused' : 'reused'],
            ['Cross-session reuse', policy.reuse.crossSession === 'same-repository' ? 'same repository only' : 'never'],
          ].map(([k, v]) => (
            <div key={k} className="grid grid-cols-[300px_minmax(0,1fr)] gap-3 border-b border-line px-6 py-2.5">
              <span>{k}</span>
              <span className="font-mono text-xs text-fg-2">{v}</span>
            </div>
          ))}
          <p className="m-0 px-6 py-3 text-xs text-fg-3">Evidence is reused only when the input-set hash, toolchain digest and policy version all match.</p>
        </TabsContent>

        <TabsContent value="budgets">
          {policy.budgets.map((b) => (
            <div key={b.label} className="grid grid-cols-[280px_minmax(0,1fr)_140px] items-center gap-4 border-b border-line px-6 py-3">
              <span>{b.label}</span>
              <span className="block h-1 overflow-hidden rounded-full bg-line">
                <span className="block h-full bg-fg-2" style={{ width: pct(b.used, b.limit) }} />
              </span>
              <span className="text-right font-mono text-xs">
                {formatInt(b.used)} / {formatInt(b.limit)}
              </span>
            </div>
          ))}
          <p className="m-0 px-6 py-3 text-xs text-fg-3">Over budget, optional checks are deferred. Required checks always run — a budget can never skip the gate.</p>
        </TabsContent>

        <TabsContent value="yaml" className="px-6 py-4">
          <pre className="m-0 overflow-x-auto rounded-md border border-line bg-code px-3 py-2.5 font-mono text-xs leading-relaxed text-fg-2">{policyYaml(policy)}</pre>
          <p className="m-0 mt-2.5 text-xs text-fg-3">
            Stored as <span className="font-mono">.aheadloop/policy.yaml</span>. Writes from agent tokens are rejected.
          </p>
        </TabsContent>
      </Tabs>
    </section>
  );
}

function Bypasses({ items }: { items: BypassAttempt[] }) {
  return (
    <div className="flex flex-col gap-2.5 px-6 pt-5">
      <span className="text-xs text-fg-3">Bypass attempts · 7 days</span>
      {items.length === 0 ? <span className="text-fg-3">None.</span> : null}
      {items.map((b) => (
        <div key={b.sessionId + b.at} className="flex flex-col gap-0.5 border-l-2 border-line-strong pl-2.5">
          <Link to={`/sessions/${b.sessionId}`} className="font-mono text-[11.5px] hover:underline">
            {b.sessionId}
          </Link>
          <span className="text-fg-2">{b.attempted}</span>
          <span className="text-xs text-fg-3">{formatDate(b.at)} · denied</span>
        </div>
      ))}
    </div>
  );
}

export function PoliciesPage() {
  const { policyId } = useParams();
  const data = useResource(async (s) => ({ policies: await s.policies.list(), bypass: await s.policies.bypassAttempts() }), ['policies']);

  return (
    <>
      <PageHeader
        title="Policies"
        meta={
          <span className="flex items-center gap-1.5 text-xs text-fg-3">
            <Lock className="size-3" aria-hidden />
            Intended: enforced by the control plane; agent tokens cannot edit or skip policies. Simulated here — edits stay in memory until reload and nothing is enforced.
          </span>
        }
      />
      <DataState resource={data} loading={<LoadingRows rows={7} label="Loading policies" />}>
        {({ policies, bypass }) => {
          const sel = policies.find((p) => p.id === policyId) ?? policies[0];
          return (
            <div className="flex flex-1 flex-wrap items-stretch">
              <nav aria-label="Policies" className="flex flex-col border-line pb-4 max-md:w-full max-md:border-b md:w-[300px] md:shrink-0 md:border-r">
                <div className="px-6 pb-1.5 pt-4 text-xs text-fg-3">Policies</div>
                {policies.map((p) => (
                  <Link key={p.id} to={`/policies/${p.id}`} replace aria-current={p.id === sel?.id ? 'page' : undefined} className={cn('grid grid-cols-[minmax(0,1fr)_auto] gap-x-3 gap-y-0.5 px-6 py-2 hover:bg-hover', p.id === sel?.id && 'bg-hover')}>
                    <span className="font-mono text-xs">{p.name}</span>
                    <span className="font-mono text-xs text-fg-3">v{p.version}</span>
                    <span className="text-xs text-fg-3">{p.scope === 'all' ? 'all repositories · inherited' : p.scope}</span>
                  </Link>
                ))}
                <Bypasses items={bypass} />
              </nav>
              {sel ? <Editor key={`${sel.id}@${sel.version}`} policy={sel} onSaved={data.reload} /> : null}
            </div>
          );
        }}
      </DataState>
    </>
  );
}
