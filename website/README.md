# website

Source for [aheadloop.mihnk.org](https://aheadloop.mihnk.org), the Aheadloop
product page. A static [Astro](https://astro.build) site in English (`/`) and
Turkish (`/tr/`). Fonts (League Spartan, Inter, JetBrains Mono) are bundled, so
the page makes no third-party requests.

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

| Path (EN · TR under `/tr/`) | Purpose                                                                                                 |
| --------------------------- | ------------------------------------------------------------------------------------------------------- |
| `/`                         | Landing: the real recording (Fig. 1), the problem, how it works (Fig. 2), modes (Fig. 3), start, limits |
| `/product/`                 | How it works: one session, the four architecture panels, the four parts, gate states, feedback          |
| `/agents/`                  | Claude Code, Codex and CLI agents; hook lifecycle (Fig. 4); safeguards; install guarantees              |
| `/evidence/`                | Correctness tests, real agent sessions, what is not measured yet; each with its source                  |
| `/start/`                   | Requirements, five commands, `aheadloop.json` and CLI reference                                         |
| `/roadmap/`                 | Works today, not yet, limits                                                                            |

Views live in `src/views/`; `src/pages/` only routes. All copy is in
`src/i18n/en.ts`; `tr.ts` is typed against it, so a missing translation fails the
typecheck.

## Design

The approved final design (mihnk identity): League Spartan for headings, Inter
for body text, JetBrains Mono for technical text; navy accent, a small yellow
marker. Light is the default; the header button switches to dark and the choice
is kept in `localStorage` (applied before first paint, no flash). Tokens are at
the top of `src/styles/global.css`; the landing page, header, footer and
architecture panels are in `src/styles/landing.css` (classes prefixed `l-`).
Status colours appear only next to real product states.

Product visuals come only from the real recording (`public/media/`: the video,
its WebVTT captions, poster and four crops). Diagrams that are not captures are
labelled illustrative. Every figure and evidence block names its source in the
repository. The other figure with motion, the session story on `/product/`, is
decorative and off with `prefers-reduced-motion`.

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

`.github/workflows/website.yml` deploys the site: on every push to `main` that
touches `website/` (or a manual run on `main`), the build job checks and builds
`dist/`, and the deploy job uploads exactly that `dist/` with `npx wrangler
deploy` to the Cloudflare Worker `aheadloop` (static assets, no Worker code;
`wrangler.jsonc`). Pull requests are checked, never deployed. Until the secret exists the deploy
job only warns that nothing was deployed.

| Setting                          | Value                                          |
| -------------------------------- | ---------------------------------------------- |
| Secret `CLOUDFLARE_API_TOKEN`    | API token with Account → Workers Scripts: Edit |
| Variable `CLOUDFLARE_ACCOUNT_ID` | the Cloudflare account id                      |
| GitHub environment               | `website`                                      |
| Custom domain                    | `aheadloop.mihnk.org` (Cloudflare dashboard)   |
| workers.dev and preview URLs     | off (`wrangler.jsonc`)                         |

To deploy by hand, run `npm ci && npm run build && npx wrangler deploy` in
`website/` after `npx wrangler login`.

## at publication

When the repository becomes public, update the source-availability strings in
`src/i18n/en.ts` and `src/i18n/tr.ts`: `footer.note`, `start.lead` and the last
item of `roadmap.limits` (and `roadmap.not` / `roadmap.lead` once there is a
release). Links to the repository may then be added.
