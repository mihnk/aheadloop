# ADR-0003: Result reuse requires the full identity, an opt-in and eligibility

Status: implemented ([VERIFICATION_IDENTITY](../VERIFICATION_IDENTITY.md)).

## Context

A matching source hash does not prove equivalent verification: the environment, toolchain,
resolved dependencies, undeclared files, environment variables, policy and external state can all
change an outcome. Reusing a result incorrectly makes a gate pass on code that was never verified.

## Options

1. Reuse whenever source and command match.
2. Reuse only with a full identity (project, policy revision, resolved check definition, source or
   declared inputs, upstream identities, consumed artifact digests, executor, profile, image,
   platform, runtime), an explicit per-check opt-in and mechanical eligibility rules.
3. Never reuse completed results.

## Decision

Option 2. A check opts in with `"reuse": "result"`. The opt-in is rejected unless the check has no
network access, mounts no persistent cache, has no credential-like environment and is not an
image build or network-enabled dependency preparation. Every reuse re-validates the stored
evidence; any doubt executes the check. The default (`in_flight`) shares only queued or running
executions.

## Consequences

- Lower reuse rates than naive hashing, and no reuse for checks whose outcome depends on state
  Aheadloop cannot identify.
- The opt-in remains the developer's declaration of determinism; Aheadloop cannot prove
  hermeticity. Opting in is a weakening policy change that needs approval.
- Identity inputs are versioned; adding one needs a schema bump.
