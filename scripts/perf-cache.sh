#!/usr/bin/env bash
# Lightweight performance validation (not a benchmark matrix): a few
# reproducible repetitions of what the cache features change, with real
# Docker. Prints a report; nothing is compared with other tools.
#   REPS=3 scripts/perf-cache.sh | tee perf-cache.txt
. "$(dirname "$0")/demo-lib.sh"
REPS=${REPS:-3}
TMP=$(mktemp -d /tmp/al-perf.XXXXXX)
HOMES=()
cleanup() { for h in "${HOMES[@]}"; do "$BIN" --home "$h" daemon stop >/dev/null 2>&1 || true; done; }
trap cleanup EXIT
new_home() { H="$TMP/home-$1"; HOMES+=("$H"); "$BIN" --home "$H" daemon start --max-parallel 4 >/dev/null; }
med() { python3 -c 'import sys,statistics; xs=[float(x) for x in sys.argv[1:]]; runs=", ".join("%.0f" % x for x in xs); print("median %.0f ms  (runs: %s)" % (statistics.median(xs), runs))' "$@"; }
executed() { python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); r=r.get("request",r); print(sum(1 for c in r["checks"] if c.get("disposition")=="executed"))' "$TMP/last.json"; }

echo "# Aheadloop cache performance validation"
echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "host: $(sysctl -n machdep.cpu.brand_string 2>/dev/null || uname -m), $(sysctl -n hw.ncpu 2>/dev/null) cpus, $(( $(sysctl -n hw.memsize 2>/dev/null || echo 0) / 1073741824 )) GiB, $(uname -sr)"
echo "docker: $(docker version --format '{{.Server.Version}} {{.Server.Os}}/{{.Server.Arch}}'), $(docker info --format '{{.NCPU}} cpus, {{.MemTotal}} bytes')"
echo "binary: $("$BIN" version)   repetitions: $REPS   daemon --max-parallel 4"
echo "workloads: examples/go-service (Go module, 4 packages), examples/go-monorepo (3 components)"
echo "image: $GOIMAGE (present locally; no pulls during measurement)"
echo

reuse_cfg() {
  cat <<JSON
{"version": 2, "project": {"id": "perf-$1"},
 "defaults": {"image": "$GOIMAGE", "timeout_seconds": 600, "cpus": 2, "memory_mb": 2048, "network": "none"},
 "caches": [{"name": "go-build", "path": "/cache/go-build", "scope": "$2"}],
 "checks": [
  {"name": "build", "run": ["go", "build", "./..."], "env": $goenv, "caches": ["go-build"], "reuse": "$3"},
  {"name": "vet", "run": ["go", "vet", "./..."], "env": $goenv, "caches": ["go-build"], "depends_on": ["build"], "reuse": "$3"},
  {"name": "test", "run": ["go", "test", "./..."], "env": $goenv, "caches": ["go-build"], "depends_on": ["build"], "reuse": "$3"}
 ]}
JSON
}

echo "## 1. First vs repeated verification (completed-result reuse; build, vet, test reuse \"result\", execution-scoped Go build cache)"
first=(); repeat=(); restart=(); fresh=(); ex_first=(); ex_repeat=()
for i in $(seq 1 "$REPS"); do
  new_home "reuse-$i"
  WS=$(workspace "$ROOT/examples/go-service" "reuse-$i"); reuse_cfg "reuse-$i" execution result >"$WS/aheadloop.json"
  (cd "$WS" && al init --approve >/dev/null && al session start --agent perf >/dev/null)
  first+=("$(verify_json "$WS")"); ex_first+=("$(executed)")
  repeat+=("$(verify_json "$WS")"); ex_repeat+=("$(executed)")
  al daemon stop >/dev/null && al daemon start --max-parallel 4 >/dev/null
  (cd "$WS" && al session start --agent perf2 >/dev/null)
  restart+=("$(verify_json "$WS")")
  fresh+=("$(verify_json "$WS" --no-reuse)")
done
echo "first (cold, all executed):           $(med "${first[@]}")   executions per run: ${ex_first[*]}"
echo "repeat (identical, reused):           $(med "${repeat[@]}")   executions per run: ${ex_repeat[*]}"
echo "after daemon restart (reused):        $(med "${restart[@]}")"
echo "fresh execution (--no-reuse):         $(med "${fresh[@]}")"
echo "(wall time of 'aheadloop verify' incl. snapshot capture, image resolution and CLI startup)"
echo

