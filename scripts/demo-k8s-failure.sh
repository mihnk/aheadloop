#!/usr/bin/env bash
# Demo F — failure and recovery on Kubernetes: execution Pod deletion
# (the generation is lost and reassigned; a replaced Pod is never
# accepted), server Pod restart during execution (in-flight generations
# are interrupted and their late results refused; state is preserved),
# executor restart (its old Jobs are removed; work is reassigned), and
# OOM, unschedulable and image-pull failures (errored or failed with the
# Kubernetes reason, never passed). Needs Demo A's installation; it raises
# the executor's CPU capacity above one node's so that unschedulable work
# reaches Kubernetes.
source "$(dirname "$0")/k8s-lib.sh"
AL_EXEC_CPUS=16 k8s_install
k8s_connect
issue developer dana failure-demo
WS="$K/ws-failure"
rm -rf "$WS"; mkdir -p "$WS"
write_cfg() { # write_cfg CHECKS_JSON
  python3 - "$WS/aheadloop.json" "$ALPINE" "$1" <<'PY'
import json, sys
p, img, checks = sys.argv[1:4]
json.dump({"version": 2, "project": {"id": "failure-demo"}, "defaults": {"image": img, "timeout_seconds": 300, "cpus": 0.5, "memory_mb": 128, "network": "none"},
           "checks": json.loads(checks)}, open(p, "w"), indent=1)
PY
}
write_cfg '[{"name": "long", "retry": "lost", "run": ["sh", "-c", "echo start; sleep 20; echo done"]}]'
seed() { echo "$(date +%s%N)" >"$WS/seed"; }
seed
approve_fixture "$WS"
(cd "$WS" && as dana session start --agent demo-f >/dev/null)
wait_running() { # wait_running: the first run Job's check container is running; prints Job and Pod
  for _ in $(seq 1 120); do
    local p
    p=$(kc -n "$EXEC_NS" get pods -l aheadloop.mihnk.org/kind=run -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.labels.aheadloop\.mihnk\.org/job} {.status.containerStatuses[?(@.name=="main")].state.running.startedAt}{"\n"}{end}' 2>/dev/null | awk '$3!=""{print $1, $2; exit}')
    [ -n "$p" ] && { echo "$p"; return 0; }
    sleep 0.5
  done
  return 1
}
submit() { (cd "$WS" && as dana --json verify --async >"$K/last.json"); python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("request",d)["id"])' "$K/last.json"; }
await() { # await REQ: until the request ended
  for _ in $(seq 1 600); do
    (cd "$WS" && as dana --json status --request "$1" >"$K/last.json") 2>/dev/null || true
    python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("state") != "active" else 1)' "$K/last.json" 2>/dev/null && return 0
    sleep 0.5
  done
}

step "1. an execution Pod is deleted: the generation is lost, reassigned (retry: lost) and passes"
REQ=$(submit)
read -r POD JOB < <(wait_running)
echo "  running: $POD (Job $JOB)"
kc -n "$EXEC_NS" delete pod "$POD" --wait=false >/dev/null
echo "  deleted Pod $POD"
await "$REQ"
rsummary
expect "the check passed on a later generation" 'c["long"]["status"] == "passed" and c["long"].get("generation", 1) >= 2'
kc -n aheadloop logs deploy/aheadloop-executor --since=3m | grep -E "deleted|replaced|lost|interrupt|gen [0-9]" | tail -4 | sed 's/^/  executor: /'

step "2. the server Pod restarts during an execution: interrupted, late result refused, state preserved"
seed
REQ=$(submit)
read -r POD JOB < <(wait_running)
echo "  running: $POD"
kc -n "$NS" delete pod aheadloop-server-0 --wait=true >/dev/null
kc -n "$NS" wait --for=condition=Ready pod/aheadloop-server-0 --timeout=180s >/dev/null
wait_server
await "$REQ"
rsummary
expect "the request was interrupted by the restart (never passed)" 'r["result"] != "passed" and c["long"]["status"] in ("interrupted", "error", "cancelled")'
sleep 3
kc -n aheadloop logs deploy/aheadloop-executor --since=2m | grep -E "release|stale|refused|register|discard" | tail -5 | sed 's/^/  executor: /'
for _ in $(seq 1 60); do kc -n "$EXEC_NS" get job "$JOB" >/dev/null 2>&1 || break; sleep 1; done
echo "  the interrupted generation's Job is gone: $(kc -n "$EXEC_NS" get job "$JOB" >/dev/null 2>&1 && echo no || echo yes)"
wait_executor
REQ=$(submit)
await "$REQ"
expect "resubmitted after the restart: passed" 'r["result"] == "passed"'

step "3. the executor restarts during an execution: its old Jobs are removed, work is reassigned"
seed
REQ=$(submit)
read -r POD JOB < <(wait_running)
EXPOD=$(kc -n "$NS" get pod -l app.kubernetes.io/component=executor -o jsonpath='{.items[0].metadata.name}')
echo "  running: $POD; deleting the executor Pod $EXPOD"
kc -n "$NS" delete pod "$EXPOD" --wait=false >/dev/null
await "$REQ"
rsummary
expect "the check passed on a new generation of the new executor instance" 'c["long"]["status"] == "passed" and c["long"].get("generation", 1) >= 2'
echo "  the old instance's Job $JOB exists: $(kc -n "$EXEC_NS" get job "$JOB" >/dev/null 2>&1 && echo yes || echo no)"
kc -n aheadloop logs deploy/aheadloop-executor | grep -m2 -E "registered|removed" | sed 's/^/  new executor: /' || true

step "4. OOM, unschedulable and image pull failures"
write_cfg '[{"name": "oom", "memory_mb": 64, "run": ["sh", "-c", "a=$(head -c 400000000 /dev/zero | tr \"\\000\" x); echo ${#a}"]},
 {"name": "huge", "cpus": 12, "run": ["true"]},
 {"name": "nopull", "image": "alpine@sha256:0000000000000000000000000000000000000000000000000000000000000000", "run": ["true"]}]'
seed
approve_fixture "$WS"
REQ=$(submit)
sleep 8
kstatus
await "$REQ"
rsummary
expect "OOM is a failure with the Kubernetes reason" 'c["oom"]["status"] == "failed" and "out of memory" in c["oom"]["reason"]'
expect "unschedulable is an error with the scheduler message, never a verdict" 'c["huge"]["status"] == "error" and "nsufficient cpu" in c["huge"]["reason"]'
expect "an image that cannot be pulled is an error" 'c["nopull"]["status"] == "error" and "pull" in c["nopull"]["reason"]'
echo "  Jobs left: $(kc -n "$EXEC_NS" get jobs --no-headers 2>/dev/null | wc -l | tr -d ' ')"

step "persistent state: every request of this demo is still known"
as ops-admin --json audit --limit 5 >/dev/null
as ops-admin audit --verify | tail -1 | sed 's/^/  audit: /'
k8s_install # back to the default capacity
echo
echo "demo F passed. state: $K"
