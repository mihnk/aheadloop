#!/usr/bin/env bash
# Lightweight measurements on the real (kind) cluster: Job creation,
# scheduling, container start and cleanup latency (measured by the
# executor from the Kubernetes API), Kubernetes API requests per Job,
# end-to-end wall time of a burst, Aheadloop queue wait, snapshot transfer
# (first upload and a deduplicated repeat) and server memory. One small
# local cluster on one machine: these are not production capacity claims.
source "$(dirname "$0")/k8s-lib.sh"
N=${AL_PERF_JOBS:-40}
AL_EXEC_SLOTS=8 AL_EXEC_CPUS=8 AL_EXEC_MAX_PENDING=8 k8s_install
k8s_connect
issue developer perf perf-k8s
snap() { as ops-admin --json worker list | python3 -c '
import json,sys
for w in json.load(sys.stdin):
    if w["id"]=="k8s-exec": k=w["capabilities"]["kubernetes"]; print(k["created"], k.get("api_requests",0))'; }
mem() { metrics 'aheadloop_process_(heap|memory)_bytes|aheadloop_process_goroutines' | awk '{printf "%s=%s ", $1, $2}'; echo; }
WS="$K/ws-perf"
rm -rf "$WS"; mkdir -p "$WS/data"
python3 - "$WS" "$ALPINE" "$N" <<'PY'
import json, os, sys
ws, img, n = sys.argv[1], sys.argv[2], int(sys.argv[3])
json.dump({"version": 2, "project": {"id": "perf-k8s"}, "defaults": {"image": img, "timeout_seconds": 300, "cpus": 0.25, "memory_mb": 64},
           "checks": [{"name": f"j{i:03d}", "run": ["true"]} for i in range(n)]}, open(os.path.join(ws, "aheadloop.json"), "w"))
for i in range(200):
    with open(os.path.join(ws, "data", f"f{i:03d}.bin"), "wb") as f: f.write(os.urandom(50_000))
PY
approve_fixture "$WS"
(cd "$WS" && as perf session start --agent perf >/dev/null)
step "server memory before"
echo "  $(mem)"
read -r c0 r0 < <(snap)
step "a burst of $N one-second-free checks (each a Kubernetes Job; slots 8, max_pending 8, 2 Jobs/s burst 4)"
ms=$(rverify perf "$WS")
read -r c1 r1 < <(snap)
rsummary | head -3
echo "  wall ${ms} ms for $((c1 - c0)) Jobs; Kubernetes API requests: $((r1 - r0)) ($(python3 -c "print(round(($r1-$r0)/max(1,$c1-$c0),1))") per Job, including watches, logs, Secrets and deletes)"
kstatus
metrics 'aheadloop_queue_wait_seconds_(sum|count)' | sed 's/^/  /'
step "snapshot transfer: 200 files x 50 kB (10 MB) uploaded, then the same content again"
echo "change $(date +%s%N)" >"$WS/seed"
t0=$(now_ms); (cd "$WS" && as perf --json verify --async --checks j000 >/dev/null); echo "  submit with upload: $(($(now_ms) - t0)) ms"
echo "change $(date +%s%N)" >"$WS/seed"
t0=$(now_ms); (cd "$WS" && as perf --json verify --async --checks j000 >/dev/null); echo "  submit, content already on the server (one changed file): $(($(now_ms) - t0)) ms"
step "server memory after"
echo "  $(mem)"
k8s_install
