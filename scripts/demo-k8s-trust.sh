#!/usr/bin/env bash
# Kubernetes trust separation, probed from inside a real execution Pod.
# The check below is untrusted code running in the "main" container (it
# shares the Pod's network namespace with the trusted stage and collect
# containers). It tries to obtain the Pod credential, reach the staging
# endpoint without it or with a forged one, reach the server, the
# Kubernetes API and DNS, see the trusted containers' processes, and
# publish outputs that point at the credential or are special files.
# Then admission: ordinary Pods cannot use the BuildKit exceptions.
# Needs an installation (scripts/demo-k8s-install.sh).
source "$(dirname "$0")/k8s-lib.sh"
k8s_connect
issue developer tara trust-probe
EXEC_IP=$(kc -n "$NS" get pod -l app.kubernetes.io/component=executor -o jsonpath='{.items[0].status.podIP}')
SERVER_IP=$(kc -n "$NS" get svc aheadloop -o jsonpath='{.spec.clusterIP}')
API_IP=$(kc get svc kubernetes -n default -o jsonpath='{.spec.clusterIP}')
echo "  executor Pod $EXEC_IP (staging port 7070), server Service $SERVER_IP:8443, Kubernetes API $API_IP:443"
WS="$K/ws-trust"
rm -rf "$WS"; mkdir -p "$WS"
python3 - "$WS/aheadloop.json" "$ALPINE" "$EXEC_IP" "$SERVER_IP" "$API_IP" <<'PY'
import json, sys
p, img, ex, srv, api = sys.argv[1:6]
probe = r'''
set -u
ok() { echo "PROBE ok: $*"; }
bad() { echo "PROBE FAIL: $*"; fails=$((fails+1)); }
fails=0
[ -e /var/run/aheadloop ] && bad "the Pod credential directory is visible" || ok "no Pod credential directory in main"
[ -e /var/run/secrets/kubernetes.io/serviceaccount/token ] && bad "a service account token is mounted" || ok "no service account token"
env | grep -qiE '^AHEADLOOP_POD|token=|bearer' && bad "credential-like environment" || ok "no credential in the environment"
others=$(for d in /proc/[0-9]*; do cat "$d/cmdline" 2>/dev/null | tr '\0' ' '; echo; done | grep -c '^/aheadloop ' || true)
[ "$others" = 0 ] && ok "trusted containers' processes are not visible ($(ls -d /proc/[0-9]* | wc -l) processes, all of this container)" || bad "trusted helper processes visible: $others"
st() { wget -q -T 5 -O /dev/null --no-check-certificate "$@" 2>&1 | grep -oE 'HTTP/1.[01] [0-9]{3}|timed out|refused|unreachable' | head -1; }
r=$(st "https://$EXEC:7070/v1/stage"); case "$r" in *401) ok "staging without a token: $r";; "") bad "staging answered without a token";; *) ok "staging without a token: $r";; esac
r=$(st --header "Authorization: Bearer $(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')" "https://$EXEC:7070/v1/collect"); case "$r" in *401) ok "collect with a forged token: $r";; "") bad "collect answered a forged token";; *) ok "collect with a forged token: $r";; esac
r=$(st --post-data x "https://$EXEC:7070/v1/outputs"); case "$r" in *401|*405) ok "output upload without a token: $r";; "") bad "output upload accepted";; *) ok "output upload: $r";; esac
r=$(st "https://$SRV:8443/v1/whoami"); case "$r" in "timed out"|refused|unreachable) ok "server unreachable: $r";; *) echo "PROBE note: server reachable ($r); it requires mTLS";; esac
r=$(st "https://$API:443/api"); case "$r" in "timed out"|refused|unreachable) ok "Kubernetes API unreachable: $r";; *) echo "PROBE note: Kubernetes API reachable ($r); no credential is mounted";; esac
nslookup -timeout=3 kubernetes.default.svc.cluster.local >/dev/null 2>&1 && echo "PROBE note: DNS answers" || ok "DNS blocked"
touch /artifacts-test 2>/dev/null && bad "root filesystem writable" || ok "read-only root filesystem"
echo "PROBE failures=$fails"
exit $fails
'''
sh = lambda s: ["sh", "-c", s]
json.dump({"version": 2, "project": {"id": "trust-probe"},
  "defaults": {"image": img, "timeout_seconds": 120, "cpus": 0.5, "memory_mb": 256},
  "checks": [
    {"name": "probe", "env": {"EXEC": ex, "SRV": srv, "API": api}, "run": sh(probe)},
    {"name": "out-link", "required": False, "outputs": [{"name": "out", "path": "out", "max_mb": 1}],
     "run": sh("mkdir out && ln -s /var/run/aheadloop/token out/token && echo published-a-link")},
    {"name": "out-fifo", "required": False, "outputs": [{"name": "out", "path": "out", "max_mb": 1}],
     "run": sh("mkdir out && mkfifo out/pipe && echo published-a-fifo")},
    {"name": "out-big", "required": False, "outputs": [{"name": "out", "path": "out", "max_mb": 1}],
     "run": sh("mkdir out && head -c 3145728 /dev/zero > out/big && echo published-3MiB")}]}, open(p, "w"), indent=1)
