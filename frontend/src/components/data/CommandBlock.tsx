import { useState, type ReactNode } from 'react';
import { Check, Copy } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';

/** A copyable shell command or snippet. Only copies; never runs anything. */
export function CommandBlock({ command, output, className, size = 'md' }: { command: string; output?: ReactNode; className?: string; size?: 'sm' | 'md' }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(command);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      setCopied(false);
    }
  };
  return (
    <div className={cn('flex items-stretch gap-2', className)}>
      <pre className={cn('m-0 flex-1 overflow-x-auto rounded-md border border-line bg-code px-3 py-2.5 font-mono leading-relaxed text-fg', size === 'sm' ? 'text-xs' : 'text-[13px]')}>
        {command}
        {output ? (
          <>
            {'\n'}
            {output}
          </>
        ) : null}
      </pre>
      <Button variant="default" className="h-auto" onClick={copy} aria-label={copied ? 'Copied' : 'Copy command'}>
        {copied ? <Check aria-hidden /> : <Copy aria-hidden />}
      </Button>
    </div>
  );
}
