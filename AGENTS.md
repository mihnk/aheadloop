# AGENTS.md: instructions for coding agents and contributors

Read this before changing the repository. It applies to automated agents and humans alike.
[CONTRIBUTING.md](CONTRIBUTING.md) covers prerequisites and the pull request process.

Aheadloop is verification infrastructure: it runs a project's approved checks on immutable
workspace snapshots and evaluates fail-closed gates. It is not a coding agent, a CI replacement,
a container runtime, an image builder, a registry, a deployment tool or an observability
platform. Reuse existing execution technology (Docker, BuildKit, Kubernetes) through standard
interfaces.

## Repository layout

| Path | Contents |
| --- | --- |
| `cmd/aheadloop/` | the single binary: CLI, daemon, server, worker, Kubernetes Pod helper |
| `internal/` | engine, policy, snapshot, cas, evidence, gate, scheduler, executors, server, worker, storage, webui, ... ([docs/architecture/ENGINE.md](docs/architecture/ENGINE.md)) |
| `test/e2e/` | end-to-end tests with the real binary and Docker (Kubernetes opt-in) |
| `test/repo/` | repository rule tests |
| `frontend/` | web console (React, TypeScript, Vite, Tailwind CSS, pnpm) |
| `website/` | product website aheadloop.mihnk.org (Astro, npm); independent of the console |
| `deploy/helm/aheadloop/` | Helm chart |
| `examples/` | example projects used by demos and tests |
| `scripts/` | demos, measurements, the kind cluster helpers |
| `docs/` | user guides; `docs/architecture/` design documents and ADRs |

The product is the Go module `github.com/mihnk/aheadloop`. Spell the product name Aheadloop in
prose; `aheadloop` is the command and package name.

## Build and test

```bash
make build                       # bin/aheadloop
make build-ui                    # with the embedded console (pnpm)
make vet                         # go vet + gofmt check
go test -race -short ./...       # no Docker
go test -count=1 -timeout 30m ./test/e2e/     # real Docker
make test                        # vet + everything, race-enabled
cd frontend && pnpm check        # typecheck, lint, unit tests, build
make test-ui-e2e                 # live console, real daemon and Docker, headless Chrome
scripts/k8s-kind-up.sh && AHEADLOOP_K8S_E2E=1 go test -count=1 -timeout 60m -run K8s ./test/e2e
make release-candidate           # release archives, checksums, SBOMs, chart (docs/releasing.md)
make release-image-candidate     # the two-platform OCI image layout (never pushed)
```

- Never report a test or check as passed unless you ran it and saw it pass. Say what you did not
  run.
- Never weaken a required check, a timeout or an isolation default to make a test pass.
- Scripts that use model quota (`scripts/ui-agent-demo.sh`, `scripts/demo-remote-agent.sh`,
  `scripts/demo-k8s-agent.sh`) run a real agent: run them only when asked.
- Demos and tests that approve policies do so for synthetic projects of throwaway servers or
  homes, never for this repository.
- Scripts and browser tests never write into `docs/`. Use `scripts/assets-guard.sh`
  (`shots_dir`, `evidence_dir`); output goes to a temporary directory by default.
- This repository verifies itself with the root `aheadloop.json`. Its Docker e2e, browser,
  Kubernetes and release tests are not run inside it (no Docker-in-Docker, no Docker socket
  mount): they run on the host or in GitHub Actions.
- When UI behaviour changes, check the affected screens in a browser in both themes if one is
  available, and say how.

## Engineering conventions

- **Standard library first.** `go.mod` has no `require` entries. Every new dependency needs a
  written justification: maintenance, transitive footprint, security, performance, license,
  replacement cost. Do not upgrade dependencies as a side effect; use the pinned package manager
  and lockfile (`pnpm install --frozen-lockfile`).
- **Independent implementation.** Do not copy, vendor, translate or paraphrase source code of
  other projects into this repository. Implement from behavioural requirements and public
  specifications. Keep legally required notices.
