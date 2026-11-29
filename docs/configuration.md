# Configuration reference

## `aheadloop.json`

The project configuration lives at the workspace root. It is plain JSON, at most 1 MiB. Unknown
fields, invalid names, out-of-range limits, unknown references and dependency cycles are
rejected before anything runs. What executes is always the project's approved revision of this
file ([POLICY_REVISIONS](architecture/POLICY_REVISIONS.md)); editing the workspace file has no
effect until `aheadloop policy approve`.

```json
{
  "version": 2,
  "project": {"id": "go-service", "name": "Go service"},
  "defaults": {
    "image": "golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280",
    "timeout_seconds": 600, "cpus": 2, "memory_mb": 2048, "network": "none"
  },
  "concurrency": {"max_parallel": 4},
  "snapshot": {"exclude": ["tmp/", "*.log"], "max_file_mb": 50, "max_total_mb": 1024},
  "caches": [
    {"name": "go-build", "path": "/cache/go-build", "scope": "project", "max_mb": 4096},
    {"name": "tmp-build", "path": "/cache/tmp-build", "scope": "execution"}
  ],
  "checks": [
    {"name": "build", "run": ["go", "build", "./..."],
     "env": {"GOCACHE": "/cache/go-build"}, "caches": ["go-build"]},
    {"name": "test-api", "run": ["go", "test", "./api/..."],
     "env": {"GOCACHE": "/cache/tmp-build"}, "caches": ["tmp-build"],
     "inputs": ["go.mod", "api/", "pricing/"], "reuse": "result"},
    {"name": "test-uncached", "run": ["go", "test", "-count=1", "./..."],
     "depends_on": ["build"], "reuse": "none", "required": false}
  ],
  "ci": {"required": ["build", "test-api", "test-uncached"]}
}
```

### Top level

| Field | Required | Meaning |
| --- | --- | --- |
| `version` | yes | `2` (current) or `1`. `aheadloop init` writes version 2. |
| `project.id` | yes | `[a-z0-9][a-z0-9._-]{0,63}`. Clones of one repository should share it; results never cross projects. |
| `project.name` | no | display name |
| `defaults` | yes | values for every check that does not set them; `defaults.image` is required |
| `concurrency.max_parallel` | no | concurrent executions of this project (0-256; 0 = no project limit) |
| `concurrency.fail_fast` | no | `true`: when a required check fails, cancel the request's unfinished checks (below) |
| `snapshot` | no | snapshot rules (below) |
| `caches` | no | dependency cache declarations (below) |
| `checks` | yes | 1 to 200 checks |
| `ci` | no | the CI gate (below) |

### `defaults`

| Field | Default | Notes |
| --- | --- | --- |
| `image` | (required) | pin images by digest; the Kubernetes executor refuses tags |
| `timeout_seconds` | 600 | 1 to 86400 |
| `cpus` | 2 | 0 to 64 |
| `memory_mb` | 2048 | 16 to 262144; swap is disabled |
| `network` | `none` | `none` or `bridge` (outbound access) |
| `user` | the daemon's uid:gid | `name`, `uid` or `uid:gid` |
| `read_only_rootfs` | `true` | |
| `platform` | the executor's default | requested execution platform, `os/arch` (for example `linux/arm64`); in remote mode only compatible workers run the check |

### Checks

