#!/usr/bin/env bash
# Demo B — Kubernetes-native verification: real Go checks as
# Kubernetes Jobs (no Docker socket, no Docker-in-Docker), snapshot
# transfer, logs, immutable artifact consumption, output publication,
# passing and failing gates against a fresh-execution oracle, and
# cancellation. Needs Demo A's installation (scripts/demo-k8s-install.sh).
source "$(dirname "$0")/k8s-lib.sh"
k8s_connect
issue developer bob go-artifacts,cancel-demo
WS="$K/ws-go"
rm -rf "$WS"; cp -R "$ROOT/examples/go-artifacts" "$WS"
echo "// run $(date +%s%N)" >>"$WS/internal/id/id.go"
# One more check: a consumer that tries to modify the artifact it reads.
python3 - "$WS/aheadloop.json" "$ALPINE" <<'PY'
import json, sys
p, img = sys.argv[1:3]; c = json.load(open(p))
c["checks"].append({"name": "artifact-ro", "image": img, "uses": [{"artifact": "deps.modules", "path": "/gomod"}], "inputs": ["go.mod"],
  "run": ["sh", "-c", "ls /gomod >/dev/null && ! touch /gomod/x 2>/dev/null && ! rm -rf /gomod/cache 2>/dev/null && echo 'artifact is read-only'"]})
json.dump(c, open(p, "w"), indent=1)
PY
approve_fixture "$WS"
(cd "$WS" && as bob session start --agent demo-b >/dev/null)
step "verification on Kubernetes Jobs (watching the execution namespace)"
kc -n "$EXEC_NS" get jobs -w --no-headers -o custom-columns=JOB:.metadata.name,ASSIGNMENT:.metadata.labels.aheadloop\\.mihnk\\.org/assignment,GEN:.metadata.labels.aheadloop\\.mihnk\\.org/generation >"$K/jobs-watch.txt" 2>/dev/null &
WATCH=$!
PIDS+=("$WATCH")
ms=$(rverify bob "$WS")
kill $WATCH 2>/dev/null || true
echo "  wall ${ms} ms"
rsummary
expect "every check passed; every executed check ran as a Kubernetes Job (an identical earlier result may be reused, shown as reused)" \
  'r["result"] == "passed" and all(x.get("worker") == "k8s-exec" for x in c.values() if x.get("disposition") == "executed") and c["test"]["disposition"] == "executed"'
expect "the build published its binary and smoke consumed exactly that digest" \
  'c["smoke"]["consumes"][0]["digest"] == c["build"]["outputs"][0]["digest"]'
echo "  Jobs observed: $(sort -u "$K/jobs-watch.txt" | awk '{print $1}' | sort -u | wc -l | tr -d ' ') distinct (one per assignment generation)"
sort -u "$K/jobs-watch.txt" | awk '{print "    "$1"  "$2" gen "$3}' | sort -u | head -8
echo "  Jobs left in $EXEC_NS after completion: $(kc -n "$EXEC_NS" get jobs --no-headers 2>/dev/null | wc -l | tr -d ' ')"
REQ=$(cat "$K/last.id")
step "logs (read by the executor from the Kubernetes API)"
(cd "$WS" && as bob logs --request "$REQ" --check artifact-ro | tail -2 | sed 's/^/  artifact-ro: /')
(cd "$WS" && as bob logs --request "$REQ" --check test | tail -3 | sed 's/^/  test: /')
step "snapshot transfer and materialization (measured by the executor)"
as ops-admin --json events --type assignment --limit 200 >/dev/null 2>&1 || true
python3 - "$K/last.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1])); r = r.get("request", r)
for c in r["checks"]:
    t = c.get("transfer") or {}
    if t: print(f"  {c['check']:<12} downloaded {t.get('bytes_downloaded',0):>9} B  fetched {t.get('objects_fetched',0):>3}  reused {t.get('objects_reused',0):>3}  tree_reused={t.get('tree_reused')}  materialize={t.get('materialize_mode')} {t.get('materialize_ms',0):.0f} ms")
