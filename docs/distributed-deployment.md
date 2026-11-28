# Distributed deployment

One binary has three roles. Standalone mode (the local daemon) stays the default; nothing here
is needed for it.

| Role | Command | Owns | Needs Docker |
| --- | --- | --- | --- |
| Client | every ordinary command, with a `client.json` in `"mode": "remote"` | the workspace: hashing, uploading missing content, agent hooks, waiting, the gate of its workspace | no |
| Central server | `aheadloop server start --config server.json` | sessions, approved policies, requests, scheduling, assignments, evidence, gates, artifacts, the shared object store, organization state | no |
| Worker | `aheadloop worker start --config worker.json` | execution: input materialization, Docker or BuildKit, resource limits, output upload | yes (or Kubernetes: [kubernetes.md](kubernetes.md)) |

The server runs the same verification engine as the daemon; workers only execute what it
assigns. Remote mode never falls back to local execution: if the server is unreachable, nothing
is verified (exit 3). Architecture: [DISTRIBUTED_ARCHITECTURE](architecture/DISTRIBUTED_ARCHITECTURE.md).

## Setup: one server, two workers, one developer

```bash
# Build once (one binary for every role; make build omits the web console)
make build-ui

# Server host: PKI and configuration. --hosts lists every name and IP clients and workers use.
aheadloop server init --dir /srv/aheadloop --hosts server.example.internal,10.0.0.5 --listen 0.0.0.0:8443

# Server host: issue credentials offline (the CA key never leaves this host)
S=https://server.example.internal:8443
aheadloop server credential issue --config /srv/aheadloop/server.json --role worker    --name w1 --out ./w1 --server $S
aheadloop server credential issue --config /srv/aheadloop/server.json --role worker    --name w2 --out ./w2 --server $S
aheadloop server credential issue --config /srv/aheadloop/server.json --role developer --name alice --project go-service --out ./alice --server $S
aheadloop server credential issue --config /srv/aheadloop/server.json --role admin     --name ops --out ./ops --server $S

# Server host: run the server
aheadloop server start --config /srv/aheadloop/server.json

# Each worker host (Docker running): copy its bundle, adjust worker.json, run
aheadloop worker start --config ./w1/worker.json

# Developer machine: install the bundle as the client configuration
mkdir -p ~/.aheadloop && cp alice/* ~/.aheadloop/      # or: export AHEADLOOP_CLIENT_CONFIG=/path/alice/client.json
aheadloop remote status                                # mode, server, identity, protocol compatibility

# An administrator approves the project's policy (never with an agent's credential)
cd ~/src/go-service && AHEADLOOP_CLIENT_CONFIG=/secure/ops/client.json aheadloop policy approve

# Developer or agent: the usual commands now use the server
aheadloop session start --agent claude-code
aheadloop verify --async && aheadloop wait && aheadloop gate
aheadloop worker list
aheadloop ui                                           # the local console reads the server through the loopback adapter
aheadloop integration install claude-code              # hooks use the same client configuration
```

`scripts/demo-remote-execution.sh` runs the same shape on one machine with temporary state and
loopback addresses.

