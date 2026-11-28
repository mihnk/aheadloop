import { useCallback, useEffect, useRef, useState } from 'react';
import { useServicesContext } from '@/app/services';
import type { AheadloopServices } from '@/services/types';

export type ResourceState<T> = { status: 'loading' } | { status: 'success'; data: T; refreshing: boolean } | { status: 'error'; error: unknown };

export type Resource<T> = ResourceState<T> & { reload: () => void };

/**
 * Load data through the service layer. Re-runs when `key` or the demo
 * scenario changes. `reload()` refetches in the background: the previous
 * data stays on screen (with `refreshing: true`) until the new result lands.
 */
export function useResource<T>(load: (services: AheadloopServices) => Promise<T>, key: readonly unknown[]): Resource<T> {
  const { services, scenario } = useServicesContext();
  const [nonce, setNonce] = useState(0);
  const base = JSON.stringify([...key, scenario]);
  const k = `${base}#${nonce}`;
  const [settled, setSettled] = useState<{ k: string; base: string; state: ResourceState<T> } | null>(null);
  const loadRef = useRef(load);

  useEffect(() => {
    loadRef.current = load;
  });

  useEffect(() => {
    let alive = true;
    loadRef.current(services).then(
      (data) => alive && setSettled({ k, base, state: { status: 'success', data, refreshing: false } }),
      (error: unknown) => alive && setSettled({ k, base, state: { status: 'error', error } }),
    );
    return () => {
      alive = false;
    };
  }, [k, base, services]);

  const reload = useCallback(() => setNonce((n) => n + 1), []);

  let state: ResourceState<T> = { status: 'loading' };
  if (settled?.k === k) state = settled.state;
  else if (settled?.base === base && settled.state.status === 'success') state = { ...settled.state, refreshing: true };
  return { ...state, reload };
}
