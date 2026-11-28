# ADR-0007: Durable state in a write-ahead journal, not a database

Status: implemented ([PERSISTENCE](../PERSISTENCE.md)).

## Context

One fsynced JSON file per record, written synchronously on the engine loop, bounded admission by
fsync latency. State must still be durable before anything is acknowledged.

## Options

1. An embedded or external database.
2. A write-ahead journal with group commit and periodic checkpoints into the existing record files,
   standard library only.

## Decision

Option 2. One transaction per engine loop step, CRC-framed, fsynced in batches; callers wait for
durability, the loop does not. Checkpoints coalesce writes into record files. A failed commit
fail-stops the engine.

## Consequences

- No new dependency or operational component; recovery is a replay plus a directory scan.
- Nothing derived from a step may leave the engine before that step is durable.
- No fsync under the worker-pool lock or on the engine loop.
- Single writer per state directory, enforced with a file lock.
