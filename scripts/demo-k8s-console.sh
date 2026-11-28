#!/usr/bin/env bash
# Console demonstration: the read-only live console (aheadloop ui,
# administrator view) against the Kubernetes-hosted server while real Jobs
# run and one check is unschedulable. Screenshots (both themes) go to
# AL_SHOTS (default: a temporary directory). Needs Demo A's installation,
# headless system Chrome and bin/aheadloop built with the UI (make build-ui).
source "$(dirname "$0")/k8s-lib.sh"
SHOTS=$(shots_dir k8s-console) || exit 2
AL_EXEC_CPUS=16 k8s_install
k8s_connect
issue developer vera console-demo
WS="$K/ws-console"
rm -rf "$WS"; mkdir -p "$WS"
cat >"$WS/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "console-demo"}, "defaults": {"image": "$ALPINE", "timeout_seconds": 300, "cpus": 0.5, "memory_mb": 128},
 "checks": [{"name": "long-1", "run": ["sh", "-c", "sleep 90"]}, {"name": "long-2", "run": ["sh", "-c", "sleep 90"]},
            {"name": "too-big", "cpus": 12, "run": ["true"]}]}
JSON
echo "$(date +%s%N)" >"$WS/seed"
approve_fixture "$WS"
(cd "$WS" && as vera session start --agent console >/dev/null)
(cd "$WS" && as vera --json verify --async >/dev/null)
AHEADLOOP_HOME="$K/ops-admin" "$BIN" ui --no-open --port 0 >"$K/ui.out" 2>"$K/ui.err" &
PIDS+=("$!")
for _ in $(seq 1 100); do grep -q '#login=' "$K/ui.out" 2>/dev/null && break; sleep 0.1; done
LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$K/ui.out" | head -1)
(cd "$ROOT/frontend" && AL_K8S_LINK="$LINK" AL_SHOTS="$SHOTS" pnpm exec playwright test e2e/kubernetes.spec.ts)
k8s_install
echo "console demo passed. screenshots: $SHOTS"
