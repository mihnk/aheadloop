# Policy revisions

`aheadloop.json` lives in the workspace, so any process that can write the workspace, including
a coding agent, can change it. Requests and gates therefore use the project's **approved
policy**, an immutable revision of the configuration, not the workspace file.

## Concepts

| Term | Meaning |
| --- | --- |
| Observed configuration | the `aheadloop.json` in a workspace now; only read, compared and reported |
| Policy revision | an immutable copy of one configuration; ID `pol_` + 24 hex digits of `SHA-256("aheadloop/policy/v1", project id, SHA-256(bytes))`. Same bytes, same ID. |
| Approved policy | the project's current revision: requests run its checks, gates evaluate its required checks |
| Approval history | per approval: revision, previous revision, time, actor, source, note and acknowledged weakening changes (200 entries per project) |

Revisions are stored in `state/policies/`, project records in `state/projects/`. On load, each
revision's digest and ID are recomputed from its stored bytes; a revision that does not match is
ignored, so the project has no usable policy (fail closed).

## Lifecycle

```
aheadloop init             # writes aheadloop.json; approves it only if the project has no policy and you confirm
aheadloop policy show      # approved revision, who approved it, whether the workspace matches (--raw: the file)
aheadloop policy diff      # approved -> workspace, change by change, weakening flagged
aheadloop policy approve   # confirmation (or --yes); --allow-weakening if needed; --note
aheadloop policy history
```

- **No approved policy:** `verify` is refused (`policy_not_approved`, exit 8); gates report
  `unknown`; agent hooks report that verification is not configured and never block.
- **Workspace differs:** requests still run the approved checks and record
  `observed_config_digest`, `policy_mismatch` and a change summary; `verify`, `status` and `gate`
  warn; a `policy.mismatch` event is emitted. Because `aheadloop.json` is part of the snapshot, the
  changed file also changes the snapshot.
- **Approval:** the CLI shows the diff and sends the digest of what it displayed
  (`expect_digest`); if the file changed in between, the approval is rejected. Approving the
  current content again is a no-op.
- **After approval:** the policy revision is part of every identity, so earlier results no longer
  apply and checks verify again. Nothing is invalidated by deleting records, so there is no window
  in which stale evidence could be accepted.

## Workspaces belong to one project

The project, and with it the approved policy a gate uses, is named in the
workspace's own `aheadloop.json`, a file an agent or a pull request can edit.
So each workspace is bound to its project: by an approval made in it, or else
by its first session (key: the resolved workspace path; on a server, the
authenticated identity and its workspace label). A later session whose
`aheadloop.json` names another project is refused (`workspace … belongs to
project …`, exit 8): editing `project.id`, or copying another project's
approved file, never substitutes another policy. Moving a workspace to
another project is an approval in it that allows weakening
(`aheadloop policy approve --allow-weakening`); the move is recorded in the
approval history. Bindings are durable and bounded (20,000; the oldest is
dropped and bound again on its next use).

A workspace never seen before is bound on first use: whoever controls its
`aheadloop.json` before its first session chooses its project. The session,
request and gate always name that project and its policy revision. CI jobs
pin the project explicitly (`aheadloop ci verify --project`), and a CI
credential is issued for exactly one project.

## Configurations pinned by earlier versions

Sessions of versions that predate approved policies pinned the workspace configuration they ran
with. On upgrade, the newest pinned configuration of a project without a policy is stored as a
revision and a `policy.migration_pending` event names it; it is **not approved**. Verification
stays refused until a developer reviews it and runs `aheadloop policy approve`.

## Weakening changes

`policy.Compare` flags a change as weakening when it can make a gate pass that would otherwise
fail, or reduces isolation. Weakening approvals need `--allow-weakening`; the acknowledged lines
are stored in the history.

| Change | Classification |
| --- | --- |
| removing a required check; required -> optional | weakening |
| a more permissive reuse mode (`none` -> `in_flight` -> `result`) | weakening |
| narrowing declared inputs | weakening |
| `network` none -> bridge; `read_only_rootfs` true -> false | weakening |
| adding a `snapshot.exclude` pattern | weakening |
| dropping a CI-required or fresh check | weakening |
| project id change; moving a workspace to another project | weakening |
| adding a `ci.allow_excluded` pattern | weakening |
| changed `run`, `image`, `env`, limits, caches, dependencies | listed, not classified |
| adding a check, optional -> required, removing an optional check | listed |

A changed command or image cannot be classified automatically: replacing `go test ./...` with
`true` weakens verification completely. Every such change is listed and the reviewer is reminded
to read it. Environment variable values are never shown, only the names of changed variables.

## Who can approve

- Agent hooks have no code path that calls the approval API.
- The daemon rejects approval requests whose source is a hook or integration.
- `init` approves only when the project has no approved policy.
- In remote mode, approval needs an administrator credential or a developer credential issued
  with `--allow-approve` (permission `policy:approve`) for that project. CI credentials cannot
  approve. `init --approve` is not available.

**Standalone limitation.** There is no authentication. A coding agent that runs shell commands as
the same OS user can run `aheadloop policy approve --yes --allow-weakening` or call the socket
directly. Approval prevents accidental and silent changes and leaves an audit trail; it is not a
boundary against a deliberate same-user process. A separate principal (remote mode with an
approval credential the agent cannot read) is the way to get that boundary.
