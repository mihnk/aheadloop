import * as React from 'react';
import { cn } from '@/lib/utils';

export function Input({ className, type = 'text', ...props }: React.ComponentProps<'input'>) {
  return (
    <input
      type={type}
      data-slot="input"
      className={cn('h-7 w-full min-w-0 rounded-md border border-line-strong bg-canvas px-2 text-xs text-fg placeholder:text-fg-3 disabled:opacity-50', className)}
      {...props}
    />
  );
}
