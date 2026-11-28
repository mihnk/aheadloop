#!/usr/bin/env bash
# CI verification against a Kubernetes-hosted server: a CI credential runs
# `aheadloop ci verify` on clean checkouts of a temporary Git repository;
# executions are Kubernetes Jobs. Success with development reuse, failure,
# cancellation (the Job is deleted), scoped access, and no local fallback
# when the server is unreachable. Needs an installation
# (scripts/demo-k8s-install.sh).
source "$(dirname "$0")/k8s-lib.sh"
OUT=$(evidence_dir k8s-ci)
k8s_connect
issue developer dana k8s-ci
issue ci ci-k8s k8s-ci
issue ci ci-elsewhere other-project
git_() { git -c user.name=demo -c user.email=demo@example.invalid -c init.defaultBranch=main "$@"; }
DEV="$K/ws-k8s-ci"
rm -rf "$DEV" "$K"/ci-k8s-*; mkdir -p "$DEV"
python3 - "$DEV/aheadloop.json" "$ALPINE" <<'PY'
import json, sys
p, img = sys.argv[1:3]
sh = lambda s: ["sh", "-c", s]
json.dump({"version": 2, "project": {"id": "k8s-ci"}, "defaults": {"image": img, "timeout_seconds": 300, "cpus": 0.5, "memory_mb": 256},
  "checks": [
    {"name": "build", "reuse": "result", "run": sh("grep -q '^status: ok' app.txt && echo built")},
    {"name": "test", "reuse": "result", "depends_on": ["build"], "run": sh("grep -q '^status: ok' app.txt && echo tested")},
    {"name": "integration", "reuse": "none", "run": sh("sleep ${PAUSE:-1}; echo integration")}],
  "ci": {"fresh": ["test"]}}, open(p, "w"), indent=1)
PY
printf 'status: ok\n' >"$DEV/app.txt"; printf '.aheadloop/\n' >"$DEV/.gitignore"
git_ -C "$DEV" init -q; git_ -C "$DEV" add -A; git_ -C "$DEV" commit -qm initial
approve_fixture "$DEV"
ci() { # ci RUN CHECKOUT WHO [args] -> exit code; report $K/ci-k8s-RUN.json
  local run=$1 dir=$2 who=$3
  shift 3
  set +e
  (cd "$dir" && exec env GITHUB_ACTIONS=true GITHUB_REPOSITORY=example/k8s-ci GITHUB_RUN_ID="$run" GITHUB_RUN_ATTEMPT=1 GITHUB_JOB=verify \
     GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main AHEADLOOP_HOME="$K/$who" "$BIN" ci verify --report "$K/ci-k8s-$run.json" "$@" >"$K/ci-k8s-$run.out" 2>&1)
  local rc=$?
  set -e
  echo "$rc"
}
check() { # check RUN EXPR DESCRIPTION
  python3 - "$K/ci-k8s-$1.json" "$2" <<'PY' || { echo "FAILED: $3" >&2; cat "$K/ci-k8s-$1.out" >&2; exit 1; }
import json, sys
r = json.load(open(sys.argv[1])); c = {x["check"]: x for x in r.get("checks") or []}
sys.exit(0 if eval(sys.argv[2]) else 1)
PY
  echo "  ok: $3"
}
show() {
  python3 - "$K/ci-k8s-$1.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
print(f"  {r['status']} (exit {r['exit_code']}) commit {r.get('commit','')[:12]} source {(r.get('source') or {}).get('status','-')} total {r['timing']['total_ms']} ms")
for c in r.get("checks") or []:
    print(f"    {c['check']:<12} {c['status']:<9} {c.get('disposition','-'):<9} worker={c.get('worker','-'):<9} fresh={c.get('fresh',False)}")
PY
}

