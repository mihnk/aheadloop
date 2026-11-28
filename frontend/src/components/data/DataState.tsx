import type { ReactNode } from 'react';
import type { Resource } from '@/hooks/useResource';
import { ErrorState, LoadingRows } from './States';

interface DataStateProps<T> {
  resource: Resource<T>;
  children: (data: T) => ReactNode;
  loading?: ReactNode;
  /** Return true when `data` should render the `empty` node instead. */
  isEmpty?: (data: T) => boolean;
  empty?: ReactNode;
}

/** One place that turns a resource into loading / error / empty / content. */
export function DataState<T>({ resource, children, loading, isEmpty, empty }: DataStateProps<T>) {
  if (resource.status === 'loading') return <>{loading ?? <LoadingRows />}</>;
  if (resource.status === 'error') return <ErrorState error={resource.error} onRetry={resource.reload} />;
  if (isEmpty?.(resource.data) && empty) return <>{empty}</>;
  return <>{children(resource.data)}</>;
}
