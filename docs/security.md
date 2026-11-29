# Security model

This document states what Aheadloop protects, how, and what it does not claim. Design details:
[DISTRIBUTED_SECURITY](architecture/DISTRIBUTED_SECURITY.md),
[KUBERNETES_EXECUTOR](architecture/KUBERNETES_EXECUTOR.md),
[WEB_ADAPTER](architecture/WEB_ADAPTER.md). Reporting vulnerabilities: [SECURITY.md](../SECURITY.md).

## What is not claimed

- **No hostile multi-tenant isolation.** Containers and Pods share a kernel. Pools, quotas and
  project authorization are governance within one trusted organization, not a boundary between
  mutually hostile tenants. For stronger isolation use VM or sandboxed runtimes (on Kubernetes,
  `executor.execution.runtimeClassName`; not tested).
- **No proof of execution.** Workers are trusted infrastructure. Authentication proves which
  worker reported a result, not that the check really ran.
- **No protection against a same-user process in standalone mode.** A coding agent runs as the
  developer and can do anything the developer can, including approving a policy.
- **Not a merge control by itself.** A gate is evidence for one snapshot under one policy. Branch
  protection and required status checks remain the CI system's job ([ci.md](ci.md)).
- **No signed evidence.** Evidence records are sealed with a SHA-256 digest that detects
  corruption and naive edits; it is not a signature.
- **No hermeticity proof.** Result reuse relies on the developer's declaration that an opted-in
  check depends only on its identified inputs.
- **No power-loss durability guarantee.** Crash tests kill processes; durability across power loss
  depends on the storage honouring fsync.