- **Do not hand-roll** cryptography (use `crypto/*`), protocols, container runtimes, compilers or
  test frameworks. Never hand-roll hashing of stored content or bypass the verified reads of
  `internal/cas`.
- **Address explicitly:** races, deadlocks and goroutine leaks; unbounded queues and
  backpressure; cancellation propagation; duplicate and out-of-order events; worker and partial
  failures; starvation; invalid evidence and incorrect gate acceptance.
- Prefer the smallest change. No speculative abstractions, empty packages or unrequested
  refactors. When a requirement is ambiguous, choose the conservative option (fail closed,
  withhold a number rather than guess) and document the assumption.
- Present tense in docs; distinguish measured, estimated and unavailable values. Never present
  simulated or demo data as real.

## Invariants code changes must keep

Weakening one of these needs an explicit, documented decision first
([docs/architecture/decisions/](docs/architecture/decisions/README.md)).

**Verification**

- Execution status and result validity are separate. Gates fail closed; a result from an obsolete
  snapshot never satisfies the current gate; gate state never implies that unverified code is
  safe. Session state and agent claims are never gate inputs.
- Any false gate acceptance (a passed gate the independent oracle rejects) is release-blocking.
  New gate, evidence, reuse or authorization logic needs fail-closed tests.
- New identity inputs need a schema version bump (`evidence.IdentitySchema`, executor profile
  versions such as `docker.Profile`).
- A workspace belongs to one project (`internal/engine/bindings.go`): the workspace's own
  `aheadloop.json` never selects another project's approved policy; moving it is an explicit
  approval that allows weakening.

**CI** ([docs/ci.md](docs/ci.md))

- A CI request is admitted only if the snapshot is exactly the claimed commit, recomputed by the
  verifier from stored content (`internal/gitsource`); the commit SHA alone is never trusted.
  Unverifiable checkouts fail closed, including committed paths the snapshot rules exclude
  (unless the approved policy accepts them with `ci.allow_excluded`).
- CI sessions need a `ci` credential, issued for exactly one project; a `ci` credential starts
  nothing else, never approves policies and is never widened by team membership. CI context (repository, run, pull request) is recorded as a claim, never as verified.
- `ci.fresh` checks accept only an execution owned by the CI request (no reuse, no sharing).
  `aheadloop ci verify` exits 0 only when the gate passed.

**Caching and reuse** ([docs/architecture/CACHE_ARCHITECTURE.md](docs/architecture/CACHE_ARCHITECTURE.md))

- Dependency caches, object-store hits, locality hints and the client digest index are never
  evidence.
- Only passed results of checks that opt in with `"reuse": "result"` and are eligible are reused,
  always re-validated. A check with network access, persistent caches or credentials is never
  reuse-eligible; the one exception is the fixed, verified Go module download
  (`"verify": "go-modules"`,
  [ADR-0009](docs/architecture/decisions/0009-verified-go-module-reuse.md)).
- A gate accepts another session's result only through a recorded, eligible reuse.
- A reused result is never presented as a new execution, never gets an execution (attempt)
  record, and no "time saved" is estimated.
- Every object-store writer goes through `Reserve`. Gates and completion boundaries read every
  file.

**Artifacts and builds**

- An artifact is never a verdict; only passed executions publish; consumers get verified,
  read-only copies; the gate recomputes a consumer's identity from sealed producer evidence.
- Builds use the existing Docker/BuildKit builder through the daemon or worker only: no Docker
  socket mount, no forwarded credentials, no registry push; builds are never result-reused.

**Distributed operation** ([docs/architecture/DISTRIBUTED_ARCHITECTURE.md](docs/architecture/DISTRIBUTED_ARCHITECTURE.md))

- One binary, one engine. The server runs `internal/engine` with a remote `Runner`; never add a
  second verification engine or a separate service. Standalone is the default; remote mode never
  falls back to local execution.
- Every server endpoint is authenticated (mTLS, `internal/pki` registry) and authorized by role
  and project. No unauthenticated endpoints; no client endpoints that create results or declare
  gates.
