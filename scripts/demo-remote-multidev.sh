#!/usr/bin/env bash
# Demo C — three developers (separate identities, client homes and
# workspaces), concurrent agent sessions, overlapping workloads on two
# workers: global scheduling, in-flight deduplication, result reuse, and
# non-cacheable checks executed independently per request.
source "$(dirname "$0")/remote-lib.sh"
cluster_setup remote-c 5
worker_start w1 '{"slots": 2}'
worker_start w2 '{"slots": 2}'
CHECKS='[
 {"name": "unit", "inputs": ["src/"], "reuse": "result", "run": ["sh", "-c", "sleep 3; grep -q ok src/app.txt"]},
 {"name": "lint", "inputs": ["src/"], "reuse": "in_flight", "run": ["sh", "-c", "sleep 2; grep -q ok src/app.txt"]},
 {"name": "audit", "reuse": "none", "run": ["sh", "-c", "sleep 1; echo audited"]}]'
for d in alice bob carol; do
  issue developer "$d" shop
  WS=$(project_ws "ws-$d" shop "$d" "$CHECKS")
  mkdir -p "$WS/src" && echo "status ok" > "$WS/src/app.txt"
done
approve_fixture "$T/ws-alice"
for d in alice bob carol; do (cd "$T/ws-$d" && as "$d" session start --agent "agent-$d" >/dev/null); done
echo
echo "== three developers submit identical content at the same time"
JOBS=()
for d in alice bob carol; do (cd "$T/ws-$d" && as "$d" --json verify --async > "$T/req-$d.json") & JOBS+=($!); done
for j in "${JOBS[@]}"; do wait "$j"; done
sleep 0.5
for d in alice bob carol; do
  id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["id"])' "$T/req-$d.json")
  for _ in $(seq 1 400); do
    (cd "$T/ws-$d" && as "$d" --json status --request "$id" > "$T/last.json")
    python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["state"] != "active" else 1)' "$T/last.json" && break
    sleep 0.25
  done
  echo "  $d:"; rsummary | tail -3
  cp "$T/last.json" "$T/res-$d.json"
done
python3 - "$T" <<'PY'
import json, sys
T = sys.argv[1]
reqs = {d: json.load(open(f"{T}/res-{d}.json")) for d in ("alice", "bob", "carol")}
att = lambda n: {d: [c for c in r["checks"] if c["check"] == n][0]["attempt_id"] for d, r in reqs.items()}
u, l, a = att("unit"), att("lint"), att("audit")
assert all(r["result"] == "passed" for r in reqs.values()), "all passed"
assert len(set(u.values())) == 1, f"unit shared one execution: {u}"
assert len(set(l.values())) == 1, f"lint shared one execution: {l}"
assert len(set(a.values())) == 3, f"audit executed per request: {a}"
print("  ok: unit and lint executed once and were shared in flight by three sessions; audit (non-cacheable) executed three times")
PY
echo
echo "== bob verifies the same content again later"
rverify bob "$T/ws-bob" >/dev/null; rsummary
expect "unit reused (result), lint and audit executed again" 'c["unit"]["disposition"] == "reused" and c["lint"]["disposition"] == "executed" and c["audit"]["disposition"] == "executed"'
echo
echo "== scheduling decisions (who ran where)"
as admin --json status >/dev/null 2>&1 || true
AHEADLOOP_HOME="$T/admin" python3 - "$BIN" <<'PY'
import json, subprocess, sys
# the scheduler view through the same authenticated API
out = subprocess.run([sys.argv[1], "--json", "events", "--type", "verification.started", "--limit", "100"], capture_output=True, text=True).stdout
for e in json.loads(out)[-12:]: # the last 12, chronological (newest last)
    d = e.get("data") or {}
    print(f"    {e['check']:<6} session {e['session'][:13]}  worker {d.get('worker')}  basis {d.get('basis')}  consumers {d.get('consumers')}")
PY
assignments
echo
echo "demo C passed. state: $T"
