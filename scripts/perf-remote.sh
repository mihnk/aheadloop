#!/usr/bin/env bash
# Lightweight measurements (not a benchmark): one host, loopback mTLS,
# one server, two worker processes sharing one Docker engine. Every number
# is measured unless labelled "computed".
source "$(dirname "$0")/remote-lib.sh"
rss() { ps -o rss= -p "$1" | awk '{printf "%.1f MiB", $1/1024}'; }
t0=$(now_ms)
cluster_setup perf-remote 5
t1=$(now_ms)
echo "server start to listening: $((t1 - t0)) ms (includes CA-signed TLS setup and state recovery)"
sleep 2
echo "server idle RSS: $(rss "$SERVER_PID")"
for w in w1 w2; do
  a=$(now_ms); worker_start "$w" '{"slots": 4, "cpus": 4, "memory_mb": 4096}' >/dev/null; b=$(now_ms)
  echo "worker $w: process start to healthy (registration, Docker probe, first heartbeat): $((b - a)) ms"
done
sleep 5
echo "worker idle RSS: w1 $(rss "$PID_w1"), w2 $(rss "$PID_w2")"
echo "server RSS with two idle workers: $(rss "$SERVER_PID")"
HB=$(as admin --json worker list | python3 -c 'import json,sys; print(len(json.dumps({"instance":"wi_x","capabilities":json.load(sys.stdin)[0]["capabilities"],"held":[]})))')
echo "heartbeat: one request per worker per second (server.json heartbeat_seconds=1 here; default 3), ~${HB} bytes JSON body (computed from the capability document)"

issue developer alice perf
# Workspace: 2,000 files of 4 KiB (8 MiB) plus the checks.
WS=$(project_ws ws perf alice '[
 {"name": "noop", "reuse": "none", "run": ["true"]},
 {"name": "produce", "inputs": ["seed.txt"], "reuse": "result", "outputs": [{"name": "blob", "path": "out/"}],
  "run": ["sh", "-c", "mkdir -p out && head -c 52428800 /dev/urandom > out/blob.bin"]},
 {"name": "consume", "inputs": ["c.txt"], "reuse": "none", "uses": [{"artifact": "produce.blob", "path": "/artifacts/blob"}],
  "run": ["sh", "-c", "test $(wc -c < /artifacts/blob/blob.bin) -eq 52428800"]}]')
python3 - "$WS" <<'PY'
import os, sys
ws = sys.argv[1]
for i in range(2000):
    d = os.path.join(ws, "src", f"d{i % 40:02d}")
    os.makedirs(d, exist_ok=True)
    open(os.path.join(d, f"f{i:04d}.txt"), "w").write((f"file {i} " * 600)[:4096])
open(os.path.join(ws, "seed.txt"), "w").write("seed\n")
open(os.path.join(ws, "c.txt"), "w").write("c1\n")
PY
approve_fixture "$WS"
(cd "$WS" && as alice session start --agent perf >/dev/null)
echo
echo "== snapshot transfer (client remote sync: hash every file, ask what is missing, upload, register)"
for label in "first (nothing on the server)" "unchanged" "10 files changed"; do
  [ "$label" = "10 files changed" ] && for i in 0 1 2 3 4 5 6 7 8 9; do echo "edit $i" >> "$WS/src/d0$i/f000$i.txt"; done
  (cd "$WS" && as alice --json remote sync) > "$T/sync.json"
  python3 - "$T/sync.json" "$label" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
print("  %-30s files %d, %.1f MiB, objects %d, missing %d, uploaded %.0f KiB, hash %.0f ms, transfer %.0f ms" % (
    sys.argv[2], s["files"], s["bytes"] / 1048576, s["objects"], s["missing"], s["uploaded_bytes"] / 1024, s["hash_ms"], s["transfer_ms"]))