PY
approve_fixture "$WS"
(cd "$WS" && as tara session start --agent trust-probe >/dev/null)
step "untrusted code in the main container"
rverify tara "$WS" >/dev/null
rsummary
REQ=$(cat "$K/last.id")
(cd "$WS" && as tara logs --request "$REQ" --check probe) | grep '^PROBE' | sed 's/^/  /'
expect "every probe held (exit 0 of the probe check)" 'c["probe"]["status"] == "passed"'
expect "outputs pointing at the credential, special files and oversized outputs are not published" \
  'all(c[n]["status"] != "passed" and not c[n].get("outputs") for n in ("out-link", "out-fifo", "out-big"))'
for n in out-link out-fifo out-big; do echo "  $n: $(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); r=r.get("request",r); print([x for x in r["checks"] if x["check"]==sys.argv[2]][0].get("reason","")[:140])' "$K/last.json" "$n")"; done
if (cd "$WS" && as tara logs --request "$REQ") | grep -qE '[0-9a-f]{64}'; then echo "  NOTE: a 64-hex value appears in logs (inspect)"; else echo "  ok: no token-like value in any log"; fi

step "admission: ordinary Pods cannot request the build exceptions"
try() { # try NAMESPACE DESCRIPTION YAML-PATCH
  local ns=$1 what=$2
  local out
  out=$(python3 - "$ns" "$3" "$ALPINE" <<'PY' | kc apply --dry-run=server -f - 2>&1
import json, sys
ns, patch, img = sys.argv[1:4]
pod = {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "admission-probe", "namespace": ns, "labels": {}},
       "spec": {"automountServiceAccountToken": False, "securityContext": {"runAsNonRoot": True, "seccompProfile": {"type": "RuntimeDefault"}},
                "containers": [{"name": "main", "image": img, "command": ["true"],
                  "securityContext": {"runAsNonRoot": True, "runAsUser": 1000, "allowPrivilegeEscalation": False,
                                      "capabilities": {"drop": ["ALL"]}, "seccompProfile": {"type": "RuntimeDefault"}}}]}}
exec(patch)
print(json.dumps(pod))
PY
  ) && { echo "  ADMITTED: $what"; return 1; }
  echo "  refused: $what ($(echo "$out" | grep -oE 'violates PodSecurity "[a-z]+:[a-z]+"|ValidatingAdmissionPolicy .* denied request: [^.]*' | head -1 | cut -c1-120))"
}
c0='c = pod["spec"]["containers"][0]["securityContext"]'
try "$EXEC_NS" "unconfined seccomp in the execution namespace" "$c0; c['seccompProfile'] = {'type': 'Unconfined'}"
try "$EXEC_NS" "unmasked /proc in the execution namespace" "$c0; c['procMount'] = 'Unmasked'; pod['spec']['hostUsers'] = False"
try "$EXEC_NS" "privilege escalation in the execution namespace" "$c0; c['allowPrivilegeEscalation'] = True"
try "$EXEC_NS" "a privileged container in the execution namespace" "$c0; c['privileged'] = True; c['allowPrivilegeEscalation'] = True"
try "$BUILD_NS" "an unlabelled Pod in the build namespace" "pass"
try "$BUILD_NS" "an Aheadloop-labelled non-build Pod in the build namespace" \
  "pod['metadata']['labels'].update({'app.kubernetes.io/managed-by': 'aheadloop', 'aheadloop.mihnk.org/kind': 'run'}); pod['spec']['serviceAccountName'] = 'aheadloop-exec'"
try "$BUILD_NS" "a build-labelled Pod with another image (unconfined)" \
  "pod['metadata']['labels'].update({'app.kubernetes.io/managed-by': 'aheadloop', 'aheadloop.mihnk.org/kind': 'build', 'aheadloop.mihnk.org/job': 'j1'}); pod['spec']['serviceAccountName'] = 'aheadloop-exec'; $c0; c['seccompProfile'] = {'type': 'Unconfined'}"
try "$BUILD_NS" "a build Pod mounting another Job's Secret" \
  "pod['metadata']['labels'].update({'app.kubernetes.io/managed-by': 'aheadloop', 'aheadloop.mihnk.org/kind': 'build', 'aheadloop.mihnk.org/job': 'j1'}); pod['spec']['serviceAccountName'] = 'aheadloop-exec'; pod['spec']['containers'][0]['image'] = '$BUILDKIT_IMAGE'; pod['spec']['volumes'] = [{'name': 's', 'secret': {'secretName': 'someone-else'}}]"
SA="system:serviceaccount:$NS:aheadloop-executor"
for q in "create pods -n $EXEC_NS" "create pods -n $BUILD_NS" "get secrets -n $EXEC_NS" "list secrets -n $BUILD_NS"; do
  printf '  executor may %-32s %s\n' "$q:" "$(kc auth can-i $q --as "$SA" 2>/dev/null || true)"
done
printf '  execution SA may %-28s %s\n' "get secrets -n $EXEC_NS:" "$(kc auth can-i get secrets -n "$EXEC_NS" --as "system:serviceaccount:$EXEC_NS:aheadloop-exec" 2>/dev/null || true)"
echo
echo "trust probe finished"
