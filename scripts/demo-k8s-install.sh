#!/usr/bin/env bash
# Demo A — Helm installation on a real Kubernetes cluster: image,
# chart, persistent single-writer state (ReadWriteOncePod + state lock),
# mTLS developer access, RBAC scope, metrics protection, server restart
# and upgrade with state preserved. Default target: the local kind cluster
# (scripts/k8s-kind-up.sh). AL_FRESH=1 removes an earlier installation first.
source "$(dirname "$0")/k8s-lib.sh"
if [ "${AL_FRESH:-}" = 1 ]; then
  step "fresh start: remove an earlier release, its volumes and the demo CA"
  helmc uninstall aheadloop -n "$NS" >/dev/null 2>&1 || true
  kc delete namespace "$NS" "$EXEC_NS" "$BUILD_NS" --ignore-not-found --wait=true >/dev/null
  rm -rf "$K"; mkdir -p "$K"
fi
step "cluster"
kc get nodes -o custom-columns=NAME:.metadata.name,VERSION:.status.nodeInfo.kubeletVersion,RUNTIME:.status.nodeInfo.containerRuntimeVersion,ARCH:.status.nodeInfo.architecture
kc get storageclass
step "image (multi-stage, scratch runtime, non-root; loaded into the nodes, never pushed)"
k8s_image
docker image inspect "$IMAGE_REPO:$IMAGE_TAG" --format '  user={{.Config.User}} entrypoint={{.Config.Entrypoint}} size={{.Size}} version={{index .Config.Labels "org.opencontainers.image.version"}}'
step "helm lint and install"
helm lint "$ROOT/deploy/helm/aheadloop" -f "$K/values.yaml" --set image.digest="$(cat "$K/digest")" 2>/dev/null | tail -1 || true
t0=$(now_ms)
k8s_install
echo "  installed and ready in $(($(now_ms) - t0)) ms"
kc -n "$NS" get pods,pvc,svc -o wide | sed 's/^/  /'
echo "  PVC access mode: $(kc -n "$NS" get pvc state-aheadloop-server-0 -o jsonpath='{.spec.accessModes[0]}')"
echo "  server probes: $(kc -n "$NS" get pod aheadloop-server-0 -o jsonpath='{range .spec.containers[0]}startup={.startupProbe.httpGet.path} ready={.readinessProbe.httpGet.path} live={.livenessProbe.httpGet.path}{end}')"
echo "  namespaces: $(kc get ns "$EXEC_NS" -o jsonpath='{.metadata.name}={.metadata.labels.pod-security\.kubernetes\.io/enforce}') $(kc get ns "$BUILD_NS" -o jsonpath='{.metadata.name}={.metadata.labels.pod-security\.kubernetes\.io/enforce}')"
step "RBAC: what the executor's service account may do"
SA="system:serviceaccount:$NS:aheadloop-executor"
for q in "create jobs -n $EXEC_NS" "delete jobs -n $EXEC_NS" "create secrets -n $EXEC_NS" "get secrets -n $EXEC_NS" "list secrets -n $EXEC_NS" \
  "create pods -n $EXEC_NS" "create jobs -n default" "get secrets -n $NS" "list nodes" "create clusterrolebindings"; do
  printf '  %-36s %s\n' "$q" "$(kc auth can-i $q --as "$SA" 2>/dev/null || true)"
done
printf '  %-36s %s\n' "server SA: list pods -n $NS" "$(kc auth can-i list pods -n "$NS" --as "system:serviceaccount:$NS:aheadloop-server" 2>/dev/null || true)"
step "secure connectivity (port-forward; the Service is ClusterIP only)"
k8s_connect
issue developer alice demo-a
echo "  alice: $(as alice remote status | grep identity)"
code=$(curl -sk -o /dev/null -w '%{http_code}' "https://127.0.0.1:$PORT/v1/whoami" || true)
echo "  without a client certificate: HTTP $code (TLS handshake refused when 000)"
step "metrics are protected"
pod=aheadloop-server-0
(kc -n "$NS" port-forward "$pod" 19090:9090 >/dev/null 2>&1 &
  echo $! >"$K/mpf.pid")
