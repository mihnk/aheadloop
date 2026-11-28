#!/usr/bin/env bash
# Demo D — organizational contention on Kubernetes: three teams, a
# team quota, weighted fairness, a restricted worker pool served by a
# second Kubernetes executor (its own credential, namespace and node), and
# dynamic Job creation bounded by Aheadloop's admission (slots, pending Jobs,
# creation rate). Needs Demo A's installation.
source "$(dirname "$0")/k8s-lib.sh"
k8s_install
k8s_connect
step "a second executor for a restricted pool (team ml): own credential, namespace aheadloop-exec-ml, node worker2"
[ -f "$K/k8s-ml/cert.pem" ] || issue_local worker k8s-ml
push_registry
kc -n "$NS" create secret generic aheadloop-ml-credential --from-file="$K/k8s-ml/ca.pem" --from-file="$K/k8s-ml/cert.pem" \
  --from-file="$K/k8s-ml/key.pem" --dry-run=client -o yaml | kc apply -f - >/dev/null
sleep 60 # the server's registry (a mounted Secret) must know the new worker credential
helmc upgrade --install aheadloop-ml "$ROOT/deploy/helm/aheadloop" -n "$NS" -f "$K/values.yaml" --set image.digest="$(cat "$K/digest")" \
  --set server.enabled=false --set metrics.enabled=false --set executor.serverName="aheadloop.$NS.svc" \
  --set executor.credentialSecret=aheadloop-ml-credential --set executor.execution.namespace=aheadloop-exec-ml \
  --set executor.buildkit.enabled=false --set executor.slots=2 --set executor.cpus=2 --set executor.memoryMB=2048 \
  --set-string 'executor.execution.nodeSelector.kubernetes\.io/hostname'="$KIND_CLUSTER-worker2" >/dev/null
kc -n "$NS" rollout status deploy/aheadloop-ml-executor --timeout=180s >/dev/null
for _ in $(seq 1 90); do
  as ops-admin --json worker list | python3 -c 'import json,sys; sys.exit(0 if sum(w["state"]=="healthy" for w in json.load(sys.stdin))>=2 else 1)' && break
  sleep 1
done
as ops-admin worker list | sed 's/^/  /'
step "organization: teams web (weight 1), api (weight 2), ml (weight 1); web limited to 1 concurrent execution; ml pinned to ml-pool"
for t in "web 1" "api 2" "ml 1"; do set -- $t; as ops-admin team create "$1" --weight "$2" >/dev/null 2>&1 || as ops-admin team set-weight "$1" "$2" >/dev/null; done
as ops-admin project assign-team web-app web >/dev/null
as ops-admin project assign-team api-svc api >/dev/null
as ops-admin project assign-team ml-train ml >/dev/null
as ops-admin quota set --team web --slots 1 >/dev/null
as ops-admin pool set ml-pool --teams ml >/dev/null
as ops-admin pool add-worker ml-pool k8s-ml >/dev/null
as ops-admin project set-pool ml-train ml-pool >/dev/null
as ops-admin pool list | sed 's/^/  /'
issue developer wendy web-app
issue developer arno api-svc
issue developer mira ml-train
mk() { # mk DIR PROJECT N
  local ws="$K/ws-$1"
  rm -rf "$ws"; mkdir -p "$ws"
  python3 - "$ws/aheadloop.json" "$2" "$3" "$ALPINE" <<'PY'
import json, sys
p, pid, n, img = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4]
json.dump({"version": 2, "project": {"id": pid}, "defaults": {"image": img, "timeout_seconds": 300, "cpus": 0.5, "memory_mb": 128},
           "checks": [{"name": f"c{i}", "run": ["sh", "-c", f"echo {pid} c{i}; sleep 8"]} for i in range(n)]}, open(p, "w"), indent=1)
PY
  echo "$(date +%s%N)" >"$ws/seed"
  approve_fixture "$ws"
  echo "$ws"
}
WEB=$(mk web web-app 6); API=$(mk api api-svc 6); ML=$(mk ml ml-train 4)
(cd "$WEB" && as wendy session start --agent web-agent >/dev/null)
(cd "$API" && as arno session start --agent api-agent >/dev/null)
(cd "$ML" && as mira session start --agent ml-agent >/dev/null)
step "contention: 16 checks submitted at once (6 web, 6 api, 4 ml)"
: >"$K/timeline.txt"
live_pods() { # live_pods NS: Pods not finished and not being deleted
  kc -n "$1" get pods -o jsonpath='{range .items[*]}{.status.phase} {.metadata.deletionTimestamp}{"\n"}{end}' 2>/dev/null | awk '($1=="Pending"||$1=="Running") && $2==""' | wc -l | tr -d ' '
}
(while true; do
  printf '%s %s %s\n' "$(now_ms)" "$(live_pods "$EXEC_NS")" "$(live_pods aheadloop-exec-ml)" >>"$K/timeline.txt"
  sleep 0.5
done) &
SAMPLER=$!
PIDS+=("$SAMPLER")
(cd "$WEB" && as wendy --json verify --async >"$K/web.json")
(cd "$API" && as arno --json verify --async >"$K/api.json")
(cd "$ML" && as mira --json verify --async >"$K/ml.json")
sleep 3
metrics 'aheadloop_checks_queued|aheadloop_executions_active|aheadloop_kubernetes_workloads\{.*(running|pending|starting)' | sed 's/^/  metrics: /'
kstatus
for f in web api ml; do
  id=$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("request",d)["id"])' "$K/$f.json")
  eval "REQ_$f=$id"