- Worker results need the fence (assignment id, generation, instance) and server-side validation
  (`validateResult`). Only `"retry": "lost"` checks that satisfy the retry rules are reassigned.
- Knowing a digest is never access; project ownership and assignment scope decide.
- Identities bind to an explicit environment class per request, never to worker registration order.
- Verified input trees are read-only, never hardlinked into executions, and re-hashed before reuse.
- Persistence goes through the write-ahead journal: acknowledge nothing before its transaction is
  durable; nothing derived from a loop step leaves the engine before the step is durable; a failed
  commit fail-stops. Never fsync under the pool lock or on the engine loop.
- Organization state, memberships, quotas and pools are server-owned; never authorize or account
  by a client label. Every organization change is committed with its audit record. Quotas are
  enforced on the engine loop (no check-then-act); pools never fall back silently. Storage quotas
  count logical ownership; deduplication never bypasses them.

**Kubernetes executor** ([docs/architecture/KUBERNETES_EXECUTOR.md](docs/architecture/KUBERNETES_EXECUTOR.md))

- A worker backend, never a second engine. Only the kubelet's terminated state of the check
  container, read from the Kubernetes API, decides passed or failed; never a file or message the
  check wrote. A replacement Pod is never accepted.
- Execution Pods: non-root, all capabilities dropped, no privilege escalation, seccomp
  RuntimeDefault, no service-account token, no host namespaces or paths; the Pod Secret only in
  trusted containers; generated specs pass `validate`. The BuildKit exceptions apply only to its
  container in the build namespace. Do not weaken either set; record the problem instead.
- The executor's RBAC stays namespaced (jobs; pods read; pods/log; secrets create/delete only).
  Never grant Secret reads or cluster-wide permissions; the server gets no Kubernetes API access.
- `internal/kube` stays a narrow client. Adding client-go needs a justified decision.
- One server replica, single writer.

**Browser console** ([docs/architecture/WEB_ADAPTER.md](docs/architecture/WEB_ADAPTER.md))

- The browser API (`internal/webui`) is read-only and allowlisted. Never add browser endpoints
  that approve policies, start or cancel verification, administer the daemon or server, or proxy
  arbitrary paths.
- The browser credential is an in-memory bearer token: never a cookie, never stored, never in a
  URL or log.
- The live console reads the real API; demo screens run only in demo mode (`pnpm dev:demo`),
  always labelled. Never add a silent mock fallback.
- Frontend dependency direction: demo screens
  `features -> components -> hooks -> services (interfaces) -> logic -> domain`, only
  `services/mock` imports `mocks/`; live screens `live/pages -> live/components -> live/useLive ->
  live/client`, pure logic in `live/logic.ts` with unit tests, never importing `mocks/` or
  `services/mock`. `frontend/src/domain` and `frontend/src/services/types.ts` are provisional
  frontend models, not the backend API.

## Agents working in this repository

- **Never approve policies.** Do not run `aheadloop policy approve`; approval is the developer's
  decision.
- Aheadloop is developed with Aheadloop: a separately installed, pinned stable binary verifies
  this repository with the root `aheadloop.json` (fast checks on every change, `test-race` after
  them, the completion gate before a task is reported done). Candidate binaries built from this
  tree never replace the stable one automatically; promotion follows independent verification.
- The repository's agent hooks (`aheadloop integration install claude-code`, project-local) are
  installed by the developer. Agents never install, change or remove them, and never edit global
  agent configuration (`~/.claude`, `~/.codex`) or Codex trust state.
- Never place administrator credentials in agent workspaces.
- Do not commit, push, create remote repositories or publish anything unless explicitly asked for
  that specific action: that includes Git tags, image pushes (`release-image.sh --push`), release
  drafts and starting the release workflow with `publish`. Do not choose or change the software
  license.
- Preserve unrelated files. If something outside the task is broken, report it instead of fixing
  it silently.
- Claims about real agent integrations need a real agent run. Label fixture-driven hook tests
  (`test/e2e/integrations_test.go`) as fixtures, not provider verification.
