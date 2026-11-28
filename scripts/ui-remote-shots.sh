#!/usr/bin/env bash
# Console screenshots of a central server: two workers, a pipeline
# across workers, a worker killed during execution (lost generation,
# reassigned), then the console (no agent, no model usage).
source "$(dirname "$0")/remote-lib.sh"
source "$(dirname "${BASH_SOURCE[0]}")/assets-guard.sh"
SHOTS=$(shots_dir ui-remote) || exit 2

cluster_setup ui-remote 3
worker_start w1
worker_start w2
issue developer alice console
WS=$(project_ws ws console alice '[
 {"name": "build", "inputs": ["app.txt"], "reuse": "result", "outputs": [{"name": "bin", "path": "out/"}], "run": ["sh", "-c", "mkdir -p out && cp app.txt out/app"]},
 {"name": "test", "inputs": ["t.txt"], "retry": "lost", "uses": [{"artifact": "build.bin", "path": "/artifacts/bin"}], "run": ["sh", "-c", "sleep 4; grep -q ok /artifacts/bin/app"]},
 {"name": "lint", "run": ["sh", "-c", "grep -q ok app.txt"], "reuse": "result"}]')
echo "status ok" > "$WS/app.txt"; echo 1 > "$WS/t.txt"
approve_fixture "$WS"
(cd "$WS" && as alice session start --agent console-demo >/dev/null)
rverify alice "$WS" >/dev/null; rsummary
echo 2 > "$WS/t.txt"
id=$(cd "$WS" && as alice --json verify --async | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
for _ in $(seq 1 100); do
  (cd "$WS" && as alice --json status --request "$id" > "$T/st.json")
  w=$(python3 -c 'import json,sys; c=[c for c in json.load(open(sys.argv[1]))["checks"] if c["check"]=="test"][0]; print(c.get("worker","") if c["status"]=="running" else "")' "$T/st.json")
  [ -n "$w" ] && break; sleep 0.2
done
echo "test running on $w: kill -9"; eval "kill -9 \$PID_$w"
for _ in $(seq 1 200); do (cd "$WS" && as alice --json status --request "$id" > "$T/last.json"); python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["state"]!="active" else 1)' "$T/last.json" && break; sleep 0.25; done
rsummary
echo "bad" > "$WS/app.txt"; rverify alice "$WS" >/dev/null; rsummary
echo "status ok" > "$WS/app.txt"; rverify alice "$WS" --no-reuse >/dev/null
AHEADLOOP_HOME="$T/alice" "$BIN" ui --no-open --port 0 >"$T/ui.out" 2>"$T/ui.err" &
PIDS+=($!)
for _ in $(seq 1 100); do grep -q '#login=' "$T/ui.out" 2>/dev/null && break; sleep 0.1; done
LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$T/ui.out" | head -1)
cd "$ROOT/frontend"
AL_REMOTE_SHOTS=1 AL_LINK="$LINK" AL_SHOTS="$SHOTS" pnpm exec playwright test e2e/remote-console.spec.ts
echo "screenshots in $SHOTS"
