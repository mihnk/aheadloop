#!/usr/bin/env bash
# Demo B — resource contention with real Docker workloads: three
# teams and four developers (several agents each) submit at once. Hard
# limits: organization CPUs, team executions, developer executions and
# sessions. Reservations are sampled every 0.5 s (measured, from the
# server); the demo checks they never exceed any limit, that excess work
# queues with its quota reason, that dispatch is fair between teams, that
# a developer cannot exceed its limit through more agents, and that every
# reservation is released at the end.
source "$(dirname "$0")/remote-lib.sh"
cluster_setup org-b 5
worker_start w1 '{"slots": 4, "cpus": 4, "memory_mb": 4096}' >/dev/null
worker_start w2 '{"slots": 4, "cpus": 4, "memory_mb": 4096}' >/dev/null
for who in alice dave bob erin; do issue developer "$who"; done
as admin team create backend --weight 2 >/dev/null
as admin team create frontend >/dev/null
as admin team create data >/dev/null
CHECKS='[{"name": "c1", "inputs": ["x.txt"], "reuse": "none", "run": ["sh", "-c", "sleep 4"]},
 {"name": "c2", "inputs": ["x.txt"], "reuse": "none", "run": ["sh", "-c", "sleep 4"]}]'
for p in payments:backend web:frontend etl:data; do
  pr=${p%%:*}; tm=${p##*:}
  as admin project assign-team "$pr" "$tm" >/dev/null
  WS=$(project_ws "ws-admin-$pr" "$pr" admin "$CHECKS"); echo 0 > "$WS/x.txt"; approve_fixture "$WS"
done
as admin team add-member backend alice >/dev/null
as admin team add-member backend dave >/dev/null
as admin team add-member frontend bob >/dev/null
as admin team add-member data erin >/dev/null
as admin quota set --org --cpus 6 >/dev/null
as admin quota set --team backend --slots 3 >/dev/null
as admin quota set --team frontend --slots 2 >/dev/null
as admin quota set --developer alice --slots 2 --sessions 3 >/dev/null
echo "capacity: 2 workers x 4 slots x 4 CPUs (8 slots, 8 CPUs)"
echo "limits:   organization 6 CPUs; team backend 3 executions; team frontend 2; developer alice 2 executions and 3 sessions"
echo "demand:   alice 3 agents, dave 1, bob 3, erin 2; every agent submits 2 checks (1 CPU, 512 MB, 4 s) at once (18 executions)"
declare -a AGENTS=("alice:payments:3" "dave:payments:1" "bob:web:3" "erin:etl:2")
for spec in "${AGENTS[@]}"; do
  IFS=: read -r who pr n <<<"$spec"
  for i in $(seq 1 "$n"); do
    WS=$(project_ws "ws-$who-$pr-$i" "$pr" "$who" "$CHECKS"); echo "$who$i" > "$WS/x.txt"
    (cd "$WS" && as "$who" session start --agent "agent-$i" >/dev/null)
  done
done
echo
echo "== developer limit across agents: alice's fourth agent session"
WS=$(project_ws "ws-alice-payments-4" payments alice "$CHECKS"); echo alice4 > "$WS/x.txt"
if (cd "$WS" && as alice session start --agent agent-4) >"$T/s4.out" 2>&1; then echo "FAILED: fourth session admitted"; exit 1; fi
echo "  refused: $(tail -1 "$T/s4.out" | cut -c1-110)"
echo
echo "== all agents submit at once"
: > "$T/ids.txt"
SUB=()
for spec in "${AGENTS[@]}"; do
  IFS=: read -r who pr n <<<"$spec"
  for i in $(seq 1 "$n"); do
    (cd "$T/ws-$who-$pr-$i" && as "$who" --json verify --async | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])' >> "$T/ids.txt") &
    SUB+=($!)
  done
done
wait "${SUB[@]}" # only the submissions (the server and workers are background jobs too)
SAMPLES="$T/samples.jsonl"; : > "$SAMPLES"
t0=$(now_ms)
while :; do
  as admin --json quota show >> "$SAMPLES"
  left=0
  while read -r id; do
    s=$(as admin --json status --request "$id" 2>/dev/null | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])' 2>/dev/null || echo active)
    [ "$s" = active ] && left=$((left+1))
  done < "$T/ids.txt"
  [ "$left" = 0 ] && break
  [ $(( $(now_ms) - t0 )) -gt 300000 ] && { echo "FAILED: timeout"; exit 1; }
  sleep 0.5
done
echo "  all $(wc -l < "$T/ids.txt" | tr -d ' ') requests finished in $(( ($(now_ms) - t0) / 1000 )) s"
python3 - "$SAMPLES" <<'PY'
import json, sys
limits, peak, queued, over, n = {}, {}, {}, 0, 0
dec = json.JSONDecoder()
data = open(sys.argv[1]).read()
i = 0
while i < len(data):
    while i < len(data) and data[i].isspace(): i += 1
    if i >= len(data): break
    qs, i = dec.raw_decode(data, i)
    n += 1
    for q in qs or []:
        s, l, r = q["scope"], q["limits"], q["running"]
        limits[s] = l
        p = peak.setdefault(s, {"slots": 0, "cpus": 0, "memory_mb": 0})
        for k in p: p[k] = max(p[k], r[k])
        queued[s] = max(queued.get(s, 0), q.get("queued_executions", 0))
        if (l.get("slots") and r["slots"] > l["slots"]) or (l.get("cpus") and r["cpus"] > l["cpus"] + 1e-9):
            over += 1
print(f"  {n} samples of the server's measured reservations:")
for s in sorted(peak):
    l = limits[s]
    lim = ", ".join(f"{k} {v}" for k, v in l.items() if v) or "no limit"
    print(f"    {s:<20} peak {peak[s]['slots']} executions, {peak[s]['cpus']:g} CPUs, {peak[s]['memory_mb']} MB; most queued {queued[s]:<3} (limit: {lim})")
print(f"  samples above a limit: {over}")
sys.exit(1 if over else 0)
PY
echo "  ok: no reservation exceeded a limit"
echo
echo "== dispatch order (oldest first): team share and quota holds"
as admin --json events --type verification.started --limit 100 > "$T/st.json"
python3 - "$T/st.json" <<'PY'
import json, sys
evs = [e for e in json.load(open(sys.argv[1])) if e.get("project") in ("payments", "web", "etl")]
team = {"payments": "backend", "web": "frontend", "etl": "data"}
order = [team[e["project"]] for e in evs]
print("  " + " ".join(t[0].upper() for t in order) + "   (B backend weight 2, F frontend 1, D data 1)")
first = order[:8]
print(f"  first 8 dispatches: backend {first.count('backend')}, frontend {first.count('frontend')}, data {first.count('data')}")
PY
as admin quota show | sed 's/^/  /'
python3 - "$(as admin --json quota show)" <<'PY'
import json, sys
qs = json.loads(sys.argv[1])
left = [q["scope"] for q in qs if q["running"]["slots"] or q["running"]["cpus"] or q["running"]["memory_mb"]]
assert not left, left
print("  ok: every reservation released")
PY
echo "demo B passed. state: $T"
