# Kubernetes executor

Implemented in `internal/kube`, `internal/executor/kube` and the internal `aheadloop kube-pod`
entry point. Installation and operations: [kubernetes.md](../kubernetes.md). Security summary:
[security.md](../security.md#kubernetes).

## Shape

The Kubernetes executor is an ordinary worker whose backend creates Jobs instead of Docker
containers. It registers over mTLS like any worker, receives assignment generations after the
engine applied policy, scheduling, quotas and pools, and reports fenced results that the server
validates. It is a worker backend, never a second engine.

```
 server (StatefulSet)         executor (Deployment)                       execution namespace
 engine: requests, policy,  mTLS  worker loop: acquire, fetch and   Jobs API  Job al-<assignment>-g<gen>
 quotas, fairness, identity ----> verify inputs, result      ------------->   + stage   (trusted, init)
 generations, evidence,     <---- staging server (TLS, per-Job                + main    (the check, untrusted)
 gates                            token) <---------- stage/collect ---------- + collect (trusted)
```

Aheadloop decides requests, policy, scheduling priority, quotas, identity, generations,
cancellation, evidence and gates. Kubernetes decides Pod placement and runs and limits containers.

## One execution

1. The executor materializes the verified inputs exactly as a Docker worker does.
2. It creates the Job `al-<assignment>-g<generation>` (deterministic: a retried create finds its
   own Job, another generation never does), then a Secret of the same name owned by the Job,
   holding a random per-Job token and the staging server's certificate and URL. The executor can
   create and delete Secrets, never read them.
3. `stage` (Aheadloop image, init container) downloads the inputs once with the token over TLS
   pinned to that certificate, verifying every file's SHA-256 while writing it.
4. `main` runs the check's command in the check's image, pinned by digest, as a non-root uid, with
   the workspace, read-only artifacts, an empty `/tmp`, empty cache directories, and the check's
   CPU and memory as requests and limits. It mounts no Secret and no service-account token.
5. The executor watches the Pod. Only the Job's own Pod counts: its controller owner reference
   must carry the UID of the Job the executor created, and its `main` must run the template's
   command and arguments; a Pod with copied labels ends the execution as an error. Only the
   kubelet's terminated state of `main` (exit code, `OOMKilled`), read from the Kubernetes API,
   decides passed or failed. The image the kubelet reports must be the identified digest; a
   missing image ID is an error.
6. `collect` waits for the executor's decision. Only a passed execution with declared outputs is
   collected: the collector reads the declared paths through `os.Root` (no symlink escapes; it
   cannot be led to the Pod Secret) and uploads them once. The executor extracts them confined to
   the workspace, bounded by `max_mb`, and publishes them with the normal artifact rules. A build
   output must be one regular file (never a link or directory); the executor opens it without
   following links.
7. Logs are followed from the Kubernetes API while `main` runs (bounded, hashed) and read again in
   full if the stream broke.
8. The executor deletes the Job (and with it Pod and Secret) after logs, outputs and terminal state
   were collected; `ttlSecondsAfterFinished` (1 h) is a safety net.

## Trust separation in the Pod

The three containers share the Pod's network namespace, so NetworkPolicy cannot separate them.
Isolation comes from credential placement and the staging endpoint's authentication:

- The Pod Secret is mounted only into `stage` and `collect`. `validate` refuses a spec that mounts
  it into `main`; repository-controlled mount targets may not cover the Secret's path, `/tmp` or the
  workspace root.
- The Pod does not share a process namespace between containers.
- The staging endpoint requires the Job's bearer token (constant-time comparison). A token can
  download that Job's inputs once, read the collection decision, and upload the declared outputs
  once. It cannot submit results: results go from the executor to the server over mTLS, fenced and
  validated by `validateResult`.
- NetworkPolicy additionally restricts egress: execution Pods reach only the executor's staging
  port; checks with `"network": "bridge"` and build Pods also reach DNS and IPv4 destinations
  outside the excepted ranges (private ranges and link-local `169.254.0.0/16`, the cloud instance
  metadata address; the chart always excepts link-local). No IPv6 egress is admitted.

## Pod security

| Control | Execution Pods | Build Pods |
| --- | --- | --- |
| non-root (`runAsNonRoot`, uid 65532 or the check's numeric non-root user) | yes | BuildKit uid 1000 |
| capabilities dropped (`ALL`), none added | yes | trusted containers yes; BuildKit none added |
| `allowPrivilegeEscalation: false` | yes | trusted yes; BuildKit **true** (setuid `newuidmap`) |
| seccomp `RuntimeDefault` | yes | trusted yes; BuildKit **Unconfined** (and AppArmor Unconfined) |
| read-only root file system | the check's `read_only_rootfs` (default on); trusted always | trusted yes |
| host network, PID, IPC, hostPath, host ports, privileged | never (refused by `validate`) | never; also enforced by the admission policy |
| service-account token | not mounted; dedicated service account without RBAC | same |
| Pod user namespace | no | with `processSandbox: true` (default): **yes** (`hostUsers: false`) with unmasked `/proc`; with `processSandbox: false`: **no**, the Pod runs in the host user namespace (BuildKit uid 1000 is uid 1000 on the node) with seccomp and AppArmor unconfined and no PID sandbox for RUN steps |

- Every generated spec passes `validate` (`pod.go`) before it is sent.
  `TestForbiddenPodConfigurationsAreRejected` shows privileged containers, host namespaces,
  hostPath (including the Docker socket), added capabilities, privilege escalation, root, mounted
  tokens, other service accounts, the Pod Secret in the check container, missing limits,
  unconfined seccomp, unmasked `/proc`, sidecars, pinned nodes, retries and unbounded `emptyDir`
  all refused.
- Repository configuration contributes only the image (digest-pinned), command, environment
  (validated names, literal values), resources, timeout, network opt-in and validated mount
  targets. Node selectors, tolerations, affinity, runtime class and priority come only from the
  operator's Helm values.
- The execution namespace enforces Pod Security `restricted`, so even a compromised executor cannot
  create privileged Pods there.
- The BuildKit exceptions apply only to its container in the build namespace, which a
  ValidatingAdmissionPolicy restricts to Aheadloop build Pods with pinned images, required labels,
  only emptyDir volumes and their own Job Secret, no environment references, no ephemeral
  containers (also matched on `pods/ephemeralcontainers`), no `nodeName` and a controller
  reference to their Job ([kubernetes.md](../kubernetes.md#image-builds-with-rootless-buildkit)).
- Builds use only BuildKit's built-in Dockerfile frontend: a Dockerfile `syntax` parser directive
  (any comment style, JSON headers) and the `BUILDKIT_SYNTAX` build argument are refused before a
  Job exists, since a selected frontend decides how RUN steps run, network mode included.
- Do not weaken either set of controls to make something work; record the problem instead.

## RBAC

The executor's Role, in the execution and build namespaces only:

| Resource | Verbs | Why |
| --- | --- | --- |
| `batch/jobs` | create, get, list, watch, delete | the workloads |
| `pods` | get, list, watch | state and reasons |
| `pods/log` | get | logs |
| `secrets` | create, delete | the per-Job credential; never get, list or watch |

No direct Pod creation, no Secret reads in any namespace, nothing in other namespaces, nothing
cluster-wide. The effective privilege of "create Jobs" is running Pods in those namespaces, bounded
by Pod Security admission and the build admission policy. Secrets in these namespaces are the
per-Job Secrets (token, staging certificate and URL, id map) and whatever the operator adds, such as
the pull secrets named in `imagePullSecrets`. In the build namespace the policy admits a Secret
volume only if it is named after the Pod's Job label and the Pod's controller reference names a Job
of that name, so a Pod created through a Job mounts only its own Job's Secret. It does not cover
everything: a principal that may create Pods directly can forge the controller reference (and with
it mount another Job's Secret), and any Pod may name the namespace's pull secrets in
`imagePullSecrets` (the kubelet then pulls with them; the Pod cannot read them). The executor
itself cannot create Pods directly. The server has no Kubernetes API access.

## Reconciliation

The executor lists and then watches its Pods per namespace (label selector of its worker name),
with rate-limited requests (20 QPS, burst 40, 30 s timeouts), retries only for idempotent calls, a
re-list after 410 and backoff on errors. Each execution follows its Job to one outcome:

| Observation | Outcome |
| --- | --- |
| `main` terminated, exit 0 | passed, then collection |
| `main` terminated, non-zero | failed (`exit code N`) |
| `OOMKilled` | failed (out of memory, with the limit) |
| exit 137 not caused by Aheadloop; `StartError`, `ContainerCannotRun` | error |
| Pod `Unschedulable` | waits; error after `unschedulableTimeoutSeconds` with the scheduler's message |
| `ErrImagePull`/`ImagePullBackOff` | error after `imagePullTimeoutSeconds`; `InvalidImageName` at once |
| `CreateContainerConfigError` and similar | error after 30 s |
| stage container failed | error |
| `DisruptionTarget`, Pod failed before `main` ended, Pod deleting | interrupted (a lost generation: reassigned if `"retry": "lost"`) |
| a second Pod for the Job | interrupted, never accepted (`backoffLimit: 0`, `podReplacementPolicy: Failed`) |
| Job deleted outside Aheadloop | interrupted |
| Job `DeadlineExceeded` or the check timeout | timed out; Job deleted |
| cancellation | cancelled; Job deleted (wins over a simultaneous completion) |
| API unavailable longer than 300 s | interrupted |
| a Pod with the Job's labels whose controller reference is not the created Job's UID, or whose `main` runs another command | error, never accepted |
| `main` terminated without an image ID | error (the image that ran cannot be verified) |
| a Job of the same name not created by this instance | error, never adopted |
| a Job of the same name of this instance and generation (a create whose response was lost) | adopted only if its spec equals the generated one (canonical encoding; quantities and raw JSON by value); otherwise error, never adopted |
| server restart | generations released; results discarded; Jobs deleted |
| executor restart | the new instance deletes every Job of earlier instances before registering |

Tests: `internal/executor/kube/reconcile_test.go` (a fake API for every row), `pod_test.go`;
real cluster: `AHEADLOOP_K8S_E2E=1 go test -count=1 -run K8s ./test/e2e`.

## Capacity

There is no custom autoscaler. A Job exists only after the engine dispatched an assignment
generation, so a large queue stays in Aheadloop's queue (with its fairness) instead of becoming a
Pod storm. Bounds: `slots` concurrent Jobs per executor; beyond `maxPending` Jobs not yet running,
the executor advertises fewer slots (withheld); a token bucket (`createPerSecond`, `createBurst`)
paces creation. Demand signals for external autoscalers are exported as metrics
([METRICS](METRICS.md)). One executor replica per worker credential; one server replica.

## Identity

Executor `kubernetes`, runtime `kubernetes <API gitVersion> <platform>`, profile
`kubernetes/v3;uid=...;seccomp=RuntimeDefault[;runtimeClass=...][;node:<key>=<value>...];pod=sha256:<digest>`,
image ID = the pinned digest. The `pod` digest is a canonical encoding of the node affinity,
tolerations, priority class and `emptyDir` size limits (build Pods, profile
`kubernetes-buildkit/v3`: also the BuildKit state and output limits): Pods placed or bounded
differently never share an identity.
Docker and Kubernetes classes are never equivalent (no reuse across them). Node container-runtime
versions inside one cluster are not part of the identity.

Not supported: `image_from` (it would need a registry push), persistent dependency caches.

## Why not client-go

The executor needs a few calls on three resources. `client-go` would add the Kubernetes API
machinery (dozens of transitive modules and a much larger binary, also for the standalone CLI).
`internal/kube` implements only typed Job/Pod/Secret subsets, list, watch with resource versions,
logs, a rate limiter, bounded responses and in-cluster service-account authentication, with the
standard library. Only `internal/executor/kube` uses it. Do not grow it into a general client;
adding client-go needs a justified decision.
