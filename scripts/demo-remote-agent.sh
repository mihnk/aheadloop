#!/usr/bin/env bash
# Demo E — a real Claude Code session (`claude -p`) using remote
# execution: the agent works in a copy of examples/go-service with a planted
# rounding bug; its hooks (installed in that copy only) talk to the central
# server with a developer credential; two workers run the Go checks with
# Docker; the console (aheadloop ui, read-only) shows workers, assignments
# and the session. The developer client's PATH has no Docker. Needs the
# claude CLI (signed in), headless Chrome, and bin/aheadloop built with the
# UI (make build-ui). Uses model quota.
source "$(dirname "$0")/remote-lib.sh"
command -v claude >/dev/null || { echo "claude CLI not found" >&2; exit 2; }
source "$(dirname "${BASH_SOURCE[0]}")/assets-guard.sh"
SHOTS=$(shots_dir remote-agent) || exit 2

cluster_setup remote-e 10
worker_start w1 '{"slots": 2, "cpus": 4, "memory_mb": 4096}'
worker_start w2 '{"slots": 2, "cpus": 4, "memory_mb": 4096}'
issue developer alice go-service
WS="$T/ws"
cp -R "$ROOT/examples/go-service" "$WS"
sed -i.bak 's|(amount\*bps + 5000) / 10000|amount * bps / 10000|' "$WS/pricing/pricing.go" && rm "$WS/pricing/pricing.go.bak"
(cd "$WS" && git init -q && git add -A && git -c user.name=demo -c user.email=demo@example.invalid commit -qm init)
(cd "$WS" && as alice init --project-id go-service --no-approve >/dev/null)
approve_fixture "$WS"
# Hooks of this demo workspace only (never this repository's .claude/).
(cd "$WS" && as alice integration install claude-code >/dev/null)
grep -o "\"command\": \"[^\"]*\"" "$WS/.claude/settings.local.json" | head -2
# The developer machine's view: no docker on PATH for the agent and its hooks.
NODOCKER="$T/nodocker-bin"
mkdir -p "$NODOCKER"
for b in claude git node sh bash env python3 sed grep cat ls; do p=$(command -v "$b" || true); [ -n "$p" ] && ln -sf "$p" "$NODOCKER/$b"; done
AHEADLOOP_HOME="$T/alice" "$BIN" ui --no-open --port 0 >"$T/ui.out" 2>"$T/ui.err" &
UIPID=$!
PIDS+=("$UIPID")
for _ in $(seq 1 100); do grep -q '#login=' "$T/ui.out" 2>/dev/null && break; sleep 0.1; done
LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$T/ui.out" | head -1)
cd "$ROOT/frontend"
AL_AGENT=claude AL_TMP="$T" AL_WS="$WS" AL_LINK="$LINK" AL_SHOTS="$SHOTS" PATH="$NODOCKER:$(dirname "$(command -v pnpm)"):$(dirname "$(command -v node)"):/usr/bin:/bin" \
  AHEADLOOP_HOME="$T/alice" DOCKER_HOST=unix:///nonexistent/docker.sock \
  pnpm exec playwright test e2e/remote-agent.spec.ts
echo
echo "== the agent's session, as the server recorded it"
as alice --json session list > "$T/sessions.json"
python3 - "$T/sessions.json" <<'PY'
import json, sys
for s in json.load(open(sys.argv[1])):
    c = s.get("completion") or {}
    print(f"  {s['id']} {s['agent']} developer={s['developer']} client={s.get('client')} remote={s.get('remote')} completion gate={c.get('gate')} decision={c.get('decision')}")
PY
as admin --json events --limit 2000 > "$T/events.json"
python3 - "$T/events.json" <<'PY'
import json, sys, collections
evs = json.load(open(sys.argv[1]))
c = collections.Counter(e["type"] for e in evs)
for t in ("agent.boundary.evaluated", "workspace.change_observed", "verification.requested", "assignment.completed", "verification.failed", "gate.evaluated"):
    print(f"  {t:<28} {c.get(t, 0)}")
for e in evs:
    if e["type"] == "agent.boundary.evaluated":
        d = e.get("data") or {}
        print(f"    boundary: gate={d.get('gate')} decision={d.get('decision')} snapshot={str(e.get('snapshot',''))[:12]}")
PY
assignments
echo
echo "demo E passed. agent output: $T/claude.json ; events: $T/events.json ; screenshots: $SHOTS"
