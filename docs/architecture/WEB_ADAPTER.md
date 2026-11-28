# Web adapter and console

`aheadloop ui` serves the web console and a narrow, read-only browser API (`internal/webui`,
frontend in `frontend/src/live`). It is a separate process from the daemon, so the console can
report that the daemon is not running instead of disappearing with it.

```
browser --HTTP (127.0.0.1:7420)--> aheadloop ui --HTTP over Unix socket (0600)--> daemon
          bearer token, Host/Origin     internal/webui                            (or, in remote
          read-only allowlist           static UI (go:embed)                       mode, the server
          SSE /api/v1/stream            event poller (cursor)                      over mTLS)
```

## Build and runtime

| | |
| --- | --- |
| Build | `make build-ui`: `pnpm install --frozen-lockfile && pnpm build` in `frontend/`, copy `frontend/dist` to `internal/webui/dist`, `go build`. Assets are embedded with `go:embed`; no Node.js at runtime. |
| Without a built UI | `aheadloop ui` exits with "built without the web UI" (exit 2) |
| Development | `aheadloop ui --assets frontend/dist` serves a local build. Hot reload: `aheadloop ui --dev-origin http://localhost:5173` and `pnpm dev` in `frontend/` (Vite proxies `/api`). |
| Demo data | `pnpm dev:demo` / `pnpm build:demo` (`VITE_DATA_MODE=demo`) show synthetic data, always labelled as demo. The product build contains no demo code. Never add a silent mock fallback to the live path. |
| One UI per home | `run/ui.lock`; a second `aheadloop ui` asks the running one for a new sign-in link through `run/ui.sock` (0600) |

## Security model

Binding to loopback is not treated as sufficient: every web page the user visits and every local
process can send requests to 127.0.0.1.

| Threat | Control |
| --- | --- |
| Remote access | listens on `127.0.0.1` only |
| DNS rebinding | `Host` must be `127.0.0.1:PORT`, `localhost:PORT` or `[::1]:PORT`; otherwise 421 before any processing |
| Cross-origin reads and CSRF | `Sec-Fetch-Site` must be `same-origin` or `none` when present; `Origin`, when present, must be the UI's own; no CORS headers; the only POSTs (sign-in, sign-out) require `Origin` and `Content-Type: application/json` |
| Other services on 127.0.0.1 | cookies are not isolated by port, so the console uses **no cookie**: the session token lives in page memory only and is sent as `Authorization: Bearer`; other ports never receive it |
| Unauthenticated local processes | a bearer token is required for `/api/*` except sign-in, valid only for the Host it was issued for; cookies and query parameters are never consulted; credential-like query parameters are rejected |
| Credential leakage | sign-in uses a one-time code in the URL fragment (never sent to servers), removed from the address bar before it is posted. Codes: 256-bit, single use, 2-minute expiry, at most 16 outstanding. Tokens: 256-bit, 12 h, at most 32, stored server-side as SHA-256 hashes, client-side in memory only (no cookie, no localStorage). Sign-out revokes. Failed sign-ins are throttled (20 per minute). Nothing credential-like is logged. |
| Script injection | CSP `script-src 'self'`, `frame-ancestors 'none'`, `object-src 'none'`, `base-uri 'none'`, `form-action 'none'`; `X-Frame-Options: DENY`; `nosniff`; `Referrer-Policy: no-referrer`; COOP/CORP same-origin; engine strings rendered as text |
| Untrusted check output | stripped of control sequences and redacted before it leaves the adapter; logs bounded to the last 64 KiB; lists never carry output |
| Abuse of the daemon through the browser | explicit allowlist of read endpoints; no generic proxy; ids and query values validated; GET/HEAD only. No policy approval, verification, cancellation, session control, daemon administration, file or command access. |
| Resource exhaustion | 16 concurrent API requests, 10 s upstream timeout, 8 MiB responses, pages of at most 200, at most 500 events per call; SSE at most 8 streams with a 256-message buffer, 10-minute lifetime, 15 s heartbeat |
| Viewing causes work | gate evaluations from the UI are `quiet` and cached 2 s; the UI never submits verification. The session view's gate is a stat-validated observation labelled `observed`, never authoritative. |

**Trust boundary.** The browser API protects against other origins and other users, not against
code running as the same OS user, which can read the daemon socket or mint a sign-in link through
`run/ui.sock` directly.

**Rules for changes.** Never add browser endpoints that approve policies, start or cancel
verification, administer the daemon or server, or proxy arbitrary daemon paths. Do not
reintroduce cookies or persist the token.