Each bundle contains `ca.pem`, `cert.pem`, `key.pem` and either `client.json` or (role `worker`)
`worker.json`. Keys are written with mode 0600 and refused if group- or world-readable.
Configuration fields: [configuration.md](configuration.md#serverjson).

## Credentials and roles

```bash
aheadloop server credential issue --config server.json --role R --name N [--project P,...] [--allow-approve] [--days 90] [--server URL] --out DIR
aheadloop server credential list --config server.json
aheadloop server credential revoke --config server.json --name N     # effective on the next request
```

| Role | For | Can |
| --- | --- | --- |
| `admin` | operators | everything, including policy approval, organization changes, worker drain/disable/enable, pruning |
| `developer` | a developer and the agents using that developer's credential | own sessions in authorized projects: submit, wait, cancel, gate, hooks; read project state. Policy approval only if issued with `--allow-approve`. |
| `ci` | CI jobs (`aheadloop ci verify`) | CI sessions of exactly one named project (one CI credential per project; `*` is refused); never policies or team memberships ([ci.md](ci.md)) |
| `observer` | dashboards, the console | read the state of authorized projects |
| `worker` | execution infrastructure | register, take assignments, submit fenced results; never a client |

- `--project` takes a comma-separated list, or `*` (a CI credential takes exactly one project). A
  developer or observer credential without projects gets access only through team memberships.
  `--allow-approve` covers only the projects the credential names, never projects a team
  membership adds.
- A name keeps its role: issuing an existing name (also a revoked one) under another role is
  refused.
- Client and worker credentials default to 90 days; the server certificate to 397 days.
- Rotate by issuing a new credential with the same name and role, deploying it, then revoking the
  old one.
- Issuing and revoking may run concurrently (the registry is locked across processes and replaced
  atomically). Changes made while the server is stopped are audited when it starts.
- Administrator credentials print a warning when issued. Never place them where an agent runs.
- The server's `pki/` directory (CA key and the credential registry `access.json`) can issue
  credentials: keep it owner-only and off developer and agent machines.

Security model: [DISTRIBUTED_SECURITY](architecture/DISTRIBUTED_SECURITY.md) and
[security.md](security.md).

## Workers

```bash
aheadloop worker list                     # state, reservations, platform, runtime, builder
aheadloop worker status W                 # one worker (also: worker inspect W)
aheadloop worker drain W [--reason TEXT]  # admin: no new assignments; running ones finish
aheadloop worker disable W                # admin: no new assignments; its environment class is not offered
aheadloop worker enable W
```

- A worker advertises `slots`, `cpus` and `memory_mb`; the server never reserves more. Docker
  enforces per-container limits.
- Workers initiate every connection; they need outbound access to the server URL only.
- Checks are placed only on workers of the environment class the request chose (executor,
  runtime, profile, platform). Pin images by digest so a reference resolves identically on every
  worker.
- To replace a worker: issue a new credential, start the new worker, drain and revoke the old one.
- A lost worker's checks are reassigned only if they opt in with `"retry": "lost"` and are
  eligible (no network, no persistent writable cache, no credentials); otherwise they end
  `interrupted` and the gate cannot pass.

## Organizations, teams, quotas and pools

The server owns organization state. An administrator creates teams, assigns projects, adds
members, sets quotas and defines worker pools; every change is authorized server-side and
audited.

```bash
export AHEADLOOP_CLIENT_CONFIG=/secure/ops/client.json
aheadloop team create backend --weight 2
aheadloop project assign-team go-service backend
aheadloop team add-member backend alice
aheadloop quota set --team backend --slots 4 --pending 50
aheadloop pool set ml-pool --projects ml && aheadloop pool add-worker ml-pool w3
aheadloop audit --verify
```

Reference: [resource-governance.md](resource-governance.md).

## Operations

- **State:** the server's `home` holds the write-ahead journal, records, the object store and
  events. Back up by stopping the server and copying the directory
  ([PERSISTENCE](architecture/PERSISTENCE.md)).
- **Restart:** active requests are interrupted (never recorded as passed), open assignments are
  fenced off, workers re-register.
- **Health and metrics:** set `ops_listen` for `/healthz`, `/readyz` and, with
  `metrics_token_file`, `/metrics` ([METRICS](architecture/METRICS.md)).
- **Uploads:** an upload's body must arrive within 60 s plus its declared length at 64 KiB/s,
  otherwise the server answers 408. Object collection never holds up other transfers; while
  uploads keep the store leased it skips the round (retried later).
- **Resources:** the server needs disk for the object store (`objects_max_mb`) and records;
  workers need Docker and the CPU, memory and disk they advertise; clients need no Docker.

## Exit codes in remote mode

| Code | Meaning |
| --- | --- |
| 2 | invalid configuration, or protocol not supported by the server |
| 3 | the server is not reachable (nothing was verified) |
| 7 | capacity or quota refused (object store, queue, limits) |
| 9 | authentication or authorization refused (unknown, revoked or expired credential; role or project not allowed) |

## Topologies tested

- One server, several workers and clients as separate processes on one host (workers sharing one
  Docker engine), over mTLS on loopback.
- One server and client on a macOS host with two workers in separate Linux VMs, each with its own
  kernel, filesystem and Docker engine, including network partitions simulated inside a VM.
  `scripts/demo-multihost*.sh` reproduce this with Colima VMs.
- A kind cluster for the Kubernetes executor ([kubernetes.md](kubernetes.md)).

Not tested: separate physical machines, cross-subnet routing, NAT, slow or lossy links.

## Known limitations

- One server, single writer: no high availability, no multi-server operation. A server outage
  stops verification (clients report not verified).
- Workers are trusted infrastructure. Authentication proves which worker reported a result, not
  that the result is true ([security.md](security.md)).
- Isolation between mutually hostile tenants is not claimed. Pools and quotas are governance.
- A developer machine's credential is readable by processes running as that developer, including
  agents.
- The client computes its workspace identity. The server recomputes the manifest hash and verifies
  the content it receives, but cannot prove that a modified client sent its whole workspace.
- Docker Desktop on macOS: worker homes must be in a directory Docker Desktop shares.
