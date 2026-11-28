import type { ReactNode } from 'react';
import { CloudOff, TriangleAlert } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Skeleton } from '@/components/ui/skeleton';
import { isServiceError } from '@/services/errors';

export function EmptyState({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex flex-col items-start gap-2 px-6 py-10">
      <p className="m-0 font-medium">{title}</p>
      {children ? <p className="m-0 max-w-lg text-fg-2">{children}</p> : null}
      {action ? <div className="pt-2">{action}</div> : null}
    </div>
  );
}

export function ErrorState({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  if (isServiceError(error) && error.code === 'unreachable') {
    return (
      <div role="alert" className="flex flex-col items-start gap-2 px-6 py-10">
        <p className="m-0 flex items-center gap-2 font-medium">
          <CloudOff className="size-4 text-fg-3" aria-hidden />
          Control plane unreachable
        </p>
        <p className="m-0 max-w-lg text-fg-2">{error.message} Agents keep working; their verification results are delivered when the connection returns.</p>
        <Button onClick={onRetry} className="mt-2">
          Retry
        </Button>
      </div>
    );
  }
  const message = error instanceof Error ? error.message : 'Unexpected error';
  return (
    <div role="alert" className="flex flex-col items-start gap-2 px-6 py-10">
      <p className="m-0 flex items-center gap-2 font-medium">
        <TriangleAlert className="size-4 text-fail" aria-hidden />
        Couldn’t load this view
      </p>
      <p className="m-0 max-w-lg text-fg-2">{message}</p>
      <Button onClick={onRetry} className="mt-2">
        Try again
      </Button>
    </div>
  );
}

export function LoadingRows({ rows = 6, label = 'Loading' }: { rows?: number; label?: string }) {
  return (
    <div role="status" aria-label={label} className="flex flex-col">
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="flex h-10 items-center gap-6 border-b border-line px-6">
          <Skeleton className="h-3 w-28" />
          <Skeleton className="h-3 w-40" />
          <Skeleton className="h-3 w-20" />
          <Skeleton className="ml-auto h-3 w-12" />
        </div>
      ))}
    </div>
  );
}

export function LoadingStrip({ cells = 5 }: { cells?: number }) {
  return (
    <div role="status" aria-label="Loading metrics" className="grid grid-cols-[repeat(auto-fit,minmax(150px,1fr))] border-b border-line">
      {Array.from({ length: cells }, (_, i) => (
        <div key={i} className="flex flex-col gap-2.5 border-r border-line px-6 pb-5 pt-5 last:border-r-0">
          <Skeleton className="h-3 w-24" />
          <Skeleton className="h-6 w-16" />
          <Skeleton className="h-3 w-20" />
        </div>
      ))}
    </div>
  );
}
