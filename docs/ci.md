# CI verification

`aheadloop ci verify` verifies a Git checkout from an ordinary CI job, without
a coding-agent integration. It runs the project's approved checks under the
project's CI gate, reuses development results only where that is provably
safe, and exits 0 only if the gate passed.

```bash
aheadloop ci verify --project payments --timeout 60m --report aheadloop-report.json
```

`--project` (or `$AHEADLOOP_PROJECT`) pins the project the job verifies: a
checkout whose `aheadloop.json` names another project is refused, so a change
cannot pick a more lenient project's policy by editing `project.id`. Set it in
the CI configuration (a repository variable), never from the checkout.

What it does:

1. Reads `HEAD` of the checkout: the commit object, the commit's full tree and
   the paths Git LFS manages.
2. Starts a CI session (one per CI job attempt).
3. Captures the workspace and submits it with the commit claim. The server
   (or the local daemon) verifies that the snapshot is exactly that commit
   before it admits anything.
4. Waits for the required checks, then evaluates the gate for that request.
5. Writes the report and a Markdown summary, ends the session and maps the
   outcome to an exit code.

## Quick start with a server

An administrator issues a CI credential for the one project it verifies:

```bash
aheadloop server credential issue --config server.json \
  --role ci --name ci-payments --project payments --out ./ci-payments
```

The bundle contains `ca.pem`, `cert.pem`, `key.pem` and `client.json`. The CI
job writes these files from its secret store into a private temporary
directory (mode 0600 for the key) and points `AHEADLOOP_CLIENT_CONFIG` at
`client.json`. Credentials are never passed as command-line arguments.

```bash
export AHEADLOOP_CLIENT_CONFIG="$RUNNER_TEMP/aheadloop-client/client.json"
aheadloop ci verify --project payments
```

The project's policy must already be approved on the server by a developer
or administrator (`aheadloop policy approve`). A CI credential cannot approve
it.

Standalone mode also works (no `client.json`: the local daemon executes), but
only on a persistent runner whose daemon already holds an approved policy for
the project. A fresh, ephemeral runner has none and exits 8. A standalone
daemon trusts its local user: any job that runs as the runner's user can
approve a policy through the daemon's socket, so every later CI gate on that
runner would use it. Use standalone CI only for trusted jobs on a dedicated
runner (never for forks or branches of untrusted contributors); otherwise use
a server and a CI credential, which cannot approve policies.

## The CI gate

The `ci` section of `aheadloop.json` is the merge policy. It is part of the
approved policy: changing it needs a new approval, and `aheadloop policy diff`
marks dropping a CI-required or fresh check as weakening.

```json
"ci": {
  "required": ["build", "test", "integration", "lint"],
  "fresh": ["integration"]
}
```

- `required` replaces the checks' own `required` flags in CI sessions. Without
  it, CI requires the same checks as every other session. A check that is
  optional during development can be required in CI.
