# ADR-0004: Gate evaluation semantics

Status: implemented (`internal/gate`, `internal/engine/gates.go`).

## Context

A gate must describe the evidence for one snapshot under one policy revision. Deriving it from
session lifecycle or agent claims would let a finished session look verified.

## Options

1. Two states (passed, not passed): hides the difference between failing and unverified.
2. Lifecycle-derived state: rejected; a session ending says nothing about the code.
3. Carry previous passes forward to new snapshots: rejected; a result for an obsolete snapshot
   must never satisfy the current gate.
4. A pure function of (target snapshot, policy revision, bound requests, evidence) with four
   states and fail-closed precedence.

## Decision

Option 4. States in precedence order: `failed` (an applicable failing verdict), `unknown` (no
required checks, missing, invalid or non-verdict evidence, an unresolvable environment), `pending`
(in flight), `passed` (every required check passed, nothing missing, running or unknown). A
verdict is never displaced by a later non-verdict for the same identity. Session state and agent
claims are not inputs. A gate never starts verification.

## Consequences

- Completed sessions can show failed, pending or unknown gates; the console labels sessions that
  ended without a passed completion gate as unverified.
- A gate verifies a snapshot, not a merge result. CI verifies the commit it checks out (which may
  be a merge commit); merge controls stay with the CI system.