| Field | Default | Meaning |
| --- | --- | --- |
| `name` | (required) | `[a-z0-9][a-z0-9._:-]{0,63}`, unique |
| `run` | (required, except `kind: image` and `verify`) | argument list executed in `/workspace`; no shell unless you call one |
| `image` | `defaults.image` | exclusive with `image_from` |
| `env` | none | explicit environment; no host variable is forwarded. Values are part of the check definition. |
| `depends_on` | none | checks that must pass first in the same request; a failed dependency skips dependants |
| `required` | `true` | optional checks are reported but never fail a request or gate |
| `timeout_seconds`, `cpus`, `memory_mb`, `network`, `user`, `read_only_rootfs`, `platform` | from `defaults` | per-check overrides |
| `tmp_mb` | 1024 | size of the check's `/tmp` (a memory-backed tmpfs, 16 to `memory_mb`: it counts against the memory limit). On Kubernetes, the size of the Pod's `/tmp` volume. |
| `complete_on_failure` | `false` | with `concurrency.fail_fast`: run this check to its end even after another required check failed (diagnostics the policy wants every time) |
| `verify` | none | `go-modules`: a verified Go module download, `kind: dependencies` only ([artifacts.md](artifacts.md#verified-go-modules)) |
| `caches` | none | names of declared caches to mount; `"name:ro"` mounts read-only |
| `reuse` | `in_flight` | `none`, `in_flight` or `result` (below) |
| `inputs` | the whole snapshot | declared source inputs (below) |
| `kind` | `command` | `command`, `dependencies` or `image` ([artifacts.md](artifacts.md)) |
| `outputs` | none | declared outputs published as artifacts after a passed execution |
| `uses` | none | artifacts consumed read-only: `{"artifact": "<check>.<output>", "path": "..."}` |
| `build` | none | image build settings, `kind: image` only |
| `image_from` | none | run this check in the image built by the named `kind: image` check |
| `retry` | `none` | `lost`: allow reassignment after a lost worker (remote mode; eligibility rules below) |
| `workspace` | `writable` | `readonly`: mount the verified input tree read-only instead of a private copy |
| `cacheable` | — | version 1 only: `false` means `reuse: none`, `true` means `reuse: in_flight` |

### Reuse modes

| `reuse` | Meaning |
| --- | --- |
| `none` | Every request executes the check itself. Its result applies only to that request. Use it for checks that read state outside the snapshot. |
| `in_flight` | Identical executions that are queued or running are shared between requests. Completed results are not reused. |
| `result` | A completed passed result with an identical verification identity may be reused instead of executing. |

`"reuse": "result"` is accepted only for eligible checks. Configuration validation rejects the
opt-in if the check:

- has network access (`network` other than `none`);
- mounts a project-scoped cache, read-write or read-only (execution-scoped caches are allowed);
- has an environment variable whose name looks like a credential (`TOKEN`, `SECRET`, `PASSWORD`,
  `PASSWD`, `CREDENTIAL`, `API_KEY`, `PRIVATE_KEY`, `ACCESS_KEY`, case-insensitive);
- is an image build (`kind: image`).

A verified Go module download (`"verify": "go-modules"`) is the one network-enabled check that
may opt in; its command and environment are fixed
([ADR-0009](architecture/decisions/0009-verified-go-module-reuse.md)).

### Fail-fast

With `"concurrency": {"fail_fast": true}`, the first failed required check ends the request's
other unfinished checks:

- a queued or running check whose execution no other request needs is cancelled (status
  `cancelled`, reason `fail-fast: required check X failed, so the request cannot pass`);
- an execution another request shares keeps running for that request; only this request stops
  waiting for it;
- checks with `"complete_on_failure": true` run to their end;
- a cancelled check is never a pass: the request and its gate fail because of the failed check,
  and the cancelled checks have no verdict.

Fail-fast saves compute on requests that cannot pass. It is off by default, because the
remaining failures are not reported in the same request.

Eligibility is necessary, not sufficient. The opt-in is your declaration that the check depends
only on its identified inputs (no clocks, randomness or undeclared external state). Aheadloop
cannot prove that. See [caching.md](caching.md).

### Declared inputs

`inputs` lists paths relative to the workspace root, matched segment by segment (`path.Match`;
`*` never crosses `/`): `go.mod`, `services/billing/` (a trailing `/` matches directories only),
`libs/*/`, `*.go`. Absolute paths, `..`, `.` segments and invalid globs are rejected; at most 64
entries. The check executes in a workspace that contains only the selected files, and its
identity covers exactly those files. `aheadloop.json` itself is not an input unless declared.

### `retry` and `workspace`

`"retry": "lost"` lets the server reassign a check whose worker was lost. Reassignment can run a
check twice, so the opt-in is rejected unless the check has no network access, no persistent
writable cache and no credential-like environment variable. Without it, a lost execution ends
`interrupted`.

`"workspace": "readonly"` is refused for checks that publish outputs, build images, or mount an
artifact at a relative (in-workspace) path.

### Snapshot rules

| Field | Default | Meaning |
| --- | --- | --- |
| `exclude` | none | extra exclusions: `name` or `*.log` match the last path component, `dir/` a directory at any depth, `a/b` an anchored path. `**` is rejected with the equivalent pattern: `dir/` already matches at any depth and `*.ext` matches a file name anywhere |
| `max_file_mb` | 50 | largest captured file |
| `max_total_mb` | 1024 | total captured bytes |
| `max_files` | 100000 | captured files |

In a git work tree the snapshot contains tracked and untracked files that git does not ignore.
Always excluded, regardless of configuration: `.git/`, `.aheadloop/`, `.env`, `.env.*`, `*.pem`,
`*.key`, `*.p12`, `*.pfx`, `id_rsa*`, `id_dsa*`, `id_ecdsa*`, `id_ed25519*`, `.netrc`, `.npmrc`,
`.pypirc`, `.ssh/`, `.aws/`, `.gnupg/`, `.docker/config.json`. Symlinks that point outside the
workspace fail the capture; submodule contents and special files are not captured. Details:
[EXECUTION_MODEL](architecture/EXECUTION_MODEL.md).

### Caches

```json
"caches": [
  {"name": "go-build", "path": "/cache/go-build", "scope": "project", "writers": "shared", "max_mb": 4096},
  {"name": "go-mod", "path": "/cache/go-mod", "scope": "project", "writers": "exclusive", "key_files": ["go.sum"]},
  {"name": "tmp", "path": "/cache/tmp", "scope": "execution"}
]
```

| Field | Default | Meaning |
| --- | --- | --- |
| `name` | (required) | unique identifier |
| `path` | (required) | absolute container path, outside `/workspace` and system directories |
| `scope` | `project` | `project`: a persistent, mutable directory shared by the project's executions. `execution`: an empty directory per execution. |
| `writers` | `shared` | `exclusive`: at most one writer at a time |
| `key_files` | none | snapshot files whose content selects the cache instance (up to 16) |
| `max_mb` | 0 | per-instance size bound applied by pruning (0: only the global bound) |

`scope`, `writers`, `key_files`, `max_mb` and `"name:ro"` need version 2. Caches are never
evidence; see [caching.md](caching.md).

### `ci`

```json
"ci": {"required": ["build", "test", "integration"], "fresh": ["integration"]}
```

`required` replaces the checks' `required` flags for CI sessions (`aheadloop ci verify`).
`fresh` checks must be executed for the CI request itself: neither a reused result nor an
execution shared with another request satisfies them. Every fresh check is required. Both lists
must name declared checks. See [ci.md](ci.md).

### Version 1

Version 1 files are still read with the same meaning. They cannot use `reuse`, `inputs`, cache
`scope`/`writers`/`key_files`/`max_mb`, `"name:ro"`, `kind`, `outputs`, `uses`, `build` or
`image_from`. `aheadloop config migrate` prints the version 2 equivalent (`--write` rewrites the
file); it opts nothing into result reuse.

## Daemon flags

`aheadloop daemon start` (and `daemon run`, the foreground form) accepts:

| Flag | Default | Meaning |
| --- | --- | --- |
| `--max-parallel` | 4 | concurrent executions |
| `--max-queue` | 512 | queued executions |
| `--max-sessions` | 64 | active sessions |
| `--max-snapshots` | 500 | stored snapshots |
| `--retention` | 168h | how long finished records, logs and snapshots are kept |
| `--objects-max-mb` | 20480 | hard limit of the object store (snapshots and artifacts) |
| `--cache-max-mb` | 20480 | bound of all dependency caches together |
| `--durable-objects` | off | fsync every stored object |
| `--debounce`, `--debounce-max` | 1.5s, 10s | change coordination for agent integrations |
| `--builder-cpus`, `--builder-memory-mb`, `--builder-name` | off | use a resource-limited BuildKit builder for image builds |

## `client.json`

A client is in remote mode when `$AHEADLOOP_CLIENT_CONFIG`, or else `<home>/client.json`, exists
and says `"mode": "remote"`. Without the file, or with `"mode": "standalone"`, the CLI uses the
local daemon. `aheadloop server credential issue` writes this file into the credential bundle.

| Field | Meaning |
| --- | --- |
| `mode` | `standalone` or `remote` |
| `server` | `https://host:port` |
| `ca`, `cert`, `key` | files of the credential bundle (relative to the configuration file) |
| `server_name` | TLS name, if it differs from the URL host |

## `server.json`

Written by `aheadloop server init`. Relative paths are relative to the file.

| Field | Default | Meaning |
| --- | --- | --- |
| `listen` | `127.0.0.1:8443` | TLS listen address |
| `home`, `pki` | `state`, `pki` | state directory; PKI directory (CA, server certificate, credential registry) |
| `max_parallel` | 64 | assignments in progress across all workers |
| `max_queue` | 512 | queued executions |
| `max_sessions` | 64 | active sessions across all projects |
| `max_requests` | 256 | active verification requests across all projects |
| `max_snapshots`, `retention`, `durable_objects` | as the daemon | |
| `objects_max_mb` | 20480 | hard limit of the shared object store |
| `max_upload_mb`, `max_output_mb` | 64, 4096 | largest workspace object, largest output object |
| `lease_seconds`, `heartbeat_seconds`, `ack_seconds` | 15, 3, 10 | assignment lease, expected heartbeat, acknowledgement timeout |
| `max_retries` | 2 | reassignments of a `"retry": "lost"` check |
| `default_platform` | `linux/<server architecture>` | platform of checks that request none |
| `ops_listen` | off | plain-HTTP listener for `/healthz`, `/readyz` and `/metrics` |
| `metrics_token_file` | none | bearer token for `/metrics`; without it `/metrics` is disabled |

## `worker.json`

Written into a worker credential bundle by `server credential issue --role worker`.

| Field | Meaning |
| --- | --- |
| `server`, `ca`, `cert`, `key`, `server_name` | connection and credential |
| `home` | worker state: object cache, input trees, work copies, dependency caches, logs |
| `slots`, `cpus`, `memory_mb` | capacity the server may reserve on this worker |
| `builder` | `{"name", "cpus", "memory_mb"}`: a resource-limited BuildKit builder, verified at start |
| `no_builder` | offer no image builds |
| `cache_max_mb`, `store_max_mb` | bounds of the worker's dependency caches and object cache |
| `trees_max_mb` | verified input trees (default 4096; `-1` disables tree reuse) |
| `pids_limit`, `no_pull` | container pids limit; refuse to pull missing images |
| `kubernetes` | selects the Kubernetes backend; set by the Helm chart ([kubernetes.md](kubernetes.md)) |
| `ops_listen` | plain-HTTP listener for probes |
