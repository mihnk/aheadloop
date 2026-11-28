#!/usr/bin/env bash
# Demo B — cross-worker artifact pipeline: an artifact produced on
# worker A is uploaded to the server's object store and consumed, verified
# and read-only, by a check on worker B; the final gate is confirmed by an
# independent fresh run (a standalone daemon in another home, no reuse).
source "$(dirname "$0")/remote-lib.sh"
cluster_setup remote-b 5
worker_start w1
issue developer alice pipeline
WS=$(project_ws ws pipeline alice '[
 {"name": "produce", "inputs": ["app.txt"], "reuse": "result", "outputs": [{"name": "dist", "path": "dist/"}],
  "run": ["sh", "-c", "mkdir -p dist && cp app.txt dist/app.txt && sha256sum app.txt > dist/SHA256 && echo produced on $(hostname)"]},
 {"name": "consume", "inputs": ["check.sh"], "reuse": "result", "uses": [{"artifact": "produce.dist", "path": "/artifacts/dist"}],
  "run": ["sh", "check.sh"]}]')
echo "status=ok" > "$WS/app.txt"
cat > "$WS/check.sh" <<'SH'
set -e
grep -q status=ok /artifacts/dist/app.txt
cd /artifacts/dist && sha256sum -c SHA256
if touch /artifacts/dist/x 2>/dev/null; then echo "artifact is writable"; exit 1; fi
echo "artifact verified and read-only"
SH
approve_fixture "$WS"
(cd "$WS" && as alice session start --agent demo-b >/dev/null)
echo
echo "== 1. only worker A: produce and consume on w1"
rverify alice "$WS" >/dev/null; rsummary
expect "produced on w1" 'r["result"] == "passed" and c["produce"]["worker"] == "w1"'
PROD=$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); print([c for c in r["checks"] if c["check"]=="produce"][0]["outputs"][0]["digest"])' "$T/last.json")
echo
echo "== 2. worker B joins, worker A stops; the consumer's input changes"
worker_start w2
kill "$PID_w1"; wait "$PID_w1" 2>/dev/null || true
echo "# changed" >> "$WS/check.sh"
rverify alice "$WS" >/dev/null; rsummary
expect "producer reused, consumer executed on w2 with the same artifact" 'c["produce"]["disposition"] == "reused" and c["consume"]["worker"] == "w2" and c["consume"]["status"] == "passed" and c["consume"]["consumes"][0]["digest"] == "'"$PROD"'"'
grep -E "assignment|consume" "$T/w2.log" | head -3
echo
echo "== 3. the gate, and an independent fresh run (standalone daemon, no reuse)"
(cd "$WS" && as alice gate | head -1)
OH="$T/oracle-home"; OWS="$T/oracle-ws"
cp -R "$WS" "$OWS"
"$BIN" --home "$OH" daemon start >/dev/null
(cd "$OWS" && "$BIN" --home "$OH" policy approve --yes >/dev/null && "$BIN" --home "$OH" session start --agent oracle >/dev/null)
(cd "$OWS" && "$BIN" --home "$OH" verify --no-reuse >/dev/null) && echo "  oracle: passed" || echo "  oracle: FAILED"
"$BIN" --home "$OH" daemon stop >/dev/null
echo
echo "demo B passed. state: $T"