- `fresh` checks must be executed for the CI request itself. A reused result
  does not satisfy them, and neither does an execution shared with another
  session's request, even an identical one. Every fresh check is required.
  Fresh applies to the named check only: artifacts it consumes may come from
  a reused producer (they are bound to the producer's sealed evidence). List
  the producer as fresh too if it must run again.
- `allow_excluded` (optional) accepts committed paths that the snapshot rules
  exclude (see [Source provenance](#source-provenance)), for example
  `[".env.example"]`. Adding a pattern is marked as weakening.

Development sessions keep using the checks' `required` flags. A passed
development gate never becomes a CI result: the CI gate is evaluated for the
CI request, under the CI gate, with the identities recomputed for the CI
snapshot.

## Source provenance

The client sends the commit object, the commit's recursive tree listing, the
object format (SHA-1 or SHA-256) and the LFS-managed paths. Nothing in that
claim is trusted. The verifier:

1. hashes the commit object and requires it to equal the claimed commit id;
2. rebuilds every tree object from the listing and requires the root to equal
   the tree the commit names (the listing is then exactly the commit's tree);
3. hashes every committed blob from the content it holds for the snapshot
   (symlinks from their target, LFS files from their canonical pointer) and
   compares it with the listed object id and mode.

The snapshot is `verified` only if it contains exactly the commit's files, with
the committed content and executable bits, and nothing else. Otherwise the
request is refused (exit 10) and the report lists the differences:

| Status | Meaning |
| --- | --- |
| `verified` | The snapshot is exactly the commit. |
| `dirty` | Files are modified, missing or untracked (generated files outside `.gitignore` count as untracked). |
| `mismatch` | The claim is inconsistent: the commit object, the tree listing or the commit id do not agree. |
| `unsupported` | The checkout cannot be verified, for example because the commit has submodules. |

Ignored files are never part of a snapshot. A committed path that the
snapshot rules exclude (the built-in sensitive-file patterns such as `.env.*`,
`*.pem`, `*.key` and `.npmrc`, and `snapshot.exclude`) would be invisible to
the checks, so the snapshot is not exactly the commit: the source is
`unsupported` and the request is refused (exit 10), listing the paths. Remove
such files from the commit (or from `snapshot.exclude`), or accept them
explicitly in the approved policy with `ci.allow_excluded`; accepted paths are
counted (`excluded_allowed`) and the summary no longer says "exactly".

What the server verifies itself: the commit id, its tree, its parents, and
that the verified files are the snapshot the checks ran on. When a pull
request head commit is reported, it is marked `commit` if it is the verified
commit and `merge-parent` if it is a parent of the verified merge commit.

What it records as a claim of the CI identity (`reported_by`): the repository,
run, workflow, job, event, refs, pull request number and base commit. The
server cannot check them against the forge; trusted CI infrastructure is
responsible for them. Anyone who holds the CI credential can make these
claims, so protect it like any deployment credential.

Not supported, and therefore failing closed:

- submodules (snapshots do not capture submodule content);
- checkouts that change committed content on the way to the work tree: line
  ending conversion, custom clean and smudge filters, non-canonical LFS
  pointers (these show as `modified`);
- sparse or partial checkouts (missing files);
- historic non-canonical tree entry modes.

SHA-1 repositories rely on SHA-1's collision resistance for the commit and tree
binding. The file content itself is always identified by SHA-256 in the
snapshot.

## Reusing development results in CI

A result produced during development is reused by a CI request only if all of
these hold:

- the check opts into result reuse (`"reuse": "result"`) and is eligible: no
  network access, no persistent dependency cache, no credentials;
- the verification identity is equal. That identity covers the project, the
  approved policy revision, the check definition, the source content (the
  whole snapshot, or the check's declared inputs), consumed artifact digests,
  the execution environment (executor, image digest, platform, runtime and
  execution profile) and the identities of its dependencies;
- the stored result passed, its evidence is intact, and it is re-validated
  when it is reused;
- the check is not `fresh` in the CI gate.

Any change to an input invalidates the result: a different commit (including
a different merge commit for the same pull request head), modified, untracked
or generated files in a check's inputs, another image digest, another policy
revision, another toolchain or execution profile. Results are never shared
across projects. A check with `"reuse": "none"` executes for every request.

The report shows each check's disposition: `executed` (by this request),
`shared` (an identical execution another request started while it was queued
or running) or `reused` (with the execution that produced the result).
Reused results are never presented as new executions.

## CI credentials

A CI credential names exactly one project; no project, several projects or
`*` are refused. Issue one CI credential per project. A CI credential can:

- start CI sessions of its project, and only CI sessions. The session's
  project is the credential's: a checkout whose `aheadloop.json` names another
  project is refused (`the checkout names project …`);
- upload snapshot content for its own sessions, submit, wait, cancel and
  evaluate the gate of its own requests;
- read verification state of its project.

It cannot approve or change policies, change quotas, teams or pools, register
as a worker or submit worker results, act on another identity's sessions, or
read projects it is not authorized for. A CI identity cannot be a team member:
team memberships never add projects to a CI credential. Developers and agents
cannot start CI sessions or act on CI sessions. A name keeps its role, so a
developer credential cannot be issued under a CI credential's name. Resource governance applies to CI requests like any other: quotas,
pool restrictions and queue limits reject or queue them (exit 7 when
rejected).

Short-lived credentials from the CI system (for example GitHub Actions OIDC
tokens) are not supported yet; use a dedicated, revocable CI credential with a
limited lifetime (`--days`) and rotate it.

## Exit codes and report

| Code | Status | Meaning |
| --- | --- | --- |
| 0 | `passed` | The CI gate passed for this exact commit. |
| 1 | `failed` | A required check failed. |
| 2 | `error` | Invalid arguments, configuration or workspace. |
| 3 | `error` | The daemon or server could not be reached. |
| 4 | `incomplete` / `timeout` | The gate is not passed (missing or invalid evidence), or `--timeout` expired (the request was cancelled). |
| 5 | `error` | Unexpected error. |
| 6 | `cancelled` | The CI job was cancelled (SIGINT or SIGTERM), or the request ended without a result. The request is cancelled. |
| 7 | `rejected` | Admission refused: queue full, quota or limit reached, server stopping. |
| 8 | `rejected` | No approved policy for the project. |
| 9 | `unauthorized` | Authentication or authorization refused. |
| 10 | `rejected` | The checkout is not exactly the commit (source provenance). |

No outcome other than a passed gate exits 0.

`--report FILE` writes a JSON report (`"schema": "aheadloop.ci/v1"`) that
contains:

- the verified source and the claimed CI context;
- the session, request and policy revision;
- each check's requirement, fresh flag, status, disposition, origin of reused
  results, worker, environment and published artifacts;
- the gate verdicts;
- counts and timings.

`--json` prints the same report. A Markdown summary goes to `--summary FILE`,
or to `$GITHUB_STEP_SUMMARY` when that variable is set. Server addresses and
credentials are not part of either.

Retries: the session and request are keyed by the CI job attempt (on GitHub
Actions: repository, run id, run attempt, workflow and job; override with
`--run-key`). A retried step of the same attempt resumes the same session and
request instead of verifying twice. A new run attempt starts a new session and
may reuse eligible results.

## GitHub Actions

[examples/ci/github-actions.yml](../examples/ci/github-actions.yml) is a
complete workflow:

- `permissions: contents: read`, `persist-credentials: false`, actions pinned
  by commit.
- The binary comes from a URL your organization controls, checked against a
  SHA-256 kept in repository variables. On self-hosted runners with a
  preinstalled binary, drop that step.
- The credential comes from the secrets of the `aheadloop` environment and is
  written to `$RUNNER_TEMP` with `umask 077`, then removed. The project is
  pinned with the `AHEADLOOP_PROJECT` repository variable.
- `verify` runs for pushes and for pull requests from branches of the same
  repository. Pull requests from forks get no secrets: they run the `isolated`
  job, which executes the project's ordinary tests without Aheadloop.
- `aheadloop` always runs and passes only if `verify` succeeded. Make
  `aheadloop` the required status check. Do not require `verify` alone:
  GitHub reports a job skipped by its condition as successful. A fork pull
  request is never reported as verified (the `aheadloop` status fails; the
  ordinary tests appear as `isolated`): a maintainer verifies the reviewed
  commit by pushing it to a branch of the repository.

Rules for workflows that run untrusted code:

- Use `pull_request`, never `pull_request_target`, for anything that checks
  out pull request code.
- Never place `${{ github.event.* }}` values in `run:` scripts; pass them
  through `env:` if needed. `aheadloop ci verify` reads the CI context from
  the environment itself and treats it as labels.
- A pull request can change the workflow file it runs with. The CI gate is
  defined by the approved policy on the server, not by the checkout: a pull
  request that edits `aheadloop.json` is verified with the approved revision
  (the report flags the difference), and with a pinned project it cannot
  switch projects.
- Anyone with write access can read repository secrets: GitHub gives them to `pull_request`
  workflows of branches in the same repository (which run the branch's own copy of the workflow)
  and to `push` workflows of new branches. Branch protection does not prevent it. An
  `environment:` line alone does not either; the environment's protection rules do.

### Required GitHub configuration

Untrusted workflow code (any branch, any pull request, any modified workflow file) cannot obtain
the CI credential only with all of the following. Without them, treat every repository writer as
able to read the credential.

1. **No repository or organization secrets** for Aheadloop. The CA, certificate and key exist only
   as secrets of one environment (`aheadloop` in the example). Environment secrets are available
   only to jobs that reference the environment, and only after its protection rules pass.
2. **Deployment branches** of that environment: *Selected branches and tags*, then one of two
   modes. GitHub matches the rule against the run's `GITHUB_REF`; a `pull_request` run has
   `refs/pull/<n>/merge`, a push of a new branch has `refs/heads/<branch>`.
   - **Post-merge verification:** only `main`. No pull request or other branch ever receives the
     credential; `main` is verified after merge. `main` needs branch protection (changes only
     through reviewed pull requests, no force push).
   - **Pre-merge verification:** `main` and `refs/pull/*/merge`, plus **required reviewers** with
     **Prevent self-review**. Each pull request run waits until a maintainer approves it, and the
     approval is the decision to trust that run: the maintainer reviews the pull request's
     changes to `.github/workflows/`, the steps that run before `aheadloop ci verify`, and
     anything else the job executes, before approving. Never approve a run whose workflow you
     have not read.
3. **CODEOWNERS** entries for `.github/workflows/` (and rulesets or branch protection requiring
   code owner review), so a workflow change reaches `main` only after a maintainer's review.
4. Pin the project with a **repository variable** (`AHEADLOOP_PROJECT`), not from the checkout.
   Variables are not secret; the credential's single project enforces the same on the server.

Fork pull requests never reach the environment (no secrets for forks), run the ordinary
`isolated` job, and are never reported as verified. A maintainer verifies a reviewed fork change
by pushing it to a branch and opening a pull request from there (pre-merge mode) or merging it
(post-merge mode). Contribution CI without Aheadloop credentials stays usable: this repository's
own `ci.yml` uses no secrets at all.

- What a leaked CI credential allows: starting CI sessions of its project,
  labelling them with any CI context (repository, run, pull request are
  claims), reading the project's verification state and artifacts, and
  ending or cancelling other jobs' sessions of the same credential (all jobs
  share one identity). It cannot make failing code pass: the commit binding,
  the execution and the gate stay on the server. Revoke it
  (`aheadloop server credential revoke`) and issue a new one.

GitHub Checks API integration and a published action are not provided; the
workflow job's status is the check.

## GitLab CI, Jenkins and other systems

The command is the same everywhere. Examples, runnable but not validated on
those systems: [GitLab CI](../examples/ci/gitlab-ci.yml),
[Jenkins](../examples/ci/Jenkinsfile) and a [shell script](../examples/ci/verify.sh)
for any other pipeline. GitLab CI and Jenkins contexts are detected from their
environment variables. Elsewhere, pass `--repository`, `--run-id`,
`--pull-request` and `--head-sha`. Keep the credential in protected variables
that pipelines of forks and unprotected branches do not receive. In the GitLab
example the job runs only for protected branches, so merge request pipelines
are not verified (protected variables are not available to them). Use the
file variables in place (the examples never copy key material into the
build directory). In Jenkins multibranch pipelines, do not build pull
requests from forks with these credentials.

## Kubernetes-hosted servers

CI jobs talk to a server installed with the Helm chart exactly as to any
other server; executions run as Kubernetes Jobs. The server Service is not
exposed outside the cluster by default. Give CI runners a route (an internal
load balancer or ingress with TLS passthrough; the server terminates mTLS)
and allow them in `server.networkPolicy.clients`. Remote mode never falls back
to local execution: if the server is unreachable the command exits 3.

## Troubleshooting

| Message | Cause |
| --- | --- |
| `source provenance rejected: the workspace is not commit …` | Files changed after checkout (build output outside `.gitignore`, formatting, line endings). Run `ci verify` before generating files, or ignore them. |
| `… submodules …` | Submodules are not supported. |
| `… path(s) that the snapshot rules exclude …` (exit 10) | The commit contains files the snapshot never captures (for example `.env.example`, `*.pem`). Remove them from the commit, or accept them in the approved policy (`ci.allow_excluded`). |
| `… names project …, but the session is pinned to project …` (exit 8) | The checkout's `aheadloop.json` names another project than `--project`. |
| `not a Git work tree` | The job did not check out with Git, or `--dir` points elsewhere. |
| `no approved policy` (exit 8) | Approve the project's policy on the server first. |
| `a CI credential starts CI sessions only` | Use `aheadloop ci verify`, not `verify` or `session start`, with a CI credential. |
| `CI sessions need a CI credential` | The client configuration holds a developer credential. |
| `the checkout names project …, but CI credential … is issued for project …` | The checkout's `aheadloop.json` names another project than the CI credential. Use that project's CI credential. |
| `this CI credential is not issued for exactly one project` | The credential predates the one-project rule. Issue one CI credential per project and revoke it. |
| Exit 9 | The credential is revoked, expired, or not authorized for the project. |

## Security assumptions

- Workers and the server are trusted infrastructure. Verification commands
  are untrusted and run isolated (see [security.md](security.md)). This is
  not hostile multi-tenant isolation.
- The CI credential's holder is trusted to report the CI context truthfully;
  the commit binding does not depend on it. Repository writers who can run
  workflows with the credential are such holders (see GitHub Actions above).
- Development and CI results are produced by the same trusted executors, so
  reuse needs no trust in developers or agents: they can cause an execution,
  never author its result.
