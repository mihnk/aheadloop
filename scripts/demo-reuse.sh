#!/usr/bin/env bash
# Demo A — persistent result reuse (real Docker).
#   1. a real verification (cold: everything executes)
#   2. the same verification again (eligible checks are reused)
#   3. daemon restart, a new session, the same content (reuse survives)
#   4. fresh execution on demand (--no-cache), compared with the reused result
#   5. an independent fresh-execution oracle for the final gate
. "$(dirname "$0")/demo-lib.sh"
demo_setup reuse
WS=$(workspace "$ROOT/examples/go-service" ws)
cat >"$WS/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "demo-reuse"},
 "defaults": {"image": "$GOIMAGE", "timeout_seconds": 600, "cpus": 2, "memory_mb": 2048, "network": "none"},
 "caches": [{"name": "go-build", "path": "/cache/go-build", "scope": "execution"}],
 "checks": [
  {"name": "build", "run": ["go", "build", "./..."], "env": $goenv, "caches": ["go-build"], "reuse": "result"},
  {"name": "vet", "run": ["go", "vet", "./..."], "env": $goenv, "caches": ["go-build"], "depends_on": ["build"], "reuse": "result"},
  {"name": "test", "run": ["go", "test", "./..."], "env": $goenv, "caches": ["go-build"], "depends_on": ["build"], "reuse": "result"},
  {"name": "test-uncached", "run": ["go", "test", "-count=1", "./..."], "env": $goenv, "caches": ["go-build"], "reuse": "none", "required": false}
 ]}
JSON
(cd "$WS" && git add -A && git -c user.name=demo -c user.email=demo@example.invalid commit -qm config && al init --approve >/dev/null && al session start --agent demo-a >/dev/null)

echo "== 1. first verification (cold)"
t1=$(verify_json "$WS"); summary; echo "  took ${t1} ms"
expect "first run executes build" "$(dispositions | tr ',' '\n' | grep '^build=')" "build=executed:passed"

echo "== 2. same content again"
t2=$(verify_json "$WS"); summary; echo "  took ${t2} ms"
expect "repeat reuses build/vet/test" "$(dispositions | tr ',' '\n' | grep -E '^(build|vet|test)=' | tr '\n' ' ')" "build=reused:passed vet=reused:passed test=reused:passed "
expect "non-cacheable check executes" "$(dispositions | tr ',' '\n' | grep '^test-uncached=')" "test-uncached=executed:passed"

echo "== 3. daemon restart, new session, same content"
al daemon stop >/dev/null && al daemon start --max-parallel 4 >/dev/null
(cd "$WS" && al session start --agent demo-a2 >/dev/null)
t3=$(verify_json "$WS"); summary; echo "  took ${t3} ms"; cp "$TMP/last.json" "$TMP/reused.json"
expect "reuse survives the restart" "$(dispositions | tr ',' '\n' | grep '^test=')" "test=reused:passed"

echo "== 4. fresh execution (--no-cache), compared with the reused result"
t4=$(verify_json "$WS" --no-cache); summary; echo "  took ${t4} ms"; cp "$TMP/last.json" "$TMP/fresh.json"
expect "fresh execution executes test" "$(dispositions | tr ',' '\n' | grep '^test=')" "test=executed:passed"
python3 - "$TMP/reused.json" "$TMP/fresh.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1])); a = {c["check"]: c for c in d.get("request", d)["checks"]}
d = json.load(open(sys.argv[2])); b = {c["check"]: c for c in d.get("request", d)["checks"]}
for k in a:
    same = a[k]["status"] == b[k]["status"] and a[k]["identity"] == b[k]["identity"]
    print(f"  {k:<14} reused={a[k]['status']:<7} fresh={b[k]['status']:<7} identity {'equal' if a[k]['identity']==b[k]['identity'] else 'DIFFERENT'}")
    if not same:
        sys.exit("reused and fresh results differ")
print("ok: fresh results equal the reused results (status and identity)")
PY

echo "== 5. final gate and independent oracle"
g=$(gate_state "$WS"); o=$(oracle "$WS")
echo "  gate=$g oracle=$o"
[ "$g" = "passed" ] && [ "$o" != "passed" ] && { echo "FALSE GATE ACCEPTANCE" >&2; exit 1; }
expect "gate agrees with the oracle" "$g" "$o"
al cache status
al cache ls --kind results
echo "demo-reuse: passed (times: cold ${t1} ms, repeat ${t2} ms, after restart ${t3} ms, fresh ${t4} ms; home $H)"
