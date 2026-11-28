# Example: TypeScript artifact pipeline

Locked dependency preparation, type checking, unit tests and a production build, verified as an
artifact pipeline by `scripts/demo-ts-artifacts.sh`:

| Check | Network | Consumes | Publishes |
| --- | --- | --- | --- |
| `deps` (`npm ci` from `package-lock.json`, integrity-checked by npm) | bridge | — | `node_modules` |
| `typecheck` (`tsc --noEmit`) | none | `deps.node_modules` read-only at `node_modules/` | — |
| `test` (compiled with `tsc`, run with `node --test`) | none | `deps.node_modules` | — |
| `build` (`tsc -p tsconfig.build.json`) | none | `deps.node_modules` | `dist` |
| `smoke` (`node dist/main.js`) | none | `build.dist` at `/artifacts/dist` | — |

`deps` uses the network and executes on every request; the other checks opt into result reuse and
are reused when the prepared `node_modules` artifact is byte-identical. See
[docs/artifacts.md](../../docs/artifacts.md).
