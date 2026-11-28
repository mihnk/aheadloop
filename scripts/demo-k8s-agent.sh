#!/usr/bin/env bash
# Demo C — a real Claude Code session (`claude -p`) against the
# Kubernetes-hosted server: the agent works in a copy of examples/go-service
# with a planted rounding bug; its hooks (installed in that copy only) talk
# to the server through the port-forward with a developer credential; the
# checks run as Kubernetes Jobs. The agent's PATH has no Docker and
# DOCKER_HOST points nowhere. Needs the claude CLI (signed in). Uses model
# quota. Needs Demo A's installation.
source "$(dirname "$0")/k8s-lib.sh"
command -v claude >/dev/null || { echo "claude CLI not found" >&2; exit 2; }
k8s_connect
issue developer carl go-service
WS="$K/ws-agent"
rm -rf "$WS"; cp -R "$ROOT/examples/go-service" "$WS"
sed -i.bak 's|(amount\*bps + 5000) / 10000|amount * bps / 10000|' "$WS/pricing/pricing.go" && rm "$WS/pricing/pricing.go.bak"
(cd "$WS" && git init -q && git add -A && git -c user.name=demo -c user.email=demo@example.invalid commit -qm init)
(cd "$WS" && as carl init --project-id go-service --no-approve >/dev/null)
approve_fixture "$WS"
(cd "$WS" && as carl integration install claude-code >/dev/null) # this demo workspace only
NODOCKER="$K/nodocker-bin"
rm -rf "$NODOCKER"; mkdir -p "$NODOCKER"
for b in claude git node sh bash env python3 sed grep cat ls head tail dirname basename; do p=$(command -v "$b" || true); [ -n "$p" ] && ln -sf "$p" "$NODOCKER/$b"; done
before=$(as ops-admin --json worker list | python3 -c 'import json,sys; print(sum((w["capabilities"].get("kubernetes") or {}).get("created",0) for w in json.load(sys.stdin)))')
step "the agent (claude -p): no Docker on PATH, DOCKER_HOST unreachable, checks on Kubernetes"
prompt='In pricing/pricing.go, add a one-line doc comment above the Item struct fields block saying amounts are in minor units. Keep the change minimal: do not change any other code unless Aheadloop reports a failing verification; if it does, fix the cause in the code (not the tests).'
t0=$(now_ms)
(cd "$WS" && env -u DOCKER_CONTEXT PATH="$NODOCKER:/usr/bin:/bin" AHEADLOOP_HOME="$K/carl" DOCKER_HOST=unix:///nonexistent/docker.sock \
  claude -p "$prompt" --permission-mode acceptEdits --output-format json </dev/null >"$K/claude.json" 2>"$K/claude.err") || { echo "claude exited non-zero" >&2; tail -5 "$K/claude.err" >&2; }
echo "  agent finished in $(( ($(now_ms) - t0) / 1000 )) s"
python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print("  agent result:", (d.get("result") or "")[:400].replace("\n"," "))' "$K/claude.json" || true
step "what the agent changed"
(cd "$WS" && git --no-pager diff --stat && git --no-pager diff pricing/pricing.go | grep '^[-+][^-+]' | sed 's/^/  /')
step "the server's record of the session"
(cd "$WS" && as carl --json session list >"$K/sessions.json")
python3 - "$K/sessions.json" <<'PY'
import json, sys
for s in json.load(open(sys.argv[1])):
    c = s.get("completion") or {}
    print(f"  {s['id']} agent={s['agent']} developer={s['developer']} remote={s.get('remote')} state={s['state']} completion gate={c.get('gate')} decision={c.get('decision')}")
PY
(cd "$WS" && as carl --json status --limit 20 >"$K/requests.json" 2>/dev/null) || true
as ops-admin --json events --limit 3000 >"$K/events.json"
python3 - "$K/events.json" <<'PY'
import json, sys, collections
evs = [e for e in json.load(open(sys.argv[1])) if e.get("project") == "go-service" or (e.get("data") or {}).get("project") == "go-service"]
c = collections.Counter(e["type"] for e in evs)
for t in ("agent.boundary.evaluated", "verification.requested", "verification.started", "verification.failed", "verification.passed", "gate.evaluated", "feedback.delivered"):
    print(f"  {t:<28} {c.get(t, 0)}")
for e in evs:
    if e["type"] == "agent.boundary.evaluated":
        d = e.get("data") or {}
        print(f"    boundary: gate={d.get('gate')} decision={d.get('decision')} snapshot={str(e.get('snapshot',''))[:12]}")
workers = collections.Counter((e.get("data") or {}).get("worker") for e in evs if e["type"] == "verification.started")
print(f"  executions by worker: {dict(workers)}")
PY
after=$(as ops-admin --json worker list | python3 -c 'import json,sys; print(sum((w["capabilities"].get("kubernetes") or {}).get("created",0) for w in json.load(sys.stdin)))')
echo "  Kubernetes Jobs created during the session: $((after - before))"
python3 - "$K/sessions.json" <<'PY' || { echo "FAILED: the session did not complete with a passed gate" >&2; exit 1; }
import json, sys
ss = json.load(open(sys.argv[1]))
assert any((s.get("completion") or {}).get("gate") == "passed" for s in ss), "no verified completion"
PY
echo "  ok: the agent saw the failure, fixed the code, and completed with a passed gate"
echo
echo "demo C passed. agent output: $K/claude.json ; events: $K/events.json"
