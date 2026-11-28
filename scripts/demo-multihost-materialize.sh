#!/usr/bin/env bash
# Demo D — efficient worker-side materialization on a real VM worker
# (ext4, its own Docker engine): a 3,000-file repository verified
# repeatedly. Compares the earlier behaviour (trees disabled: every execution
# materializes from the object store, verifying every object) with the current behaviour
# (a verified read-only input tree reused: a private copy for writable
# checks, a read-only mount for "workspace": "readonly" checks). Checks
# that execution writes never reach the shared tree.
source "$(dirname "$0")/multihost-lib.sh"
mh_setup mh-d 6
issue developer alice mat
WS=$(project_ws ws mat '[
 {"name": "write", "inputs": ["src/"], "reuse": "none", "run": ["sh", "-c", "grep -q original src/d00/f0000.txt && echo modified > src/d00/f0000.txt && test $(find src -type f | wc -l) -eq 3000"]},
 {"name": "read", "inputs": ["src/"], "reuse": "none", "workspace": "readonly", "run": ["sh", "-c", "grep -q original src/d00/f0000.txt && ! touch src/x 2>/dev/null && test $(find src -type f | wc -l) -eq 3000"]}]')
python3 - "$WS" <<'PY'
import os, sys
for i in range(3000):
    d = os.path.join(sys.argv[1], "src", f"d{i % 60:02d}"); os.makedirs(d, exist_ok=True)
    open(os.path.join(d, f"f{i:04d}.txt"), "w").write(("original " if i == 0 else "") + f"line {i} " * 1200)
PY
echo "repository: $(find "$WS/src" -type f | wc -l | tr -d ' ') files, $(du -sh "$WS/src" | cut -f1)"
approve_fixture "$WS"
(cd "$WS" && as alice session start --agent demo-d >/dev/null)
run() { # run LABEL CHECK N
  for i in $(seq 1 "$3"); do
    echo "$1 $i" > "$WS/NOTES.md" # a new snapshot each time; the src/ tree stays identical
    ms=$(rverify alice "$WS" --checks "$2")
    python3 - "$T/last.json" "$1" "$i" "$ms" <<'PY'
import json, sys
r = json.load(open(sys.argv[1])); c = r["checks"][0]; t = c.get("transfer") or {}
print(f"  {sys.argv[2]:<26} run {sys.argv[3]}: {c['status']:<7} materialize {t.get('materialize_ms', 0):7.0f} ms ({t.get('materialize_mode', '-')}, tree {'reused' if t.get('tree_reused') else 'built'}), fetch {t.get('fetch_ms', 0):5.0f} ms / {t.get('bytes_downloaded', 0) // 1024} KiB, wall {sys.argv[4]} ms")
sys.exit(0 if c["status"] == "passed" else 1)
PY
  done
}
echo
echo "== without input trees: trees disabled (verified copy from the object store every time)"
mh_worker w1 al-w1 '{"slots": 2, "cpus": 2, "memory_mb": 1536, "trees_max_mb": -1}' >/dev/null
run "no-trees writable" write 3
mh_worker_signal w1 TERM; sleep 2
echo
echo "== verified input tree reused"
mh_worker w1 al-w1 '{"slots": 2, "cpus": 2, "memory_mb": 1536}' >/dev/null
run "trees writable (copy)" write 3
run "trees readonly (shared)" read 3
echo
echo "== the shared tree is unchanged after writable executions"
vm al-w1 sh -c 'f=$(ls -d al/w1/state/trees/*/ | head -1); head -c 9 "$f/src/d00/f0000.txt"; echo; stat -c "%A %n" "$f/src/d00/f0000.txt"'
echo "demo D passed. state: $T"
