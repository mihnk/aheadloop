#!/usr/bin/env bash
# Live UI browser end-to-end test: real daemon, real Docker, real browser API,
# headless system Chrome (Playwright). Screenshots go to a temporary directory (or AL_SHOTS, guarded: scripts/assets-guard.sh).
# Usage: make test-ui-e2e   (builds the binary with the embedded UI first)
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
BIN="$ROOT/bin/aheadloop"
docker info >/dev/null 2>&1 || { echo "Docker is not running" >&2; exit 2; }
TMP=$(mktemp -d /tmp/aluie2e.XXXXXX)
H="$TMP/h"
source "$(dirname "${BASH_SOURCE[0]}")/assets-guard.sh"
SHOTS=$(shots_dir ui-e2e) || exit 2

cleanup() {
  [ -n "${UIPID:-}" ] && kill "$UIPID" 2>/dev/null || true
  # Docker cache volumes outlive the home: remove them while the daemon runs.
  "$BIN" --home "$H" cache prune --all-deps >/dev/null 2>&1 || true
  "$BIN" --home "$H" daemon stop >/dev/null 2>&1 || true
}
trap cleanup EXIT
for w in a b; do
  cp -R "$ROOT/examples/go-service" "$TMP/ws-$w"
  (cd "$TMP/ws-$w" && git init -q && git add -A && git -c user.name=e2e -c user.email=e2e@example.invalid commit -qm init)
done
"$BIN" --home "$H" daemon start --max-parallel 2
(cd "$TMP/ws-a" && "$BIN" --home "$H" init --project-id go-service --approve)
(cd "$TMP/ws-b" && "$BIN" --home "$H" init --project-id go-service --approve)
# init proposes fmt as optional. The test shows persistent result reuse in a
# session's gate, which lists required checks only, and fmt is the generated
# check that opts into result reuse: make it required in both workspaces (a
# strengthening, approved like any policy change).
for w in a b; do
  python3 -I - "$TMP/ws-$w/aheadloop.json" <<'EOF'
import json, sys
p = sys.argv[1]
c = json.load(open(p))
for ch in c["checks"]:
    if ch["name"] == "fmt":
        ch.pop("required")
json.dump(c, open(p, "w"), indent=2)
EOF
done
(cd "$TMP/ws-a" && "$BIN" --home "$H" policy approve --yes --actor e2e --note "fmt required for the reuse test")
"$BIN" --home "$H" ui --no-open --port 0 >"$TMP/ui.out" 2>"$TMP/ui.err" &
UIPID=$!
for _ in $(seq 1 50); do grep -q '#login=' "$TMP/ui.out" 2>/dev/null && break; sleep 0.1; done
LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$TMP/ui.out" | head -1)
[ -n "$LINK" ] || { cat "$TMP/ui.out" "$TMP/ui.err" >&2; exit 1; }
cd "$ROOT/frontend"
AL_BIN="$BIN" AL_HOME="$H" AL_WS_A="$TMP/ws-a" AL_WS_B="$TMP/ws-b" AL_LINK="$LINK" AL_SHOTS="$SHOTS" pnpm exec playwright test e2e/live.spec.ts "$@"
echo "ui-e2e: passed (workspaces and daemon home in $TMP; screenshots in $SHOTS)"