sleep 1.5
echo "  /healthz without auth: HTTP $(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:19090/healthz)"
echo "  /metrics without token: HTTP $(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:19090/metrics)"
echo "  /metrics wrong token:   HTTP $(curl -s -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer wrong-token-wrong-token' http://127.0.0.1:19090/metrics)"
echo "  /metrics with token:    HTTP $(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $(cat "$K/metrics-token")" http://127.0.0.1:19090/metrics)"
kill "$(cat "$K/mpf.pid")" 2>/dev/null || true
step "persistent state: a verification, then a server restart"
WS="$K/ws-demo-a"
rm -rf "$WS"; mkdir -p "$WS"
cat >"$WS/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "demo-a"}, "defaults": {"image": "$ALPINE", "timeout_seconds": 120, "cpus": 0.5, "memory_mb": 256},
 "checks": [{"name": "hello", "run": ["sh", "-c", "cat /workspace/README && echo verified on kubernetes"], "reuse": "result"}]}
JSON
echo "demo A $(date +%s%N)" >"$WS/README"
approve_fixture "$WS"
(cd "$WS" && as alice session start --agent demo-a >/dev/null)
ms=$(rverify alice "$WS")
rsummary
expect "the check ran as a Kubernetes Job and passed" 'r["result"] == "passed" and c["hello"]["worker"] == "k8s-exec"'
REQ=$(cat "$K/last.id")
before=$(as ops-admin --json audit --limit 1000 | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["records"]))')
uid=$(kc -n "$NS" get pod aheadloop-server-0 -o jsonpath='{.metadata.uid}')
t0=$(now_ms)
kc -n "$NS" delete pod aheadloop-server-0 --wait=true >/dev/null
kc -n "$NS" wait --for=condition=Ready pod/aheadloop-server-0 --timeout=180s >/dev/null
echo "  server Pod replaced ($uid -> $(kc -n "$NS" get pod aheadloop-server-0 -o jsonpath='{.metadata.uid}')), ready again after $(($(now_ms) - t0)) ms"
wait_server
(cd "$WS" && as alice --json status --request "$REQ" >"$K/last.json")
expect "the request survived the restart" 'r["result"] == "passed"'
(cd "$WS" && as alice gate >"$K/gate.txt" 2>&1) || true
grep -E "gate|passed|hello" "$K/gate.txt" | head -3 | sed 's/^/  /'
after=$(as ops-admin --json audit --limit 1000 | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["records"]))')
echo "  audit records before/after restart: $before/$after; chain: $(as ops-admin audit --verify 2>&1 | tail -1)"
wait_executor
ms=$(rverify alice "$WS")
expect "the same content is reused after the restart (stored result, no new Job)" 'c["hello"]["disposition"] == "reused"'
step "single writer: a second Pod cannot mount the server's volume (ReadWriteOncePod)"
kc -n "$NS" delete pod al-writer-probe --ignore-not-found >/dev/null
cat <<YAML | kc -n "$NS" apply -f - >/dev/null
apiVersion: v1
kind: Pod
metadata: {name: al-writer-probe, labels: {app: al-writer-probe}}
spec:
  automountServiceAccountToken: false
  securityContext: {runAsNonRoot: true, runAsUser: 65532, seccompProfile: {type: RuntimeDefault}}
  containers:
  - name: probe
    image: $IMAGE_REPO:$IMAGE_TAG@$(cat "$K/digest")
    args: ["--help"]
    securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}, readOnlyRootFilesystem: true}
    volumeMounts: [{name: state, mountPath: /state}]
  volumes: [{name: state, persistentVolumeClaim: {claimName: state-aheadloop-server-0}}]
YAML
sleep 8
echo "  probe Pod: $(kc -n "$NS" get pod al-writer-probe -o jsonpath='{.status.phase} {.status.conditions[?(@.type=="PodScheduled")].message}')"
kc -n "$NS" delete pod al-writer-probe --wait=false >/dev/null
step "upgrade (a configuration change rolls the server; state is kept)"
t0=$(now_ms)
k8s_install --set server.config.maxSessions=96
echo "  upgraded in $(($(now_ms) - t0)) ms: revision $(helmc -n "$NS" status aheadloop -o json | python3 -c 'import json,sys; print(json.load(sys.stdin)["version"])')"
wait_server
(cd "$WS" && as alice --json status --request "$REQ" >"$K/last.json")
expect "the request is still there after the upgrade" 'r["result"] == "passed"'
echo
echo "demo A passed. state: $K"