echo "## 2. Cold vs warm dependency cache (project-scoped Go build cache, reuse \"in_flight\": every request executes)"
warm=(); cold=()
for i in $(seq 1 "$REPS"); do
  new_home "deps-$i"
  WS=$(workspace "$ROOT/examples/go-service" "deps-$i"); reuse_cfg "deps-$i" project in_flight >"$WS/aheadloop.json"
  (cd "$WS" && al init --approve >/dev/null && al session start --agent perf >/dev/null)
  verify_json "$WS" >/dev/null # populate the cache
  warm+=("$(verify_json "$WS")")
  cold+=("$(verify_json "$WS" --fresh-caches)")
done
echo "warm dependency cache:                $(med "${warm[@]}")"
echo "cold (--fresh-caches):                $(med "${cold[@]}")"
echo

echo "## 3. Full vs incremental verification (go-monorepo, one service changed; all checks reuse \"result\")"
inc=(); full=(); ex_inc=(); ex_full=()
for i in $(seq 1 "$REPS"); do
  for mode in incremental full; do
    new_home "mono-$mode-$i"
    WS=$(workspace "$ROOT/examples/go-monorepo" "mono-$mode-$i")
    sed -i.bak "s/\"go-monorepo\"/\"perf-mono-$mode-$i\"/" "$WS/aheadloop.json"
    if [ "$mode" = full ]; then python3 - "$WS/aheadloop.json" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p))
for ch in c["checks"]: ch.pop("inputs", None)
json.dump(c, open(p, "w"), indent=1)
PY
    fi
    rm -f "$WS/aheadloop.json.bak"
    (cd "$WS" && al init --approve >/dev/null && al session start --agent perf >/dev/null)
    verify_json "$WS" >/dev/null
    sed -i.bak 's/{"pn-2", "Pen"}}/{"pn-2", "Pen"}, {"pc-3", "Pencil"}}/' "$WS/services/catalog/catalog.go" && rm "$WS/services/catalog/catalog.go.bak"
    t=$(verify_json "$WS")
    if [ "$mode" = incremental ]; then inc+=("$t"); ex_inc+=("$(executed)"); else full+=("$t"); ex_full+=("$(executed)"); fi
  done
done
echo "incremental (declared inputs):        $(med "${inc[@]}")   executions: ${ex_inc[*]} of 4 checks"
echo "full (whole-snapshot identity):       $(med "${full[@]}")   executions: ${ex_full[*]} of 4 checks"
echo

echo "## 4. Measured overhead, storage and daemon memory (one home per section, from the daemon's own analytics)"
for h in "$TMP/home-reuse-1" "$TMP/home-deps-1" "$TMP/home-mono-incremental-1"; do
  curl -s --unix-socket "$h/run/aheadloop.sock" http://local/v1/analytics >"$TMP/an.json"
  curl -s --unix-socket "$h/run/aheadloop.sock" http://local/v1/cache >"$TMP/cs.json"
  pid=$(cat "$h/run/daemon.pid")
  rss=$(ps -o rss= -p "$pid" | tr -d ' ')
  python3 - "$TMP/an.json" "$TMP/cs.json" "$(basename "$h")" "$rss" <<'PY'
import json, sys
a = json.load(open(sys.argv[1])); c = a["cache"]; s = json.load(open(sys.argv[2]))
def m(x):
    return "-" if x["count"] == 0 else f"p50 {x['p50']:.1f} / max {x['max']:.1f} {x['unit']} (n={x['count']})"
mib = lambda b: f"{b/1048576:.1f} MiB"
print(f"{sys.argv[3]}: executions {a['executions']['total']}, reused {c['hits']}, shared {a['executions']['deduplicated']}, lookups {c['lookups']} (rate {'-' if c['reuse_rate'] is None else round(c['reuse_rate']*100,1)}%)")
print(f"  lookup overhead {m(c['lookup_overhead'])}; snapshot capture {m(c['capture_overhead'])}; new content stored {mib(c['captured_new_bytes'])}")
print(f"  storage: objects {s['objects']['objects']} ({mib(s['objects']['bytes'])}), snapshots {s['snapshots']}, result entries {s['results']}, dependency caches {s['dependency_instances']} ({mib(s['dependency_bytes'])})")
print(f"  daemon RSS {int(sys.argv[4])/1024:.1f} MiB")
PY
done
echo
echo "## 5. Snapshot store micro-benchmarks (Go, 5,000 distinct 4 KiB files)"
(cd "$ROOT" && go test -run '^$' -bench 'Capture(Cold|OneChanged)5000|Hash5000|ObserveUnchanged5000' -benchtime 5x ./internal/snapshot/ | grep -E '^Benchmark')
