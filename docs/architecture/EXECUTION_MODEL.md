# Snapshots and the Docker executor

## Workspace snapshots (`internal/snapshot`)

### Selection

| Workspace | Rule |
| --- | --- |
| git work tree | `git ls-files -z --cached --others --exclude-standard`: tracked and untracked files, never ignored ones; tracked-but-deleted files are absent |
| anything else | every regular file and symlink |

Always excluded: `.git/`, `.aheadloop/`; `.env`, `.env.*`, `*.pem`, `*.key`, `*.p12`, `*.pfx`;
`id_rsa*`, `id_dsa*`, `id_ecdsa*`, `id_ed25519*`; `.netrc`, `.npmrc`, `.pypirc`, `.ssh/`, `.aws/`,
`.gnupg/`, `.docker/config.json`; and the project's `snapshot.exclude` patterns. The built-in
exclusions cannot be disabled.

Exclude patterns: `name` or `*.log` match the last path component, `dir/` a directory at any
depth, `a/b` and `a/b/` an anchored path or directory.

### Safety rules

- Absolute paths, `..` components and NUL bytes are rejected.
- Symlinks are recorded by target and never followed. A symlink whose target is absolute or
  leaves the workspace fails the capture with a message to exclude it.
- Sockets, FIFOs and devices are skipped and listed. Submodule contents are not captured.
- Limits (configurable): `max_file_mb` 50, `max_total_mb` 1024, `max_files` 100000.

### Identity and consistency

The snapshot identity is SHA-256 over sorted entries `(path, type, executable bit, content
SHA-256 or symlink target)`. Timestamps and ownership are not part of it.

Files are hashed while they are stored, so stored bytes are exactly the hashed bytes. After the
copy, size, modification time and mode are re-checked; if anything changed the capture is
retried, and after three tries it fails rather than publish a state that never existed. Content
goes into the object store ([CACHE_ARCHITECTURE](CACHE_ARCHITECTURE.md)); only content not stored
yet is copied. The manifest is published atomically.

A published snapshot is never written again. Each execution runs on a private materialized copy
(only the declared inputs, if the check declares them), deleted afterwards. Edits to the live
workspace during an execution cannot affect it (tested).

## Docker executor (`internal/executor/docker`)

The executor drives the `docker` CLI against Docker Engine or Docker Desktop.

### Images

The reference is resolved with `docker image inspect` and pulled once if missing (never for gate
evaluation or read-only views, which resolve with `executor.WithoutPull`: a missing image there
means the environment cannot be identified). The container
runs by image ID, so a tag that moves between resolution and execution cannot change what runs.
The image ID is part of the identity and of the evidence.

### Container settings

| Setting | Value |
| --- | --- |
| User | the daemon's `uid:gid` (named in the profile), or the check's `user` (Docker accepts `0`/`root`; Kubernetes refuses it) |
| Privileges | `--cap-drop ALL`, `--security-opt no-new-privileges:true` |
| Processes | `--pids-limit` (1024 by default; worker `pids_limit`) |
| Root filesystem | `--read-only` unless `read_only_rootfs: false`; `--tmpfs /tmp:rw,exec,nosuid,nodev,size=<tmp_mb>m` (1024 by default) |
| Network | `none` unless `network: bridge` |
| CPU and memory | `--cpus`; `--memory` equal to `--memory-swap` (no swap) |
| Mounts | the private workspace copy at `/workspace`; declared caches from directories the daemon created; consumed artifacts read-only. No Docker socket, no other host paths. Container paths use only letters, digits and `. _ @ + - /`; a mount field with `,`, `=`, `"` or a control character is refused (never escaped). |
| Environment | the check's `env` plus `HOME=/tmp`, `TMPDIR=/tmp`; no host variables |
| Init | `--init` |
| Labels | `aheadloop.managed=true`, `aheadloop.instance=<home hash>`, `aheadloop.attempt=<id>` |

The `docker` CLI process itself receives only `PATH`, `HOME`, `DOCKER_*` and `XDG_RUNTIME_DIR`.

These settings form the executor profile (`docker/v4;pids=<limit>;user=<uid>:<gid>`, plus
`;caches=volume` where dependency caches are Docker named volumes), which is
versioned and part of the identity. Changing the profile needs a profile version bump.

### Outcome mapping

| Situation | Outcome |
| --- | --- |
| exit 0 | `passed` |
| non-zero exit | `failed` (`exit code N`) |
| OOM killed | `failed` (out of memory, with the limit) |
| `timeout_seconds` exceeded | `timed_out`; container force-removed |
| request cancelled, no consumers left | `cancelled`; container force-removed |
| container never started (bad image, Docker error), entrypoint not executable | `error` |
| SIGKILL from outside (137, not OOM, not Aheadloop) | `error` |
| daemon shutdown during the run | `interrupted` |

Only `passed` can satisfy a gate. `failed` and `timed_out` are negative verdicts; every other
outcome carries no verdict, so the gate is `unknown`.

### Output

stdout and stderr are combined into `logs/<attempt>.log` (0600), capped at 8 MiB (marked
`log_truncated` beyond it). The SHA-256 of the stored log is part of the evidence. The last 16
KiB are kept for feedback.

### Cleanup

Every attempt ends with `docker rm --force --volumes`. At daemon start every container labelled
with this home's instance is removed.

## Limitations

- Each execution gets a full private copy of its inputs (no copy-on-write in standalone mode).
- Git-ignored generated files are not captured; checks must regenerate them.
- Module caches and registries are outside the snapshot.
