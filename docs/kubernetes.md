# Kubernetes

The Helm chart in `deploy/helm/aheadloop` installs the central server and a Kubernetes executor:
a worker whose backend runs every check as a Kubernetes Job instead of a Docker container. The
executor registers with the server over mTLS like any worker; the server's engine still decides
policy, scheduling, quotas, identity and gates. Design and security details:
[KUBERNETES_EXECUTOR](architecture/KUBERNETES_EXECUTOR.md).

| Component | Workload | Namespace | Kubernetes API access |
| --- | --- | --- | --- |
| Central server | StatefulSet, exactly one replica, one PVC | release namespace | none (no token mounted) |
| Kubernetes executor | Deployment, one replica per worker credential, `Recreate` | release namespace | a Role in the execution namespaces only |
| Check executions | one Job per assignment generation | `aheadloop-exec` (Pod Security `restricted`) | none |
| Image builds (optional) | one rootless BuildKit Job per build | `aheadloop-build` | none |

Docker workers on other hosts can register with the same server.

Tested on a local three-node kind cluster (Kubernetes 1.37, containerd, arm64). No managed or
cloud cluster has been tested. The chart declares Kubernetes 1.30 or later; compatibility beyond
the tested cluster is not claimed.

## Prerequisites

- `kubectl`, `helm` 3.12 or later, a cluster with a NetworkPolicy-enforcing CNI.
- A StorageClass. The default access mode is `ReadWriteOncePod`; for drivers without it set
  `server.persistence.accessMode=ReadWriteOnce` (the server's state lock still enforces one
  writer).
