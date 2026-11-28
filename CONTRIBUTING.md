# Contributing to Aheadloop

Thank you for considering a contribution. Read [AGENTS.md](AGENTS.md) as well: it lists the
repository rules and the invariants changes must keep, for humans and coding agents alike.

Aheadloop is licensed under the [Apache License 2.0](LICENSE). Unless you state otherwise, a
contribution you submit is licensed under the same terms (section 5 of the license).

## Prerequisites

| Tool | Needed for |
| --- | --- |
| Go 1.27 or later | building and all Go tests |
| Docker Engine or Docker Desktop | executing checks, the e2e tests, the demos |
| git | snapshots in git work trees; CI verification tests |
| Node.js 22 and pnpm (via `corepack enable`; version pinned in `frontend/package.json`) | the web console |
| headless Chrome | `make test-ui-e2e` |
| kind, kubectl, helm | Kubernetes tests |

## Build

```bash
make build        # bin/aheadloop
make build-ui     # with the web console embedded (runs pnpm install --frozen-lockfile and pnpm build)
```

## Format and test

```bash
gofmt -w cmd internal test       # formatting
make vet                         # go vet ./... and a gofmt check
go test -race -short ./...       # unit, property and race tests; no Docker
go test -count=1 -timeout 30m ./test/e2e/     # end-to-end tests against the local Docker engine
make test                        # vet and the full race-enabled suite, including e2e
```

Console:

```bash
cd frontend
pnpm install --frozen-lockfile
pnpm check                       # typecheck, lint, unit tests, build
pnpm dev:demo                    # development with labelled demo data
cd .. && make test-ui-e2e        # live console against a real daemon and Docker, headless Chrome
```

Website (`website/`, Node.js 22, npm; see [website/README.md](website/README.md)):

```bash
cd website
npm ci
npm run format:check && npm run typecheck && npm run build && npm run check:links
```

Kubernetes (a disposable local kind cluster):

```bash
scripts/k8s-kind-up.sh
AHEADLOOP_K8S_E2E=1 go test -count=1 -timeout 60m -run K8s ./test/e2e
scripts/k8s-kind-down.sh
```

Which tests a change needs:

- Engine, executor, cache or gate changes: the short suite and the Docker e2e tests.
- Cache or identity changes: tests in `internal/engine/cache_test.go` that compare reuse and
  incremental cases with the fresh-execution oracle, plus real-Docker coverage in
  `test/e2e/reuse_test.go`.
- New gate, evidence, reuse or authorization logic: fail-closed tests (stale, duplicate,
  unauthorized, cross-project).
- Console changes: `pnpm check`, unit tests for logic in `frontend/src/live/logic.ts`, and a
  browser check of the affected screens in both themes.
- Kubernetes executor or chart changes: the Kubernetes tests above.
- Website changes: the website checks above. Every statement on the site must be checkable in
  this repository (see website/README.md).

Use the pinned package manager and the existing lockfile; do not upgrade dependencies as a side
effect of another change. New Go dependencies need a written justification (see AGENTS.md).

## Reporting bugs

Open an issue using the bug report template (`.github/ISSUE_TEMPLATE/`). Include the
`aheadloop version`, the mode (standalone, remote server or Kubernetes), the OS and Docker or
Kubernetes version, the commands you ran, the relevant part of `aheadloop.json` and the output.
Do not include credentials, private keys or client bundles.

Feature proposals use the feature request template: describe the problem first.

## Pull requests

- One concern per pull request. Describe what changed and why.
- Report the commands you ran and their actual results (the pull request template has a
  checklist). Do not describe checks you did not run as passing.
- Describe compatibility effects: changes to verification identity, stored state, protocols or
  the configuration format, and how they are migrated.
- Update the affected documentation in the same pull request. State current behaviour; keep
  measured, estimated and unavailable values distinct.

## Security issues

Do not open a public issue for a vulnerability. Follow [SECURITY.md](SECURITY.md).
