#!/usr/bin/env bash
# Demo C — multi-agent coordination (real Docker), observed through the
# live web UI (Playwright, headless system Chrome).
#
# Three sessions, labelled agent-a/b/c, work in three clones of one
# repository (same project). They are driven by this script through the
# CLI: scripted sessions, not LLM agents (a real-agent variant is
# scripts/ui-agent-demo.sh). They submit overlapping verification at the
# same time:
#   - identical whole-snapshot checks run once and are shared in flight, or
#     reused once completed;
#   - the non-cacheable check executes independently for every request.
. "$(dirname "$0")/demo-lib.sh"
demo_setup multi
source "$(dirname "${BASH_SOURCE[0]}")/assets-guard.sh"
SHOTS=$(shots_dir multiagent) || exit 2

for a in a b c; do
  W=$(workspace "$ROOT/examples/go-service" "ws-$a")
  cat >"$W/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "demo-multi"},
 "defaults": {"image": "$GOIMAGE", "timeout_seconds": 600, "cpus": 1, "memory_mb": 1024, "network": "none"},
 "caches": [{"name": "go-build", "path": "/cache/go-build", "scope": "execution"}],
 "checks": [
  {"name": "build", "run": ["go", "build", "./..."], "env": $goenv, "caches": ["go-build"], "reuse": "result"},
  {"name": "test", "run": ["go", "test", "./..."], "env": $goenv, "caches": ["go-build"], "depends_on": ["build"], "reuse": "result"},
  {"name": "integration", "run": ["sh", "-c", "sleep 3; go test -count=1 ./pricing/"], "env": $goenv, "caches": ["go-build"], "reuse": "none"}
 ]}
JSON
  (cd "$W" && git add -A && git -c user.name=demo -c user.email=demo@example.invalid commit -qm config)
done
(cd "$TMP/ws-a" && al init --approve >/dev/null)
for a in a b c; do (cd "$TMP/ws-$a" && al session start --agent "agent-$a" --developer "dev-$a" --team demo >/dev/null); done
al ui --no-open --port 0 >"$TMP/ui.out" 2>"$TMP/ui.err" &
UIPID=$!
trap 'kill $UIPID 2>/dev/null || true; demo_cleanup' EXIT
for _ in $(seq 1 50); do grep -q '#login=' "$TMP/ui.out" 2>/dev/null && break; sleep 0.1; done
LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$TMP/ui.out" | head -1)
[ -n "$LINK" ] || { cat "$TMP/ui.out" "$TMP/ui.err" >&2; exit 1; }
cd "$ROOT/frontend"
AL_BIN="$BIN" AL_HOME="$H" AL_WS="$TMP" AL_LINK="$LINK" AL_SHOTS="$SHOTS" pnpm exec playwright test e2e/multiagent.spec.ts
echo "demo-multiagent: passed (home $H; screenshots in $SHOTS)"
