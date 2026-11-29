# website

Source for [aheadloop.mihnk.org](https://aheadloop.mihnk.org), the Aheadloop
product page. A static [Astro](https://astro.build) site in English (`/`) and
Turkish (`/tr/`). Fonts (Inter, JetBrains Mono) are bundled, so the page makes
no third-party requests.

This is the public product page, not the web console. The console that
`aheadloop ui` serves is built from `../frontend/` and embedded in the binary.
The two are independent: they share the mark and the colour tokens, no code.

## Copy rules

- Every claim matches the product as its public documentation describes it
  today: `../README.md`, `../docs/*.md`, `../docs/architecture/`,
  `../SECURITY.md`, `../internal/config/config.go` (the `aheadloop.json`
  fields) and the usage text in `../cmd/aheadloop/main.go` (the CLI).
- Every claim can be checked in the public repository. Evidence names the test,
  script or document that backs it (paths as plain text). No number whose
  evidence is not in the repository: no private benchmarks or measurements.
- No milestone identifiers, internal strategy, competitor names or comparisons,
  and no references to paths that are not public.
- Capabilities and limits follow the docs. "Not yet" lists only what the docs
  say is unsupported; limits from `docs/security.md`, `docs/ci.md` and
  `docs/kubernetes.md` are not softened. Statements about where code runs say
  which mode they apply to (standalone or distributed).
- Agent versions appear only as `docs/agent-integrations.md` states them.
- The licence is Apache-2.0 (`../LICENSE`). The site calls the product an early
  alpha. Download and install links point only at the published release and the
  public repository.
- Product, agent and tool names and CLI text are not translated. `tr.ts` is an
  accurate, natural translation of the final English copy.

## Pages

| Path (EN · TR under `/tr/`) | Purpose                                                                                              |
| --------------------------- | ---------------------------------------------------------------------------------------------------- |
| `/`                         | The difference from classic CI: two loops (Fig. 1), a comparison table, principles, evidence, agents |
| `/product/`                 | How it works: one session (Fig. 2), architecture (Fig. 3), the four parts, gate states, feedback     |
| `/agents/`                  | Claude Code, Codex and CLI agents; hook lifecycle (Fig. 4); safeguards; install guarantees           |
| `/evidence/`                | Correctness tests, real agent sessions, what is not measured yet; each with its source               |
| `/start/`                   | Requirements, five commands, `aheadloop.json` and CLI reference                                      |
| `/roadmap/`                 | Works today, not yet, limits                                                                         |

Views live in `src/views/`; `src/pages/` only routes. All copy is in
`src/i18n/en.ts`; `tr.ts` is typed against it, so a missing translation fails the
typecheck.

## Design

An engineering journal rather than a landing page: paper and ink (dark follows
the system), hairlines instead of boxes, numbered figures. Every figure and
evidence block carries a provenance tag (illustrative, tested, or observed with
real agents) and names its source in the repository. Colour is used only for
meaning: teal for the agent working, amber for waiting, green/red for
passed/failed.

Motion is limited to Fig. 1 (dots travelling the two loops) and Fig. 2 (a
playhead highlighting the current step). Both are decorative: everything is
readable without them, and they are off with `prefers-reduced-motion`.

## development

Requires Node.js 22.23.4 or newer (Astro’s minimum; `.nvmrc`).

```sh
npm install
npm run dev
```

| Script                 | Description                                              |
| ---------------------- | -------------------------------------------------------- |
| `npm run dev`          | Start the development server                             |
| `npm run build`        | Build the site into `dist/`                              |
| `npm run preview`      | Serve the built output                                   |
| `npm run typecheck`    | Typecheck with `astro check`                             |
| `npm run format`       | Format with Prettier                                     |
| `npm run format:check` | Check formatting (used in CI)                            |
| `npm run check:links`  | Check internal links and assets in `dist/` (build first) |

## deployment

Not deployed yet. When approved, Cloudflare Workers Builds deploys `dist/` as
static assets (`wrangler.jsonc`, no Worker code), the same way as the other
mihnk.org product sites.

| Setting         | Value                          |
| --------------- | ------------------------------ |
| Path            | `/website`                     |
| Build command   | `npm ci && npm run build`      |
| Deploy command  | `npx wrangler deploy`          |
| Preview command | `npx wrangler versions upload` |
| `NODE_VERSION`  | `22`                           |
| Custom domain   | `aheadloop.mihnk.org`          |

## at publication

When the repository becomes public, update the source-availability strings in
`src/i18n/en.ts` and `src/i18n/tr.ts`: `footer.note`, `start.lead` and the last
item of `roadmap.limits` (and `roadmap.not` / `roadmap.lead` once there is a
release). Links to the repository may then be added.
