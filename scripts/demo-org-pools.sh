#!/usr/bin/env bash
# Demo C — worker pools with real Docker workers: two restricted
# pools (team backend; project ml of team data) and a shared pool. Valid
# placements, refusal of unauthorized and incompatible placement (no silent
# fallback), administrator-only pool assignment; workers cannot place
# themselves.
source "$(dirname "$0")/remote-lib.sh"
cluster_setup org-c 5
for w in wback wml wshared; do worker_start "$w" '{"slots": 2, "cpus": 2, "memory_mb": 2048}' >/dev/null; done
for who in alice erin bob; do issue developer "$who"; done
as admin team create backend >/dev/null
as admin team create data >/dev/null
as admin team create frontend >/dev/null
CHECK='[{"name": "where", "inputs": ["x.txt"], "reuse": "none", "run": ["sh", "-c", "cat x.txt"]}]'
for p in payments:backend ml:data etl:data web:frontend; do
  pr=${p%%:*}; tm=${p##*:}
  as admin project assign-team "$pr" "$tm" >/dev/null
  WS=$(project_ws "ws-admin-$pr" "$pr" admin "$CHECK"); echo x > "$WS/x.txt"; approve_fixture "$WS"
done
as admin team add-member backend alice >/dev/null
as admin team add-member data erin >/dev/null
as admin team add-member frontend bob >/dev/null
as admin pool set backend-pool --teams backend >/dev/null
as admin pool set ml-pool --projects ml >/dev/null
as admin pool add-worker backend-pool wback >/dev/null
as admin pool add-worker ml-pool wml >/dev/null
as admin project set-pool ml ml-pool >/dev/null # ml runs only in its pool
echo "== pools (administrator view)"
as admin pool list | sed 's/^/  /'
run() { # run WHO PROJECT N -> workers that ran it
  local who=$1 pr=$2 n=$3 ws="$T/ws-$1-$2"
  if [ ! -d "$ws" ]; then project_ws "ws-$who-$pr" "$pr" "$who" "$CHECK" >/dev/null; echo "$who" > "$ws/x.txt"; (cd "$ws" && as "$who" session start --agent a >/dev/null); fi
  for i in $(seq 1 "$n"); do
    echo "$who $i" > "$ws/x.txt"
    rverify "$who" "$ws" >/dev/null
    python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); c=r["checks"][0]; print(c.get("worker","-"), c["status"])' "$T/last.json"
  done | sort | uniq -c | sed "s/^/    $pr: /"
}
echo
echo "== placements"
run alice payments 4   # backend: its restricted pool or the shared pool, never ml-pool
run erin ml 3          # pinned to ml-pool
run erin etl 3         # data team, not pinned: shared pool only (ml-pool is restricted to project ml)
run bob web 3          # frontend: shared pool only
python3 - "$(as admin --json events --type verification.started --limit 200)" <<'PY'
import json, sys
bad = []
allowed = {"payments": {"wback", "wshared"}, "ml": {"wml"}, "etl": {"wshared"}, "web": {"wshared"}}
for e in json.loads(sys.argv[1]):
    w = (e.get("data") or {}).get("worker")
    if e.get("project") in allowed and w not in allowed[e["project"]]:
        bad.append((e["project"], w))
assert not bad, bad
print("  ok: every execution ran in a pool its project may use")
PY
echo
echo "== incompatible placement is refused, never silently moved"
as admin pool set gpu-pool --projects etl >/dev/null
as admin project set-pool etl gpu-pool >/dev/null # pinned to a pool with no workers, no fallback
echo "etl pinned" > "$T/ws-erin-etl/x.txt"
if (cd "$T/ws-erin-etl" && as erin verify --async) >"$T/pin.out" 2>&1; then echo "FAILED: ran without a worker in its pool"; exit 1; fi
echo "  refused: $(tail -1 "$T/pin.out" | cut -c1-150)"
echo
echo "== only administrators assign pools; workers cannot place themselves"
if as erin pool add-worker ml-pool wshared >/dev/null 2>&1; then echo "FAILED"; exit 1; fi
echo "  ok: a developer cannot assign workers"
# A client configuration built from the worker's own credential.
python3 - "$T/wshared" <<'PY'
import json, os, sys
d = sys.argv[1]; w = json.load(open(os.path.join(d, "worker.json")))
json.dump({"mode": "remote", "server": w["server"], "ca": "ca.pem", "cert": "cert.pem", "key": "key.pem"}, open(os.path.join(d, "client.json"), "w"))
PY
set +e
AHEADLOOP_CLIENT_CONFIG="$T/wshared/client.json" "$BIN" pool add-worker ml-pool wshared >"$T/wself.out" 2>&1
rc=$?
set -e
[ "$rc" = 9 ] || { echo "FAILED: worker self-assignment exit $rc"; cat "$T/wself.out"; exit 1; }
echo "  ok: the worker's own credential is refused by the server (exit 9: $(tail -1 "$T/wself.out" | cut -c1-80))"
echo
echo "== pool capacity and the audit of pool changes"
as admin pool list | sed 's/^/  /'
as admin audit --limit 12 | grep -E "pool|project.pool" | sed 's/^/  /'
echo "demo C passed. state: $T"
