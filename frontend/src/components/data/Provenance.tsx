import type { Provenance } from '@/domain';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';

/**
 * Marks a number that is not a plain measurement. Measured values carry no
 * mark: absence of a mark *means* measured, and the legend says so.
 */
export function ProvenanceMark({ provenance }: { provenance: Provenance }) {
  if (provenance.kind === 'measured') return null;
  const isEst = provenance.kind === 'estimated';
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <button type="button" className={isEst ? 'cursor-help text-[11px] text-block' : 'cursor-help text-[11px] text-fg-3'}>
          {isEst ? 'est.' : 'n/a'}
        </button>
      </TooltipTrigger>
      <TooltipContent>{isEst ? `Estimated: ${provenance.method}` : `Unavailable: ${provenance.reason}`}</TooltipContent>
    </Tooltip>
  );
}

export function ProvenanceLegend() {
  return (
    <span className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-fg-3">
      <span>Unmarked values are measured</span>
      <span>
        <span className="text-block">est.</span> derived with a stated method
      </span>
      <span>
        <span>n/a</span> input missing, not guessed
      </span>
    </span>
  );
}
