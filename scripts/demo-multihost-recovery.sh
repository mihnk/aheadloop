#!/usr/bin/env bash
# Demo E — operational recovery across two VMs, observed in the
# console: drain a worker while it runs work (it finishes, new work goes
# elsewhere), partition the other worker (SIGSTOP) during a retry-eligible
# check, re-enable the drained worker so the lost generation is reassigned
# to it, resume the partitioned worker and see its stale generation
# rejected. Screenshots: AL_SHOTS (guarded) or a temporary directory.
source "$(dirname "$0")/multihost-lib.sh"
source "$(dirname "$0")/assets-guard.sh"
SHOTS=$(shots_dir multihost) || exit 2
mh_setup mh-e 6
mh_worker w1 al-w1 '{"slots": 2, "cpus": 2, "memory_mb": 1536}'
mh_worker w2 al-w2 '{"slots": 2, "cpus": 2, "memory_mb": 1536}'
issue developer alice ops
WS=$(project_ws ws ops '[
 {"name": "job1", "inputs": ["j1.txt"], "retry": "lost", "reuse": "none", "run": ["sh", "-c", "sleep 15; uname -n"]},
 {"name": "job2", "inputs": ["j2.txt"], "retry": "lost", "reuse": "none", "run": ["sh", "-c", "sleep 15; uname -n"]}]')
echo 1 > "$WS/j1.txt"; echo 1 > "$WS/j2.txt"
approve_fixture "$WS"
# Two agents, two sessions (a second request in the same session would
# supersede the first): job1 in $WS, job2 in a copy of the project.
WS2="$T/ws2"; cp -R "$WS" "$WS2"
(cd "$WS" && as alice session start --agent agent-1 >/dev/null)
(cd "$WS2" && as alice session start --agent agent-2 >/dev/null)
# shoot PHASE: a fresh console process (one-time sign-in link) per phase.
shoot() {
  local out="$T/ui-$1.out" up L
  AHEADLOOP_HOME="$T/admin" "$BIN" ui --no-open --port 0 >"$out" 2>"$T/ui-$1.err" &
  up=$!
  for _ in $(seq 1 100); do grep -q '#login=' "$out" 2>/dev/null && break; sleep 0.1; done
  L=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$out" | head -1)
  if (cd "$ROOT/frontend" && AL_PHASE="$1" AL_LINK="$L" AL_SHOTS="$SHOTS" pnpm exec playwright test e2e/multihost.spec.ts >"$T/pw-$1.log" 2>&1); then
    echo "  screenshot: $1 (console observed the lifecycle)"
  else
    echo "  console check $1 FAILED:"; tail -30 "$T/pw-$1.log"; kill "$up"; return 1
  fi
  kill "$up" 2>/dev/null || true
}
status_of() { (cd "$WS" && as alice --json status --request "$1"); } # request ids are global to the caller
running_on() { for _ in $(seq 1 100); do w=$(status_of "$1" | python3 -c 'import json,sys; c=[x for x in json.load(sys.stdin)["checks"] if x["check"]==sys.argv[1]][0]; print(c.get("worker","") if c["status"]=="running" else "")' "$2"); [ -n "$w" ] && { echo "$w"; return; }; sleep 0.3; done; }
echo
echo "== 1. job1 starts; its worker is drained while it runs"
r1=$(cd "$WS" && as alice --json verify --async --checks job1 | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
X=$(running_on "$r1" job1); Y=w1; [ "$X" = w1 ] && Y=w2
as admin worker drain "$X" --reason "maintenance window" | head -2 | sed 's/^/  /'
shoot draining
echo
echo "== 2. job2 goes to $Y (the draining worker takes nothing new); $Y is partitioned (SIGSTOP) while it runs"
r2=$(cd "$WS2" && as alice --json verify --async --checks job2 | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
W2=$(running_on "$r2" job2); echo "  job2 runs on $W2"
mh_worker_signal "$W2" STOP
sleep 9
echo "  after the lease: check $(status_of "$r2" | python3 -c 'import json,sys; c=json.load(sys.stdin)["checks"][0]; print(c["status"])'); latest assignment event: $(as admin --json events --type assignment --limit 50 | python3 -c '
import json, sys
es = [e for e in json.load(sys.stdin) if e.get("check") == "job2"]
e = es[-1] if es else {} # newest last
d = e.get("data") or {}
print(e.get("type", "-"), "gen", d.get("generation"), "-", (d.get("reason") or "")[:70])')"
echo "  (no eligible worker: $X is draining, $W2 is partitioned; the attempt stays open until one is)"
shoot waiting
echo
echo "== 3. job1 finished on the draining worker; re-enable it: the lost job2 generation is reassigned there"
for _ in $(seq 1 100); do s=$(status_of "$r1" | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])'); [ "$s" != active ] && break; sleep 0.5; done
status_of "$r1" > "$T/last.json"; rsummary
expect "job1 finished on the draining worker (running work is never cut off)" 'c["job1"]["status"] == "passed" and c["job1"]["worker"] == "'"$X"'"'
echo "  $X: $(as admin --json worker status "$X" | python3 -c 'import json,sys; w=json.load(sys.stdin); print(w["state"])') (no assignments left)"
as admin worker enable "$X" >/dev/null
for _ in $(seq 1 120); do s=$(status_of "$r2" | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])'); [ "$s" != active ] && break; sleep 0.5; done
status_of "$r2" > "$T/last.json"; rsummary
expect "job2 recovered on the re-enabled worker (generation 2)" 'c["job2"]["status"] == "passed" and c["job2"]["generation"] == 2 and c["job2"]["worker"] == "'"$X"'"'
echo
echo "== 4. the partitioned worker resumes: its stale generation is rejected"
mh_worker_signal "$W2" CONT
sleep 20
eval "v=\$VM_$W2"; vm "$v" sh -c "grep -E 'discarded|refused|stopped' al/$W2.log | tail -3" | sed 's/^/    /'
status_of "$r2" > "$T/last.json"
expect "the result stays the reassigned generation's" 'c["job2"]["worker"] == "'"$X"'" and r["result"] == "passed"'
as admin --json events --type assignment --limit 500 > "$T/asg.json"
python3 - "$T/asg.json" <<'PY'
import json, sys
for e in json.load(open(sys.argv[1])): # chronological (newest last)
    d = e.get("data") or {}
    if e["type"] in ("assignment.lost", "assignment.reassigned", "assignment.stale_result"):
        print(f"    {e['type']:<24} {e.get('check')} gen {d.get('generation')} worker {d.get('worker')} {str(d.get('reason') or '')[:70]}")
PY
shoot final
echo "demo E passed. screenshots: $SHOTS ; state: $T"
