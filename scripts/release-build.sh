#!/usr/bin/env bash
# Release archives of the aheadloop binary (docs/releasing.md).
#
#   scripts/release-build.sh --version 0.1.0-alpha.1 [--out dist] [--release]
#                            [--targets "linux/amd64 linux/arm64 darwin/arm64 darwin/amd64"]
#
# For each target: aheadloop_<version>_<os>_<arch>.tar.gz with the binary
# (embedded web console), LICENSE, third-party notices and INSTALL.md. Also
# aheadloop_<version>_build.json (source revision and build settings), SBOMs
# (SPDX and CycloneDX, with syft), the Helm chart package (with helm) and
# SHA256SUMS. Nothing is signed or published.
#
# Without --release the archives are a candidate: the binary reports a
# development build. --release requires a clean checkout whose HEAD is
# tagged v<version>, and every tool (syft, helm).
#
# Reproducibility settings: a staging copy of the committed file set,
# CGO_ENABLED=0, -trimpath, -buildvcs=false, no build ID, fixed GOAMD64 and
# GOARM64, SOURCE_DATE_EPOCH from the commit, deterministic archives
# (scripts/release/archive.go). The same source, Go and pnpm versions give
# the same binaries and archives; SBOMs and the Helm package are not
# byte-reproducible (they record their creation time).
set -euo pipefail
# shellcheck source=release/lib.sh disable=SC2153
. "$(dirname "$0")/release/lib.sh"

version="" out="$ROOT/dist" release=0 targets="linux/amd64 linux/arm64 darwin/arm64 darwin/amd64"
while [ $# -gt 0 ]; do
  case $1 in
  --version) version=$2; shift ;;
  --out) out=$2; shift ;;
  --release) release=1 ;;
  --targets) targets=$2; shift ;;
  *) die "unknown argument $1" ;;
  esac
  shift
done
[ -n "$version" ] || die "--version is required"
check_version "$version"
if [ $release = 1 ]; then source_state --release "$version"; else source_state; fi
out=$(out_dir "$out")
[ -z "$(ls -A "$out")" ] || die "output directory $out is not empty"
for t in go pnpm node; do command -v $t >/dev/null || die "$t is required"; done
if [ $release = 1 ]; then for t in syft helm; do command -v $t >/dev/null || die "$t is required for a release build"; done; fi

work=$(mktemp -d "${TMPDIR:-/tmp}/aheadloop-release.XXXXXX")
work=$(cd "$work" && pwd -P) # the real path: syft matches exclusions against it
trap 'rm -rf "$work"' EXIT
src=$work/src
stage "$src"
digest=$(source_digest "$src")
echo "source: ${COMMIT:-no commit} (${TREE_STATE:-unknown}), staged tree sha256 $digest, SOURCE_DATE_EPOCH $SOURCE_DATE_EPOCH"

# SBOMs of the staged source before any dependency is installed: the Go
# module (standard library only) and the web console's locked npm packages
# (build and runtime; the embedded runtime subset is listed in its notices).
if command -v syft >/dev/null; then
  for f in spdx-json cyclonedx-json; do
    ext=${f%-json}
    syft scan "dir:$src" --source-name aheadloop --source-version "$version" \
      --exclude './website/**' --exclude './examples/**' --exclude './test/**' --exclude './scripts/**' --exclude './docs/**' --exclude './.github/**' \
      -o "$f=$out/aheadloop_${version}_sbom.$ext.json" -q
  done
else
  echo "warning: syft not found; no SBOM generated" >&2
fi

# The web console, embedded with go:embed (as make ui-assets).
(cd "$src/frontend" && CI=true pnpm install --frozen-lockfile --silent && pnpm build >/dev/null)
find "$src/internal/webui/dist" -mindepth 1 ! -name README.txt -exec rm -rf {} +
cp -R "$src/frontend/dist/." "$src/internal/webui/dist/"
test -s "$src/internal/webui/dist/index.html" && test -s "$src/internal/webui/dist/THIRD_PARTY_NOTICES.txt" || die "web console build incomplete"

sed "s/@VERSION@/$version/g" "$src/scripts/release/INSTALL.md" >"$work/INSTALL.md"
ldflags="-s -w -buildid= -X main.version=$version -X main.release=$RELEASE -X main.commit=$COMMIT -X main.treeState=$TREE_STATE"
host="$(go env GOHOSTOS)/$(go env GOHOSTARCH)"
for t in $targets; do
  os=${t%/*} arch=${t#*/}
  name=aheadloop_${version}_${os}_${arch}
  mkdir -p "$work/$name"
  (cd "$src" && env GOFLAGS= CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" GOAMD64=v1 GOARM64=v8.0 \
    go build -trimpath -buildvcs=false -ldflags "$ldflags" -o "$work/$name/aheadloop" ./cmd/aheadloop)
  go run "$src/scripts/release/archive.go" -out "$out/$name.tar.gz" -dir "$name" -mtime "$SOURCE_DATE_EPOCH" \
    "aheadloop=$work/$name/aheadloop:755" "LICENSE=$src/LICENSE" "INSTALL.md=$work/INSTALL.md" \
    "licenses/go/LICENSE=$src/cmd/aheadloop/notices/go-LICENSE" \
    "licenses/web-console/THIRD_PARTY_NOTICES.txt=$src/internal/webui/dist/THIRD_PARTY_NOTICES.txt"
  if [ "$t" = "$host" ]; then
    got=$("$work/$name/aheadloop" --json version)
    if ! grep -q "\"version\": \"$version\"" <<<"$got" || ! grep -q '"console": "embedded"' <<<"$got"; then
      die "$name: version smoke test failed: $got"
    fi
    notices=$("$work/$name/aheadloop" licenses)
    grep -q 'Apache License' <<<"$notices" || die "$name: licenses smoke test failed"
    echo "$name: built, archived, native smoke test passed"
  else
    echo "$name: cross-compiled and archived (not run on this host)"
  fi
done

if command -v helm >/dev/null; then
  helm lint "$src/deploy/helm/aheadloop" --set image.digest="sha256:$(printf '0%.0s' $(seq 64))" \
    --set executor.platform=linux/amd64 --set server.pkiSecret=pki --set executor.credentialSecret=worker >/dev/null
  helm package "$src/deploy/helm/aheadloop" --version "$version" --app-version "$version" -d "$out" >/dev/null
  tar -tzf "$out/aheadloop-$version.tgz" | grep -qx 'aheadloop/LICENSE' || die "Helm package has no LICENSE"
else
  echo "warning: helm not found; no chart package" >&2
fi

build=development
[ "$RELEASE" = true ] && build=release
cat >"$out/aheadloop_${version}_build.json" <<EOF
{
  "version": "$version",
  "build": "$build",
  "commit": "$COMMIT",
  "tree_state": "$TREE_STATE",
  "staged_source_sha256": "$digest",
  "source_date_epoch": $SOURCE_DATE_EPOCH,
  "go": "$(go env GOVERSION)",
  "node": "$(node --version)",
  "pnpm": "$(cd "$src/frontend" && pnpm --version)",
  "targets": "$targets",
  "settings": "CGO_ENABLED=0 GOAMD64=v1 GOARM64=v8.0 go build -trimpath -buildvcs=false -ldflags '$ldflags'"
}
EOF
sums "$out"
echo "wrote $out:"
(cd "$out" && cat SHA256SUMS)
