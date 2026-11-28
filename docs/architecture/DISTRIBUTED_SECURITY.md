# Distributed security

Implemented in `internal/pki`, `internal/server/api.go`, `transfer.go`, `workerapi.go` and
`org.go`. Scope: a trusted organization deployment. Isolation between mutually hostile tenants is
not claimed. Overview: [security.md](../security.md).

## Authentication

- Mutually authenticated TLS 1.3 with a private CA created by `aheadloop server init`. Go standard
  library X.509, ECDSA P-256 and TLS; no cryptographic primitive is implemented here.
- The registry (`pki/access.json`) is the authority. Per credential: name, role, projects,
  permissions, serial, certificate fingerprint, issue and expiry dates, revocation. The server
  authenticates by serial and also requires the exact fingerprint, CN and OU (name and role)
  matching the entry, neither entry nor certificate expired, and not revoked. A CA-signed
  certificate that is not registered is rejected (401). The registry is re-read when it changes;
  an unreadable registry authorizes nobody.
- Issuing and revoking run as separate processes on the CA host. Every registry update holds an
  exclusive lock on `pki/access.json.lock` across processes and replaces `access.json` atomically
  (unique temporary file, fsync, rename, directory fsync), so concurrent updates lose no
  acknowledged issuance or revocation and the server never reads a torn registry. Key and
  certificate files are written the same way.
- A name keeps its role. Issuing a name that the registry already holds under another role is
  refused, revoked and expired entries included: session ownership, team memberships and
  team-administrator rights are recorded by name. Rotation keeps the role; use a new name for
  another role.
- Keys are written 0600 and refused if group- or world-readable. Credentials are files referenced
  from configuration, never command-line arguments or environment values.
- No endpoint is unauthenticated; unknown paths answer 404 only after authentication. The ops
  listener (`/healthz`, `/readyz`, token-protected `/metrics`) is separate and carries no API.

## Roles and authorization

| | admin | developer | ci | observer | worker |
| --- | --- | --- | --- | --- | --- |
| Read state of authorized projects | all | yes | own projects | yes | — |
| Start sessions, submit, wait, cancel, gate, hooks | any session | own sessions | own CI sessions only | — | — |
| Upload content, register snapshots | yes | own sessions | own sessions | — | — |
| Approve or weaken policies | yes | only with `policy:approve`, projects the credential names | — | — | — |
| Organization, quotas, pools, prune, worker lifecycle | yes | — | — | — | — |
| Register, take assignments, submit results | — | — | — | — | yes |
| Read objects | artifacts of authorized projects | same | same | same | only the current generation's inputs |

- Sessions are owned by the identity that created them; the developer label used for fair
  scheduling is that identity.
- Project access (credential projects plus team memberships) is checked on every id-addressed call
  and filtered on every list. Team memberships widen project access of developer and observer
  credentials only; they never widen a CI or worker credential, and never `policy:approve`, which
  applies only to the projects the credential itself names.
- Events of other projects are not shown. Events without a project (worker, storage and transfer
  events, denials, audit failures) and the server's status (state directory, process id, global
  counts) are shown only to identities authorized for every project; other readers get the
  server's version and configured bounds with activity counted for their own projects.
- A developer never acts on a CI session, and only developer and administrator credentials
  exercise team-administrator rights.
- **Clients cannot submit evidence.** No client endpoint creates or alters results.
- **Workers cannot approve policies or choose the policy they execute.** Every job carries the
  server's resolved check from the approved revision.
