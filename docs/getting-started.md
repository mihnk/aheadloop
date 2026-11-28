# Getting started

This guide builds Aheadloop from source and verifies a project in standalone mode: one machine,
one local daemon, checks executed in Docker.

## Requirements

- macOS or Linux.
- Go 1.27 or later to build. The binary needs no Go toolchain at runtime.
- Docker Engine or Docker Desktop, running. Checks execute in containers.
- git (recommended). In a git work tree, snapshots follow `.gitignore`.
- To build the embedded web console: Node.js 22 and pnpm (enabled with `corepack enable`).

There are no published releases or packages. Build from source.

## Build

```bash
git clone <repository URL> aheadloop
cd aheadloop
make build        # bin/aheadloop: CLI, daemon, server and worker, without the web console
make build-ui     # the same binary with the web console embedded (needs Node.js and pnpm)
make install      # optional: copies bin/aheadloop to ~/.local/bin (PREFIX=... to change)
```

Agent hooks call the binary by its absolute path. Install it somewhere stable before you
install an agent integration.

## First verification

```bash
cd your-project
aheadloop daemon start      # local daemon; state in ~/.aheadloop (--home or $AHEADLOOP_HOME)
aheadloop init              # writes aheadloop.json and offers to approve it as the first policy
aheadloop doctor            # checks Docker, the daemon, the configuration, the policy, integrations
```

`aheadloop init` writes a version 2 [`aheadloop.json`](configuration.md). For a Go module it
generates `build`, `vet`, `fmt` and `test` checks plus an optional uncached test check; for
anything else it writes one placeholder check that you must edit. Review the file before you
approve it.

### Approve the policy

Aheadloop never runs the workspace `aheadloop.json` directly. It runs the project's
**approved policy**, an immutable revision of that file. `init` approves the file only if the
project has no policy yet and you confirm (in a terminal) or pass `--approve`. Later changes
need an explicit approval:

```bash
aheadloop policy diff       # approved revision -> workspace file; weakening changes are flagged
aheadloop policy approve    # shows the diff and asks; --allow-weakening if a change weakens verification
aheadloop policy history
```

Without an approved policy, `verify` exits with code 8. Coding agents must not approve
policies; see [agent-integrations.md](agent-integrations.md).

### Verify, wait, gate

```bash
aheadloop session start --agent me   # a session for this workspace (agent integrations create their own)
aheadloop verify --async             # snapshot the workspace, submit; prints the request id
aheadloop wait                       # block until the required checks resolve
aheadloop feedback                   # what failed, where, and what to do next
aheadloop gate                       # passed | failed | pending | unknown for the workspace as it is now
```

- `verify` without `--async` waits for the required checks and exits 1 if one failed.
- `wait` and synchronous `verify` cover required checks; `--all` includes optional ones.
- Interrupting `wait` (Ctrl-C) ends the wait, not the request.
- `gate` re-reads every file of the workspace and accepts only evidence that applies to exactly
  that content. A result for an earlier snapshot never passes the current gate.
- `logs --request ID --check NAME` prints a check's output; `events` lists lifecycle events;
  `cancel --request ID` cancels a request.

### Web console

```bash
aheadloop ui                # http://127.0.0.1:7420, opened with a one-time sign-in link
```

The console is read-only and listens on loopback only. It needs a binary built with
`make build-ui`. A reload needs a new sign-in link: run `aheadloop ui` again.

<!-- screenshot -->

### Stop the daemon

```bash
aheadloop daemon stop            # interrupts active requests (never recorded as passed)
aheadloop daemon stop --drain    # lets active requests finish first (bounded by --timeout)
```

## Session resolution

Commands that need a session take `--session`, else `$AHEADLOOP_SESSION`, else the session
recorded in the workspace's `.aheadloop/session` file. Global flags: `--home DIR` and `--json`.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | success; the checks or gate passed |
| 1 | a required (or explicitly selected) check failed, or the gate failed |
| 2 | usage or configuration error |
| 3 | daemon or server not reachable |
| 4 | gate `unknown` or `pending`, required checks incomplete, or a wait timed out |
| 5 | internal error |
| 6 | request cancelled, superseded or interrupted |
| 7 | rejected: queue full, limit or quota reached, session ended, daemon stopping, capacity |
| 8 | no approved policy for the project |
| 9 | remote mode: authentication or authorization refused |
| 10 | `ci verify`: the checkout is not exactly the commit |
| 130 | the CLI was interrupted (the request keeps running) |

## Next steps

- [configuration.md](configuration.md): every `aheadloop.json` field.
- [agent-integrations.md](agent-integrations.md): Claude Code, Codex and other CLI agents.
- [caching.md](caching.md): result reuse, incremental verification and dependency caches.
- [distributed-deployment.md](distributed-deployment.md): a central server with remote workers.
- [ci.md](ci.md): verifying commits from CI.
- [troubleshooting.md](troubleshooting.md).

The [examples/](../examples/) directory holds small repositories used by the demo scripts:
`make demo` runs a scripted two-session demonstration against `examples/go-service` with real
Docker.
