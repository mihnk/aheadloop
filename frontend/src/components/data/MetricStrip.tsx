import type { ReactNode } from 'react';
import { Link } from 'react-router';
import { cn } from '@/lib/utils';

export function MetricStrip({ children, className }: { children: ReactNode; className?: string }) {
  return <section className={cn('grid grid-cols-[repeat(auto-fit,minmax(150px,1fr))] border-b border-line', className)}>{children}</section>;
}

interface MetricCellProps {
  label: string;
  value: ReactNode;
  sub?: ReactNode;
  mark?: ReactNode;
  to?: string;
  mono?: boolean;
}

export function MetricCell({ label, value, sub, mark, to, mono }: MetricCellProps) {
  const body = (
    <>
      <span className="flex items-center gap-2 text-xs text-fg-3">
        {label}
        {mark}
      </span>
      <span className={cn('text-[26px] font-medium leading-[1.1] tracking-tight text-fg', mono && 'font-mono text-[22px]')}>{value}</span>
      {sub ? <span className="text-xs text-fg-3">{sub}</span> : null}
    </>
  );
  const cls = 'flex flex-col gap-1.5 border-r border-line px-6 pb-5 pt-[18px] last:border-r-0';
  return to ? (
    <Link to={to} className={cn(cls, 'hover:bg-hover')}>
      {body}
    </Link>
  ) : (
    <div className={cls}>{body}</div>
  );
}
