# Aheadloop web console

The read-only web console of Aheadloop (React, TypeScript, Vite, Tailwind CSS,
shadcn/ui primitives, React Router, Recharts). The product build is embedded
into the `aheadloop` binary and served by `aheadloop ui` on 127.0.0.1; it reads
the local daemon or, in remote mode, the central server through the browser
API described in [../docs/architecture/](../docs/architecture/).

| Mode | How | Data |
| --- | --- | --- |
| Live | `make build-ui` at the repository root, then `aheadloop ui` | the daemon or server, live |
| Live, hot reload | `aheadloop ui --dev-origin http://localhost:5173` and `pnpm dev` here | the daemon or server, live |
| Demo | `pnpm dev:demo` | synthetic data, always labelled DEMO |

Requirements: Node 22 (`.nvmrc`) and pnpm (`corepack enable`; the version is
pinned in `package.json`).

```bash
pnpm install --frozen-lockfile
pnpm check        # typecheck, lint, unit tests, production build
```

Browser end-to-end tests against a real daemon and Docker: `make test-ui-e2e`
at the repository root (headless system Chrome). They write screenshots to a
temporary directory, never into `docs/`.

## Layout

```
src/
  live/        live screens: pages → components → useLive → client; pure logic in logic.ts (+ tests)
  domain/      types of the demo screens (provisional frontend models, not a backend contract)
  logic/       pure functions of the demo screens (+ tests)
  services/    service interfaces and the in-memory demo adapter (only services/mock imports mocks/)
  mocks/       synthetic demo dataset
  app/         providers, router, data mode
  hooks/       shared hooks
  components/  ui/ (shadcn/ui primitives), layout/, data/, status/, timeline/
  features/    demo screens
```

Dependencies point one way: `features → components → hooks → services
(interfaces) → logic → domain` for the demo screens, and `live/pages →
live/components → live/useLive → live/client` for the live ones. Live code
never imports `mocks/` or `services/mock`, and there is no fallback from live
data to demo data.

Rules the screens keep:

- Execution status and result validity are shown separately; a result from an
  older snapshot never counts toward the gate.
- Reused results are labelled with the execution that produced them, never as
  new executions; no time saved is estimated.
- Measured, estimated and unavailable values are distinguishable.
- Values reported by a CI system (repository, run, pull request) are labelled
  as reported; only the server-verified commit binding is shown as verified.

## Design

Inter and JetBrains Mono are bundled with Fontsource. Tokens are in
`src/styles/globals.css` and mapped onto shadcn/ui semantic tokens; light and
dark themes follow the system preference unless chosen. The shadcn/ui
components in `src/components/ui` were authored from the "new-york" sources and
restyled to the tokens; `components.json` is included.
