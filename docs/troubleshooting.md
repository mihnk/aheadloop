# Troubleshooting

Start with `aheadloop doctor` (in the project directory). It checks the binary, Docker, the
daemon and version skew, `aheadloop.json`, the approved policy and whether the workspace matches
it, and every agent integration. In remote mode, `aheadloop remote status` shows the server,
your identity and protocol compatibility.

Logs: `~/.aheadloop/daemon.log` (daemon started with `daemon start`), `~/.aheadloop/hooks.log`
(agent hooks), `aheadloop logs --request ID --check NAME` (check output), `aheadloop events`
(lifecycle events; `--type` filters by type or prefix).

## Standalone

| Symptom | Cause and fix |
| --- | --- |
| `daemon is not running` (exit 3) | `aheadloop daemon start`; see `daemon.log` |
| `permission denied connecting to the ... socket` | the command runs inside an agent sandbox (for example Codex `workspace-write`); hooks are unaffected |
| exit 8, `no approved policy` | `aheadloop policy diff`, then `aheadloop policy approve` |
| "aheadloop.json differs from the approved policy" | requests run the approved checks. Intended change: `policy approve`; otherwise revert the file |
| approval refused as weakening | the diff removes or relaxes verification; re-run with `--allow-weakening` if intended |
| `workspace … belongs to project …` (exit 8) | `aheadloop.json` now names another project than the one this workspace was bound to; revert `project.id`, or move the workspace explicitly with `aheadloop policy approve --allow-weakening` |
| a check is `error`, not `failed` | infrastructure: Docker down, image missing, container did not start, inputs unavailable. Not a verdict; the gate stays `unknown`. Run `aheadloop doctor`. |
| a check is `skipped` | a dependency did not pass |
| `interrupted` | the daemon stopped or restarted before a result was recorded; verify again |
| `queue is full` / `limit reached` (exit 7) | wait, end unused sessions, or restart the daemon with larger `--max-queue` / `--max-sessions` |
| `object store capacity reached` (exit 7) | `aheadloop cache prune`, or raise `--objects-max-mb` |
| configuration error on `reuse "result" is not allowed` | the check has network access, a project-scoped cache or a credential-like variable ([caching.md](caching.md)) |
| a check runs every time although nothing changed | it is not opted into `"reuse": "result"`, or is not eligible; `aheadloop status --request ID --json` shows each check's `cache` status and reason |
| a declared-input check fails with "not found" | an undeclared file is needed: add it to `inputs` |
| a check fails with `offline_dependency` and a hint | it tried to download (module proxy, registry) without network access. Download in a dependency phase and consume it ([artifacts.md](artifacts.md#dependency-preparation)); for Go, `aheadloop init` proposes a verified module download |
| `output contains a file matching a secret pattern: N file(s): ...` | the output contains files named like credentials (test fixtures, keys). Every path is listed: exclude them in `outputs[].exclude`, or fix the build |
| `"**" is not supported` | `dir/` already matches a directory at any depth and `*.ext` a file name anywhere: use those |
| `no space left on device` under `/tmp` | raise the check's `tmp_mb` (default 1024, at most `memory_mb`) or point the tool's temporary directory at an execution-scoped cache |
| a check needs `gcc`, `cgo` or native headers | the image lacks them: see [choosing the execution image](getting-started.md#choosing-the-execution-image) |
| capture fails on a symlink | the symlink points outside the workspace: exclude it in `snapshot.exclude` |
| gate `unknown` after upgrading | evidence from an older identity schema satisfies no current gate: verify again |
| agent hooks do nothing | `aheadloop integration status`, `aheadloop doctor`, `hooks.log`; Codex needs project trust and hook review |
| `aheadloop ui`: "built without the web UI" | build with `make build-ui`, or serve a build with `aheadloop ui --assets frontend/dist` |
| console asks to sign in from the terminal | the token is held in page memory only: run `aheadloop ui` again for a new link |
| image build errors on `limits` | `"limits": "enforced"` needs a resource-limited builder (`daemon start --builder-cpus N --builder-memory-mb M`) |

## Remote mode

| Symptom | Cause and fix |
| --- | --- |
| `authentication failed: credential is not registered` | the bundle belongs to another server's registry, or was removed; `server credential list` |
| `credential has been revoked` / `expired` (exit 9) | issue a new credential |
| `the server's certificate is not trusted` | the `ca` of the client or worker configuration; the server certificate's host names (`server init --hosts`) |
| `the Aheadloop server ... is not reachable` (exit 3) | address, firewall, server running; hooks report NOT VERIFIED meanwhile |
| `policy approve` exits 9 | the credential may not approve: use an administrator credential or one issued with `--allow-approve` |
| a check waits with `held_by: worker` | no healthy compatible worker has a free slot; `aheadloop worker list` and the placement reason on the check |
| `no registered worker can run this check: it requires ...` | platform, runtime, builder, enforced build limits or resources no worker offers |
| a check waits with `quota: ...` | a quota of its organization, team, project or developer is reached (`aheadloop quota show`) |
| `image X is ... on this worker, but the request identified ...` | a mutable image tag resolves differently on workers: pin images by digest |
| a lost check ends `interrupted` instead of being reassigned | it does not opt in with `"retry": "lost"`, or is not eligible |
| worker `draining`, `drained` or `disabled` | an administrator ran `worker drain` or `worker disable`; `aheadloop worker enable W` |
| worker `unhealthy` | Docker unavailable on the worker (`docker version`), or heartbeats are not arriving |
| `registration refused: no common worker protocol` | upgrade the worker or the server |
| `... needs remote mode` | organization, worker and audit commands exist only with a central server |

## CI and Kubernetes

See [ci.md](ci.md#troubleshooting) and [kubernetes.md](kubernetes.md#troubleshooting).
