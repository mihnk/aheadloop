#!/usr/bin/env bash
# The live console with a coding-agent session and a CI session of the same
# commit (standalone daemon, real Docker, headless system Chrome). Screenshots
# go to a temporary directory (or AL_SHOTS, guarded: scripts/assets-guard.sh).
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
BIN="$ROOT/bin/aheadloop"
source "$ROOT/scripts/assets-guard.sh"
docker info >/dev/null 2>&1 || { echo "Docker is not running" >&2; exit 2; }
SHOTS=$(shots_dir ui-ci) || exit 2
TMP=$(mktemp -d /tmp/al-ui-ci.XXXXXX)
H="$TMP/h"
cleanup() { [ -n "${UIPID:-}" ] && kill "$UIPID" 2>/dev/null || true; "$BIN" --home "$H" daemon stop >/dev/null 2>&1 || true; }
trap cleanup EXIT
git_() { git -c user.name=demo -c user.email=demo@example.invalid -c init.defaultBranch=main "$@"; }
cp -R "$ROOT/examples/go-service" "$TMP/dev"
python3 - "$TMP/dev/aheadloop.json" <<'PY'
import json, sys
p = sys.argv[1]
img = "golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280"
env = {"GOFLAGS": "-mod=mod", "GOCACHE": "/tmp/gocache", "CGO_ENABLED": "0"}
json.dump({"version": 2, "project": {"id": "ci-console"}, "defaults": {"image": img, "timeout_seconds": 600, "network": "none"},
  "checks": [{"name": "build", "run": ["go", "build", "./..."], "env": env, "reuse": "result"},
             {"name": "vet", "run": ["go", "vet", "./..."], "env": env, "reuse": "result", "depends_on": ["build"]},
             {"name": "test", "run": ["go", "test", "./..."], "env": env, "reuse": "result", "depends_on": ["build"]}],
  "ci": {"fresh": ["test"]}}, open(p, "w"), indent=1)
PY
(cd "$TMP/dev" && git_ init -q && git_ add -A && git_ commit -qm init)
"$BIN" --home "$H" daemon start --max-parallel 2 >/dev/null
(cd "$TMP/dev" && "$BIN" --home "$H" init --approve >/dev/null && "$BIN" --home "$H" session start --agent claude-code >/dev/null && "$BIN" --home "$H" verify >/dev/null)
git_ clone -q "$TMP/dev" "$TMP/ci"
(cd "$TMP/ci" && env GITHUB_ACTIONS=true GITHUB_REPOSITORY=example/ci-console GITHUB_RUN_ID=4711 GITHUB_RUN_ATTEMPT=1 GITHUB_WORKFLOW=aheadloop \
  GITHUB_JOB=verify GITHUB_EVENT_NAME=pull_request GITHUB_REF=refs/pull/12/merge GITHUB_HEAD_REF=feature/pricing GITHUB_BASE_REF=main \
  "$BIN" --home "$H" ci verify --report "$TMP/ci.json" >/dev/null)
CI_SESSION=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["session"])' "$TMP/ci.json")
"$BIN" --home "$H" ui --no-open --port 0 >"$TMP/ui.out" 2>"$TMP/ui.err" &
UIPID=$!
for _ in $(seq 1 50); do grep -q '#login=' "$TMP/ui.out" 2>/dev/null && break; sleep 0.1; done
LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$TMP/ui.out" | head -1)
cd "$ROOT/frontend"
AL_CI_LINK="$LINK" AL_CI_SESSION="$CI_SESSION" AL_SHOTS="$SHOTS" pnpm exec playwright test e2e/ci.spec.ts "$@"
echo "ui-ci: passed (screenshots in $SHOTS)"
