# Verification identity, applicability and gates

Implemented in `internal/evidence`, `internal/engine/identity.go`, `internal/engine/gates.go` and
`internal/gate`.

## Identity (schema `aheadloop/identity/v3`)

A result applies only to an execution with exactly the same identity:
`identity = sha256("aheadloop/identity/v3", canonical JSON of the components below)`. The
components are stored with the evidence (`evidence.inputs`), so a cache miss can name what
changed.

| Component | Covers |
| --- | --- |
| `project` | the project; results never cross projects |
| `policy` | the approved policy revision the check definition comes from; any approved change invalidates every result of the project (conservative) |
| `check_digest` | the fully resolved check: command, image reference, environment, limits, network, user, read-only root, mounted caches (declaration and mode), declared inputs, reuse mode, kind, outputs, uses, build; `platform`, `retry`, `workspace`, `tmp_mb`, `complete_on_failure` and `verify` only when set |
| `source`, `source_digest` | the whole snapshot hash, or the digest of exactly the declared input files' manifest entries |
| `upstream` | the identity of every `depends_on` check, recursively |
| `artifacts` | per consumed artifact: mount path and content digest (not the producer's identity) |
| `environment.executor`, `profile` | the executor and the version of its execution profile (isolation flags, mounts, working directory, `HOME`/`TMPDIR`, pids limit) |
| `environment.image_id`, `platform` | the resolved image content ID and its OS, architecture and variant |
| `environment.runtime` | the container runtime (Docker server version and platform, or the Kubernetes API version) |

Not identified, by design: anything outside the snapshot a check can read (network services,
clocks, randomness, dependency cache contents). That is why reuse is restricted.

Secrets: Aheadloop has no secret inputs. Environment values in `aheadloop.json` are committed
configuration and enter the identity only hashed, through the check digest. Evidence, logs and
cache keys never contain environment values.

**Rule for changes:** adding an identity input needs a schema version bump
(`evidence.IdentitySchema`, or the executor profile version such as `docker.Profile`). Identities
of different schema versions never compare equal, so older evidence stops satisfying gates
instead of being misread.

## Pending identities

A check that consumes an artifact or runs in a built image has no identity until its producers
passed. It is finalized from the producers' sealed evidence in the same request. The gate
recomputes it the same way, never from the identity the request recorded.

## Environment classes (remote mode)

The environment part of an identity comes from an explicit environment class chosen per request,
never from worker registration order:

1. Classes are the distinct run environments (executor, runtime and version, profile, platform)
   of usable workers, listed in a fixed order independent of registration and health.
2. One class per platform per request, chosen before identities are fixed: among classes with a
   healthy, enabled worker, the one under which the most reuse-eligible checks have a stored
   result, then the one with the most free capacity, then the first in order.
3. Jobs are placed only on workers of their identity's class. A worker verifies that the image
   reference resolves to the identified image ID before running; otherwise the job errors.
4. The gate binds to the class the bound request recorded, checks that it is still a registered
   class compatible with the check's platform, resolves the image in it and recomputes the
   identity. A class without a healthy worker cannot confirm a mutable reference, so the gate fails
   closed once the cached resolution expires (30 s).
5. Different architectures, runtimes, profiles or executors (Docker versus Kubernetes) are never
   equivalent. A platform no class provides is refused at submission.

## Reuse modes and eligibility

| `reuse` | Meaning |
| --- | --- |
| `none` | executes for every request; the result is request-scoped |
| `in_flight` (default) | identical queued or running executions are shared; completed results are not reused |
| `result` | additionally, a completed passed result with the identical identity may be reused |

`"reuse": "result"` is validated when the configuration is parsed (an ineligible opt-in is a
configuration error, never a silent execution) and again before every reuse
(`config.Resolved.ReuseProblems`):

1. `network` is `none`;
2. no project-scoped cache is mounted, read-write or read-only;
3. no credential-like environment variable name;
4. not an image build; network-enabled dependency preparation is not eligible either;
5. the opt-in itself: the developer's declaration that the check depends only on its identified
   inputs. Aheadloop cannot prove this.

Only passed executions whose check was eligible when it ran are stored as reusable
(`evidence.reusable`). Moving a check to a more permissive reuse mode or narrowing its inputs is
a weakening policy change. Version 1's `cacheable` flag is not reinterpreted as reuse permission.

## Applicability: what a gate accepts

Every required check is bound to one verification request: the request asked about
(`gate --request`), else the session's latest request for the evaluated snapshot that includes the
check. Evidence applies to that request only if:

| How | Condition |
| --- | --- |
| executed | the request's own execution produced it, or the request joined that execution while it was queued or running (it is listed among the consumers) |
| reused | the request recorded a validated reuse (`disposition: reused`) of passed, reusable, not request-scoped evidence, and the check is reuse-eligible under the **current** approved policy |
| request-scoped (`reuse: none`) | only the request whose own execution produced it |

A gate never accepts another session's completed result because the identity matches: that would
be reuse without eligibility. Reuse happens only through an eligible, recorded hit. CI gates add
`fresh` checks, which accept only an execution by the CI request itself ([ci.md](../ci.md)).

## Gate semantics

A gate evaluation is a read-only function of the target snapshot, the approved policy (its
required checks), the bound requests and the evidence. Per required check, the latest applicable
evidence for the recomputed identity must be intact and `passed`.

Precedence:

1. `failed`: a required check has an applicable `failed` or `timed_out` verdict;
2. `unknown`: missing evidence, a non-verdict (`error`, `cancelled`, `interrupted`, `skipped`),
   invalid evidence (identity or seal mismatch), an unresolvable image or class, no approved
   policy, or no required checks;
3. `pending`: required checks still in flight;
4. `passed`: every required check passed, nothing missing, running or unknown.

Further rules:

- A verdict is never displaced by a later non-verdict for the same identity. A later verdict
  replaces an earlier one, so a newer failure overrides an older pass.
- Session state and agent claims are never inputs.
- The live-workspace gate (`aheadloop gate`, the completion boundary) re-reads every file. The
  console's stat-validated "observed" gate is labelled as an observation and decides nothing. The
  remote client's digest index is a hint; authoritative gates read every file.
- A gate never starts verification.

## Tests

`internal/gate/gate_test.go` (applicability and eligibility, including a randomized fail-closed
property test), `internal/engine/cache_test.go` (reuse and incremental scenarios compared with a
fresh-execution oracle), `internal/server/environments_test.go` (registration order, class
binding, mixed architectures, no reuse across classes), `test/e2e/reuse_test.go` (real Docker).