PY
step "gate: passed, and the oracle agrees (fresh local execution of go test on the same content)"
(cd "$WS" && as bob gate | head -1 | sed 's/^/  /')
oracle() { docker run --rm --network none -v "$WS:/src:ro" -w /src -e GOFLAGS=-mod=mod -e GOPROXY=off -e GOTOOLCHAIN=local \
  -e GOMODCACHE=/src/gomod -e GOCACHE=/tmp/c "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["defaults"]["image"])' "$WS/aheadloop.json")" \
  sh -c 'cp -r /src /w && cd /w && go test ./... >/dev/null 2>&1' && echo passed || echo failed; }
# The oracle needs the modules: take the deps artifact the server holds? It
# runs with network instead (the oracle is independent of Aheadloop).
oracle() { docker run --rm -v "$WS:/src:ro" -e GOTOOLCHAIN=local -e GOCACHE=/tmp/c -e GOFLAGS=-buildvcs=false \
  "$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["defaults"]["image"])' "$WS/aheadloop.json")" \
  sh -c 'cp -r /src /w && cd /w && rm -rf gomod && go test ./... >/dev/null 2>&1' && echo passed || echo failed; }
echo "  oracle (fresh docker run): $(oracle)"
step "a failing change: the gate fails on Kubernetes, the oracle agrees"
sed -i.bak 's/prefix + "-" + uuid/prefix + "_" + uuid/' "$WS/internal/id/id.go" && rm -f "$WS/internal/id/id.go.bak"
ms=$(rverify bob "$WS")
rsummary
expect "the test check failed (a verdict), dependent smoke did not pass" 'c["test"]["status"] == "failed" and r["result"] == "failed"'
(cd "$WS" && as bob gate >"$K/gate.txt" 2>&1) || true
echo "  $(head -1 "$K/gate.txt")"
echo "  oracle (fresh docker run): $(oracle)"
grep -q "FAILED\|failed\|BLOCKED\|blocked" "$K/gate.txt" || { echo "FAILED: gate did not fail" >&2; exit 1; }
(cd "$WS" && as bob logs --request "$(cat "$K/last.id")" --check test | grep -m2 -E "FAIL|got|want" | sed 's/^/  test log: /') || true
step "cancellation: the Job is deleted, the check ends cancelled (never passed)"
CW="$K/ws-cancel"
rm -rf "$CW"; mkdir -p "$CW"
cat >"$CW/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "cancel-demo"}, "defaults": {"image": "$ALPINE", "timeout_seconds": 600, "cpus": 0.5, "memory_mb": 128},
 "checks": [{"name": "slow", "run": ["sh", "-c", "echo started; sleep 300; echo finished"]}]}
JSON
echo "$(date +%s%N)" >"$CW/seed"
approve_fixture "$CW"
(cd "$CW" && as bob session start --agent demo-b-cancel >/dev/null)
(cd "$CW" && as bob --json verify --async >"$K/last.json")
CREQ=$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("request",d)["id"])' "$K/last.json")
for _ in $(seq 1 120); do
  [ "$(kc -n "$EXEC_NS" get pods -l aheadloop.mihnk.org/kind=run -o jsonpath='{.items[0].status.containerStatuses[?(@.name=="main")].state.running.startedAt}' 2>/dev/null)" != "" ] && break
  sleep 1
done
JOB=$(kc -n "$EXEC_NS" get jobs -o jsonpath='{.items[0].metadata.name}')
echo "  running: Job $JOB"
t0=$(now_ms)
(cd "$CW" && as bob cancel --request "$CREQ" >/dev/null)
for _ in $(seq 1 60); do kc -n "$EXEC_NS" get job "$JOB" >/dev/null 2>&1 || break; sleep 0.5; done
echo "  Job deleted $(($(now_ms) - t0)) ms after the cancel request"
for _ in $(seq 1 60); do
  (cd "$CW" && as bob --json status --request "$CREQ" >"$K/last.json")
  python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["checks"][0]["status"] not in ("running","queued") else 1)' "$K/last.json" && break
  sleep 0.5
done
rsummary
expect "the cancelled check is cancelled, not passed" 'c["slow"]["status"] == "cancelled" and r["result"] != "passed"'
echo
kstatus
echo
echo "demo B passed. state: $K"
