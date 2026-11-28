#!/usr/bin/env bash
# Demo D — worker failure: (1) a worker killed (SIGKILL) during real
# execution: its lease expires, the retry-eligible check ("retry":
# "lost") is reassigned to the
# other worker (generation 2); (2) a worker partitioned (SIGSTOP) during
# execution: reassigned, and when it resumes its stale generation is
# released and its result never counts; (3) a check with network access is
# not retried: it ends interrupted and never passes.
source "$(dirname "$0")/remote-lib.sh"
cluster_setup remote-d 3
worker_start w1
worker_start w2
issue developer alice resilience
WS=$(project_ws ws resilience alice '[{"name": "slow", "inputs": ["n.txt"], "retry": "lost", "run": ["sh", "-c", "sleep 8; echo finished"]}]')
echo 1 > "$WS/n.txt"
approve_fixture "$WS"
(cd "$WS" && as alice session start --agent demo-d >/dev/null)
running_on() { # waits until the request's check runs; prints its worker
  for _ in $(seq 1 200); do
    (cd "$WS" && as alice --json status --request "$1" > "$T/st.json")
    w=$(python3 -c 'import json,sys; c=json.load(open(sys.argv[1]))["checks"][0]; print(c.get("worker","") if c["status"]=="running" else "")' "$T/st.json")
    [ -n "$w" ] && { echo "$w"; return; }
    sleep 0.2
  done
}
wait_done() {
  for _ in $(seq 1 400); do
    (cd "$WS" && as alice --json status --request "$1" > "$T/last.json")
    python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["state"] != "active" else 1)' "$T/last.json" && return
    sleep 0.25
  done
}
echo
echo "== 1. SIGKILL the worker running the check"
id=$(cd "$WS" && as alice --json verify --async | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
w=$(running_on "$id"); echo "  running on $w; kill -9"
eval "kill -9 \$PID_$w"
t0=$(now_ms); wait_done "$id"; t1=$(now_ms)
rsummary
expect "reassigned after the lease and passed on the survivor (generation 2)" 'r["result"] == "passed" and c["slow"]["generation"] == 2 and c["slow"]["worker"] != "'"$w"'"'
echo "  recovery after the kill: $((t1 - t0)) ms (lease 3 s + execution 8 s)"
worker_start "$w"   # the killed worker comes back (new instance)
echo
echo "== 2. partition (SIGSTOP) the worker running the check, resume it later"
echo 2 > "$WS/n.txt"
id=$(cd "$WS" && as alice --json verify --async | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
w=$(running_on "$id"); echo "  running on $w; SIGSTOP"
eval "P=\$PID_$w"; kill -STOP "$P"
wait_done "$id"; rsummary
expect "reassigned to the other worker" 'r["result"] == "passed" and c["slow"]["generation"] == 2 and c["slow"]["worker"] != "'"$w"'"'
kill -CONT "$P"; echo "  $w resumed"; sleep 10
grep -E "discarded|refused|released|stale|stopped" "$T/$w.log" | tail -3 || true
(cd "$WS" && as alice --json status --request "$id" > "$T/last.json")
expect "the late generation changed nothing" 'r["result"] == "passed" and c["slow"]["worker"] != "'"$w"'"'
echo
echo "== 3. a check with network access is not blindly retried"
python3 - "$WS/aheadloop.json" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p)); c["checks"][0]["network"] = "bridge"; c["checks"][0].pop("retry", None); json.dump(c, open(p, "w"), indent=1)
PY
approve_fixture "$WS"
echo 3 > "$WS/n.txt"
id=$(cd "$WS" && as alice --json verify --async | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
w=$(running_on "$id"); echo "  running on $w; kill -9"
eval "kill -9 \$PID_$w"
wait_done "$id"; rsummary
expect "interrupted, not passed, not re-executed" 'c["slow"]["status"] == "interrupted" and r["result"] != "passed"'
(cd "$WS" && as alice gate | head -1) || true
echo
echo "== assignment history"
as admin --json events --type assignment --limit 500 > "$T/asg.json"
python3 - "$T/asg.json" <<'PY'
import json, sys
for e in json.load(open(sys.argv[1])): # chronological (newest last)
    d = e.get("data") or {}
    if e["type"] in ("assignment.lost", "assignment.reassigned", "assignment.stale_result", "assignment.completed"):
        why = d.get("reason") or d.get("state") or ""
        print(f"    {e['type']:<24} {d.get('assignment')} gen {d.get('generation')} worker {d.get('worker')}  {why[:80]}")
PY
echo
echo "demo D passed. state: $T"
