# Example: Go artifact pipeline

A Go service with a real third-party dependency (`github.com/google/uuid`), verified as an
artifact pipeline by `scripts/demo-go-artifacts.sh`:

| Check | Kind | Network | Consumes | Publishes |
| --- | --- | --- | --- | --- |
| `deps` | dependency preparation (`go mod download`, verified against `go.sum`) | bridge | — | `modules`: the module cache |
| `build` | command | none | `deps.modules` read-only at `/gomod` | `svc`: the static binary |
| `test`, `vet` | command | none | `deps.modules` | — |
| `smoke` | command, in a plain Alpine image | none | `build.svc` at `/artifacts/svc` | — |

Every check except `deps` opts into result reuse. `deps` uses the network, so it is not
reuse-eligible and executes on every request. Downstream checks run without network access and
depend on the module set by content: if `deps` downloads identical modules, nothing downstream is
invalidated and their stored results are reused. See [docs/artifacts.md](../../docs/artifacts.md).
