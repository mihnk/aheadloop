import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { getJSON, hasToken, isLiveError, readStream, signIn, takeLoginCode, type StreamMessage } from './client';
import type { LiveEvent, SystemView } from './contract';
import { LiveContext, type AuthState, type DaemonState, type StreamState } from './context';
import { mergeEvents } from './logic';

const BUMP_DELAY_MS = 600;
const MAX_LIVE_EVENTS = 300;

export function LiveProvider({ children }: { children: ReactNode }) {
  const [auth, setAuth] = useState<AuthState>('checking');
  const [authMessage, setAuthMessage] = useState<string | null>(null);
  const [stream, setStream] = useState<StreamState>('connecting');
  const [daemon, setDaemon] = useState<DaemonState>('unknown');
  const [version, setVersion] = useState(0);
  const [events, setEvents] = useState<LiveEvent[]>([]);
  const [lastEventAt, setLastEventAt] = useState<number | null>(null);
  const bumpTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  const bump = useCallback(() => {
    if (bumpTimer.current) return; // coalesce bursts into one refresh
    bumpTimer.current = setTimeout(() => {
      bumpTimer.current = null;
      setVersion((v) => v + 1);
    }, BUMP_DELAY_MS);
  }, []);

  // Sign in with a one-time code from the URL fragment, then probe. Runs on
  // load and whenever a new sign-in link is opened in this tab (a link that
  // differs only in its fragment does not reload the page).
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const onHash = () => {
      if (window.location.hash.startsWith('#login=')) setAttempt((n) => n + 1);
    };
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);
  useEffect(() => {
    let alive = true;
    (async () => {
      const code = takeLoginCode();
      if (attempt > 0 && !code) return;
      if (code) {
        setAuthMessage(null);
        try {
          await signIn(code);
        } catch (e) {
          if (!alive) return;
          setAuthMessage(e instanceof Error ? e.message : 'Sign-in failed');
        }
      }
      if (!hasToken()) {
        // The token lives in memory only: a reload or a new tab needs a new
        // sign-in link (run `aheadloop ui` again).
        if (alive) setAuth(code ? 'link-invalid' : 'signed-out');
        return;
      }
      try {
        const sys = await getJSON<SystemView>('/api/v1/system');
        if (!alive) return;
        setDaemon(sys.data.daemon.state === 'running' ? 'up' : sys.data.daemon.state === 'not_running' ? 'down' : 'unreachable');
        setAuth('signed-in');
      } catch (e) {
        if (!alive) return;
        if (isLiveError(e) && e.status === 401) setAuth(code ? 'link-invalid' : 'signed-out');
        else setAuth('signed-in'); // the UI server answered oddly; screens show the error
      }
    })();
    return () => {
      alive = false;
    };
  }, [attempt]);

  // Live updates: an SSE stream read with fetch (it carries the in-memory
  // token; EventSource cannot send headers). Reconnects with Last-Event-ID.
  useEffect(() => {
    if (auth !== 'signed-in') return;
    const ctrl = new AbortController();
    let lastId: string | undefined;
    let retry: ReturnType<typeof setTimeout> | null = null;
    let delay = 1000;
    const daemonState = (data: string) => {
      try {
        const d = JSON.parse(data) as { state?: string; daemon?: string };
        const st = d.state ?? d.daemon;
        setDaemon(st === 'up' ? 'up' : st === 'down' ? 'down' : st === 'unreachable' ? 'unreachable' : 'unknown');
      } catch {
        /* ignore malformed */
      }
    };
    const onMessage = (m: StreamMessage) => {
      if (m.id) lastId = m.id;
      switch (m.event) {
        case 'hello':
          daemonState(m.data);
          break;
        case 'daemon':
          daemonState(m.data);
          bump();
          break;
        case 'reset':
          bump();
          break;
        case 'aheadloop':
          try {
            const e = JSON.parse(m.data) as LiveEvent;
            setEvents((prev) => mergeEvents(prev, [e], MAX_LIVE_EVENTS));
            setLastEventAt(Date.now());
            setDaemon('up');
            bump();
          } catch {
            /* ignore malformed */
          }
          break;
      }
    };
    const open = () => {
      setStream((s) => (s === 'live' ? 'reconnecting' : s));
      readStream({
        signal: ctrl.signal,
        ...(lastId ? { lastEventId: lastId } : {}),
        onOpen: () => {
          setStream('live');
          delay = 1000;
          bump(); // anything may have changed while disconnected
        },
        onMessage,
      })
        .then(() => {
          // The server ended the stream (lifetime bound or shutdown): resume.
          if (!ctrl.signal.aborted) {
            setStream('reconnecting');
            retry = setTimeout(open, 250);
          }
        })
        .catch((e: unknown) => {
          if (ctrl.signal.aborted) return;
          if (isLiveError(e) && e.status === 401) {
            setAuth('signed-out');
            return;
          }
          setStream('reconnecting');
          retry = setTimeout(open, delay);
          delay = Math.min(delay * 2, 5000);
        });
    };
    open();
    return () => {
      ctrl.abort();
      if (retry) clearTimeout(retry);
      setStream('closed');
    };
  }, [auth, bump]);

  useEffect(
    () => () => {
      if (bumpTimer.current) clearTimeout(bumpTimer.current);
    },
    [],
  );

  const lostAuth = useCallback(() => setAuth('signed-out'), []);
  const value = useMemo(() => ({ auth, authMessage, stream, daemon, version, events, lastEventAt, lostAuth }), [auth, authMessage, stream, daemon, version, events, lastEventAt, lostAuth]);
  return <LiveContext.Provider value={value}>{children}</LiveContext.Provider>;
}
