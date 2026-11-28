# Organizations and resource governance

Organizations, teams, quotas, worker pools and audit exist only on a central server. Standalone
mode has one implicit local owner and no quotas. All commands below need a remote client
configuration and accept `--json`.

## Model

| Entity | What it is | Managed by |
| --- | --- | --- |
| Organization | one trusted organization per server | the server |
| Team | a name and a fair-share weight | organization administrators |
| Project | belongs to at most one team; optionally pinned to a worker pool | organization administrators |
| Identity | an mTLS credential from the registry, kind `human` or `service` | the CA holder (offline) |
| Member | an identity with a team membership (`member` or `admin`) | organization or team administrators |
| Agent session | a session started with an identity's credential; never an identity of its own | its identity |
| Worker pool | a set of workers, shared or restricted to teams or projects | organization administrators |
| Quota | hard limits of a scope: organization, team, project or developer | organization administrators |

- Team, project ownership and membership are server-owned. A client's team label is ignored: the
  server derives a session's team from its project.
- A coding agent is not authenticated on its own. Its sessions count against the identity whose
  credential it uses, so many agent sessions of one developer share that developer's limits and
  fair-share position.
- Project access = the projects the credential names, plus the projects of the identity's teams.
  Teams widen developer and observer credentials only. A CI credential acts only for the one
  project it was issued for and cannot be a team member; `policy:approve` applies only to the
  projects the credential names.
- Memberships are recorded by identity name; a name keeps one role (the CA refuses to issue it
  under another role). Team-administrator rights are exercised only through developer credentials
  (and organization administrators).
- Membership changes apply immediately. Sessions that lose access end and their pending requests
  are cancelled. A revoked credential's sessions end when the server sees the registry change
  (within about 2 s).
- Removing a member or team, or reassigning a project, never deletes verification history.

## Authorization

| Action | Org admin (`admin` role) | Team admin | Developer / service | Observer |
| --- | --- | --- | --- | --- |
| See the organization | everything | own teams, their projects, usable pools | same | same |
| Create or delete teams, set weights | yes | — | — | — |
| Add or remove team members | yes | own team, role `member` only; never removes or demotes a team admin; never a CI identity | — | — |
| Assign projects to teams, pin pools | yes | — | — | — |
| Set quotas; manage pools | yes | — | — | — |
| Approve policies | yes | — | only with `policy:approve`, projects the credential names | — |
| Submit verification | yes | own projects | own projects | — |
| Read verification state, analytics | all | own projects and teams | own projects and teams | own projects |
| Read audit history | all, with chain verification | own teams' records | — | — |
| Worker drain, disable, enable | yes | — | — | — |