done
done_all() {
  for f in web api ml; do
    local ws who id
    case $f in web) ws=$WEB who=wendy id=$REQ_web ;; api) ws=$API who=arno id=$REQ_api ;; ml) ws=$ML who=mira id=$REQ_ml ;; esac
    (cd "$ws" && as "$who" --json status --request "$id" >"$K/$f.json") || return 1
    python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("state") != "active" else 1)' "$K/$f.json" || return 1
  done
}
for _ in $(seq 1 600); do done_all && break; sleep 1; done
kill $SAMPLER 2>/dev/null || true
python3 - "$K/web.json" "$K/api.json" "$K/ml.json" "$K/timeline.txt" <<'PY'
import json, sys
from datetime import datetime
def ts(s):
    import re
    return datetime.fromisoformat(re.sub(r"(\.\d{6})\d+", r"\1", s.replace("Z", "+00:00"))).timestamp()
reqs = {}
for p in sys.argv[1:4]:
    r = json.load(open(p)); r = r.get("request", r); reqs[r["project_id"] if "project_id" in r else p] = r
spans = []
for name, r in reqs.items():
    for c in r["checks"]:
        if c.get("started_at") and c.get("finished_at"):
            spans.append((name, c.get("worker"), ts(c["started_at"]), ts(c["finished_at"])))
    print(f"  {name}: {r['state']} {r.get('result')} workers={sorted(set(c.get('worker') for c in r['checks']))}")
def peak(filter_):
    ev = []
    for s in spans:
        if filter_(s): ev += [(s[2], 1), (s[3], -1)]
    cur = best = 0
    for _, d in sorted(ev, key=lambda x: (x[0], x[1])):
        cur += d; best = max(best, cur)
    return best
web = [k for k in reqs if "web" in json.dumps(reqs[k]["checks"][0])][:1]
for name in reqs:
    print(f"  peak concurrent executions {name}: {peak(lambda s, n=name: s[0] == n)}")
print(f"  peak concurrent on k8s-exec: {peak(lambda s: s[1] == 'k8s-exec')} (slots 4); on k8s-ml: {peak(lambda s: s[1] == 'k8s-ml')} (slots 2)")
t = [l.split() for l in open(sys.argv[4]) if l.strip()]
print(f"  live execution Pods (Pending or Running, not deleting) sampled every 0.5 s: max {max(int(x[1]) for x in t)} in aheadloop-exec, max {max(int(x[2]) for x in t)} in aheadloop-exec-ml")
json.dump(spans, open(sys.argv[4] + ".spans.json", "w"))
PY
python3 - "$K/web.json" "$K/api.json" "$K/ml.json" <<'PY' || { echo "FAILED: contention assertions" >&2; exit 1; }
import json, sys
from datetime import datetime
def ts(s):
    import re
    return datetime.fromisoformat(re.sub(r"(\.\d{6})\d+", r"\1", s.replace("Z", "+00:00"))).timestamp()
rs = [json.load(open(p)) for p in sys.argv[1:]]
rs = [r.get("request", r) for r in rs]
web, api, ml = rs
assert all(r["result"] == "passed" for r in rs), "all passed"
assert all(c["worker"] == "k8s-ml" for c in ml["checks"]), "ml ran only on the restricted pool"
assert all(c["worker"] == "k8s-exec" for c in web["checks"] + api["checks"]), "web and api never used the restricted pool"
def peak(cs):
    ev = sorted([(ts(c["started_at"]), 1) for c in cs] + [(ts(c["finished_at"]), -1) for c in cs], key=lambda x: (x[0], x[1]))
    cur = best = 0
    for _, d in ev: cur += d; best = max(best, cur)
    return best
assert peak(web["checks"]) <= 1, "web quota (1 slot) held"
assert peak(web["checks"] + api["checks"]) <= 4, "k8s-exec slots held"
print("  ok: all passed; web never exceeded its quota of 1; ml ran only on ml-pool; web/api never on ml-pool; shared executor never above 4 Jobs")
PY
as ops-admin quota show | grep -E "SCOPE|team/" | sed 's/^/  /'
kstatus
step "dynamic Job creation bounds (executor configuration)"
kc -n "$NS" get cm aheadloop-executor -o jsonpath='{.data.worker\.json}' | python3 -c '
import json, sys
c = json.load(sys.stdin); k = c["kubernetes"]
print("  slots=%s cpus=%s memory_mb=%s max_pending=%s create_per_second=%s create_burst=%s" % (c["slots"], c["cpus"], c["memory_mb"], k["max_pending"], k["create_per_second"], k["create_burst"]))'
echo
echo "demo D passed. state: $K"
