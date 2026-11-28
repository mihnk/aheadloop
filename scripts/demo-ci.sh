#!/usr/bin/env bash
# CI verification demonstrations against a throwaway server with a real
# Docker worker, using temporary Git repositories (real commits):
#   A  development session -> commit -> clean CI checkout: eligible results
#      reused, fresh and CI-required checks executed;
#   B  source changed after development verification: stale evidence does
#      not satisfy the CI gate (confirmed by an independent fresh run);
#      same claimed commit with other content is refused;
#   C  stricter CI policy: a check optional in development blocks CI;
#   plus retries, cancellation, timeout, server failure and scoped access,
#   and the example GitHub Actions workflow's own step scripts run locally.
# Approvals approve the synthetic project of this throwaway server.
# Output: a temporary directory (AL_EVIDENCE to choose another).
source "$(dirname "$0")/remote-lib.sh"
source "$(dirname "$0")/assets-guard.sh"
OUT=$(evidence_dir ci)
command -v ruby >/dev/null || { echo "ruby is needed to read the example workflow" >&2; exit 2; }

cluster_setup ci-demo
worker_start w1 '{"slots": 4}'
issue developer dev ci-demo
issue ci ci-bot ci-demo
issue ci ci-other other

git_() { git -c user.name=demo -c user.email=demo@example.invalid -c init.defaultBranch=main "$@"; }
DEV="$T/dev-ws"
mkdir -p "$DEV"
python3 - "$DEV/aheadloop.json" "$ALPINE" <<'PY'
import json, sys
p, img = sys.argv[1:3]
sh = lambda s: ["sh", "-c", s]
json.dump({"version": 2, "project": {"id": "ci-demo"},
  "defaults": {"image": img, "timeout_seconds": 120, "cpus": 1, "memory_mb": 256},
  "checks": [
    {"name": "build", "reuse": "result", "run": sh("sleep 2; grep -q '^status: ok' app.txt && echo built")},
    {"name": "test", "reuse": "result", "depends_on": ["build"], "run": sh("sleep 3; grep -q '^status: ok' app.txt && echo tested")},
    {"name": "lint", "required": False, "reuse": "result", "run": sh("! grep -n TODO app.txt")},
    {"name": "integration", "reuse": "none", "run": sh("sleep 1; echo integration")},
    {"name": "slow", "required": False, "run": sh("sleep ${SLOW:-0}")}],
  "ci": {"required": ["build", "test", "lint", "integration"], "fresh": ["test"]}}, open(p, "w"), indent=1)
PY
printf 'status: ok\n' > "$DEV/app.txt"
printf '.aheadloop/\n' > "$DEV/.gitignore"
git_ -C "$DEV" init -q
git_ -C "$DEV" add -A && git_ -C "$DEV" commit -qm "initial"
approve_fixture "$DEV"

ci_env() { # GitHub Actions-like environment of one job attempt
  echo GITHUB_ACTIONS=true GITHUB_REPOSITORY=example/ci-demo GITHUB_RUN_ID="$1" GITHUB_RUN_ATTEMPT=1 GITHUB_WORKFLOW=aheadloop \
    GITHUB_JOB=verify GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_STEP_SUMMARY="$T/summary-$1.md"
}
# ci RUN CHECKOUT [args] -> exit code; report in $T/ci-RUN.json
ci() {
  local run=$1 dir=$2
  shift 2
  set +e
  (cd "$dir" && env $(ci_env "$run") AHEADLOOP_HOME="$T/ci-bot" "$BIN" ci verify --report "$T/ci-$run.json" "$@" >"$T/ci-$run.out" 2>&1)
  local rc=$?
  set -e
  echo "$rc"
}
report() { # report RUN PYTHON-EXPR DESCRIPTION
  python3 - "$T/ci-$1.json" "$2" <<'PY' || { echo "FAILED: $3" >&2; cat "$T/ci-$1.out" >&2; exit 1; }
import json, sys
r = json.load(open(sys.argv[1])); c = {x["check"]: x for x in r.get("checks") or []}
sys.exit(0 if eval(sys.argv[2]) else 1)
PY
  echo "  ok: $3"
}
show() {
  python3 - "$T/ci-$1.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
s = r.get("source") or {}
print(f"  status {r['status']} (exit {r['exit_code']})  commit {r.get('commit','')[:12]}  source {s.get('status','-')} ({s.get('files','-')} files)")
for c in r.get("checks") or []:
    o = c.get("origin") or {}
    print(f"    {c['check']:<12} {c['status']:<8} {c.get('disposition','-'):<9} required={c['required']!s:<5} fresh={c.get('fresh',False)!s:<5}"
          + (f" origin execution {o['attempt'][:16]} (session {o.get('session','')[:16]})" if o else ""))
t = r["timing"]; n = r["counts"]
print(f"  executed {n['executed']} shared {n['shared']} reused {n['reused']} failed {n['failed']}  total {t['total_ms']} ms (capture {t['capture_ms']}, submit+sync {t['submit_ms']}, wait {t['wait_ms']}, gate {t['gate_ms']})")
PY
}
fresh_oracle() { # fresh_oracle CHECKOUT: a fresh developer session, every check executed
  (cd "$1" && as dev session start --agent oracle >/dev/null && as dev --json verify --no-reuse >"$T/oracle.json" 2>/dev/null; as dev session end >/dev/null) || true
  python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); r=r.get("request",r); print(r.get("result"))' "$T/oracle.json"
}

