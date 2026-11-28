# ADR-0001: Separate execution, result, evidence and applicability

Status: implemented.

## Context

"What happened" (a check ran and exited) and "what it means for this snapshot" (the code is
verified) are different questions. A model that stores reuse as an execution status, or shows
applicability as a property of a run, makes it easy to present unverified code as verified.

## Options

1. One run record whose status includes values such as "reused".
2. Four concepts: **execution attempt** (a physical run with an execution status), **result**
   (a verdict for an input identity), **evidence** (an immutable, sealed record binding the result
   to its identity, environment and requests), **applicability** (a computed relation between
   evidence and a target request, snapshot and policy).
3. Two concepts: run and evidence, with applicability computed.

## Decision

Option 2. Reuse is an applicability of existing evidence, never an execution status, and no
attempt record is created for it. Applicability is computed by the gate, not stored.

## Consequences

- Execution views show only real executions; reuse appears as evidence applied to a request, with
  its origin.
- In-flight sharing (several requests consuming one attempt) and result reuse (several requests
  referencing one evidence record) stay distinct in records and metrics.
- Execution status and result validity can be shown independently, and gate state never implies
  that unverified code is safe.
