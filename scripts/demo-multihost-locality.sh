#!/usr/bin/env bash
# Demo B — cache-locality placement across two VMs. (1) The worker
# that already holds a job's verified input tree gets it again: zero bytes
# transferred. (2) When that worker is busier, the other worker is
# preferable despite lower locality: it receives the content instead.
source "$(dirname "$0")/multihost-lib.sh"
mh_setup mh-b 6
mh_worker w1 al-w1 '{"slots": 4, "cpus": 2, "memory_mb": 1536}'
mh_worker w2 al-w2 '{"slots": 4, "cpus": 2, "memory_mb": 1536}'
issue developer alice loc
WS=$(project_ws ws loc '[
 {"name": "test", "inputs": ["src/"], "reuse": "none", "cpus": 0.25, "memory_mb": 128, "run": ["sh", "-c", "test $(find src -type f | wc -l) -eq 400 && grep -q marker src/d00/f000.txt"]},
 {"name": "busy1", "inputs": ["busy/"], "reuse": "none", "cpus": 0.25, "memory_mb": 128, "required": false, "run": ["sh", "-c", "sleep 25"]},
 {"name": "busy2", "inputs": ["busy/"], "reuse": "none", "cpus": 0.25, "memory_mb": 128, "required": false, "run": ["sh", "-c", "sleep 25"]},
 {"name": "busy3", "inputs": ["busy/"], "reuse": "none", "cpus": 0.25, "memory_mb": 128, "required": false, "run": ["sh", "-c", "sleep 25"]}]')
python3 - "$WS" <<'PY'
import os, sys
for i in range(400):
    d = os.path.join(sys.argv[1], "src", f"d{i % 20:02d}"); os.makedirs(d, exist_ok=True)
    open(os.path.join(d, f"f{i:03d}.txt"), "w").write(("marker " if i == 0 else "") + f"file {i} " * 400)
os.makedirs(os.path.join(sys.argv[1], "busy"), exist_ok=True); open(os.path.join(sys.argv[1], "busy", "x"), "w").write("x")
PY
approve_fixture "$WS"
(cd "$WS" && as alice session start --agent demo-b >/dev/null)
echo
echo "== 1. first run: no worker holds the inputs"
rverify alice "$WS" --checks test >/dev/null; rsummary
HOLDER=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["checks"][0]["worker"])' "$T/last.json")
sleep 5 # the holder advertises its new input tree with its next heartbeats
echo
echo "== 2. same inputs again (another snapshot: an unrelated file changed)"
echo note > "$WS/NOTES.md"
rverify alice "$WS" --checks test >/dev/null; rsummary
expect "placed on the holder by locality, nothing transferred, tree reused" \
  'c["test"]["worker"] == "'"$HOLDER"'" and c["test"]["placement"].startswith("locality") and c["test"]["transfer"]["bytes_downloaded"] == 0 and c["test"]["transfer"]["tree_reused"]'
echo
echo "== 3. the holder is busier (3 of 4 slots): the other worker is preferable despite lower locality"
OTHER=w1; [ "$HOLDER" = w1 ] && OTHER=w2
as admin worker disable "$OTHER" --reason "demo: steer busy work to the holder" >/dev/null
(cd "$WS" && as alice --json verify --async --checks busy1,busy2,busy3 > "$T/busy.json")
for _ in $(seq 1 100); do
  n=$(as admin --json worker status "$HOLDER" | python3 -c 'import json,sys; print(json.load(sys.stdin)["used_slots"])')
  [ "$n" = 3 ] && break; sleep 0.3
done
as admin worker enable "$OTHER" >/dev/null
echo "  $HOLDER: 3/4 slots busy; $OTHER: idle"
echo note2 > "$WS/NOTES.md"
rverify alice "$WS" --checks test >/dev/null; rsummary
expect "placed on the idle worker; the inputs were transferred" \
  'c["test"]["worker"] == "'"$OTHER"'" and "busier" in c["test"]["placement"] and c["test"]["transfer"]["bytes_downloaded"] > 0'
echo
echo "demo B passed. state: $T"
