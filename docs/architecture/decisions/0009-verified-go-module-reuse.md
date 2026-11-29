# ADR-0009: A verified Go module download may be reused

Status: implemented ([artifacts.md](../../artifacts.md#verified-go-modules)).

## Context

ADR-0003 makes every check with network access ineligible for result reuse: a lockfile does not
prove what the network serves. For Go modules that rule forces every request to download the
whole module graph again, although the go command already authenticates each module against a
cryptographic hash in `go.sum`. In real repositories (onboarding of an external Go service) the
download is the slowest phase and is repeated for every edit, even when `go.mod` and `go.sum` did
not change.

The weakness ADR-0003 guards against is content that the identity does not determine. For a Go
module graph the identity can determine it, provided that:

- every module zip and `go.mod` that ends up in the module cache is pinned by an `h1:` hash in
  `go.sum`, and `go.sum` is part of the identity;
- nothing can switch that authentication off (`GONOSUMDB`, `GOPRIVATE`, `GOINSECURE`,
  `GOSUMDB=off`, `GOFLAGS=-insecure`), whether it comes from the check, the image's environment
  or a go env file in the image;
- the toolchain is the image's (pinned by digest, part of the identity), never a downloaded one;
  the image is named by the approved policy, never built from workspace content (`image_from`);
- the command is fixed, so no user step runs with network access;
- no credentials reach the download (a reusable phase never holds credentials);
- nothing from the workspace other than `go.mod` and `go.sum` enters the download.

## Options

1. Keep the rule: never reuse a network-enabled preparation.
2. Allow `"reuse": "result"` on any `kind: dependencies` check with a lockfile.
3. Allow reuse only for one recognized, fixed shape: `"verify": "go-modules"`.

## Decision

Option 3. A `kind: dependencies` check with `"verify": "go-modules"`:

- has no `run`; Aheadloop runs a fixed command (`config.GoModulesRun`) that overrides
  `GOENV`, `GOFLAGS`, `GOTOOLCHAIN`, `GOWORK`, `GOSUMDB`, `GONOSUMDB`, `GOPRIVATE`, `GONOPROXY`,
  `GOINSECURE`, `GOAUTH` (`off`), `NETRC` (`/dev/null`) and the git configuration files. An
  empty Go setting falls back to `$GOROOT/go.env`, so the exemption lists are set to a pattern
  that matches no module, and the command checks with `go env` that the values in effect are
  the overridden ones. It then empties the module cache, runs `go mod download -json`, fails
  unless every downloaded zip and `go.mod` has its exact hash in `go.sum`, runs `go mod verify`,
  and fails if `go.sum` changed;
- runs in the policy's `image`, never `image_from`;
- declares exactly `go.mod` and `go.sum` as inputs (Go workspaces are not supported), no caches
  and no consumed artifacts;
- declares exactly one output, the module cache, with `GOMODCACHE` set to it;
- may set only `GOMODCACHE`, `GOPROXY` (content is still pinned by `go.sum`; `direct`, `off`
  or http(s) URLs without credentials, query or fragment; the Go default
  `https://proxy.golang.org,direct` is set explicitly when absent, so the image's environment
  cannot choose the proxy), `GOFLAGS` (`-modcacherw` only) and `GOTOOLCHAIN` (must be `local`).

Reuse eligibility re-checks the resolved definition: a phase whose command is not exactly the
fixed one, or that runs in a built image, is not reusable even if validation was bypassed.

Any other configuration is rejected when the policy is validated. Its output is exempt from the
secret-name scan of artifacts (module trees contain test fixtures named like keys), because its
content is the authenticated module graph, not workspace content.

## Consequences

- An unchanged `go.mod`/`go.sum` reuses the stored module tree: no download. Changing either
  file changes the identity and downloads again.
- Reuse is re-validated like every other result. A consumer that finds the stored module content
  damaged fails with `error` (never with the damaged content), the result that published it is
  discarded, and the next request downloads again; publication verifies existing objects and
  stores damaged ones anew.
- Residual trust: the go command in the pinned image and its implementation of module
  authentication. Metadata files the go command keeps next to verified content
  (`cache/download/**/*.info`, `list`, and with `GOPROXY=direct` the version control checkouts
  under `cache/vcs`) are not covered by `go.sum` hashes of their own; they record versions, times
  and sources, and the compiled content is still the hashed module zips.
- Amended 2026-11-29 (review before the first release): the original command left empty exemption
  settings that fell back to `$GOROOT/go.env`, accepted credentials inside `GOPROXY`, left
  `GOAUTH`/netrc in effect and allowed `image_from`; all four are now rejected or overridden.
  Content was pinned by `go.sum` throughout, so no unpinned module could have been accepted, but a
  reusable result could have been produced with credentials or by workspace-built tools.
- Modules that need credentials (private repositories) are unsupported: no credentials reach a
  dependency check.
- The invariant in `AGENTS.md` ("a check with network access ... is never reuse-eligible") now
  names this exception. Any further exception needs its own record.
