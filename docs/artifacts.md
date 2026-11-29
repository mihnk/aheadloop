# Artifacts and image builds

An **artifact** is a declared output of a **passed** execution, stored immutably in the object
store and identified by its content. Three things stay separate:

| | Says | Recorded in |
| --- | --- | --- |
| Execution outcome | the check passed or failed | evidence `outcome` |
| Verification evidence | the result applies to a request (identity, seal) | evidence |
| Artifact | these exact bytes were produced by that execution | artifact record and objects |

An artifact is never a verdict. A consumer only ever receives artifacts of producers whose
evidence passed and applies to the same request.

## Configuration

```json
{"name": "deps", "kind": "dependencies", "network": "bridge", "inputs": ["go.mod", "go.sum"], "reuse": "in_flight",
 "run": ["go", "mod", "download"], "env": {"GOMODCACHE": "/workspace/gomod", "GOFLAGS": "-modcacherw"},
 "outputs": [{"name": "modules", "path": "gomod/", "max_mb": 512, "exclude": ["sumdb/"]}]},
{"name": "build", "uses": [{"artifact": "deps.modules", "path": "/gomod"}], "inputs": ["go.mod", "go.sum", "cmd/", "internal/"],
 "run": ["go", "build", "-trimpath", "-o", "out/svc", "./cmd/svc"], "env": {"GOMODCACHE": "/gomod", "GOPROXY": "off"},
 "outputs": [{"name": "svc", "path": "out/svc", "max_mb": 64}], "reuse": "result"},
{"name": "smoke", "image": "alpine:3@sha256:...", "uses": [{"artifact": "build.svc", "path": "/artifacts/svc"}],
 "inputs": ["go.mod"], "run": ["/artifacts/svc", "--check"], "reuse": "result"}
```

| Field | Meaning |
| --- | --- |
| `outputs[].name` | output name, unique per check |
| `outputs[].path` | relative path in the execution workspace: a file, or a directory (`dist/`). No globs, no `..`. |
| `outputs[].max_mb` | size bound (default 1024, maximum 16384) |
| `outputs[].exclude` | patterns left out of the artifact (volatile metadata, fixtures that look like secrets) |
| `uses[].artifact` | `<check>.<output>` of the same configuration; the producer runs first |
| `uses[].path` | read-only mount point: relative = inside `/workspace`, absolute = outside it (not a system directory) |

Validation rejects unknown producers and outputs, self-use, duplicate mount points, unsafe paths
and cycles (artifact edges count as dependencies). At most 16 outputs and 16 uses per check.
Complete examples: [examples/go-artifacts](../examples/go-artifacts/README.md) and
[examples/ts-app](../examples/ts-app/README.md).

## Publication

After a producer passed, each declared output is read from the execution's private workspace
and published:

- regular files are hashed (SHA-256) and stored; symlinks must be relative and stay inside the
  output; special files are refused;
- files matching the built-in secret patterns (`.env*`, `*.pem`, `*.key`, SSH and cloud
  credential files) are refused unless the output excludes them explicitly; the error names
  every such path (the first 20 and a count, never content) so one change can exclude them all;
- the output must exist and stay within `max_mb` and 200,000 files;
- new bytes are reserved against the object store's hard limit before they are written;
- the artifact's identity is the hash of its manifest (path, type, executable bit, content
  digest, symlink target).

Any refusal ends the execution with `error` (no verdict): dependants are skipped and the gate
does not pass. Outputs of failed, timed-out, cancelled or interrupted executions are never
recorded. The producing evidence lists its outputs inside its seal.

## Consumption

A consumer's identity is pending until its producers passed. It is then finalized from what they
published: each consumed artifact enters the identity as `mount path -> artifact digest`. Before
the consumer runs, each artifact is materialized from the object store into a private directory
(every object verified while copied) and mounted read-only. The object store is never mounted.

- A producer that did not pass skips its consumers.
- A missing record, missing or corrupted content, or a manifest that does not hash to the
  identity fails the consumer with `error`.
- Producer and consumer must run on the same OS and architecture.
- A relative mount must not already exist in the workspace snapshot.

Because consumers depend on content, a producer that runs again and publishes identical bytes
keeps its consumers' identities, so their stored results are reused. Different bytes invalidate
them. The gate recomputes a consumer's expected identity from the producer evidence sealed in the
bound request, never from the identity the request recorded for the consumer.

## Dependency preparation

