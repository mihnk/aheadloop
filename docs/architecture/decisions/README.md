# Architecture decision records

Lightweight records of decisions that shape the code. Each states the context, the options
considered, the decision as implemented, and its consequences. A change that reverses one of
these decisions needs a new record.

| ADR | Decision |
| --- | --- |
| [0001](0001-separate-execution-result-evidence-applicability.md) | Execution, result, evidence and applicability are separate concepts |
| [0002](0002-snapshot-identity.md) | Snapshot identity is a content manifest hash, independent of commits |
| [0003](0003-reuse-requires-full-input-identity.md) | Result reuse requires the full identity, an explicit opt-in and eligibility |
| [0004](0004-gate-evaluation-semantics.md) | Gates are fail-closed functions of snapshot, policy and evidence |
| [0005](0005-blocked-time-measurement.md) | Agent blocked time is measured only from observed waits |
| [0006](0006-one-engine.md) | One engine for standalone and distributed operation |
| [0007](0007-journal-instead-of-database.md) | Durable state in a write-ahead journal, not a database |
| [0008](0008-narrow-kubernetes-client.md) | A narrow Kubernetes client instead of client-go |
| [0009](0009-verified-go-module-reuse.md) | A verified Go module download (`"verify": "go-modules"`) may be reused |

Format: Status, Context, Options, Decision, Consequences.