echo
echo "== Demo A: development session, commit, clean CI checkout"
(cd "$DEV" && as dev session start --agent claude-code >/dev/null)
ms=$(rverify dev "$DEV")
rsummary
expect "development verification passed" 'r["result"] == "passed" and c["build"]["disposition"] == "executed"'
git_ clone -q "$DEV" "$T/ci-a"
rc=$(ci 101 "$T/ci-a")
show 101
report 101 'r["exit_code"] == 0 and r["status"] == "passed" and r["source"]["status"] == "verified"' "CI gate passed for the exact commit (exit $rc)"
report 101 'c["build"]["disposition"] == "reused" and c["build"]["origin"]["attempt"]' "build reused from the development execution, with its origin"
report 101 'c["test"]["fresh"] and c["test"]["disposition"] == "executed"' "fresh CI check executed although a reusable result existed"
report 101 'c["lint"]["required"] and c["integration"]["disposition"] == "executed"' "CI-required (development-optional) and non-cacheable checks executed"
report 101 'r["gate"]["state"] == "passed" and {v["check"]: v.get("applied") for v in r["gate"]["verdicts"]} == {"build": "reused", "test": "executed", "lint": "reused", "integration": "executed"}' "gate verdicts record executed vs reused"
test -s "$T/summary-101.md" && echo "  ok: job summary written ($(wc -l <"$T/summary-101.md") lines)"
cp "$T/ci-101.json" "$OUT/demo-a-report.json"; cp "$T/summary-101.md" "$OUT/demo-a-summary.md"

echo
echo "== Demo A': the same commit without development evidence (no reuse possible)"
git_ -C "$DEV" commit -q --allow-empty -m "empty commit: same tree"
printf 'status: ok\nrevision: 2\n' > "$DEV/app.txt"; git_ -C "$DEV" commit -qam "new content, not verified in development"
git_ clone -q "$DEV" "$T/ci-a2"
rc=$(ci 102 "$T/ci-a2")
show 102
report 102 'r["exit_code"] == 0 and r["counts"]["reused"] == 0 and all(x["disposition"] == "executed" for x in r["checks"])' "no development evidence for this content: every check executed"
cp "$T/ci-102.json" "$OUT/demo-a2-report.json"

echo
echo "== Demo B: source changed after development verification"
(cd "$DEV" && rverify dev "$DEV" >/dev/null) # development verifies revision 2 ...
printf 'status: broken\n' > "$DEV/app.txt"    # ... then the developer changes it and commits without verifying
git_ -C "$DEV" commit -qam "change after verification"
git_ clone -q "$DEV" "$T/ci-b"
rc=$(ci 201 "$T/ci-b")
show 201
report 201 'r["exit_code"] == 1 and r["gate"]["state"] == "failed" and c["build"]["disposition"] == "executed"' "stale development evidence did not apply; the CI gate failed (exit $rc)"
echo "  independent fresh execution of the same checkout: $(fresh_oracle "$T/ci-b")"
[ "$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); print(r.get("request",r).get("result"))' "$T/oracle.json")" = failed ] && echo "  ok: the fresh oracle agrees (failed)"
# Same claimed commit, other content: the checkout of the earlier commit
# with the changed file is refused before anything runs.
git_ clone -q "$DEV" "$T/ci-b2" && git_ -C "$T/ci-b2" checkout -q HEAD~1 && printf 'status: broken\n' > "$T/ci-b2/app.txt"
rc=$(ci 202 "$T/ci-b2")
report 202 'r["exit_code"] == 10 and r["status"] == "rejected" and "app.txt" in r["message"]' "modified checkout of a real commit refused (exit $rc: source provenance)"
printf 'generated\n' > "$T/ci-a/generated.txt"
rc=$(ci 203 "$T/ci-a")
report 203 'r["exit_code"] == 10 and "generated.txt" in r["message"]' "untracked generated file refused (exit $rc)"
rm "$T/ci-a/generated.txt"
cp "$T/ci-201.json" "$OUT/demo-b-report.json"