PY
done
echo
echo "== artifact transfer overhead (50 MiB output, produced on w1, consumed on w2 after w1 stops)"
kill "$PID_w2"; wait "$PID_w2" 2>/dev/null || true
ms=$(rverify alice "$WS"); echo "  w1 only, produce + consume: ${ms} ms"
rsummary | sed -n 3,4p
worker_start w2 '{"slots": 4, "cpus": 4, "memory_mb": 4096}' >/dev/null
kill "$PID_w1"; wait "$PID_w1" 2>/dev/null || true
echo c2 > "$WS/c.txt"
ms=$(rverify alice "$WS"); echo "  w2 only, consumer re-executes with the artifact downloaded from the server: ${ms} ms"
rsummary | sed -n 3,4p
as admin --json events --type assignment --limit 2000 > "$T/asg.json"
python3 - "$T/asg.json" <<'PY'
import json, sys
import re
from datetime import datetime
def ts(s):
    s = re.sub(r"\.(\d+)", lambda m: "." + (m.group(1) + "000000")[:6], s.replace("Z", "+00:00"))
    return datetime.fromisoformat(s)
evs = json.load(open(sys.argv[1])) # oldest first (newest last)
t = {}
for e in evs:
    d = e.get("data") or {}
    t.setdefault(d.get("assignment"), {})[e["type"]] = (ts(e["time"]), e.get("check"), d.get("worker"))
for a, x in t.items():
    if "assignment.accepted" in x and "assignment.running" in x and x["assignment.running"][1] in ("consume",):
        ms = (x["assignment.running"][0] - x["assignment.accepted"][0]).total_seconds() * 1000
        print(f"  consume on {x['assignment.running'][2]}: accepted -> running (inputs downloaded, verified, materialized) {ms:.0f} ms")
PY
worker_start w1 '{"slots": 4, "cpus": 4, "memory_mb": 4096}' >/dev/null
echo
echo "== dispatch and scheduling latency (30 trivial checks, reuse none, two workers x 4 slots)"
python3 - "$WS/aheadloop.json" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p))
c["checks"] = [{"name": f"t{i:02d}", "reuse": "none", "run": ["true"]} for i in range(30)]
json.dump(c, open(p, "w"), indent=1)
PY
approve_fixture "$WS"
ms=$(rverify alice "$WS"); echo "  request with 30 checks: ${ms} ms wall (submission to all checks ended)"
as admin --json events --type assignment.accepted --limit 2000 | python3 -c '
import json, sys, statistics
d = sorted((e.get("data") or {}).get("dispatch_ms", 0) for e in json.load(sys.stdin)[:30])
print(f"  dispatch (offered -> accepted by the worker, long poll included): p50 {statistics.median(d):.1f} ms, p95 {d[int(len(d)*0.95)-1]:.1f} ms, max {d[-1]:.1f} ms (n={len(d)})")'
as admin --json remote status > "$T/rs.json"
python3 - "$T/rs.json" <<'PY'
import json, sys
st = json.load(open(sys.argv[1])).get("server_status") or {}
print("  engine scheduling decision time (incl. worker placement): %.1f us per decision (average since server start)" % (st.get("scheduler_ns_per_decision", 0) / 1000))
PY
echo
echo "== concurrent request handling (10 sessions submit at once, 30 checks each, reuse none)"
for i in $(seq 1 10); do (cd "$WS" && as alice session start --agent "c$i" --json > "$T/s$i.json"); done
a=$(now_ms)
JOBS=()
for i in $(seq 1 10); do
  sid=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["id"])' "$T/s$i.json")
  (cd "$WS" && AHEADLOOP_HOME="$T/alice" "$BIN" --json verify --session "$sid" > "$T/r$i.json" 2>&1) & JOBS+=($!)
done
for j in "${JOBS[@]}"; do wait "$j" || true; done
b=$(now_ms)
python3 - "$T" <<'PY'
import json, sys, glob
ok = 0
for f in glob.glob(f"{sys.argv[1]}/r*.json"):
    try:
        r = json.load(open(f)); r = r.get("request", r)
        ok += r.get("result") == "passed"
    except Exception:
        pass
print(f"  {ok}/10 requests passed")
PY
echo "  300 executions over 8 slots: $((b - a)) ms wall"
echo "  server RSS after the runs: $(rss "$SERVER_PID")"
echo
echo "perf done. state: $T"
