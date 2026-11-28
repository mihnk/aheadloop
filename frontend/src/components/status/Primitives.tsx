import type { ReactNode } from 'react';
import { cn } from '@/lib/utils';

/**
 * Status primitives shared by the live console and the demo screens (dot +
 * word, see Design system). They take presentation values only, never a
 * domain model, so live engine data and prototype data can both use them.
 */
export type DotStyle = 'solid' | 'ring' | 'square';
export type LabelTone = 'neutral' | 'fail' | 'block' | 'muted' | 'reuse';

export function Dot({ color, style = 'solid' }: { color: string; style?: DotStyle }) {
  return (
    <span
      aria-hidden
      className={cn('inline-block size-1.5 shrink-0', style === 'square' ? 'rounded-[1px]' : 'rounded-full')}
      style={style === 'solid' ? { background: color } : { boxShadow: `inset 0 0 0 1.5px ${color}` }}
    />
  );
}

export function Label({ dot, children, tone = 'neutral', className, title }: { dot: ReactNode; children: ReactNode; tone?: LabelTone; className?: string; title?: string }) {
  return (
    <span
      className={cn(
        'inline-flex items-center gap-1.5 whitespace-nowrap',
        { 'text-fg-2': tone === 'neutral', 'text-fail': tone === 'fail', 'text-block': tone === 'block', 'text-fg-3': tone === 'muted', 'text-reuse': tone === 'reuse' },
        className,
      )}
      {...(title ? { title } : {})}
    >
      {dot}
      {children}
    </span>
  );
}
