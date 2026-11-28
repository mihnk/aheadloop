/**
 * Minimal client for the browser API (same origin only).
 *
 * Authentication: the one-time sign-in code from the URL fragment is
 * exchanged for a session token that lives only in this module's memory and
 * is sent as `Authorization: Bearer`. It is never written to a cookie,
 * storage, the URL or a log: cookies are shared by every port of a host,
 * while JavaScript memory is protected by the same-origin policy, which
 * includes the port. Reloading or closing the tab discards the token.
 */
import type { ApiErrorBody, Envelope } from './contract';

export type LiveErrorCode =
  | 'unauthorized'
  | 'daemon_unavailable'
  | 'daemon_denied'
  | 'daemon_timeout'
  | 'ui_unreachable'
  | 'not_found'
  | 'bad_request'
  | 'busy'
  | 'internal'
  | string;

/** Every failed call rejects with a LiveError; screens key off `code`. */
export class LiveError extends Error {
  readonly code: LiveErrorCode;
  readonly status: number;
  constructor(code: LiveErrorCode, status: number, message: string) {
    super(message);
    this.name = 'LiveError';
    this.code = code;
    this.status = status;
  }
  /** The daemon (not the UI server) is unavailable: show the disconnected state. */
  get disconnected(): boolean {
    return this.code === 'daemon_unavailable' || this.code === 'daemon_denied' || this.code === 'daemon_timeout' || this.code === 'ui_unreachable';
  }
}

export function isLiveError(e: unknown): e is LiveError {
  return e instanceof LiveError;
}

let token: string | null = null;

/** Whether this page holds a session token (memory only). */
export function hasToken(): boolean {
  return token !== null;
}

/** Forgets the token (sign-out or a 401). */
export function dropToken(): void {
  token = null;
}

function authHeaders(extra: Record<string, string> = {}): Record<string, string> {
  return token ? { ...extra, Authorization: `Bearer ${token}` } : extra;
}

export interface Fetched<T> {
  data: T;
  meta: Envelope<T>['meta'];
  fetchedAt: string;
}

async function errorOf(resp: Response, body: unknown): Promise<LiveError> {
  const err = (body as ApiErrorBody | null)?.error;
  if (resp.status === 401) dropToken();
  return new LiveError(err?.code ?? (resp.status === 401 ? 'unauthorized' : 'internal'), resp.status, err?.message ?? `HTTP ${resp.status}`);
}

export async function getJSON<T>(path: string, signal?: AbortSignal): Promise<Fetched<T>> {
  let resp: Response;
  try {
    resp = await fetch(path, { credentials: 'omit', cache: 'no-store', headers: authHeaders({ Accept: 'application/json' }), ...(signal ? { signal } : {}) });
  } catch (e) {
    if (e instanceof DOMException && e.name === 'AbortError') throw e;
    throw new LiveError('ui_unreachable', 0, 'The Aheadloop UI server is not reachable. Is `aheadloop ui` still running?');
  }
  const text = await resp.text();
  let body: unknown;
  try {
    body = text ? JSON.parse(text) : null;
  } catch {
    body = null;
  }
  if (!resp.ok) throw await errorOf(resp, body);
  const env = body as Envelope<T> | null;
  if (!env || env.api !== 'aheadloop.ui/v1') throw new LiveError('internal', resp.status, 'Unexpected response (not aheadloop.ui/v1)');
  return { data: env.data, meta: env.meta, fetchedAt: env.fetched_at };
}

/** Exchanges a one-time sign-in code for an in-memory session token. */
export async function signIn(code: string): Promise<void> {
  const resp = await fetch('/api/v1/auth', {
    method: 'POST',
    credentials: 'omit',
    cache: 'no-store',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ code }),
  });
  let body: unknown = null;
  try {
    body = await resp.json();
  } catch {
    /* keep the status */
  }
  const tok = (body as { token?: unknown } | null)?.token;
  if (resp.ok && typeof tok === 'string' && tok.length > 0) {
    token = tok;
    return;
  }
  const message = (body as ApiErrorBody | null)?.error?.message ?? `HTTP ${resp.status}`;
  throw new LiveError(resp.status === 401 ? 'invalid_code' : 'internal', resp.status, message);
}

