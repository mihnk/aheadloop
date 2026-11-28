#!/usr/bin/env bash
# Lightweight regression measurements (not a performance claim).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d /tmp/aheadloop-perf.XXXXXX)"
export AHEADLOOP_HOME="$TMP/home"
BIN="$TMP/aheadloop"
IMG="alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"
trap '"$BIN" daemon stop >/dev/null 2>&1 || true' EXIT
cd "$ROOT" && go build -o "$BIN" ./cmd/aheadloop

ms() { python3 -c 'import time;print(int(time.time()*1000))'; }

echo "== CLI startup (aheadloop version, 20 runs)"
t0=$(ms); for i in $(seq 20); do "$BIN" version >/dev/null; done; t1=$(ms)
echo "mean $(( (t1-t0)/20 )) ms per invocation"

echo "== Daemon idle resources (after 10 s idle)"
"$BIN" daemon start >/dev/null
sleep 10
pid=$(cat "$AHEADLOOP_HOME/run/daemon.pid")
ps -o rss=,time= -p "$pid" | awk '{printf "RSS %.1f MiB, cumulative CPU %s\n", $1/1024, $2}'
t0=$(ms); for i in $(seq 20); do "$BIN" daemon status >/dev/null; done; t1=$(ms)
echo "daemon status round trip: mean $(( (t1-t0)/20 )) ms (includes CLI startup)"

echo "== Execution overhead for a trivial check ('true'), 5 runs each"
WS="$TMP/ws"; mkdir -p "$WS"; echo x > "$WS/f"
cat > "$WS/aheadloop.json" <<JSON
{"version":1,"project":{"id":"perf"},"defaults":{"image":"$IMG","cpus":1,"memory_mb":128},"checks":[{"name":"noop","run":["true"],"cacheable":false}]}
JSON
docker image inspect "$IMG" >/dev/null 2>&1 || docker pull -q "$IMG" >/dev/null
(cd "$WS" && "$BIN" policy approve --yes >/dev/null && "$BIN" session start --agent perf >/dev/null)
t0=$(ms); for i in $(seq 5); do docker run --rm --network none "$IMG" true; done; t1=$(ms)
echo "plain docker run --rm: mean $(( (t1-t0)/5 )) ms"
t0=$(ms); for i in $(seq 5); do echo "$i" > "$WS/f"; (cd "$WS" && "$BIN" verify >/dev/null); done; t1=$(ms)
echo "aheadloop verify (snapshot + schedule + hardened container + evidence + CLI): mean $(( (t1-t0)/5 )) ms"
(cd "$WS" && "$BIN" --json status --limit 5) | python3 -c '
import json,sys
d=json.load(sys.stdin)
for r in d["requests"]:
    c=r["checks"][0]; print("  check container time", c["duration_ms"], "ms")'
"$BIN" daemon status --json 2>/dev/null | python3 -c 'import json,sys; d=json.load(sys.stdin); print("scheduler: mean %.0f ns per decision" % d["scheduler_ns_per_decision"])' || true

echo "== Go micro-benchmarks"
cd "$ROOT" && go test -run '^$' -bench . -benchtime 20x ./internal/snapshot/ ./internal/scheduler/ | grep -E "^Benchmark"
rm -rf "$TMP"