Workers have no organization rights; they cannot place themselves in pools. CI credentials are
described in [ci.md](ci.md#ci-credentials).

## Commands

```bash
aheadloop org show
aheadloop team list | create NAME [--weight W] | inspect NAME | set-weight NAME W
aheadloop team add-member NAME IDENTITY [--admin] | remove-member NAME IDENTITY --yes | delete NAME --yes
aheadloop project list | assign-team PROJECT TEAM | set-pool PROJECT POOL [--fallback shared] | clear-pool PROJECT
aheadloop identity list | set-kind NAME human|service
aheadloop quota show [--org | --team T | --project P | --developer D]
aheadloop quota set (--org | --team T | --project P | --developer D) [--sessions N] [--pending N] [--slots N] \
    [--cpus N] [--memory-mb N] [--rate N] [--storage-mb N] [--results N]
aheadloop pool list | set NAME [--teams a,b] [--projects p,q] | add-worker NAME WORKER | remove-worker NAME WORKER
aheadloop audit [--limit 50] [--scope org|team/T|project/P|worker/W] [--verify]
```

The web console shows the same data read-only. Changes are CLI-only.

## Quotas

Zero means no limit. Every limit is hard; there are no warn-only thresholds.

| Flag | Dimension | Enforced at |
| --- | --- | --- |
| `--sessions` | concurrent active sessions | session start |
| `--pending` | active verification requests (counted after supersession) | admission |
| `--rate` | request admissions per minute (token bucket per scope) | admission |
| `--slots` | concurrent executions | dispatch: the work waits with a `quota: ...` reason |
| `--cpus`, `--memory-mb` | declared CPU and memory of running executions | dispatch |
| `--storage-mb` | logical storage of content the scope's projects own (org, team, project) | before a client upload; before a passed execution's outputs become owned |
| `--results` | stored reusable results (team, project) | least recently used evicted beyond it |

Other bounds:

| Bound | Where |
| --- | --- |
| Worker capacity (slots, CPUs, memory, object store) | placement, per worker |
| Physical object store | `objects_max_mb` on the server, with admission reservations |
| Dependency caches | per Docker worker (`cache_max_mb`); none persistent on Kubernetes |
| Concurrent transfers | 32 per identity, 256 in total; callers wait up to 30 s, then retry |

Counts are derived from live state on the engine loop and never persisted, so they are correct
after a restart. Concurrent admissions and dispatches cannot overshoot a limit.

Storage quotas count logical ownership: a project owns the objects its clients uploaded and its
passed executions produced. Shared, deduplicated content counts fully for every owning project,
so deduplication never lets a project exceed its quota. A client upload reserves its declared
length against the project, team and organization quotas before any byte is written (refused
with 507 / exit 7 beyond them). A passed execution whose outputs would exceed a quota becomes an
`error`, never a pass. Physical accounting (the object store) is reported separately.

## Scheduling order

For each dispatch decision:

1. Authorization: membership and project access.
2. Organization, team, project and developer limits. A scope at its limit removes its work from
   the round, so it never blocks other teams.
3. Execution compatibility: environment class and pool eligibility.
4. Resource availability: worker capacity.
5. Agent blocking: work an agent is blocked on (an active `wait`, a synchronous `verify`, a
   completion boundary) goes first, within the fairness band.
6. Fairness: weighted team share, then developer, then FIFO. A dispatch is charged its expected
   duration and corrected with the measured duration on completion.
7. Starvation guard: an item queued longer than 60 s is served, at most once per 60 s per team,
   so weights still hold in a deep backlog.
8. Cache locality: prefers a worker that already holds the inputs, but never waits for it.

## Shared executions

A physical execution is charged once, to the scopes of the session whose request created it. A
request that joins an in-flight execution is admitted under its own session, pending and rate
limits but reserves no execution resources again. Cancelling one consumer cancels only that
request; the execution continues for the others. Reused results are never counted as
executions, and no savings are estimated.

## Worker pools

- A pool with no team or project list is shared; with lists it is restricted to those teams' and
  projects' work. Workers in no pool are in the shared pool.
- `project set-pool` pins a project to a pool. There is no fallback by default; `--fallback shared`
  also allows the shared pool, never another restricted pool.
- No silent fallback: if no worker the project may use offers the needed environment, submission
  is refused with the reason. Classes of workers the project may not use are never chosen for its
  identities.
- Pool membership is changed only by organization administrators.
- Pools are governance, not a hostile-tenant isolation boundary.

## Audit

- Recorded: team, member, project, identity-kind, quota and pool changes; policy approvals;
  worker drain, disable and enable; credential issuance and revocation (observed from the
  registry, actor `offline-ca`, including changes made while the server was stopped); sessions
  ended by an access change; denied administrative attempts.
- Fields: actor and role, action, target, scope, outcome, detail, correlation (header
  `Aheadloop-Correlation` or generated), time, sequence. Credentials, keys and secrets are never
  stored.
- Organization changes, and the server's record of the credential registry it observed, are
  committed in the same journal transaction as their audit record. Policy approvals, worker
  lifecycle changes and access-change session ends are committed by the engine or pool first and
  audited right after; an audit record that cannot be committed is logged, emitted as
  `audit.failed` and counted in `aheadloop_audit_write_failures_total`, never dropped silently.
- Retention: the newest 10,000 records.
- Records form a SHA-256 hash chain, checked with `aheadloop audit --verify`. This detects edits
  and removals within the retained window. It is not immutable or compliance-grade: anyone who
  can write the server's state directory can rewrite the whole chain.

## Analytics

`GET /v1/analytics?team=T` (or `project=P`) and the console cover only what the caller may read:
visible quotas with measured use and refusal counts, usable pools with configured and reserved
capacity, active developers and sessions. Other teams' names, projects, quotas and pools do not
appear in a member's answers. Server-wide capacity and storage statistics need an identity
authorized for every project. Productivity and monetary values are not computed.
