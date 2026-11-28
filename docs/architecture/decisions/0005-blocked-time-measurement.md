# ADR-0005: Agent blocked time is measured only from observed waits

Status: implemented (`internal/engine`, waits of kind `declared` and `integration`).

## Context

Time an agent spends blocked on verification is the quantity Aheadloop aims to reduce. Execution
or CI duration is not agent waiting: agents may keep working while checks run.

## Options

1. Infer blocking from execution duration.
2. Measure only explicit waits: `aheadloop wait`, synchronous `verify`, and the completion
   boundary of agent integrations.
3. Estimate from agent idleness while a result is pending.

## Decision

Option 2. Blocked time is recorded per session between `agent.wait.started` and
`agent.wait.ended`, labelled `declared` or `integration`. Background watchers count nothing.
Time outside these waits is reported as not measured, never as zero. No estimate is presented as
a measurement.

## Consequences

- Agents without an integration report only declared waits.
- Measured, estimated and unavailable values are kept distinguishable in analytics and metrics
  (`aheadloop_agent_blocked_seconds_total{kind}`).