echo
echo "== Demo C: stricter CI policy"
printf 'status: ok\nTODO: tidy up\n' > "$DEV/app.txt"
git_ -C "$DEV" commit -qam "passes tests, lint finding"
ms=$(rverify dev "$DEV")
(cd "$DEV" && as dev --json gate >"$T/dev-gate.json" || true)
python3 -c 'import json,sys; g=json.load(open(sys.argv[1])); assert g["state"]=="passed", g["state"]; print("  ok: development gate passed (lint is optional there)")' "$T/dev-gate.json"
git_ clone -q "$DEV" "$T/ci-c"
rc=$(ci 301 "$T/ci-c")
show 301
report 301 'r["exit_code"] == 1 and c["lint"]["required"] and c["lint"]["status"] == "failed" and c["build"]["disposition"] == "reused"' "the CI-required lint blocks the CI gate (exit $rc)"
cp "$T/ci-301.json" "$OUT/demo-c-report.json"
printf 'status: ok\n' > "$DEV/app.txt" && git_ -C "$DEV" commit -qam "fix lint"

echo
echo "== Retries, cancellation, timeout, failures, access"
git_ clone -q "$DEV" "$T/ci-r"
rc1=0; rc2=0
(ci 401 "$T/ci-r" >"$T/rc401") & p1=$!
sleep 0.3
(cd "$T/ci-r" && env $(ci_env 401) AHEADLOOP_HOME="$T/ci-bot" "$BIN" ci verify --report "$T/ci-401b.json" >"$T/ci-401b.out" 2>&1) || true
wait $p1
python3 - "$T/ci-401.json" "$T/ci-401b.json" <<'PY'
import json, sys
a, b = (json.load(open(p)) for p in sys.argv[1:3])
assert a["request"] == b["request"] and a["session"] == b["session"], (a["request"], b["request"])
assert a["status"] == b["status"] == "passed"
print(f"  ok: a retried step of the same job attempt resumed session {a['session'][:16]} and request {a['request'][:16]}")
PY
python3 - "$DEV/aheadloop.json" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p))
c["ci"]["required"].append("slow")
for x in c["checks"]:
    if x["name"] == "slow": x["run"] = ["sh", "-c", "sleep 60"]
json.dump(c, open(p, "w"), indent=1)
PY
git_ -C "$DEV" commit -qam "slow CI check"
approve_fixture "$DEV"
git_ clone -q "$DEV" "$T/ci-s"
(cd "$T/ci-s" && exec env $(ci_env 501) AHEADLOOP_HOME="$T/ci-bot" "$BIN" ci verify --report "$T/ci-501.json" >"$T/ci-501.out" 2>&1) & cpid=$!
sleep 6; kill -INT $cpid; set +e; wait $cpid; rc=$?; set -e
report 501 'r["exit_code"] == 6 and r["status"] == "cancelled"' "CI job cancellation (SIGINT) cancelled the request (exit $rc)"
req=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["request"])' "$T/ci-501.json")
as admin --json status --request "$req" | python3 -c 'import json,sys; r=json.load(sys.stdin); assert r["state"]=="cancelled", r["state"]; print("  ok: request state on the server:", r["state"])'
rc=$(ci 502 "$T/ci-s" --timeout 8s)
report 502 'r["exit_code"] == 4 and r["status"] == "timeout"' "timeout cancelled the request (exit $rc)"
set +e
(cd "$T/ci-s" && env $(ci_env 503) AHEADLOOP_HOME="$T/ci-other" "$BIN" ci verify --report "$T/ci-503.json" >"$T/ci-503.out" 2>&1); rc=$?
(cd "$T/ci-s" && env $(ci_env 504) AHEADLOOP_HOME="$T/dev" "$BIN" ci verify --report "$T/ci-504.json" >"$T/ci-504.out" 2>&1); rc2=$?
set -e
report 503 'r["exit_code"] == 9 and r["status"] == "unauthorized"' "CI credential of another project refused (exit $rc)"
report 504 'r["exit_code"] == 9' "developer credential cannot run CI sessions (exit $rc2)"
sed -i.bak 's/"timeout_seconds": 120/"timeout_seconds": 3600/' "$T/ci-s/aheadloop.json" # a weaker policy a CI job would like
(cd "$T/ci-s" && AHEADLOOP_HOME="$T/ci-bot" "$BIN" policy approve --yes --allow-weakening >/dev/null 2>"$T/approve.err") && { echo "FAILED: a CI credential approved a policy" >&2; exit 1; } || echo "  ok: CI credential cannot approve the policy ($(head -1 "$T/approve.err" | cut -c1-80))"
mv "$T/ci-s/aheadloop.json.bak" "$T/ci-s/aheadloop.json"
kill "$SERVER_PID"; wait "$SERVER_PID" 2>/dev/null || true
rc=$(ci 505 "$T/ci-s" --timeout 20s)
report 505 'r["exit_code"] == 3 and r["status"] == "error"' "server unavailable: exit $rc, never success"