step "development verification on Kubernetes, then CI on a clean checkout"
(cd "$DEV" && as dana session start --agent claude-code >/dev/null)
rverify dana "$DEV" >/dev/null
rsummary
git_ clone -q "$DEV" "$K/ci-k8s-a"
kc -n "$EXEC_NS" get jobs -w --no-headers -o custom-columns=JOB:.metadata.name >"$K/ci-jobs.txt" 2>/dev/null & W=$!; PIDS+=("$W")
rc=$(ci 1 "$K/ci-k8s-a" ci-k8s)
kill $W 2>/dev/null || true
show 1
check 1 'r["exit_code"] == 0 and r["source"]["status"] == "verified" and c["build"]["disposition"] == "reused"' "CI gate passed; build reused from the development execution"
check 1 'c["test"]["fresh"] and c["test"]["disposition"] == "executed" and c["test"]["worker"] == "k8s-exec" and c["integration"]["worker"] == "k8s-exec"' "fresh and non-cacheable checks ran as Kubernetes Jobs"
echo "  Jobs created for the CI request: $(sort -u "$K/ci-jobs.txt" | wc -l | tr -d ' ')"
cp "$K/ci-k8s-1.json" "$OUT/demo-d-success.json"

step "failure"
printf 'status: broken\n' >"$DEV/app.txt"; git_ -C "$DEV" commit -qam broken
git_ clone -q "$DEV" "$K/ci-k8s-b"
rc=$(ci 2 "$K/ci-k8s-b" ci-k8s)
show 2
check 2 'r["exit_code"] == 1 and r["gate"]["state"] == "failed"' "a failing commit fails the CI gate (exit $rc)"
cp "$K/ci-k8s-2.json" "$OUT/demo-d-failure.json"

step "cancellation deletes the running Job"
printf 'status: ok\n' >"$DEV/app.txt"
python3 - "$DEV/aheadloop.json" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p))
for x in c["checks"]:
    if x["name"] == "integration": x["env"] = {"PAUSE": "120"}
json.dump(c, open(p, "w"), indent=1)
PY
git_ -C "$DEV" commit -qam slow; approve_fixture "$DEV"
git_ clone -q "$DEV" "$K/ci-k8s-c"
for _ in $(seq 1 60); do [ "$(kc -n "$EXEC_NS" get jobs --no-headers 2>/dev/null | wc -l | tr -d ' ')" = 0 ] && break; sleep 1; done
(cd "$K/ci-k8s-c" && exec env GITHUB_ACTIONS=true GITHUB_REPOSITORY=example/k8s-ci GITHUB_RUN_ID=3 GITHUB_RUN_ATTEMPT=1 GITHUB_JOB=verify \
   AHEADLOOP_HOME="$K/ci-k8s" "$BIN" ci verify --report "$K/ci-k8s-3.json" >"$K/ci-k8s-3.out" 2>&1) & cp=$!
for _ in $(seq 1 120); do
  [ -s "$K/ci-k8s-3.out" ] && kc -n "$EXEC_NS" get pods -l aheadloop.mihnk.org/kind=run --no-headers 2>/dev/null | grep -q Running && break
  sleep 1
done
echo "  running: $(kc -n "$EXEC_NS" get jobs --no-headers 2>/dev/null | awk '{print $1}' | tr '\n' ' ')"
kill -TERM $cp; set +e; wait $cp; rc=$?; set -e
check 3 'r["exit_code"] == 6 and r["status"] == "cancelled"' "SIGTERM (CI cancellation): exit $rc, request cancelled"
for _ in $(seq 1 30); do [ "$(kc -n "$EXEC_NS" get jobs --no-headers 2>/dev/null | wc -l | tr -d ' ')" = 0 ] && break; sleep 1; done
echo "  Jobs left in $EXEC_NS: $(kc -n "$EXEC_NS" get jobs --no-headers 2>/dev/null | wc -l | tr -d ' ')"

step "scoped access"
rc=$(ci 4 "$K/ci-k8s-c" ci-elsewhere)
check 4 'r["exit_code"] == 9 and r["status"] == "unauthorized"' "a CI credential of another project is refused (exit $rc)"
rc=$(ci 5 "$K/ci-k8s-c" dana)
check 5 'r["exit_code"] == 9' "a developer credential cannot start CI sessions (exit $rc)"

step "no local fallback"
rm -f "$K/connect.on"; pkill -f "port-forward svc/aheadloop $PORT:8443" 2>/dev/null || true; sleep 2
rc=$(ci 6 "$K/ci-k8s-c" ci-k8s --timeout 20s)
check 6 'r["exit_code"] == 3 and r["status"] == "error" and not r.get("checks")' "server unreachable: exit $rc, nothing executed locally"
echo
echo "Kubernetes CI demonstration passed; reports in $OUT"