- **No signed artifacts unless stated.** Release archives come with SHA-256 checksums. Image
  signatures and provenance attestations exist only for releases whose page lists them
  ([releasing.md](releasing.md#signing-and-provenance)); locally built candidates have neither.

## Trust boundaries

| Party | Trusted? |
| --- | --- |
| Repository code, check commands, check output | untrusted input to containers |
| Coding agents | untrusted for verification outcomes (they cannot author results), but run with the developer's OS permissions |
| The local user, the daemon, Docker (standalone) | trusted |
| The central server and its state directory | trusted |
| Workers and the Kubernetes executor | trusted infrastructure, fenced and validated |
| Clients (remote mode) | authenticated and authorized per call; their content is verified, their claims about CI context are labels |
| The CA holder | trusted; the CA key stays offline, never in a cluster or on agent machines |

## Verification integrity

- Gates fail closed: missing, pending, invalid or inapplicable evidence never passes. A result for
  an obsolete snapshot never satisfies the current gate. Session state and agent claims are not
  gate inputs.
- Evidence applies only to the request that executed it, joined it while it ran, or recorded an
  eligible, re-validated reuse. Non-cacheable (`reuse: none`) results apply only to their own
  request.
- Workspace `aheadloop.json` changes have no effect until approved; weakening changes need
  `--allow-weakening` and are recorded. Hooks and integrations cannot approve.
- Dependency caches and object-store hits are never evidence.
- Snapshot and artifact content is content-addressed (SHA-256) and verified on every read; a
  mismatch quarantines the object and the affected execution ends without a verdict.

## Standalone mode

| Concern | Mechanism |
| --- | --- |
| Remote access to the daemon | no network listener; HTTP on a Unix socket (`run/aheadloop.sock`, 0600, in a 0700 directory) |
| Other local users | owner-only home (0700), records, logs, hook log and backups (0600) |
| Container privileges | non-root by default, all capabilities dropped, `no-new-privileges`, read-only root, pids/CPU/memory limits, network `none` by default |
| Secrets in containers | no host environment forwarded, no credentials mounted, Docker socket never mounted |
| Secrets in snapshots | git ignore rules plus built-in exclusions (`.env*`, keys, `.netrc`, `.npmrc`, `.ssh/`, `.aws/`, ...). Untracked secret files with other names are captured. |
| Secrets in events and feedback | events carry identifiers, outcomes and timings only; check output sent to agents is redacted (best effort) and bounded |
| Prompt injection through check output | output is labelled untrusted data, never interpreted as instructions |
| Request and input abuse | bounded bodies (1 MiB), unknown fields rejected, bounded queues, sessions, requests, snapshots, events and logs |
| Path traversal | validated ids; snapshot paths with `..`, absolute paths, NUL bytes or escaping symlinks rejected; object store access confined with `os.Root` |
| Browser access | `aheadloop ui`: loopback only, Host allowlist, Origin and Sec-Fetch-Site checks, no CORS, one-time sign-in code in the URL fragment, an in-memory bearer token (no cookie, no storage), read-only allowlisted endpoints, strict CSP |
| Agent configuration | installers write project-local files only, keep unrelated entries, back up first, never touch global agent configuration |

Limitations specific to standalone mode:

- No authentication: any process of the same OS user can use the daemon socket, approve
  policies or obtain a console sign-in link.
- `aheadloop ui` never puts the one-time sign-in code on a command line (other local users can
  read process arguments): it writes the link into an owner-only file in the home's run directory
  (0700) that redirects the browser, opens that file, and removes it after 10 seconds. Verified in
  Chrome; `aheadloop ui --no-open` prints the link instead.
- Docker access is root-equivalent on Linux.
- Missing images are pulled with the host's Docker credentials; pin images by digest.
- `network: bridge` gives a check outbound access; such checks cannot use result reuse.
- "Non-root by default" means: a check without `"user"` runs as the daemon's own uid:gid (part of
  the execution profile). The Docker executor accepts an explicit `"user"` of `0`/`root` (still
  with all capabilities dropped and `no-new-privileges`); the Kubernetes executor refuses root
  and non-numeric users. The same configuration can therefore run as root on Docker and be refused
  on Kubernetes.
- Cache paths and artifact mount paths may use only letters, digits and `. _ @ + - /` (no `..`,
  no `//`): they become fields of Docker's comma-separated `--mount` value, and a separator could
  add another bind source. The Docker executor also refuses separators, quotes and control
  characters in every mount field it builds.
- Dependency caches are written by code under test and can be poisoned. This affects only
  executions that mount them; their results are never reused.
- The object store is not fsynced per object by default (`--durable-objects` to change that);
  a lost or truncated object is detected on read and never produces evidence.

## Distributed mode

- Every endpoint is authenticated with mutual TLS 1.3 against a private CA, then checked against
  the server's credential registry (serial, fingerprint, name, role, expiry, revocation). A
  CA-signed but unregistered certificate is rejected. Go standard library cryptography only.
- Every call is authorized by role and project. Roles: `admin`, `developer`, `ci`, `observer`,
  `worker` ([distributed-deployment.md](distributed-deployment.md#credentials-and-roles)).
- No client endpoint creates or alters results. Results come only from fenced worker calls
  (assignment id, generation, worker instance) and are validated by the server: environment,
  outputs, manifests, sizes, image archives, log completeness.
- Knowing a digest is not access. An object is available to a project only after it was uploaded
  or produced for that project; downloads are scoped to the current assignment or to readable
  artifacts.
- Policy approval needs an administrator or a developer credential issued with `--allow-approve`.
  CI and ordinary developer (agent) credentials cannot approve.
- Organization state is server-owned; client labels never decide authorization or accounting.
  Administrative changes and denied attempts are audited.

Assumptions and limits:

- A compromised worker can report a check as passed without running it. Run workers on
  infrastructure you control, one credential per worker, and revoke suspects.
- Workers of different projects can share hosts and Docker engines; dependency caches are
  separated per project, not isolated.
- A developer's credential is readable by processes running as that developer, including agents.
  Do not grant approval rights to credentials stored where an agent runs.
- A modified client can misreport its own workspace (for example register a subset). It cannot
  obtain other projects' content or results, or declare checks passed.
- The server's PKI directory can issue credentials. Keep it owner-only and off agent machines.
- One server, no high availability.

## Kubernetes

### Execution Pods

Every check runs as a Job in the execution namespace, which enforces Pod Security `restricted`.
Each generated Pod spec is validated before it is sent:

- non-root (uid 65532 or the check's numeric non-root user), all capabilities dropped, no
  privilege escalation, seccomp `RuntimeDefault`, read-only root (the check's `read_only_rootfs`,
  always for trusted containers);
- no host network, PID, IPC, hostPath or host ports; no privileged containers;
- no service-account token; a dedicated service account without RBAC;
- CPU and memory requests equal to limits; bounded `emptyDir` volumes only, plus the Pod Secret;
- scheduling constraints (node selectors, tolerations, affinity, runtime class, priority) come only
  from the operator's Helm values, never from repository configuration.

### Trust separation inside a Pod

A Pod has three containers: `stage` (trusted, init: downloads and verifies inputs), `main` (the
check, untrusted) and `collect` (trusted: uploads declared outputs of a passed execution). They
share the Pod's network namespace, so network policy cannot separate them. Isolation comes from
credential placement:

- The Pod Secret (a random per-Job token, the staging server's certificate and URL) is mounted
  only into `stage` and `collect`. Validation refuses any spec that mounts it into `main`, and
  `main` cannot be mounted over the Secret's path.
- Containers do not share a process namespace, so `main` cannot read the trusted containers'
  files through `/proc`.
- The executor's staging endpoint requires the Job's bearer token on every call. A token grants
  exactly one input download, the collection decision and one output upload of the declared paths
  for that Job. It cannot submit results.
- `collect` reads only the declared output paths through `os.Root` (no symlink escapes), and only
  after the executor decided the execution passed.
- Pass or fail is decided only by the kubelet's terminated state of `main` (exit code,
  `OOMKilled`), read by the executor from the Kubernetes API, never by a file or message the check
  wrote. Only the Job's own Pod counts: its controller owner reference must carry the UID of the
  Job the executor created and its `main` must run the template's command; a Pod with copied labels
  is an error, never a verdict. An existing Job of the same name is adopted only if its spec equals
  the generated one. The image the kubelet reports must be the identified digest (a missing image
  ID is an error). A replacement Pod is never accepted.

NetworkPolicy additionally restricts traffic: execution Pods have no ingress and egress only to
the executor's staging port; checks with `"network": "bridge"` (and build Pods) may also reach DNS
and IPv4 destinations outside the excepted ranges (`executor.execution.network.egressExceptCIDRs`:
private ranges, carrier-grade NAT and link-local `169.254.0.0/16`). No IPv6 egress is admitted.

Cloud instance metadata: on most clouds the node's metadata service answers at `169.254.169.254`
(link-local) and can hand out the node's cloud credentials. The chart always excepts
`169.254.0.0/16`, also when the list is overridden. NetworkPolicy is enforced only by a CNI that
implements it, and some clouds serve metadata at other addresses (for example IPv6 `fd00:ec2::254`
on AWS, unreachable here because no IPv6 egress is admitted); on clouds that support it, also
require session tokens for metadata (IMDSv2 with a hop limit of 1) or use workload identity, and
except any other metadata address in `egressExceptCIDRs`.

### Executor and server privileges

The executor's Role exists only in the execution and build namespaces:

| Resource | Verbs |
| --- | --- |
| `batch/jobs` | create, get, list, watch, delete |
| `pods` | get, list, watch |
| `pods/log` | get |
| `secrets` | create, delete (never get, list or watch) |

No cluster-wide permissions, no Pod creation outside Jobs. "Create Jobs" means running Pods in
those namespaces, bounded by Pod Security admission and, in the build namespace, the admission
policy below. Secrets there are the per-Job Secrets and what the operator adds (pull secrets named
in `imagePullSecrets`). The build policy admits a Secret volume only if it is named after the Pod's
Job label and the Pod's controller reference names that Job, so a Pod created through a Job mounts
only its own Job's Secret; a principal that may create Pods directly could forge that reference,
and any Pod may name the namespace's pull secrets in `imagePullSecrets` (used by the kubelet for
pulls, not readable by the Pod). The server has no Kubernetes API access.

### BuildKit exceptions

Rootless BuildKit with `processSandbox: true` (the default) needs a Pod user namespace, an
unmasked `/proc`, unconfined seccomp and AppArmor and privilege escalation for `newuidmap`
(`processSandbox: false`: see below). These exceptions apply only to the BuildKit
container in the dedicated build namespace, which is labelled Pod Security `privileged`. A
ValidatingAdmissionPolicy bound to that namespace admits only Aheadloop build Pods: required
labels, only the pinned BuildKit and Aheadloop images, only emptyDir volumes and the Pod's own Job
Secret (no projected volumes), no environment taken from Secrets, ConfigMaps or fields, no
ephemeral containers (the policy also matches `pods/ephemeralcontainers`), no `nodeName` at
creation, a controller reference to the Pod's Job, the execution service account, no token, no
host namespaces, no privileged containers, non-root containers, no added capabilities, no host
ports. Build Pods have no registry credentials of their own and push nothing.

With `processSandbox: false` the build Pod runs in the host user namespace (no `hostUsers: false`):
the BuildKit container is uid 1000 on the node, with seccomp and AppArmor unconfined and privilege
escalation allowed, and RUN steps get no separate PID namespace. Prefer the default
(`processSandbox: true`, Pod user namespace) wherever the cluster supports it.

RUN steps have no network unless the check opts in; that is enforced by BuildKit's built-in
Dockerfile frontend. A Dockerfile `syntax` directive or the `BUILDKIT_SYNTAX` build argument would
select another frontend image chosen by the repository, so both executors refuse such builds
before building (Docker and Kubernetes alike).
Details: [kubernetes.md](kubernetes.md#image-builds-with-rootless-buildkit).

### Server state

One server replica writes the state, guarded by the StatefulSet replica count,
`ReadWriteOncePod` and an exclusive file lock. The PKI Secret holds the CA certificate, the server
certificate and key and the credential registry, never the CA key. `/metrics` requires a bearer
token; probes carry no data.

## CI

CI credentials (`ci` role) name their projects explicitly, start only CI sessions and cannot
approve policies. `aheadloop ci verify` binds the snapshot to the Git commit it claims and refuses
a checkout that differs. The CI context (repository, run, pull request) is recorded as a claim of
the credential holder, not verified against the forge. See [ci.md](ci.md#security-assumptions).