Tests: `internal/webui/webui_test.go` (foreign Host, cross-site and other-port requests, foreign
and `null` Origin, forged cookies, methods, allowlist and traversal, codes and expiry, throttling,
no credentials in logs, headers, redaction, bounded streams, slow clients, host binding,
sign-out); browser end to end: `make test-ui-e2e`.

## Browser API `aheadloop.ui/v1`

Success: `{"api":"aheadloop.ui/v1","fetched_at":...,"data":...,"meta":...}`. Error:
`{"error":{"code","message"}}` with codes `unauthorized`, `cross_origin`, `invalid_host`,
`method_not_allowed`, `bad_request`, `not_found`, `daemon_unavailable`, `daemon_denied`,
`daemon_timeout`, `daemon_error`, `server_unavailable`, `busy`, `too_large`, `throttled`,
`invalid_code`. Header `Aheadloop-UI-API: 1`. Field names inside `data` are the local API's
([LOCAL_API](LOCAL_API.md)).

| Endpoint | Data |
| --- | --- |
| `POST /api/v1/auth` `{"code"}`, `POST /api/v1/auth/signout` | token exchange; revocation |
| `GET /api/v1/system` | UI, daemon and Docker state, host, binary; in remote mode the server connection and identity |
| `GET /api/v1/projects`, `/projects/{id}` | project summaries; approved revision, checks, history, pending workspace diff |
| `GET /api/v1/sessions`, `/sessions/{id}` | session items; detail with requests, observed gate and events |
| `GET /api/v1/requests`, `/requests/{id}`, `/requests/{id}/log?check=` | requests without output; detail with sanitized tails and the request gate; last 64 KiB of a log |
| `GET /api/v1/scheduler` | capacity, queue, running, waits, recorded decisions |
| `GET /api/v1/analytics?project&team` | measured analytics, scoped by the server in remote mode |
| `GET /api/v1/org`, `/org/identities`, `/org/quotas`, `/audit` | organization views filtered by the server (remote mode only) |
| `GET /api/v1/events?after&limit&session&request&type` | events with `meta.next`, `meta.gap` |
| `GET /api/v1/integrations` | installed integrations per known workspace, detected CLIs |
| `GET /api/v1/cache`, `/artifacts`, `/artifacts/{id}` | cache storage and result entries; artifact records and detail (read-only) |
| `GET /api/v1/workers`, `/assignments` | registered workers (including Kubernetes executor state, no credentials) and assignments; `[]` in standalone mode |
| `GET /api/v1/stream` | Server-Sent Events |

In remote mode the adapter's upstream is the authenticated remote client. The browser still talks
only to the loopback adapter, which never exposes the server and holds no credential the browser
can read. The server's authorization applies to every read.

## Live updates

Server-Sent Events, read with `fetch` (so the request can carry the bearer token) and a small
parser; the client reconnects with backoff (1-5 s) and sends `Last-Event-ID`.

- One poller per UI process reads `GET /v1/events?after=<cursor>` every 750 ms, starting at the
  newest event, and fans events out.
- Messages: `hello`, `aheadloop` (one engine event, `id:` = sequence number), `daemon` (`up`,
  `down`, `unreachable`), `reset` (refetch: events were evicted or the daemon came back).
- The server keeps a ring of the last 1,000 events; a reconnect receives exactly the missed events,
  or a `reset`. Sequence numbers are never sent twice on one stream; the client merges by sequence
  number.
- Events trigger a throttled refetch of the visible views. Data that failed to refresh is marked
  stale with its fetch time.

## Frontend structure

```
frontend/src/live/
  contract.ts      types of aheadloop.ui/v1
  client.ts        fetch wrapper, errors, sign-in
  LiveProvider.tsx sign-in bootstrap, SSE connection
  useLive.ts       resource hook: loading, ready, error, stale
  logic.ts         pure presentation logic (unit-tested)
  components.tsx   shell, banners, state views
  pages/*.tsx      Overview, Sessions, Session detail, Verifications, Execution, Analytics,
                   Integrations, Policies, Workers, Organization, Audit, Settings
```

Dependency direction: `live/pages -> live/components -> live/useLive -> live/client`, with pure
logic in `live/logic.ts`. Live screens never import `mocks/` or `services/mock`. The demo screens
(`features -> components -> hooks -> services (interfaces) -> logic -> domain`) use synthetic data;
only `services/mock` imports `mocks/`. `frontend/src/domain` and `frontend/src/services/types.ts` are
provisional frontend models and do not define the backend API.
