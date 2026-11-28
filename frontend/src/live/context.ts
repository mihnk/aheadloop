import { createContext, useContext } from 'react';
import type { LiveEvent } from './contract';

export type AuthState = 'checking' | 'signed-in' | 'signed-out' | 'link-invalid';
/** The browser's live-update connection to the UI server. */
export type StreamState = 'connecting' | 'live' | 'reconnecting' | 'closed';
/** The daemon as reported by the UI server (unknown until the first message). */
export type DaemonState = 'unknown' | 'up' | 'down' | 'unreachable';

export interface LiveContextValue {
  auth: AuthState;
  authMessage: string | null;
  stream: StreamState;
  daemon: DaemonState;
  /** Increments when engine data may have changed (events, resets, reconnects). */
  version: number;
  /** Recent live events (deduplicated by sequence number, bounded). */
  events: LiveEvent[];
  lastEventAt: number | null;
  /** Called by data hooks when a request was rejected as unauthorized. */
  lostAuth: () => void;
}

export const LiveContext = createContext<LiveContextValue | null>(null);

export function useLiveContext(): LiveContextValue {
  const ctx = useContext(LiveContext);
  if (!ctx) throw new Error('useLiveContext must be used inside <LiveProvider>');
  return ctx;
}