/** Revokes the token on the server and forgets it. */
export async function signOut(): Promise<void> {
  const headers = authHeaders({ 'Content-Type': 'application/json' });
  dropToken();
  try {
    await fetch('/api/v1/auth/signout', { method: 'POST', credentials: 'omit', headers, body: '{}' });
  } catch {
    /* the token is gone from this page either way */
  }
}

/** Reads and removes a `#login=CODE` fragment from the address bar (before it is used). */
export function takeLoginCode(loc: Location = window.location, hist: History = window.history): string | null {
  const m = /^#login=([A-Za-z0-9_-]{16,128})$/.exec(loc.hash);
  if (!m) return null;
  hist.replaceState(null, '', loc.pathname + loc.search);
  return m[1] ?? null;
}

/* ---------- live event stream (Server-Sent Events over fetch) ---------- */

export interface StreamMessage {
  event: string;
  data: string;
  id?: string;
}

/**
 * Incremental parser for the text/event-stream format: feed it chunks, it
 * returns complete messages. Comments (heartbeats) are dropped.
 */
export class SSEParser {
  private buf = '';
  private event = '';
  private data: string[] = [];
  private id: string | undefined;

  push(chunk: string): StreamMessage[] {
    this.buf += chunk;
    const out: StreamMessage[] = [];
    let nl: number;
    while ((nl = this.buf.search(/\r\n|\r|\n/)) >= 0) {
      const line = this.buf.slice(0, nl);
      const sep = this.buf.startsWith('\r\n', nl) ? 2 : 1;
      this.buf = this.buf.slice(nl + sep);
      if (line === '') {
        if (this.data.length > 0 || this.event) {
          const m: StreamMessage = { event: this.event || 'message', data: this.data.join('\n') };
          if (this.id !== undefined) m.id = this.id;
          out.push(m);
        }
        this.event = '';
        this.data = [];
        this.id = undefined;
        continue;
      }
      if (line.startsWith(':')) continue;
      const i = line.indexOf(':');
      const field = i < 0 ? line : line.slice(0, i);
      let value = i < 0 ? '' : line.slice(i + 1);
      if (value.startsWith(' ')) value = value.slice(1);
      if (field === 'event') this.event = value;
      else if (field === 'data') this.data.push(value);
      else if (field === 'id') this.id = value;
    }
    return out;
  }
}

/**
 * Reads the live stream until it ends. Unlike EventSource, fetch can send
 * the Authorization header, so the token never goes into a URL or cookie.
 * Rejects with a LiveError (401: signed out) or when the connection fails;
 * resolves when the server closes the stream (reconnect with lastEventId).
 */
export async function readStream(opts: { lastEventId?: string; signal: AbortSignal; onOpen: () => void; onMessage: (m: StreamMessage) => void }): Promise<void> {
  const headers = authHeaders({ Accept: 'text/event-stream' });
  if (opts.lastEventId) headers['Last-Event-ID'] = opts.lastEventId;
  let resp: Response;
  try {
    resp = await fetch('/api/v1/stream', { credentials: 'omit', cache: 'no-store', headers, signal: opts.signal });
  } catch (e) {
    if (e instanceof DOMException && e.name === 'AbortError') throw e;
    throw new LiveError('ui_unreachable', 0, 'The Aheadloop UI server is not reachable.');
  }
  if (!resp.ok || !resp.body) {
    let body: unknown = null;
    try {
      body = await resp.json();
    } catch {
      /* not JSON */
    }
    throw await errorOf(resp, body);
  }
  opts.onOpen();
  const reader = resp.body.getReader();
  const dec = new TextDecoder();
  const parser = new SSEParser();
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    for (const m of parser.push(dec.decode(value, { stream: true }))) opts.onMessage(m);
  }
}
