# Example: Go monorepo (incremental verification)

A small multi-component Go module used by the incremental-verification
demonstration (`scripts/demo-incremental.sh`):

| Path | Component | Used by |
| --- | --- | --- |
| `libs/money` | shared library | `services/billing` |
| `services/billing` | service | — |
| `services/catalog` | independent service | — |

`aheadloop.json` (version 2) declares, per test check, the inputs it may
read. Each check runs in a workspace that contains only those files, so it
cannot depend on anything undeclared; its identity covers exactly them. The
whole-module `vet` check uses the whole snapshot. All checks opt into
completed-result reuse; the Go build cache is execution-scoped (it starts
empty for every execution), so no mutable state is carried between runs.
See [docs/caching.md](../../docs/caching.md).