- A CI credential names exactly one project (none, several or `*` are refused). It starts only CI
  sessions, only of that project: a checkout whose `aheadloop.json` names another project is
  refused. CI identities cannot be team members, and developers cannot start CI sessions
  ([ci.md](../ci.md#ci-credentials)).
- Organization roles (team administrators) and their rights: [resource-governance.md](../resource-governance.md).
  Denied administrative attempts are audited.
- Administrator credentials are issued only on request, with a warning; Aheadloop never writes them
  into agent workspaces. Hooks use the client configuration's credential.

## Content access

- Knowing a digest is not authorization. An object counts as present for a project only after
  content with that digest was uploaded or produced for that project. A manifest naming another
  project's objects without uploading them is refused (`TestProjectIsolationAndDigestKnowledge`).
- The same holds for workers: a result's outputs (manifest, files, provenance) may reference only
  objects the assignment's current generation uploaded, its inputs, or content the project
  already owns. Anything else makes the result errored and grants no ownership
  (`TestWorkerOutputCannotClaimAnotherProjectsObject`).
- An owned object whose stored size no longer matches the recorded size (truncated by a power
  loss) is reported missing, so the client uploads it again and the store replaces it.
- Uploads publish only content that hashes to the named digest (mismatch: 422, recorded).
- Downloads are verified reads; receivers verify again before use. A reader that stops before the
  end of an object (an archive reader at its end marker) gets the verification from `Close`.
- An upload's body must arrive within 60 s plus its declared length at 64 KiB/s, or it ends with
  408. A collection of the object store never makes new leases wait (it takes the exclusive lease
  only when none is held and otherwise skips the round), so one stalled upload cannot stall other
  transfers, captures or artifact publication.
- Manifests are validated before registration; image archives are parsed with `archive/tar`,
  unsafe paths refused, every blob hashed against its name and the index walked to the claimed
  image.

## Credential lifecycle

| Action | Command (on the server host, offline) |
| --- | --- |
| Provision | `aheadloop server credential issue --config server.json --role R --name N [--project P,...] [--allow-approve] [--days 90] --out DIR` |
| Inspect | `aheadloop server credential list --config server.json` |
| Revoke | `aheadloop server credential revoke --config server.json --name N` (effective on the next request; held generations of a worker are lost at once; sessions end within about 2 s) |
| Rotate | issue a new credential with the same name and role, deploy it, revoke the old serial |
| Expiry | client and worker credentials 90 days by default; server certificate 397 days |

Issuance and revocation are audited (`credential.issue`, `credential.revoke`, actor
`offline-ca`). The server persists the registry state it last audited together with each record,
so changes made while it was not running are audited when it starts. A policy approval or worker
lifecycle change is committed before its audit record; an audit record that cannot be committed is
logged, emitted as `audit.failed` and counted in `aheadloop_audit_write_failures_total`.

## Trusted-worker model

Workers are trusted execution infrastructure. The server validates what it can verify (fence,
environment, outputs and manifests, image archives, log completeness). Every fenced call names the
assignment generation and the worker's current, non-empty instance. A compromised worker can
still report a check as passed without running it; there is no cryptographic proof of execution.
Run workers on infrastructure you control, issue one credential per worker, revoke a suspect
worker. Redundant execution on independent workers is not implemented.

Further limits:

- Containers on a worker are not a hostile-tenant boundary. Workers of different projects can
  share hosts and engines; dependency caches are separated per project, not isolated.
- A developer's credential is readable by same-user processes on that machine, including agents.
  Do not grant approval rights to credentials stored where an agent runs.
- The client computes its own workspace identity. The server recomputes the manifest hash and
  verifies received content, but a modified client can register a subset of its own workspace. It
  cannot obtain other projects' content or results, or declare checks passed.
- Locality hints are server-internal. Clients see placement reasons of their own assignments and
  per-worker counts; other projects' assignments are counted in load, never named.
- Anyone with write access to the server's PKI directory can issue credentials.

## Tests

`internal/server/security_test.go` (foreign CA, unregistered and revoked credentials, role
separation, policy protection, client evidence submission, project isolation, digest knowledge),
`internal/server/authz_regression_test.go` (worker output ownership, pool-aware image
identification, CI and approval scope, cross-role names, offline credential audit, fencing,
team-administrator limits, scoped events and status, stalled uploads),
`internal/server/ci_test.go`, `internal/server/organization_test.go`, `internal/pki/pki_test.go`
(expiry, mismatch, key permissions, one role per name, one project per CI credential, concurrent
registry updates from separate processes), `test/e2e/distributed_test.go` (an agent credential's
`policy approve` exits 9).
