import { AGENT_PROVIDERS, AGENT_PROVIDER_LABEL, type AgentProvider, type RepositoryId } from '@/domain';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { useResource } from '@/hooks/useResource';
import { cn } from '@/lib/utils';

export function RepositorySelect({ value, onChange }: { value: RepositoryId | 'all'; onChange: (v: RepositoryId | 'all') => void }) {
  const repos = useResource((s) => s.workspace.repositories(), ['repos']);
  const list = repos.status === 'success' ? repos.data : [];
  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger aria-label="Repository">
        <SelectValue placeholder="All repositories" />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="all">All repositories</SelectItem>
        {list.map((r) => (
          <SelectItem key={r.id} value={r.id}>
            {r.name}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

export function ProviderSelect({ value, onChange }: { value: AgentProvider | 'all'; onChange: (v: AgentProvider | 'all') => void }) {
  return (
    <Select value={value} onValueChange={(v) => onChange(v as AgentProvider | 'all')}>
      <SelectTrigger aria-label="Agent provider">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="all">All agents</SelectItem>
        {AGENT_PROVIDERS.map((p) => (
          <SelectItem key={p} value={p}>
            {AGENT_PROVIDER_LABEL[p]}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

/** Small segmented control (time ranges, scopes). */
export function Segmented<T extends string>({ options, value, onChange, label }: { options: readonly { value: T; label: string }[]; value: T; onChange: (v: T) => void; label: string }) {
  return (
    <div role="group" aria-label={label} className="flex gap-px">
      {options.map((o) => (
        <button
          key={o.value}
          type="button"
          aria-pressed={o.value === value}
          onClick={() => onChange(o.value)}
          className={cn('h-6 rounded-sm px-2 text-xs font-medium text-fg-3 hover:text-fg', o.value === value && 'bg-hover text-fg')}
        >
          {o.label}
        </button>
      ))}
    </div>
  );
}

export function Key({ swatch, label }: { swatch: string; label: string }) {
  return (
    <span className="inline-flex items-center gap-1.5 text-xs text-fg-3">
      <span aria-hidden className={cn('inline-block h-2 w-2.5 rounded-[1px]', swatch)} />
      {label}
    </span>
  );
}
