# Aheadloop

**Continuous verification for coding agents.** Verify code while agents work, coordinate
execution across shared infrastructure, and carry trusted verification evidence into CI.

Status: early alpha · [`0.1.0-alpha.2`](https://github.com/mihnk/aheadloop/releases/tag/v0.1.0-alpha.2) · Apache-2.0 · macOS and Linux.
Expect incompatible changes between alpha releases ([docs/releasing.md](docs/releasing.md#alpha-stability)).

![Claude Code edits a Go service; Aheadloop reports a failing check to the agent, the agent fixes it, and the gate passes.](docs/images/aheadloop-demo.gif)

Real recording of the published alpha with Claude Code (controlled demo: one bug planted in
`libs/money`). [Watch the full 64 s video with captions](https://aheadloop.mihnk.org/#top).

Aheadloop is self-hosted verification infrastructure for developers and coding agents. It runs a
project's builds, tests and other checks against immutable snapshots of a workspace while the
agent keeps working, and answers one question precisely: did this exact code pass the project's
approved checks?

It is for developers who let coding agents such as Claude Code or Codex change a real codebase
and want the agent's "done" to mean that the project's own checks passed for exactly that code.
It helps most when those checks take long enough that running them by hand after each agent turn
is a chore, or when several agent sessions work at once. If your checks finish in seconds and you
review every change as the agent makes it, you probably do not need it.

## Use it

| You are | Mode | Start here |
| --- | --- | --- |
| A developer with Claude Code or Codex | Standalone daemon, local Docker | [Quick start](#quick-start-standalone) |
| A team sharing verification | Central server, remote workers, mutual TLS | [docs/distributed-deployment.md](docs/distributed-deployment.md) |
| A platform team | Helm chart, Kubernetes Jobs, `aheadloop ci verify` | [docs/kubernetes.md](docs/kubernetes.md) · [docs/ci.md](docs/ci.md) |

## The problem

Coding agents often wait on verification: builds, tests, linters, scans.
Running checks earlier and in parallel helps only if the results stay trustworthy. A pass must
apply to exactly the code that was verified, under the policy the developer approved, in a known
environment. A result for an earlier edit, a cached shortcut that skipped verification, or a
check an agent quietly weakened must never make unverified code look verified.

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/architecture-dark.png">
  <img alt="Aheadloop modes: standalone daemon with local Docker, and a central server with remote workers" src="docs/images/architecture-light.png">
</picture>

- **Sessions.** Each agent or developer works in a session bound to a workspace. Agent
  integrations create sessions automatically.
- **Snapshots.** Verification runs on an immutable, content-addressed snapshot of the workspace,
  including uncommitted and untracked files (respecting `.gitignore` and built-in secret
  exclusions). Later edits cannot affect a running check.
- **Approved policy.** Checks are defined in `aheadloop.json`, but Aheadloop runs the project's
  approved revision of that file. Workspace edits, including an agent's, have no effect until a
  developer approves them; weakening changes are flagged.
- **Verification identity.** Every check execution has an identity covering the project, policy
  revision, resolved check definition, source content (the whole snapshot or declared inputs),
  upstream checks, consumed artifacts and the execution environment (executor profile, image
  digest, platform, runtime).
- **Gates.** A gate evaluates the required checks for one snapshot and returns `passed`,
  `failed`, `pending` or `unknown`. It fails closed: missing, stale, invalid or inapplicable
  evidence never passes.
- **Reuse.** Identical in-flight executions are shared between requests. A completed passed
  result is reused only for checks that opt in and are eligible (no network, no persistent
  caches, no credentials; the one network exception is the fixed, `go.sum`-verified Go module
  download), only for an identical identity, and always recorded as a reuse with its origin.
  Dependency caches accelerate tools but are never evidence.
- **Executors.** Checks run in hardened Docker containers locally, on remote Docker workers of a
  central server, or as Kubernetes Jobs.

![The console: a CI request with a server-verified commit, reused and fresh checks](docs/images/console-ci-request.png)

## Capabilities

- Local daemon with agent-aware fair scheduling, in-flight deduplication, supersession of
  outdated requests and cancellation that never stops work another request still needs.
- Agent integrations for Claude Code and Codex (hooks: background verification after edits,
  early failure feedback, a completion boundary that blocks finishing on a failed gate) and
  instructions for any other CLI agent.
- Machine-readable agent feedback (`aheadloop.feedback/v1`) with untrusted output redacted and
  bounded.
- Completed-result reuse, incremental verification with enforced declared inputs, bounded
  dependency caches.
- Artifacts: checks publish declared outputs as immutable, content-identified artifacts that
  other checks consume read-only; network-enabled dependency preparation as a separate phase;
  container image builds through Docker BuildKit.
- A read-only local web console (`aheadloop ui`).
- Distributed mode: one central server, remote workers, mutual TLS with a private CA, role and
  project authorization, fenced assignments, organizations, teams, quotas, worker pools and
  audit history.
- Kubernetes: a Helm chart for the server and a Kubernetes executor that runs checks as
  restricted Jobs, with optional rootless BuildKit builds and Prometheus metrics.
- CI: `aheadloop ci verify` verifies a checked-out Git commit under the project's CI gate and
  reuses development results only where that is provably safe.

## Install a release

Download the archive for your platform (`linux_amd64`, `linux_arm64`, `darwin_arm64`,
`darwin_amd64`) and `SHA256SUMS` from the [release page](https://github.com/mihnk/aheadloop/releases/tag/v0.1.0-alpha.2), check it, and follow the
`INSTALL.md` inside. No root privileges are needed.

```bash
shasum -a 256 --check --ignore-missing SHA256SUMS     # Linux: sha256sum --check --ignore-missing SHA256SUMS
tar -xzf aheadloop_0.1.0-alpha.2_darwin_arm64.tar.gz
install -m 0755 aheadloop_0.1.0-alpha.2_darwin_arm64/aheadloop ~/.local/bin/aheadloop
aheadloop version
```

The archives, the Helm chart and the container image carry GitHub build provenance
(`gh attestation verify <file> -R mihnk/aheadloop`). The image
`ghcr.io/mihnk/aheadloop:0.1.0-alpha.2` (`@sha256:fd9f082a4d8d750a181adf91076b19cb97f5425627105169e9a06e0525b5ab52`) is also signed with cosign. The release page
lists the verification commands.

## Install from source

Requirements: macOS or Linux, Go 1.27 or later, Docker (to execute checks), git (recommended).
Building the web console also needs Node.js 22 and pnpm (`corepack enable`).

```bash
git clone <repository URL> aheadloop && cd aheadloop
make build        # bin/aheadloop (CLI, daemon, server, worker), without the web console
make build-ui     # the same, with the web console embedded
make install      # optional: copy to ~/.local/bin
```

Agent hooks call the binary by absolute path, so install it somewhere stable first.
`aheadloop version` shows the version, whether it is a release or a development build, and the
source commit.

To build release archives, the container image and the Helm chart yourself, run
`make release-candidate` and `make release-image-candidate` ([docs/releasing.md](docs/releasing.md)).

Tested platforms:

- **macOS arm64:** native.
- **Linux arm64:** binary and image, in containers on macOS.
- **Linux amd64:** the release archive, installed and run on a GitHub-hosted runner (a virtual
  machine).
- **macOS amd64:** cross-compiled; version and notices checks under Rosetta 2 only.

Windows is not supported.

## Quick start (standalone)

```bash
cd your-project
aheadloop daemon start
aheadloop init                  # writes aheadloop.json; asks before approving it as the first policy
aheadloop doctor

aheadloop session start --agent me
aheadloop verify --async        # snapshot and submit; keep working
aheadloop verify                # block until the current workspace is verified (shares running work)
aheadloop feedback              # what failed, where, what to do next
aheadloop gate                  # passed | failed | pending | unknown for the workspace now
aheadloop ui                    # read-only console at http://127.0.0.1:7420
```

The first `verify` checks the repository as it is. If existing code already fails a required
check, the gate fails before an agent has changed anything: fix the problem, or make the check
optional (`"required": false`) and approve that with `aheadloop policy approve --allow-weakening`.
For Go modules, `init` proposes `fmt` as optional for this reason.

Changes to `aheadloop.json` take effect only after `aheadloop policy diff` and
`aheadloop policy approve`. Full walkthrough: [docs/getting-started.md](docs/getting-started.md).
Configuration reference: [docs/configuration.md](docs/configuration.md).

## Coding agents

```bash
aheadloop integration install claude-code   # .claude/settings.local.json (--scope project for .claude/settings.json)
aheadloop integration install codex         # .codex/hooks.json
aheadloop integration install generic       # an instructions block in AGENTS.md
```

Installers are project-local, preserve existing settings, back up before writing and support
`--dry-run`. Agents must not approve policies. See
[docs/agent-integrations.md](docs/agent-integrations.md).

## Distributed, Kubernetes and CI

- Central server, workers, credentials and roles: [docs/distributed-deployment.md](docs/distributed-deployment.md)
- Organizations, quotas and pools: [docs/resource-governance.md](docs/resource-governance.md)
- Helm chart, Kubernetes executor, BuildKit, metrics: [docs/kubernetes.md](docs/kubernetes.md)
- CI verification: [docs/ci.md](docs/ci.md)
- Caching and reuse: [docs/caching.md](docs/caching.md); artifacts and image builds: [docs/artifacts.md](docs/artifacts.md)
- Troubleshooting: [docs/troubleshooting.md](docs/troubleshooting.md)
- Architecture and design decisions: [docs/architecture/](docs/architecture/README.md)

## Security assumptions and limitations

Read [docs/security.md](docs/security.md) before deploying. In short:

- Standalone mode trusts the local user. A coding agent runs with the developer's permissions
  and can, for example, approve a policy itself; approval prevents silent changes, not a
  deliberate same-user process.
- Distributed mode assumes one trusted organization, trusted workers and a single server. Workers
  are authenticated and fenced, but a compromised worker could report a result it did not
  produce. There is no high availability.
- Hostile multi-tenant isolation is not claimed. Containers and Pods share a kernel.
- A gate is evidence for one snapshot; it does not replace branch protection or required CI
  status checks.
- Result reuse relies on the developer's declaration that an opted-in check is deterministic for
  its identified inputs.
- No telemetry: Aheadloop sends nothing to its authors or to any third party. Network traffic
  comes only from what you configure: Docker pulling the pinned images, checks you give
  `network: bridge` (such as the verified Go module download), and in distributed mode your own
  server and workers.

Not implemented: short-lived CI credentials from the CI system (for example OIDC), a published
CI action, pushing images built by checks to registries, persistent dependency caches and
`image_from` on Kubernetes, more than one server replica, Windows.

## Development

```bash
make vet                         # go vet and gofmt
go test -race -short ./...       # unit, property and race tests (no Docker)
go test -count=1 -timeout 30m ./test/e2e/     # end-to-end tests against real Docker
cd frontend && pnpm check        # console: typecheck, lint, unit tests, build
make test-ui-e2e                 # console in a headless browser against a real daemon and Docker
make release-candidate           # release archives, checksums, SBOMs and chart in dist/ (docs/releasing.md)
```

Contributors start with [CONTRIBUTING.md](CONTRIBUTING.md); coding agents working on this
repository with [AGENTS.md](AGENTS.md). Security reports: [SECURITY.md](SECURITY.md).

Repository layout: `cmd/aheadloop` (the binary), `internal/` (engine, executors, server, worker,
storage, ...), `test/` (end-to-end and repository tests), `frontend/` (web console), `deploy/helm/`
(Helm chart), `examples/` (example projects for demos and tests), `scripts/` (demos and
measurements), `docs/`.

## License

Apache License 2.0, see [LICENSE](LICENSE).

Third-party software distributed with the binary (the Go standard library and, in builds with the
web console, its JavaScript, CSS and fonts) keeps its own licenses: `aheadloop licenses` prints
every notice; the container image also carries them under `/licenses/`.
