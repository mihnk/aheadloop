#!/usr/bin/env bash
# Real agent through the live UI: Claude Code (`claude -p`) works in a copy
# of examples/go-service with a planted test failure, while headless Chrome
# watches the live console. Needs Docker, the `claude` CLI (signed in) and
# bin/aheadloop built with the UI (make build-ui). Uses model quota.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
BIN="$ROOT/bin/aheadloop"
command -v claude >/dev/null || { echo "claude CLI not found" >&2; exit 2; }
docker info >/dev/null 2>&1 || { echo "Docker is not running" >&2; exit 2; }
TMP=$(mktemp -d /tmp/aluiagent.XXXXXX)
H="$TMP/h"
WS="$TMP/ws"
source "$(dirname "${BASH_SOURCE[0]}")/assets-guard.sh"
SHOTS=$(shots_dir ui-agent) || exit 2

cleanup() {
  [ -n "${UIPID:-}" ] && kill "$UIPID" 2>/dev/null || true
  "$BIN" --home "$H" daemon stop >/dev/null 2>&1 || true
}
trap cleanup EXIT
cp -R "$ROOT/examples/go-service" "$WS"
# Planted bug: tax rounds down instead of half up (the existing tests catch it).
sed -i.bak 's|(amount\*bps + 5000) / 10000|amount * bps / 10000|' "$WS/pricing/pricing.go" && rm "$WS/pricing/pricing.go.bak"
(cd "$WS" && git init -q && git add -A && git -c user.name=e2e -c user.email=e2e@example.invalid commit -qm init)
"$BIN" --home "$H" daemon start
(cd "$WS" && "$BIN" --home "$H" init --project-id go-service --approve && "$BIN" --home "$H" integration install claude-code)
"$BIN" --home "$H" ui --no-open --port 0 >"$TMP/ui.out" 2>"$TMP/ui.err" &
UIPID=$!
for _ in $(seq 1 50); do grep -q '#login=' "$TMP/ui.out" 2>/dev/null && break; sleep 0.1; done
LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$TMP/ui.out" | head -1)
cd "$ROOT/frontend"
AL_AGENT=claude AL_TMP="$TMP" AL_WS_A="$WS" AL_LINK="$LINK" AL_SHOTS="$SHOTS" AL_BIN="$BIN" AL_HOME="$H" AL_WS_B="$WS" \
  pnpm exec playwright test e2e/agent.spec.ts
echo "agent demo: passed. Events: $BIN --home $H events --limit 200 ; workspace $WS"
"$BIN" --home "$H" --json events --limit 500 > "$TMP/events.json"
echo "raw events: $TMP/events.json ; agent output: $TMP/claude.json"