`kind: "dependencies"` is a separate phase: a command that may use the network to install what a
lockfile pins, publishing the result as an artifact that later checks consume read-only without
network access. It needs at least one output and declared inputs (the manifest and lockfile).

With network access it is **not** reuse-eligible: a lockfile does not prove what the network
serves (install scripts, republished packages, unpinned transitive content). It executes on
every request; its consumers are reused when the published artifact is byte-identical.
Preparation without network access (vendored or offline inputs) follows the normal eligibility
rules. The one exception is the verified Go module download below.

### Verified Go modules

`"verify": "go-modules"` is a dependency phase whose command Aheadloop fixes and whose result
may be reused ([ADR-0009](architecture/decisions/0009-verified-go-module-reuse.md)).
`aheadloop init` proposes it for a Go module with external requirements:

```json
{"name": "deps", "kind": "dependencies", "verify": "go-modules", "network": "bridge", "reuse": "result",
 "inputs": ["go.mod", "go.sum"],
 "env": {"GOMODCACHE": "/workspace/gomod", "GOFLAGS": "-modcacherw", "GOTOOLCHAIN": "local"},
 "outputs": [{"name": "modules", "path": "gomod/", "max_mb": 4096, "exclude": ["cache/download/sumdb/"]}]},
{"name": "build", "uses": [{"artifact": "deps.modules", "path": "/gomod"}], "run": ["go", "build", "./..."],
 "env": {"GOMODCACHE": "/gomod", "GOFLAGS": "-mod=readonly -buildvcs=false", "GOPROXY": "off", "GOTOOLCHAIN": "local"}}
```

The fixed command overrides every setting that could weaken module authentication or add
credentials (including the image's environment, go env files, `GOAUTH`, netrc and git
configuration) and checks with `go env` that the overridden values are in effect. It starts from
an empty module cache, downloads the build list, and fails unless every downloaded module zip and
`go.mod` has its exact hash in `go.sum`, `go mod verify` passes and `go.sum` is unchanged. Its log ends with
`N module(s) downloaded, each pinned by go.sum`.

Rules, checked when the policy is validated:

| Field | Rule |
| --- | --- |
| `kind` | `dependencies` |
| `run` | absent (the command is fixed) |
| `network` | `bridge` |
| `inputs` | exactly `go.mod` and `go.sum` (Go workspaces are not supported) |
| `outputs` | exactly one, the module cache; `env.GOMODCACHE` is `/workspace/<its path>` |
| `env` | only `GOMODCACHE`, `GOPROXY`, `GOFLAGS` (`-modcacherw` only) and `GOTOOLCHAIN` (`local`, required) |
| `GOPROXY` | `direct`, `off` or http(s) proxy URLs, without credentials, query or fragment; default `https://proxy.golang.org,direct` (set explicitly, not taken from the image) |
| `image` | the policy's image; `image_from` is rejected (a built image comes from workspace content) |
| `caches`, `uses` | none |

Behaviour:

- Unchanged `go.mod` and `go.sum`: the stored module tree is reused; nothing is downloaded.
- A changed `go.mod` or `go.sum` downloads again. Identical content keeps the consumers'
  identities.
- A module that `go.sum` does not pin fails the phase with the module named; nothing consumes it.
- Damaged stored module content fails the consumer with `error`; the stored result is
  discarded, and the next request downloads again and repairs the stored objects.
- Modules that need credentials are not supported: no credentials reach the phase, so a
  private module fails to download (fail closed). Prepare private modules with an ordinary
  dependency phase, which executes on every request and is never reused.
- Local `replace` directives that point into the repository (`=> ./lib`) fail: only `go.mod` and
  `go.sum` are in the phase's workspace. Vendored modules (`vendor/`) are not used by it.
- The output is not refused for file names that look like secrets: it is the authenticated
  module graph, not workspace content.

## Image builds

A check of kind `image` builds a container image with the existing Docker BuildKit builder
(`docker buildx build`) as part of the same verification graph. Aheadloop owns the lifecycle,
scheduling, cancellation, timeout, logs, build-context identity and the output artifact; it
does not implement a builder or a registry client.

```json
{"name": "image", "kind": "image",
 "build": {"context": ".", "dockerfile": "Dockerfile", "args": {"VERSION": "1"}, "output": "image"},
 "timeout_seconds": 600},
{"name": "smoke", "image_from": "image", "inputs": ["go.mod"], "run": ["/usr/local/bin/quote", "--check"], "reuse": "result"}
```

