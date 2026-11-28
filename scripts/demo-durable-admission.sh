#!/usr/bin/env bash
# Demo D — durable admission with real processes: 8 agents submit
# concurrently (each submission carries an idempotency key) while the
# server is killed with SIGKILL at three moments. After every restart:
# every acknowledged request exists, retrying an acknowledged key returns
# the same request, and a key whose answer was lost maps to one request
# only. No workers: admission is measured, executions stay queued.
source "$(dirname "$0")/remote-lib.sh"
cluster_setup org-d 5
worker_start w1 '{"slots": 2, "cpus": 2, "memory_mb": 2048}' >/dev/null
issue developer alice
as admin team create t >/dev/null
as admin project assign-team p t >/dev/null
as admin team add-member t alice >/dev/null
CHECK='[{"name": "c", "inputs": ["x.txt"], "reuse": "none", "run": ["true"]}]'
WS0=$(project_ws ws-admin p admin "$CHECK"); echo 0 > "$WS0/x.txt"; approve_fixture "$WS0"
for a in $(seq 1 8); do
  WS=$(project_ws "ws-$a" p alice "$CHECK"); echo "$a" > "$WS/x.txt"
  (cd "$WS" && as alice session start --agent "agent-$a" >/dev/null)
done
restart() {
  "$BIN" server start --config "$T/server/server.json" >>"$T/server.log" 2>&1 &
  SERVER_PID=$!; PIDS+=("$SERVER_PID")
  for _ in $(seq 1 200); do as admin --json worker list >/dev/null 2>&1 && break; sleep 0.1; done
  RESTARTED=$(now_ms)
}
key() { printf 'key-%s-%02d-%03d' "$1" "$2" "$3"; }
# submitter A ROUND N: N submissions with keys k-ROUND-A-i; acknowledged "key id" lines to acked-ROUND
submitter() {
  local a=$1 round=$2 n=$3
  for i in $(seq 1 "$n"); do
    echo "$a.$round.$i" > "$T/ws-$a/x.txt"
    out=$(cd "$T/ws-$a" && as alice --json verify --async --idempotency-key "$(key "$round" "$a" "$i")" 2>>"$T/submit-errors.log") || break # server gone
    id=$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["id"])' "$out" 2>/dev/null) || break
    echo "$(key "$round" "$a" "$i") $id" >> "$T/acked-$round"
  done
}
: > "$T/acked-warm"
echo "== admission throughput with real CLI processes (each submission: process start, sync, durable admission)"
t0=$(now_ms)
SUB=(); for a in $(seq 1 8); do submitter "$a" warm 10 & SUB+=($!); done
wait "${SUB[@]}"
t1=$(now_ms)
n=$(wc -l < "$T/acked-warm" | tr -d ' ')
echo "  $n submissions by 8 concurrent agents in $((t1 - t0)) ms: $(python3 -c "print(round($n*1000/($t1-$t0),1))") admitted/s (includes CLI process start; the in-process measurement isolates the server)"
for round in 1 2 3; do
  echo
  delay=$(python3 -c "print([0.6, 1.5, 3.0][$round-1])")
  echo "== crash $round: SIGKILL the server ${delay}s into concurrent submissions"
  : > "$T/acked-$round"
  SUB=(); for a in $(seq 1 8); do submitter "$a" "$round" 40 & SUB+=($!); done
  sleep "$delay"
  kill -9 "$SERVER_PID"; wait "$SERVER_PID" 2>/dev/null || true
  wait "${SUB[@]}" # submitters stop at their first failure (the client retries the same key first)
  acked=$(wc -l < "$T/acked-$round" | tr -d ' ')
  restart
  echo "  $acked submissions were acknowledged before the crash; server restarted"
  lost=0; same=0
  while read -r key id; do
    as admin --json status --request "$id" >/dev/null 2>&1 || { lost=$((lost+1)); echo "    LOST: $key $id"; }
    a=$((10#$(echo "$key" | cut -d- -f3)))
    rid=$(cd "$T/ws-$a" && as alice --json verify --async --idempotency-key "$key" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
    [ "$rid" = "$id" ] && same=$((same+1)) || echo "    RETRY CHANGED: $key $id -> $rid"
  done < "$T/acked-$round"
  echo "  recovered: $((acked - lost))/$acked; retries with the same key returned the same request: $same/$acked"
  [ "$lost" = 0 ] && [ "$same" = "$acked" ] || { echo "FAILED"; exit 1; }
  # Keys whose answer may have been lost: a retry creates or returns one
  # request, stably. New requests need a worker: wait for it to re-register.
  for _ in $(seq 1 100); do as admin --json worker list | python3 -c 'import json,sys; sys.exit(0 if any(w["state"]=="healthy" for w in json.load(sys.stdin)) else 1)' && break; sleep 0.2; done
  unstable=0; tried=0
  for a in $(seq 1 8); do
    for i in $(seq 1 40); do
      key="$(key "$round" "$a" "$i")"
      grep -q "^$key " "$T/acked-$round" && continue
      [ $tried -ge 16 ] && break 2
      tried=$((tried+1))
      r1=$(cd "$T/ws-$a" && as alice --json verify --async --idempotency-key "$key" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
      r2=$(cd "$T/ws-$a" && as alice --json verify --async --idempotency-key "$key" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
      [ "$r1" = "$r2" ] || unstable=$((unstable+1))
    done
  done
  echo "  unacknowledged keys retried twice: $tried, each mapped to one request: $([ $unstable = 0 ] && echo yes || echo NO)"
  [ "$unstable" = 0 ] || { echo "FAILED"; exit 1; }
done
echo
echo "journal now: $(find "$T/server" -path '*/wal/*.wal' | wc -l | tr -d ' ') segment(s) (each start replayed the crash's journal into the record files)"
echo "demo D passed. state: $T"