echo
echo "== The example GitHub Actions workflow's step scripts (local run; not GitHub-hosted)"
ruby -ryaml -e '
w = YAML.load_file(ARGV[0])
%w[verify aheadloop].each do |j|
  w["jobs"][j]["steps"].each_with_index do |s, i|
    next unless s["run"]
    File.write("#{ARGV[1]}/#{j}-#{i}.sh", s["run"])
    File.write("#{ARGV[1]}/#{j}-#{i}.env", (s["env"] || {}).map { |k, v| "#{k}=#{v}" }.join("\n"))
  end
end' "$ROOT/examples/ci/github-actions.yml" "$T"
# Restart the server on the same state for this part.
"$BIN" server start --config "$T/server/server.json" >>"$T/server.log" 2>&1 & SERVER_PID=$!; PIDS+=("$SERVER_PID")
for _ in $(seq 1 100); do (exec 3<>"/dev/tcp/127.0.0.1/$PORT") 2>/dev/null && break; sleep 0.1; done
for _ in $(seq 1 300); do
  as admin --json worker list 2>/dev/null | python3 -c 'import json,sys; sys.exit(0 if any(w["state"]=="healthy" for w in json.load(sys.stdin)) else 1)' && break
  sleep 0.2
done
git_ -C "$DEV" revert --no-edit HEAD >/dev/null
approve_fixture "$DEV"
git_ clone -q "$DEV" "$T/gha"
mkdir -p "$T/gha-home"
RUNNER_TEMP="$T/runner" && mkdir -p "$RUNNER_TEMP"
export GITHUB_ENV="$T/github.env" GITHUB_STEP_SUMMARY="$T/gha-summary.md" GITHUB_PATH="$T/github.path"
: >"$GITHUB_ENV"
SERVER_URL=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["server"])' "$T/ci-bot/client.json")
for step in "$T"/verify-*.sh; do
  envf=${step%.sh}.env
  name=$(basename "$step")
  case "$(cat "$step")" in *'curl -fsSL'*) echo "  skipped: install step (binary already on PATH; downloading needs a hosted URL)"; continue ;; esac
  (cd "$T/gha" && env HOME="$T/gha-home" RUNNER_TEMP="$RUNNER_TEMP" GITHUB_ENV="$GITHUB_ENV" GITHUB_STEP_SUMMARY="$GITHUB_STEP_SUMMARY" PATH="$(dirname "$BIN"):$PATH" \
     $(ci_env 601 | tr ' ' '\n' | grep -v STEP_SUMMARY) \
     AHEADLOOP_SERVER="$SERVER_URL" AHEADLOOP_PROJECT=ci-demo AHEADLOOP_CA="$(cat "$T/ci-bot/ca.pem")" AHEADLOOP_CI_CERT="$(cat "$T/ci-bot/cert.pem")" AHEADLOOP_CI_KEY="$(cat "$T/ci-bot/key.pem")" \
     $(grep -h '^AHEADLOOP_CLIENT_CONFIG=' "$GITHUB_ENV" 2>/dev/null) bash -e "$step" >"$T/$name.out" 2>&1) || { echo "FAILED: workflow step $name" >&2; cat "$T/$name.out" >&2; exit 1; }
  echo "  ok: step $name"
done
[ ! -e "$RUNNER_TEMP/aheadloop-client" ] && echo "  ok: the credential was removed after the job"
grep -q "Aheadloop verification: PASSED" "$GITHUB_STEP_SUMMARY" && echo "  ok: job summary: $(head -1 "$GITHUB_STEP_SUMMARY")"
for case in "success skipped 0" "skipped success 1" "skipped failure 1" "skipped skipped 1" "failure skipped 1" "cancelled skipped 1"; do
  set -- $case
  set +e; VERIFY=$1 ISOLATED=$2 GITHUB_STEP_SUMMARY=/dev/null bash -e "$T/aheadloop-0.sh" >/dev/null; rc=$?; set -e
  [ "$rc" -ne 0 ] && rc=1
  [ "$rc" = "$3" ] || { echo "FAILED: status job for verify=$1 isolated=$2 exited $rc" >&2; exit 1; }
done
echo "  ok: the required 'aheadloop' status fails closed (fork pull requests are never reported as verified; skipped verify, failures, cancellation)"
cp "$GITHUB_STEP_SUMMARY" "$OUT/github-actions-summary.md"

echo
echo "all CI demonstrations passed; reports in $OUT"
