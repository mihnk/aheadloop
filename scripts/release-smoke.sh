#!/usr/bin/env bash
# Installation and first-run smoke test of a release archive on the machine
# that runs it (docs/releasing.md). Native only: it refuses an archive whose
# OS and architecture differ from the host.
#
#   scripts/release-smoke.sh DIST_DIR VERSION
#
# Checks the archive against SHA256SUMS, installs it without root into a
# temporary prefix, then: version and platform, daemon start, a throwaway
# copy of examples/go-service with its first policy approved in a throwaway
# home (a synthetic fixture, never this repository), a real verification
# with Docker, the gate, the web console (HTTP only, no browser), cache
# pruning and a graceful daemon stop. Needs Docker.
set -euo pipefail
dist=$(cd "${1:?dist dir}" && pwd -P) version=${2:?version}
ROOT=$(cd "$(dirname "$0")/.." && pwd -P)
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $(uname -m) in x86_64 | amd64) arch=amd64 ;; aarch64 | arm64) arch=arm64 ;; *) echo "unsupported machine $(uname -m)" >&2; exit 2 ;; esac
name=aheadloop_${version}_${os}_${arch}
T=$(mktemp -d /tmp/alsmoke.XXXXXX)
H=$T/h
A=("$T/bin/aheadloop" --home "$H")
cleanup() {
  [ -n "${ui:-}" ] && kill "$ui" 2>/dev/null || true
  [ -x "$T/bin/aheadloop" ] && { "${A[@]}" cache prune --all-deps >/dev/null 2>&1 || true; "${A[@]}" daemon stop >/dev/null 2>&1 || true; }
  rm -rf "$T"
}
trap cleanup EXIT
step() { echo "== $*"; }

step "host $(uname -s) $(uname -m); archive $name"
step "checksum"
if command -v sha256sum >/dev/null; then (cd "$dist" && sha256sum --check --ignore-missing SHA256SUMS | grep -F "$name.tar.gz: OK"); else (cd "$dist" && shasum -a 256 --check --ignore-missing SHA256SUMS | grep -F "$name.tar.gz: OK"); fi
step "install without root"
mkdir -p "$T/bin" && tar -xzf "$dist/$name.tar.gz" -C "$T" && install -m 0755 "$T/$name/aheadloop" "$T/bin/aheadloop"
test -s "$T/$name/LICENSE" && test -s "$T/$name/licenses/go/LICENSE" && test -s "$T/$name/licenses/web-console/THIRD_PARTY_NOTICES.txt"
step "version"
v=$("$T/bin/aheadloop" --json version)
echo "$v"
grep -q "\"version\": \"$version\"" <<<"$v" && grep -q "\"platform\": \"$os/$arch\"" <<<"$v" && grep -q '"console": "embedded"' <<<"$v" || { echo "version mismatch" >&2; exit 1; }
step "daemon start"
"${A[@]}" daemon start
step "fixture project: examples/go-service, first policy approved in the throwaway home"
cp -R "$ROOT/examples/go-service" "$T/proj"
cd "$T/proj"
git init -q && git add -A && git -c user.name=smoke -c user.email=smoke@example.invalid commit -qm fixture
"${A[@]}" init >/dev/null
"${A[@]}" policy approve --yes
step "verify (real Docker)"
"${A[@]}" session start --agent release-smoke >/dev/null
"${A[@]}" verify
step "gate"
"${A[@]}" gate
step "web console"
"$T/bin/aheadloop" --home "$H" ui --no-open --port 17493 >"$T/ui.log" 2>&1 &
ui=$!
for _ in $(seq 1 40); do curl -sf http://127.0.0.1:17493/ >/dev/null && break; sleep 0.25; done
code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:17493/)
api=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:17493/api/v1/system)
echo "GET / $code; GET /api/v1/system without a token $api"
[ "$code" = 200 ] && [ "$api" = 401 ] || { echo "web console smoke test failed" >&2; exit 1; }
kill -INT "$ui"; wait "$ui" || { echo "ui exited non-zero after SIGINT" >&2; exit 1; }
ui=""
step "graceful stop"
"${A[@]}" cache prune --all-deps >/dev/null
"${A[@]}" daemon stop
echo "release smoke test passed: $name on $(uname -s) $(uname -m)"