| `build` field | Default | Meaning |
| --- | --- | --- |
| `context` | `.` | snapshot directory used as build context; without declared `inputs` the identity covers exactly it |
| `dockerfile` | `Dockerfile` | relative to the context |
| `target`, `platform` | | passed to the builder |
| `args` | | build arguments (part of the identity); credential-like names are rejected |
| `output` | `image` | `image`: loaded into the local image store and tagged `aheadloop.local/<project>/<check>:<attempt>`; `oci`: an OCI layout tarball stored as a file artifact |
| `limits` | | `enforced`: run only on a builder that enforces at most the check's `cpus` and `memory_mb` |

A `kind: image` check takes no `run`, `outputs`, `uses`, `caches`, `image` or `image_from`.
`image_from` on another check runs that check in the built image; its identity contains the image's
content identity.

Identity and provenance:

- The content identity of a built image is its platform manifest digest (configuration digest
  with the classic Docker image store). The local image ID and the image index digest are
  recorded but are not the identity, because they change whenever build provenance changes.
- BuildKit provenance (`mode=min`) is kept where the image store supports attestations and
  stored as metadata, never identity.
- Builder, base images, build context digest, snapshot, attempt, evidence and policy revision are
  recorded (`aheadloop artifacts inspect`).
- Image builds are never reused as completed results: base images and build steps are not
  identified before the build runs. Consumers (`image_from`) can be reused when eligible: an
  unchanged context that rebuilds to the same manifest keeps them reusable.

Trust and resources:

- Only the daemon or worker talks to Docker. The Docker socket is never mounted into checks.
- No host credentials, SSH agents or secrets are forwarded (`--ssh` and `--secret` are never
  used). Pulling a missing base image uses the Docker daemon's own registry configuration: pin
  base images by digest.
- `RUN` steps have no network unless the check sets `network: bridge`.
- The Dockerfile frontend is the builder's own: a `# syntax=` directive may name only Docker's
  official frontend (`docker/dockerfile[:tag][@digest]`), and the `BUILDKIT_SYNTAX` build argument
  is refused. Another frontend would decide how `RUN` steps execute, network mode included.
- Nothing is pushed to a registry.
- With the default builder, CPU and memory limits are not enforced for builds (the timeout is).
  For enforced limits start the daemon with `--builder-cpus N --builder-memory-mb M`, or give a
  worker `"builder": {"name": ..., "cpus": N, "memory_mb": M}`: Aheadloop then uses a dedicated
  BuildKit container builder whose limits it verifies before every build. A check with
  `"limits": "enforced"` errors instead of running unbounded when no such builder is available.
- Unsupported builder capabilities fail the build check with the builder's error; nothing falls
  back silently.

On Kubernetes, builds run as rootless BuildKit Jobs ([kubernetes.md](kubernetes.md#image-builds-with-rootless-buildkit)).
`image_from` is not supported on the Kubernetes executor (it would need a registry push); such
checks run on Docker workers.

## Remote execution

- Producers upload their outputs (only missing objects) to the server's object store. The server
  validates the manifest, every object, kinds and sizes before it accepts the result; output
  objects become owned by the project only then.
- A consumer's worker downloads exactly the objects of the artifacts it consumes, verifies them,
  materializes a private copy and mounts it read-only.
- Images travel as portable archives (`docker save`). The server verifies the archive (every
  blob hashed against its name, the index walked to the claimed manifest); the consumer's worker
  verifies, loads it and checks that the loaded image is the identified one before running it.

## Commands

```bash
aheadloop artifacts ls [--project P] [--check C]
aheadloop artifacts inspect ID              # identity, provenance, consumers, first 200 paths
aheadloop artifacts export ID --output P    # to a new path only; never overwrites (images: docker save tarball)
aheadloop artifacts prune [--dry-run]       # records whose producing evidence is gone, and their content
```

In remote mode `artifacts export` downloads and verifies the artifact on the client.

## Retention

Artifact content shares the object store with snapshots (deduplicated, verified, admission
limited). A record is kept while its producing evidence is retained; collection never removes
objects of retained artifacts, objects younger than 10 minutes, or anything while a capture,
publication or materialization holds a lease. Reusing a producer's stored result requires its
artifacts to still be retained.

## Limitations

- Consumers get a verified private copy per execution (no copy-on-write).
- Empty directories are not part of an artifact.
- Outputs of failed executions are not kept for diagnosis.
- Build graphs are declared, not inferred.
