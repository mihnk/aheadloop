# Releases

How Aheadloop versions are numbered, how release artifacts are built and verified, and how a
release is published. The current release is [`0.1.0-alpha.1`](https://github.com/mihnk/aheadloop/releases/tag/v0.1.0-alpha.1).

## Versions

One version covers everything built from one source tree: the CLI, the daemon, the central
server, workers, the Kubernetes executor and its Pod helper (all the same binary), the embedded
web console, the container image and the Helm chart.

- Versions follow SemVer 2. The Git tag is `v<version>` (for example `v0.1.0-alpha.1`); artifacts
  use the version without the `v`.
- The version is recorded in `deploy/helm/aheadloop/Chart.yaml` (`version` and `appVersion`) and
  in `frontend/package.json`. The release scripts refuse a version that differs from them.
- A plain `make build` or `docker build .` produces `0.1.0-dev`.

`aheadloop version` (or `aheadloop --json version`) reports:

| Field | Meaning |
| --- | --- |
| version | the version set at build time |
| build | `release` or `development` (with the reason) |
| commit | the source commit, with `with uncommitted changes` when the tree was modified; `unknown` when the build did not know it |
| go, platform | toolchain and target |
| protocols | worker and remote client protocol versions (`aheadloop.worker/v1`, `aheadloop.client/v1`) |
| api | daemon API and browser API versions |
| console | whether the web console is embedded |

A build is a **release build** only if it was built with `--release` from a clean checkout whose
`HEAD` carries the tag `v<version>`. Everything else is a **development build**, including
release candidates built from a modified tree. The commit comes from the Go toolchain's version
control information or from the release script, which reads it from Git. It is never invented:
a build without Git information reports no commit.

The daemon (`aheadloop daemon status`), the server (the `Aheadloop-Server` response header and
`aheadloop remote status`), workers (`aheadloop worker status`) and the web console (overview
header and settings) report the running version. Protocol negotiation is unchanged: a server refuses a client
or worker whose protocol it does not support.

### Alpha stability

`0.1.0-alpha.N` releases are early alphas:

- Configuration (`aheadloop.json`), CLI flags and output, the feedback schema, stored state and
  protocols may change incompatibly between alpha releases.
- A newer binary may refuse state written by an older one, or the reverse (`state/FORMAT`).
  Keep the old binary and a backup until an upgrade is verified.
- No availability, support or security response time is promised.
- Read [security.md](security.md) for the trust model. Hostile multi-tenant isolation is not
  claimed.

## Release artifacts

| File | Content |
| --- | --- |
| `aheadloop_<v>_linux_amd64.tar.gz`, `_linux_arm64`, `_darwin_arm64`, `_darwin_amd64` | the binary with the embedded console, `LICENSE`, `licenses/` (third-party notices), `INSTALL.md` |
| `aheadloop-<v>.tgz` | the Helm chart (contains `LICENSE`) |
| `aheadloop_<v>_build.json` | version, build kind, commit, tree state, SHA-256 of the staged source tree, toolchain versions and build settings |
| `aheadloop_<v>_sbom.spdx.json`, `aheadloop_<v>_sbom.cyclonedx.json` | SBOM of the source (syft): the Go module, which has no third-party Go modules, and the console's locked npm packages (build and runtime) |
| `aheadloop_<v>_image.oci.tar` | the container image for `linux/amd64` and `linux/arm64` as an OCI image layout |
| `aheadloop_<v>_image.json` | image index digest, per-platform manifest digests, user, entrypoint and labels |
| `aheadloop_<v>_image_<arch>_sbom.spdx.json` | SBOM of each platform image (syft) |
| `SHA256SUMS` | SHA-256 of every file above (one per output directory) |

The binary prints its third-party notices with `aheadloop licenses`; the image carries them under
`/licenses/`. The web console's notices list the packages actually bundled into it, a subset of
the lockfile SBOM.

## Building artifacts

Requirements: Git, Go 1.27.4 (the version of the image build's pinned `golang` image), Node.js 22
with pnpm 10.28 (`corepack enable`), Docker with BuildKit that can export OCI layouts (a
`docker-container` builder or the containerd image store), syft 1.40 or later and Helm 3.12 or
later.

```bash
make release-candidate         # scripts/release-build.sh --version 0.1.0-alpha.1 --out dist/0.1.0-alpha.1
make release-image-candidate   # scripts/release-image.sh --version 0.1.0-alpha.1 --out dist/0.1.0-alpha.1-image
```

- Both scripts copy exactly the files a commit of the checkout would contain (tracked and
  untracked files that are not ignored) to a staging directory and build only from there. Local
  state, ignored files and earlier build output cannot reach an artifact.
- `release-build.sh` runs the native binary (`version`, `licenses`) when a target matches the
  host. It only cross-compiles the other targets; running them is a separate check.
- `release-image.sh --load` also loads each platform into the local image store as
  `aheadloop:<v>-<arch>` for smoke tests.
- `scripts/release-smoke.sh DIST VERSION` installs the archive of the host's platform from its
  checksums into a temporary prefix and runs a first verification with Docker. It approves a
  throwaway copy of `examples/go-service` in a throwaway home, never this repository. The
  release workflow runs it natively on its Linux amd64 runner.
- `--release` builds a release. It requires a clean checkout, `HEAD` tagged `v<version>` and every
  tool.
- `release-image.sh` never pushes without `--push REPOSITORY`. With `--push` it pushes by digest,
  without a tag, and fails unless the pushed index is the one it built.

### Reproducibility

The settings are:

- `CGO_ENABLED=0`, `-trimpath`, `-buildvcs=false`, no build ID, fixed `GOAMD64=v1` and
  `GOARM64=v8.0`;
- `SOURCE_DATE_EPOCH` from the commit;
- deterministic archives (`scripts/release/archive.go`: fixed order, owner 0:0, one modification
  time, no gzip name or time);
- images exported with rewritten layer timestamps.

What has been shown:

- Two builds of the same tree on one machine produced identical archives, chart package and
  `_build.json`.
- Images built with the same BuildKit version produced identical index digests.
- Different BuildKit versions produce different image digests. The release workflow pins its
  BuildKit image.

What has not been shown: identical bytes across machines or operating systems. SBOMs are not
reproducible because they record their creation time and a random document identifier.

### Verifying artifacts

```bash
sha256sum --check SHA256SUMS              # Linux; on macOS: shasum -a 256 --check SHA256SUMS
./aheadloop version                       # version, build kind, commit
python3 -c 'import json; print(json.load(open("aheadloop_0.1.0-alpha.1_image.json"))["index"])'
```

Reference the image by its index digest (`aheadloop@sha256:...`); the Helm chart requires
`image.digest`.

## Signing and provenance

Signing and provenance happen only in the release workflow's publish job, with GitHub's OIDC
identity:

- the image is signed keylessly with cosign;
- build provenance attestations are made for the archives, the chart and the image.

Keyless signatures and provenance are recorded in public transparency logs, and attestations
need a public repository on the current plan. The publish job therefore signs and attests only
when the repository is public; a release candidate published from the private repository is
unsigned, and the run says so. No private signing key exists in this repository, and none may
be added. Locally built candidates are neither signed nor attested.

## Publishing (maintainers only)

[`.github/workflows/release.yml`](../.github/workflows/release.yml) has two jobs:

- **build** (read-only token) builds every artifact, verifies the checksums, smoke-tests the
  archive and the image, and uploads the artifacts to the workflow run. It runs on every `v*` tag
  and on manual runs; on a branch it builds candidates.
- **publish** runs only when a maintainer starts the workflow manually on a `v*` tag with
  `publish: true`, and only after a reviewer approves the protected `release` environment. It
  then:
  1. pushes the image to GHCR by digest, refusing any digest other than the one the build job
     checksummed, and tags it `<version>`;
  2. signs the image, attests provenance;
  3. creates a **draft** pre-release with the notes in `docs/releases/v<version>.md` and every
     artifact.

  A maintainer reviews and publishes the draft by hand.

Repository settings this needs (environments with required reviewers, tag rulesets and branch
protection are not available for private repositories on GitHub Free; until they are, starting
the publish run is itself the maintainer's explicit, manual authorization):

- an environment `release` with required reviewers, self-review prevented and a deployment
  tag rule `v*`;
- tag protection for `v*`;
- GHCR package visibility chosen deliberately.
