# Installing Aheadloop @VERSION@

Aheadloop @VERSION@ is an early alpha. Expect breaking changes to configuration, the CLI and
stored state between alpha releases.

This archive contains:

- `aheadloop`: the single binary (CLI, daemon, central server, worker, Kubernetes Pod helper),
  with the web console embedded;
- `LICENSE`: Apache License 2.0;
- `licenses/`: notices of the third-party software in the binary (the Go standard library and
  the web console's JavaScript, CSS and fonts). `aheadloop licenses` prints the same notices.

## 1. Verify the download

Check the archive against the release's `SHA256SUMS` before extracting it. On Linux:

```bash
sha256sum --check --ignore-missing SHA256SUMS
```

On macOS:

```bash
shasum -a 256 --check --ignore-missing SHA256SUMS
```

## 2. Install

No root privileges are needed. Install the binary somewhere stable, because agent hooks call it
by absolute path:

```bash
tar -xzf aheadloop_@VERSION@_<os>_<arch>.tar.gz
install -d ~/.local/bin
install -m 0755 aheadloop_@VERSION@_<os>_<arch>/aheadloop ~/.local/bin/aheadloop
aheadloop version
```

On macOS, a binary downloaded with a browser may be quarantined by Gatekeeper. The binary is not
notarized. To use it, remove the quarantine attribute after verifying the checksum:

```bash
xattr -d com.apple.quarantine ~/.local/bin/aheadloop
```

## 3. First run

Executing checks needs Docker (Docker Desktop on macOS, Docker Engine on Linux).

```bash
cd your-project
aheadloop daemon start
aheadloop init        # writes aheadloop.json and asks before approving it as the first policy
aheadloop doctor
aheadloop verify      # runs the approved checks on a snapshot of the workspace
aheadloop ui          # read-only web console on 127.0.0.1
```

Agent integrations: `aheadloop integration install claude-code` (or `codex`, `generic`) in the
project.

## Upgrade

Stop the daemon, replace the binary, then start the daemon again:

```bash
aheadloop daemon stop
install -m 0755 aheadloop_<new version>_<os>_<arch>/aheadloop ~/.local/bin/aheadloop
aheadloop daemon start
```

Alpha releases do not promise that state written by one version can be read by another. If the
daemon refuses its home, keep the old binary to export what you need.

## Uninstall

```bash
aheadloop cache prune --all-deps   # removes Aheadloop's Docker cache volumes for this home
aheadloop daemon stop
rm ~/.local/bin/aheadloop
rm -rf ~/.aheadloop                # daemon state, evidence and caches (default home)
```

Also remove the agent integrations you installed (`aheadloop integration uninstall claude-code`
in each project) before deleting the binary.

Documentation: the `docs/` directory of the source repository.
