#!/usr/bin/env bash
# Lightweight measurement (not a benchmark): client sync with the
# persistent digest index (intermediate syncs) against authoritative syncs
# (every file read, as gates and completion boundaries do). One host,
# loopback mTLS, a server and no workers (sync needs none). Every number is
# measured by the client (`remote sync --json`); nothing is estimated.
source "$(dirname "$0")/remote-lib.sh"
cluster_setup perf-sync 5
issue developer alice sync
WS=$(project_ws ws sync alice '[{"name": "noop", "reuse": "none", "run": ["true"]}]')
python3 - "$WS" <<'PY'
import os, sys
root = sys.argv[1]
for i in range(20000):  # 20,000 small files (4 KiB)
    d = os.path.join(root, "src", f"d{i % 200:03d}"); os.makedirs(d, exist_ok=True)
    open(os.path.join(d, f"f{i:05d}.txt"), "wb").write(os.urandom(4096))
os.makedirs(os.path.join(root, "assets"), exist_ok=True)
for i in range(8):  # 8 large files (16 MiB)
    open(os.path.join(root, "assets", f"blob{i}.bin"), "wb").write(os.urandom(16 << 20))
PY
echo "workspace: $(find "$WS" -type f | wc -l | tr -d ' ') files, $(du -sh "$WS" | cut -f1)"
approve_fixture "$WS"
(cd "$WS" && as alice session start --agent perf-sync >/dev/null)
sync() { # sync LABEL [--full]
  local t0 t1
  t0=$(now_ms)
  (cd "$WS" && as alice --json remote sync ${2:-}) > "$T/s.json"
  t1=$(now_ms)
  python3 - "$T/s.json" "$1" "$((t1 - t0))" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
print(f"  {sys.argv[2]:<44} files read {s['files_read']:>6}/{s['files']:<6} hash {s['hash_ms']:8.0f} ms  transfer {s['transfer_ms']:6.0f} ms"
      f"  uploaded {s['uploaded_bytes'] // 1024:>7} KiB  authoritative={str(s['authoritative']).lower():<5}  command {sys.argv[3]} ms")
PY
}
echo
echo "== first sync (everything uploaded)"
sync "authoritative, first" --full
echo
echo "== unchanged workspace"
for i in 1 2 3; do sync "authoritative (--full), run $i" --full; done
for i in 1 2 3; do sync "indexed, run $i"; done
echo
echo "== 20 small files and 1 large file modified"
sleep 2.2 # leave the index's racy window (2 s) for the earlier syncs
python3 - "$WS" <<'PY'
import os, sys
root = sys.argv[1]
for i in range(0, 20000, 1000):
    open(os.path.join(root, "src", f"d{i % 200:03d}", f"f{i:05d}.txt"), "wb").write(os.urandom(4096))
open(os.path.join(root, "assets", "blob0.bin"), "wb").write(os.urandom(16 << 20))
PY
sync "indexed (changes detected by stat)"
sync "authoritative (--full) after it" --full
echo
echo "== content changed with size and modification time preserved"
python3 - "$WS" <<'PY'
import os, sys
p = os.path.join(sys.argv[1], "src", "d001", "f00001.txt"); st = os.stat(p)
open(p, "wb").write(os.urandom(4096)); os.utime(p, ns=(st.st_atime_ns, st.st_mtime_ns))
PY
sync "indexed (ctime differs: re-read)"
echo "state: $T"