- The Aheadloop image in a registry the nodes can pull from, referenced **by digest**. The release
  image is `ghcr.io/mihnk/aheadloop:0.1.0-alpha.2@sha256:fd9f082a4d8d750a181adf91076b19cb97f5425627105169e9a06e0525b5ab52` (linux/amd64, linux/arm64; signed, with
  build provenance: see the release page). To build and push your own instead, use the release
  script ([releasing.md](releasing.md)); the push is by digest and fails unless the pushed
  index is the one built:

  ```bash
  scripts/release-image.sh --version 0.1.0-alpha.2 --out dist-image --push REGISTRY/aheadloop
  docker buildx imagetools create -t REGISTRY/aheadloop:0.1.0-alpha.2 REGISTRY/aheadloop@sha256:INDEX
  ```

  Only the `linux/arm64` image has run on a cluster. The `linux/amd64` image has run only under
  emulation on an arm64 machine (version, notices and the server's health endpoints), never on
  an amd64 node. For a local kind cluster, `scripts/demo-k8s-install.sh` builds the image (or uses
  `AL_IMAGE`, for example a release candidate), loads it into the nodes and records its digest
  without a registry.
- Check images referenced by digest (`golang:1.27-alpine@sha256:...`). The executor refuses tags.

## Credentials

The CA holder runs this on a trusted machine, not an agent machine. The CA key never enters the
cluster.

```bash
aheadloop server init --dir ./aheadloop-ca \
  --hosts aheadloop.aheadloop.svc,aheadloop.aheadloop.svc.cluster.local,localhost,127.0.0.1
aheadloop server credential issue --config ./aheadloop-ca/server.json --role worker --name k8s-exec --out ./k8s-exec
aheadloop server credential issue --config ./aheadloop-ca/server.json --role admin --name ops-admin \
  --server https://127.0.0.1:8443 --out ./ops-admin
aheadloop server credential issue --config ./aheadloop-ca/server.json --role developer --name alice \
  --project payments --server https://127.0.0.1:8443 --out ./alice

kubectl create namespace aheadloop
# The server's PKI without the CA key (ca-key.pem stays in ./aheadloop-ca)
kubectl -n aheadloop create secret generic aheadloop-pki \
  --from-file=./aheadloop-ca/pki/ca.pem --from-file=./aheadloop-ca/pki/server.pem \
  --from-file=./aheadloop-ca/pki/server-key.pem --from-file=./aheadloop-ca/pki/access.json
kubectl -n aheadloop create secret generic aheadloop-exec-credential \
  --from-file=./k8s-exec/ca.pem --from-file=./k8s-exec/cert.pem --from-file=./k8s-exec/key.pem
head -c 32 /dev/urandom | xxd -p -c 64 > metrics-token
kubectl -n aheadloop create secret generic aheadloop-metrics --from-file=token=metrics-token
```

`--hosts` must name the Service (`<release>.<namespace>.svc`) and every name clients use
(`127.0.0.1` for `kubectl port-forward`, or an internal load balancer name you add).

Issuing or revoking a credential later changes `access.json`. Re-apply the PKI Secret; the kubelet
refreshes the mounted file and the server reloads it:

```bash
kubectl -n aheadloop create secret generic aheadloop-pki --from-file=... --dry-run=client -o yaml | kubectl apply -f -
```

## Install

```yaml
# values.yaml (example)
image: {repository: ghcr.io/mihnk/aheadloop, tag: 0.1.0-alpha.2, digest: "sha256:fd9f082a4d8d750a181adf91076b19cb97f5425627105169e9a06e0525b5ab52"}
server:
  pkiSecret: aheadloop-pki
  persistence: {storageClass: "", size: 50Gi}
metrics: {enabled: true, tokenSecret: aheadloop-metrics}
executor:
  credentialSecret: aheadloop-exec-credential
  platform: linux/amd64          # platform of the execution nodes (required)
  cluster: prod-eu-1             # display name
  slots: 16                      # concurrent Jobs
  cpus: 32                       # CPU the executor may reserve
  memoryMB: 65536
  execution:
    nodeSelector: {pool: verification}
    tolerations: [{key: verification, operator: Exists, effect: NoSchedule}]
    equivalentNodes: true        # only for a homogeneous pool (see below)
```

Result reuse on Kubernetes: the execution identity covers the image digest, platform, the
executor's Pod settings and node selector, but not the node's kernel or container runtime (a
namespaced executor cannot read Node objects, and no cluster-wide permission is granted for it).
So results executed on Kubernetes are **not reused** unless the operator states that every node
the executions may run on is equivalent: `executor.execution.equivalentNodes: true`. Set it only
for one homogeneous node pool (same OS image, kernel and container runtime), selected with
`nodeSelector`; keep it false for mixed pools. Without it, every check executes for every request
(in-flight sharing of identical executions still applies).

```bash
helm lint deploy/helm/aheadloop -f values.yaml
helm upgrade --install aheadloop deploy/helm/aheadloop -n aheadloop -f values.yaml
kubectl -n aheadloop rollout status sts/aheadloop-server
kubectl -n aheadloop rollout status deploy/aheadloop-executor
```

Every value is documented in `deploy/helm/aheadloop/values.yaml`. `values.schema.json` refuses
`server.replicas` other than 1, tags without digests where digests are required, and invalid
namespaces. Notable values:

| Value | Default | Meaning |
| --- | --- | --- |
| `server.config.*` | as `server.json` | `maxParallel`, `maxSessions`, `maxRequests`, `maxQueue`, `objectsMaxMB`, lease and retention settings |
| `server.service.type` | `ClusterIP` | nothing is exposed outside the cluster by default |
| `server.networkPolicy.clients` | `[]` | NetworkPolicy peers allowed to reach the API port besides the executor |
| `executor.maxPending` | 4 | Jobs not yet running before the executor withholds slots |
| `executor.createPerSecond`, `createBurst` | 2, 4 | Job creation pacing |
| `executor.unschedulableTimeoutSeconds`, `imagePullTimeoutSeconds` | 600, 180 | when a pending Job becomes an error |
| `executor.execution.runtimeClassName` | `""` | a sandboxed runtime (gVisor, Kata) for stronger isolation; not tested |
| `executor.execution.network.egressExceptCIDRs` | private ranges and link-local `169.254.0.0/16` | IPv4 destinations checks with `"network": "bridge"` and build Pods may not reach; the chart always adds `169.254.0.0/16` (cloud instance metadata, see below) |
| `executor.buildkit.enabled` | `false` | rootless BuildKit image builds (below) |

Developer access (the Service is `ClusterIP`):

```bash
kubectl -n aheadloop port-forward svc/aheadloop 8443:8443 &
AHEADLOOP_HOME=./alice aheadloop remote status
```

To reach the server from elsewhere (developers, CI runners), add your own internal Service or
ingress with TLS passthrough (the server terminates mutual TLS itself) and allow it in
`server.networkPolicy.clients`.

## Versions

The chart version and its `appVersion` are the Aheadloop version (`0.1.0-alpha.2`); a chart
deploys the image of the same version, pinned by `image.digest`. `aheadloop version` in the
server or executor Pod (and the `Aheadloop-Server` response header) reports the running version
and whether it is a release or a development build. Workers and clients negotiate the protocol
(`aheadloop.worker/v1`, `aheadloop.client/v1`); `aheadloop remote status` shows both sides.
Alpha releases make no compatibility promise for values, state or protocols between versions.

## Upgrade and rollback

```bash
helm upgrade aheadloop deploy/helm/aheadloop -n aheadloop -f values.yaml --set image.digest=sha256:NEW
helm history aheadloop -n aheadloop
helm rollback aheadloop REVISION -n aheadloop
```

- The old server Pod terminates (active requests are interrupted, never passed) before the new
  one starts and recovers the journal.
- The executor uses `Recreate`. The new instance deletes the old instance's Jobs at start;
  checks with `"retry": "lost"` are reassigned, others end interrupted.
- The state format is versioned (`state/FORMAT`). A binary that does not know a newer format
  refuses to open it. Rolling back across a format change needs the backup taken before the
  upgrade.

## Backup and restore

The PVC `state-aheadloop-server-0` holds everything authoritative: the journal and records, the
object store, snapshots, events, object ownership and logs.

```bash
kubectl -n aheadloop scale sts/aheadloop-server --replicas=0   # clean stop: the journal is checkpointed
# snapshot the volume (CSI VolumeSnapshot) or copy it with a helper Pod that mounts the PVC
kubectl -n aheadloop scale sts/aheadloop-server --replicas=1
```

A CSI snapshot of a running server is a crash image; the journal recovers acknowledged
transactions from crash images (tested with copied crash images, not with a CSI snapshotter).
Restore by creating the PVC from the snapshot under the same claim name before the server starts.
Back up the CA directory separately and offline.

## Single writer

Three independent guards keep one process writing the state:

1. The StatefulSet has exactly one replica (the chart refuses more).
2. `ReadWriteOncePod`: a second Pod mounting the claim stays Pending.
3. An exclusive `flock` on `state/LOCK` (and `run/server.lock`): a second process fails with
   "the state directory is in use by another process". `flock` is reliable on local and block
   file systems; do not use NFS-backed `ReadWriteMany` volumes for state.

This is not high availability. Kubernetes restarts a failed Pod, and the restart recovers the
durable state.

## Probes, termination, storage failure

- Startup and readiness: `GET /readyz` on the ops port (started, not stopping, store not failed).
  Liveness: `GET /healthz`. Neither carries data or needs authentication.
- SIGTERM: the server stops accepting work, interrupts active requests, checkpoints the journal
  and exits (`terminationGracePeriodSeconds` 60).
- A journal write or fsync error fail-stops the server: readiness fails, the process exits non-zero,
  Kubernetes restarts it and it recovers the durable state. A volume that is still full keeps it
  unready: expand the PVC or free space.

## Metrics

With `metrics.enabled=true` and `metrics.tokenSecret`, the server serves Prometheus metrics on the
ops port (9090) at `/metrics`, with `Authorization: Bearer <token>`. Without a token the endpoint
is disabled. `metrics.scrapers` lists the namespaces the NetworkPolicy admits;
`metrics.serviceMonitor.enabled=true` renders a ServiceMonitor (Prometheus Operator CRDs needed).
Metric reference and alerting suggestions: [METRICS](architecture/METRICS.md).

Useful scaling signals: `aheadloop_checks_queued{held_by="capacity"}` (work waiting for
compatible capacity; `held_by="quota"` is governance, which scaling cannot help),
`aheadloop_kubernetes_workloads{state="unschedulable"}` and `aheadloop_kubernetes_withheld_slots`.
There is no custom autoscaler. A cluster autoscaler reacts to unschedulable execution Pods as for
any Pod (not tested). More executor capacity means more executor releases, each with its own
worker credential.

## Image builds with rootless BuildKit

```yaml
executor:
  buildkit:
    enabled: true
    image: moby/buildkit:rootless@sha256:...   # pin a digest
    version: v0.35.1                           # recorded in the builder identity
    namespace: aheadloop-build
    cacheSizeMB: 4096                          # BuildKit state emptyDir bound
    outputMB: 4096                             # output emptyDir bound
    processSandbox: true                       # RUN steps in their own PID namespace (recommended)
    admissionPolicy: true                      # ValidatingAdmissionPolicy for the build namespace
```

Each `"kind": "image"` check runs as one Job in the build namespace: the trusted `stage` container
stages the verified build context, `main` runs `buildctl-daemonless.sh` (a private BuildKit daemon
for this build only) and `collect` uploads the output archive. There is no shared build daemon and
no network endpoint to protect; the build cache lives in the Pod's bounded `emptyDir`.

The BuildKit container, and only it, needs exceptions to the restricted profile:

| Setting | Value | Why |
| --- | --- | --- |
| `hostUsers` (Pod) | `false` (only with `processSandbox: true`) | the Pod runs in its own user namespace; container uids are unprivileged on the node |
| `procMount` | `Unmasked` | the sandbox mounts a fresh `/proc` for RUN steps |
| seccomp and AppArmor | `Unconfined` | `unshare` and `mount` for the sandbox's namespaces |
| `allowPrivilegeEscalation` | `true` | `newuidmap`/`newgidmap` are setuid in the image |
| `runAsUser` | 1000 | the image's rootless user |
| `/etc/subuid`, `/etc/subgid` | `user:1001:64535` | projected from the build's Pod Secret (only these two keys, never the token), inside the Pod's 65536 ids |
| privileged, added capabilities, host namespaces, hostPath | never | |

Because these exceptions exceed Pod Security `baseline`, the build namespace is labelled
`enforce: privileged` (`warn`/`audit: baseline`). The chart therefore installs a
ValidatingAdmissionPolicy bound to that namespace that admits only Aheadloop build Pods: the
`managed-by` and build-kind labels, only the pinned BuildKit image (`main`) and the pinned
Aheadloop image (`stage`, `collect`), only the Pod's own Job Secret, the execution service account,
no token, no host namespaces, only emptyDir and Secret volumes (no projected volumes), no
environment from Secrets, ConfigMaps or fields, no ephemeral containers (it also matches
`pods/ephemeralcontainers` updates), no `nodeName` at creation, a controller reference to the
Pod's Job, no privileged container, every container non-root, no added capabilities, no host
ports. The policy does not restrict `imagePullSecrets`: a build Pod may name the namespace's pull
secrets (the kubelet pulls with them; the Pod cannot read them), and a principal that may create
Pods directly in the namespace could forge the controller reference and mount another Job's
Secret. Grant nobody else Pod or Job creation there. Keep the namespace dedicated to
builds and, where policy requires, on a separate node pool (`executor.execution.nodeSelector`
applies to builds too).

The cluster must support Pod user namespaces (Kubernetes 1.33 or later with a runtime and kernel
that support idmapped mounts). Otherwise `processSandbox: false` works without the user namespace
and unmasked `/proc`, but the Pod then runs in the host user namespace (BuildKit's uid 1000 is uid
1000 on the node, with seccomp and AppArmor unconfined and privilege escalation allowed) and RUN
steps share the PID namespace with BuildKit: much weaker isolation.

Outputs and limits:

- `"output": "oci"`: an OCI layout archive; its identity is computed from the archive (every blob
  verified). BuildKit provenance is kept inside the archive.
- `"output": "image"` (default): a Docker-loadable archive. Consuming it with `image_from` works
  on Docker workers, not on the Kubernetes executor.
- Nothing is pushed; build Pods have no registry credentials.
- Build Pod limits equal the check's `cpus` and `memory_mb`. A build with `"limits": "enforced"`
  runs here when it asks for at least 0.25 CPU and 512 MB.
- RUN steps have no network unless the check sets `"network": "bridge"`. BuildKit pulls base images
  (build Pods may reach DNS and IPv4 destinations outside the excepted ranges). The no-network
  rule is enforced by BuildKit's built-in Dockerfile frontend, so a Dockerfile `syntax` directive
  (`# syntax=...`, in any comment style) and the `BUILDKIT_SYNTAX` build argument are refused.
- Cloud instance metadata (`169.254.169.254` on most clouds) can hand out the node's cloud
  credentials. The egress policy always excepts link-local `169.254.0.0/16` and admits no IPv6
  egress. This needs a CNI that enforces NetworkPolicy; where the cloud supports it, also require
  metadata session tokens with a hop limit of 1 (IMDSv2) or use workload identity, and add any
  other metadata address of your cloud to `egressExceptCIDRs`.
- Timeout and cancellation delete the Job. Builds are never reused as completed results.

## Uninstall

```bash
helm uninstall aheadloop -n aheadloop                     # keeps the PVC (StatefulSet claims are retained)
kubectl -n aheadloop delete pvc state-aheadloop-server-0  # only to destroy the state
kubectl delete namespace aheadloop aheadloop-exec aheadloop-build
```

With `createNamespace: true`, `helm uninstall` removes the execution namespaces with their Jobs.

## Local cluster for development

```bash
scripts/k8s-kind-up.sh            # three-node kind cluster "aheadloop-dev" on the local Docker engine
scripts/demo-k8s-install.sh       # build and load the image, install the chart
AHEADLOOP_K8S_E2E=1 go test -count=1 -timeout 60m -run K8s ./test/e2e
scripts/k8s-kind-down.sh
```

The demo and test scripts approve synthetic projects on throwaway servers only.

## Not supported on Kubernetes

- `image_from` (running a built image would need a registry push, which Aheadloop never does);
  such checks run on Docker workers.
- Persistent dependency caches: every execution gets empty cache directories.
- More than one server replica, and horizontal autoscaling of executors.
- Node container-runtime versions are not part of the identity. Results are therefore reused
  only when the operator declares the execution nodes equivalent
  (`executor.execution.equivalentNodes`, default `false`).

## Troubleshooting

| Symptom | Where to look | Typical cause |
| --- | --- | --- |
| executor not ready, `register: ... not reachable` | `kubectl logs deploy/aheadloop-executor` | server not ready yet; NetworkPolicy; wrong `executor.serverName` |
| `registration refused: ... credential` | executor log | the worker credential is not in the server's `access.json` yet: re-apply the PKI Secret and wait for the kubelet refresh |
| `client credential ... readable by other users` | executor or server log | key mounted with group or other permission bits |
| check `error: unschedulable: 0/3 nodes are available...` | check reason; console Workers page | CPU or memory larger than any node; taints; node selector |
| check `error: image ... could not be pulled` | check reason | tag instead of digest; private registry without `imagePullSecrets` |
| check `interrupted: the Pod was disrupted...` | check reason | eviction, preemption, node drain; reassigned with `"retry": "lost"` |
| slots "withheld" | console Workers page, `aheadloop_kubernetes_withheld_slots` | Kubernetes is not starting Jobs: capacity, quota or scheduling |
| server not ready after a restart | server log `fatal: ... storage` | full or failing volume |
| build `error ... operation not permitted` | build log | no Pod user namespace support |

Execution Pods carry the labels `aheadloop.mihnk.org/{assignment,generation,job,kind,worker,instance}`:

```bash
kubectl -n aheadloop-exec get jobs,pods -l app.kubernetes.io/managed-by=aheadloop -o wide
```
