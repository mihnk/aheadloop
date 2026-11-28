import { useCallback, useEffect, useState } from 'react';
import { getJSON, isLiveError, type Fetched, type LiveError } from './client';
import { useLiveContext } from './context';

export interface LiveResource<T> {
  status: 'loading' | 'ready' | 'error';
  data: T | undefined;
  meta: Fetched<T>['meta'] | undefined;
  /** The last failure; with data present the data is stale, not current. */
  error: LiveError | Error | undefined;
  fetchedAt: string | undefined;
  /** Data is shown but may no longer be current (failed refresh, or no live connection). */
  stale: boolean;
  refreshing: boolean;
  reload: () => void;
}

interface Settled<T> {
  path: string;
  key: string;
  data?: Fetched<T>;
  error?: LiveError | Error;
}

/**
 * Loads one browser-API path and refreshes it when live events arrive.
 * Previous data stays on screen while refreshing and after a failed
 * refresh (marked stale). `null` disables loading.
 */
export function useLive<T>(path: string | null, opts: { live?: boolean } = {}): LiveResource<T> {
  const { version, stream, daemon, lostAuth } = useLiveContext();
  const live = opts.live ?? true;
  const [nonce, setNonce] = useState(0);
  const key = path === null ? null : `${path}#${live ? version : 0}#${nonce}`;
  const [settled, setSettled] = useState<Settled<T> | null>(null);

  useEffect(() => {
    if (path === null || key === null) return;
    const ctl = new AbortController();
    getJSON<T>(path, ctl.signal).then(
      (data) => setSettled({ path, key, data }),
      (error: unknown) => {
        if (error instanceof DOMException && error.name === 'AbortError') return;
        if (isLiveError(error) && error.status === 401) lostAuth();
        const err = error instanceof Error ? error : new Error(String(error));
        // Keep earlier data of the same path: it becomes stale, not wrong.
        setSettled((s) => ({ ...(s && s.path === path ? s : { path }), key, error: err }));
      },
    );
    return () => ctl.abort();
  }, [path, key, lostAuth]);

  const reload = useCallback(() => setNonce((n) => n + 1), []);
  const same = settled !== null && settled.path === path;
  const fetched = same ? settled.data : undefined;
  const error = same && settled.key === key ? settled.error : same && !fetched ? settled.error : undefined;
  const lastError = same ? settled.error : undefined;
  const status: LiveResource<T>['status'] = fetched ? 'ready' : error ? 'error' : 'loading';
  const connectionDown = live && (stream !== 'live' || daemon === 'down' || daemon === 'unreachable');
  return {
    status,
    data: fetched?.data,
    meta: fetched?.meta,
    error: lastError,
    fetchedAt: fetched?.fetchedAt,
    stale: Boolean(fetched && (lastError || connectionDown)),
    refreshing: Boolean(fetched && settled?.key !== key),
    reload,
  };
}
