#!/usr/bin/env bash
# Demo C — resource contention across two VMs: two developers submit
# concurrent checks with different CPU and memory needs. Reservations never
# exceed a worker's configured capacity (slots are not the limit here),
# excess work queues with its reason, decisions alternate between
# developers (fair share), and every reservation is released at the end.
source "$(dirname "$0")/multihost-lib.sh"
mh_setup mh-c 6
mh_worker w1 al-w1 '{"slots": 4, "cpus": 2, "memory_mb": 1536}'
mh_worker w2 al-w2 '{"slots": 4, "cpus": 2, "memory_mb": 1024}'
issue developer alice res
issue developer bob res
CHECKS='[
 {"name": "big1", "inputs": ["a.txt"], "cpus": 2, "memory_mb": 1024, "reuse": "none", "run": ["sh", "-c", "sleep 6"]},
 {"name": "big2", "inputs": ["a.txt"], "cpus": 2, "memory_mb": 1024, "reuse": "none", "run": ["sh", "-c", "sleep 6"]},
 {"name": "small1", "inputs": ["a.txt"], "cpus": 1, "memory_mb": 512, "reuse": "none", "run": ["sh", "-c", "sleep 6"]},
 {"name": "small2", "inputs": ["a.txt"], "cpus": 1, "memory_mb": 512, "reuse": "none", "run": ["sh", "-c", "sleep 6"]},
 {"name": "small3", "inputs": ["a.txt"], "cpus": 1, "memory_mb": 512, "reuse": "none", "run": ["sh", "-c", "sleep 6"]}]'
for d in alice bob; do WS=$(project_ws "ws-$d" res "$CHECKS"); echo a > "$WS/a.txt"; done
approve_fixture "$T/ws-alice"
for d in alice bob; do (cd "$T/ws-$d" && as "$d" session start --agent "agent-$d" >/dev/null); done
echo "capacity: w1 2 CPU / 1536 MB / 4 slots; w2 2 CPU / 1024 MB / 4 slots"
echo "demand: each developer 2 x (2 CPU, 1024 MB) + 3 x (1 CPU, 512 MB), all at once"
(cd "$T/ws-alice" && as alice --json verify --async > "$T/ra.json") & PA=$!
(cd "$T/ws-bob" && as bob --json verify --async > "$T/rb.json") & PB=$!
wait "$PA" "$PB"
MAX=$T/max.txt; : > "$MAX"
for _ in $(seq 1 120); do
  as admin --json worker list | python3 -c '
import json, sys
for w in json.load(sys.stdin):
    c = w["capabilities"]
    over = w["used_cpus"] > c["cpus"] + 1e-9 or w["used_memory_mb"] > c["memory_mb"]
    print(w["id"], w["used_slots"], w["used_cpus"], w["used_memory_mb"], "OVER" if over else "ok")' >> "$MAX"
  done_n=0
  for f in ra rb; do id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["id"])' "$T/$f.json"); s=$(as alice --json status --request "$id" 2>/dev/null | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])' 2>/dev/null || as bob --json status --request "$id" | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])'); [ "$s" != active ] && done_n=$((done_n+1)); done
  [ "$done_n" = 2 ] && break
  sleep 0.5
done
python3 - "$MAX" <<'PY'
import sys, collections
peak = collections.defaultdict(lambda: [0, 0.0, 0])
over = 0
for line in open(sys.argv[1]):
    w, s, c, m, flag = line.split()
    p = peak[w]; p[0] = max(p[0], int(s)); p[1] = max(p[1], float(c)); p[2] = max(p[2], int(m))
    over += flag == "OVER"
for w, (s, c, m) in sorted(peak.items()):
    print(f"  peak reservations {w}: {s} slots, {c:g} CPU, {m} MB")
print(f"  samples over capacity: {over}")
sys.exit(1 if over else 0)
PY
echo "  ok: reservations never exceeded configured capacity"
as admin --json events --type verification.started --limit 50 > "$T/st.json"
python3 - "$T/st.json" "$T/ra.json" "$T/rb.json" <<'PY'
import json, sys
evs = json.load(open(sys.argv[1])) # oldest first (the events API returns newest last)
who = {json.load(open(sys.argv[2]))["session_id"]: "alice", json.load(open(sys.argv[3]))["session_id"]: "bob"}
print("  dispatch order (developer · check · worker · basis):")
for e in evs:
    d = e.get("data") or {}
    print(f"    {who.get(e.get('session'), '-'):<6} {e['check']:<7} {d.get('worker', '-'):<3} {d.get('basis', '-')}")
PY
echo "  reservations after completion:"
as admin --json worker list > "$T/wl.json"
python3 - "$T/wl.json" <<'PY'
import json, sys
ws = json.load(open(sys.argv[1]))
for w in ws:
    print(f"    {w['id']}: {w['used_slots']} slots, {w['used_cpus']} CPU, {w['used_memory_mb']} MB reserved")
sys.exit(0 if all(w["used_slots"] == 0 and w["used_memory_mb"] == 0 for w in ws) else 1)
PY
echo "  ok: every reservation released"
echo "demo C passed. state: $T"
