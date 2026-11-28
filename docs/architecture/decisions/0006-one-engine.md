# ADR-0006: One engine for standalone and distributed operation

Status: implemented (`internal/engine`, `internal/server`).

## Context

Distributed operation needs a central authority for sessions, policies, scheduling, evidence and
gates, plus remote execution. Correctness rules (identity, applicability, supersession, reuse,
fail-closed gates) must be identical in both modes.

## Options

1. A separate server implementation or a set of services.
2. The same engine in the server, with narrow seams: a `Runner` that places attempts on workers,
   and remote sessions whose workspace identity is the snapshot their client registered.

## Decision

Option 2. One binary with three roles (client, `server`, `worker`). The server runs
`internal/engine` with a remote runner; workers only execute fenced assignments. The Kubernetes
executor is a worker backend. Standalone remains the default, and remote mode never falls back to
local execution.

## Consequences

- Every correctness test of the engine covers both modes.
- New behaviour belongs in the engine or behind one of the two seams, never in a second engine.
- The server is a single writer; high availability would need a new design.
