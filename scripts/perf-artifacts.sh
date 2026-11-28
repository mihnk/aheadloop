#!/usr/bin/env bash
# Lightweight performance validation: artifact pipelines and image
# builds, a few repetitions, real Docker. Not a benchmark suite.
#   REPS=3 scripts/perf-artifacts.sh | tee perf-artifacts.txt
. "$(dirname "$0")/demo-lib.sh"
REPS=${REPS:-3}
TMP=$(mktemp -d /tmp/al-perf4.XXXXXX)
HOMES=()
cleanup() { for h in "${HOMES[@]}"; do "$BIN" --home "$h" daemon stop >/dev/null 2>&1 || true; done; }
trap cleanup EXIT
new_home() { H="$TMP/home-$1"; HOMES+=("$H"); "$BIN" --home "$H" daemon start --max-parallel 4 >/dev/null; }
med() { python3 -c 'import sys,statistics; xs=[float(x) for x in sys.argv[1:]]; runs=", ".join("%.0f" % x for x in xs); print("median %.0f ms  (runs: %s)" % (statistics.median(xs), runs))' "$@"; }
executed() { python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); r=r.get("request",r); print(sum(1 for c in r["checks"] if c.get("disposition")=="executed"))' "$TMP/last.json"; }
dur() { python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); r=r.get("request",r); print([c for c in r["checks"] if c["check"]==sys.argv[2]][0].get("duration_ms",0))' "$TMP/last.json" "$1"; }

echo "# Aheadloop artifact and build performance validation"
echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "host: $(sysctl -n machdep.cpu.brand_string 2>/dev/null || uname -m), $(sysctl -n hw.ncpu 2>/dev/null) cpus, $(( $(sysctl -n hw.memsize 2>/dev/null || echo 0) / 1073741824 )) GiB, $(uname -sr)"
echo "docker: $(docker version --format '{{.Server.Version}} {{.Server.Os}}/{{.Server.Arch}}'), $(docker info --format '{{.NCPU}} cpus, {{.MemTotal}} bytes'); BuildKit cache not cleared (cold builds are forced with a unique build step)"
echo "binary: $("$BIN" version)   repetitions: $REPS   daemon --max-parallel 4"
echo

for ex in go-artifacts ts-app; do
  echo "## $ex: first vs repeated verification (artifact pipeline, all checks reuse \"result\")"
  first=(); rep=(); ex1=(); ex2=()
  for i in $(seq 1 "$REPS"); do
    new_home "$ex-$i"
    WS=$(workspace "$ROOT/examples/$ex" "$ex-$i")
    sed -i.bak "s/\"id\": \"$ex\"/\"id\": \"$ex-$i\"/" "$WS/aheadloop.json" && rm "$WS/aheadloop.json.bak"
    (cd "$WS" && al init --approve >/dev/null && al session start --agent perf >/dev/null)
    first+=("$(verify_json "$WS")"); ex1+=("$(executed)")
    rep+=("$(verify_json "$WS")"); ex2+=("$(executed)")
  done
  echo "first (everything executes, network for deps): $(med "${first[@]}")   executions: ${ex1[*]}"
  echo "repeated (identical content):                   $(med "${rep[@]}")   executions: ${ex2[*]}"
  echo
done

echo "## Image build: BuildKit cold (unique step) vs warm (BuildKit layer cache); builds are never Aheadloop-reused"
cold=(); warm=()
for i in $(seq 1 "$REPS"); do
  new_home "img-$i"
  WS=$(workspace "$ROOT/examples/go-service" "img-$i")
  mkdir -p "$WS/cmd/q" && printf 'package main\n\nimport "fmt"\n\nfunc main() { fmt.Println("ok") }\n' >"$WS/cmd/q/main.go"
  cat >"$WS/Dockerfile" <<DOCKER
FROM $GOIMAGE AS build
WORKDIR /src
COPY . .
ARG NONCE
RUN echo "\$NONCE" > /nonce && CGO_ENABLED=0 GOFLAGS=-buildvcs=false GOTOOLCHAIN=local GOPROXY=off go build -trimpath -o /out/q ./cmd/q
FROM alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
COPY --from=build /out/q /q
DOCKER
  cat >"$WS/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "perf-img-$i"}, "defaults": {"image": "$GOIMAGE", "network": "none"},
 "checks": [{"name": "image", "kind": "image", "build": {"args": {"NONCE": "$(date +%s%N)-$i"}}},
            {"name": "smoke", "image_from": "image", "run": ["/q"]}]}
JSON
  (cd "$WS" && al init --approve >/dev/null && al session start --agent perf >/dev/null)
  verify_json "$WS" >/dev/null; cold+=("$(dur image)")
  verify_json "$WS" >/dev/null; warm+=("$(dur image)")
done
echo "cold build (BuildKit cache miss on the build step): $(med "${cold[@]}")"
echo "warm build (BuildKit cache hit, same image ID):     $(med "${warm[@]}")"
echo

echo "## Storage and daemon memory after each first home"
for h in "$TMP/home-go-artifacts-1" "$TMP/home-ts-app-1" "$TMP/home-img-1"; do
  curl -s --unix-socket "$h/run/aheadloop.sock" http://local/v1/cache >"$TMP/cs.json"
  rss=$(ps -o rss= -p "$(cat "$h/run/daemon.pid")" | tr -d ' ')
  python3 - "$TMP/cs.json" "$(basename "$h")" "$rss" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
mib = lambda b: f"{b/1048576:.1f} MiB"
print(f"{sys.argv[2]}: objects {s['objects']['objects']} ({mib(s['objects']['bytes'])} on disk), artifacts {s.get('artifacts', 0)} ({mib(s.get('artifact_bytes', 0))} logical), snapshots {s['snapshots']}, result entries {s['results']}, daemon RSS {int(sys.argv[3])/1024:.1f} MiB")
PY
done
echo
echo "## Artifact store micro-benchmarks (Go, 2,000 distinct 4 KiB files)"
(cd "$ROOT" && go test -run '^$' -bench . -benchtime 5x ./internal/artifact/ | grep -E '^Benchmark')
