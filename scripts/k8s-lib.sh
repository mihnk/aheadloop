#!/usr/bin/env bash
# Shared helpers of the Kubernetes demonstrations. They install the
# Helm chart (deploy/helm/aheadloop) into an existing cluster — by default
# the local kind cluster "aheadloop-dev" (create it with
# scripts/k8s-kind-up.sh) — and talk to the server through kubectl
# port-forward with mTLS credentials issued by a local, throwaway CA.
#
# Nothing here touches ~/.aheadloop, global agent configuration or this
# repository's policy. Policy approvals approve the synthetic projects of
# this throwaway server with its administrator credential (fixtures).
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
source "$ROOT/scripts/assets-guard.sh"
BIN="${AL_BIN:-$ROOT/bin/aheadloop}"
KIND_CLUSTER="${AL_KIND_CLUSTER:-aheadloop-dev}"
KCTX="${AL_KUBE_CONTEXT:-kind-$KIND_CLUSTER}"
NS="${AL_NAMESPACE:-aheadloop}"
EXEC_NS="${AL_EXEC_NAMESPACE:-aheadloop-exec}"
BUILD_NS="${AL_BUILD_NAMESPACE:-aheadloop-build}"
# One state directory per cluster: the CA (offline: never in the cluster),
# credential bundles and the release values. Reused across demos.
K="${AL_K8S_STATE:-/tmp/al-k8s-$KIND_CLUSTER}"
IMAGE_REPO="${AL_IMAGE_REPO:-aheadloop}"
IMAGE_TAG="${AL_IMAGE_TAG:-dev}"
BUILDKIT_IMAGE="${AL_BUILDKIT_IMAGE:-moby/buildkit:rootless@sha256:7d02292556e66feea6d2d89b7ec143503b57e4f59a4efc6b7ece8547e4d3e5be}"
BUILDKIT_VERSION="${AL_BUILDKIT_VERSION:-v0.35.1}"
ALPINE="alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"
PORT="${AL_PORT:-18443}"
PIDS=()
mkdir -p "$K"

kc() { kubectl --context "$KCTX" "$@"; }
helmc() { helm --kube-context "$KCTX" "$@"; }
now_ms() { python3 -c 'import time; print(int(time.time()*1000))'; }
step() { echo; echo "== $*"; }

cleanup_bg() {
  rm -f "$K/connect.on"
  for p in "${PIDS[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null || true; done
  pkill -f "port-forward svc/aheadloop $PORT:8443" 2>/dev/null || true
  pkill -f "port-forward .* 19090:9090" 2>/dev/null || true
}
trap cleanup_bg EXIT

[ -x "$BIN" ] || { echo "build first: make build" >&2; exit 2; }
kc version >/dev/null 2>&1 || { echo "cluster context $KCTX is not reachable (scripts/k8s-kind-up.sh creates the local kind cluster)" >&2; exit 2; }

# k8s_image: builds the Aheadloop image (or uses AL_IMAGE, for example a
# release candidate loaded by scripts/release-image.sh --load) and makes it
# available to the kind nodes under its digest reference (nothing is pushed
# to any registry). A local build records no commit.
k8s_image() {
  if [ -n "${AL_IMAGE:-}" ]; then
    docker tag "$AL_IMAGE" "$IMAGE_REPO:$IMAGE_TAG"
  else
    (cd "$ROOT" && docker buildx build -q --load -t "$IMAGE_REPO:$IMAGE_TAG" --build-arg VERSION="${AL_VERSION:-0.1.0-dev}" . >/dev/null)
  fi
  DIGEST=$(docker image inspect "$IMAGE_REPO:$IMAGE_TAG" --format '{{.Id}}')
  if kind get clusters 2>/dev/null | grep -qx "$KIND_CLUSTER"; then
    kind load docker-image "$IMAGE_REPO:$IMAGE_TAG" --name "$KIND_CLUSTER" >/dev/null 2>&1
    for n in $(kind get nodes --name "$KIND_CLUSTER"); do
      # kind loads by tag; record the digest reference too (what the Pods name).
      docker exec "$n" ctr -n k8s.io images tag --force "docker.io/library/$IMAGE_REPO:$IMAGE_TAG" "docker.io/library/$IMAGE_REPO@$DIGEST" >/dev/null
    done
  fi
  echo "$DIGEST" >"$K/digest"
  echo "image $IMAGE_REPO:$IMAGE_TAG@$DIGEST"
}

# k8s_pki: a throwaway CA and the server certificate (names of the Service
# and 127.0.0.1 for port-forward), the executor's worker credential and an
# administrator credential. The CA key stays in $K/ca.
k8s_pki() {
  [ -f "$K/ca/pki/ca.pem" ] && return 0
  AHEADLOOP_HOME="$K/home" "$BIN" server init --dir "$K/ca" --listen "127.0.0.1:$PORT" \
    --hosts "aheadloop.$NS.svc,aheadloop.$NS.svc.cluster.local,localhost,127.0.0.1" >/dev/null
  issue_local worker k8s-exec
  issue_local admin ops-admin
}

issue_local() { # issue_local ROLE NAME [PROJECTS] [extra flags]
  local extra=()
  [ -n "${3:-}" ] && extra=(--project "$3")
  [ -n "${4:-}" ] && extra+=("$4")
  rm -rf "$K/$2"
  AHEADLOOP_HOME="$K/home" "$BIN" server credential issue --config "$K/ca/server.json" --role "$1" --name "$2" \
    --server "https://127.0.0.1:$PORT" ${extra[@]+"${extra[@]}"} --out "$K/$2" >/dev/null
}

# push_registry: the server reads its credential registry from the PKI
# Secret; kubelet refreshes the mounted files (typically within a minute).
push_registry() {
  kc -n "$NS" create secret generic aheadloop-pki --from-file="$K/ca/pki/ca.pem" --from-file="$K/ca/pki/server.pem" \
    --from-file="$K/ca/pki/server-key.pem" --from-file="$K/ca/pki/access.json" --dry-run=client -o yaml | kc apply -f - >/dev/null 2>&1
}

# issue ROLE NAME [PROJECTS] [flag]: a credential the server accepts.
issue() {
  issue_local "$@"
  push_registry
  for _ in $(seq 1 120); do
    as "$2" remote status >/dev/null 2>&1 && return 0
    sleep 1
  done
  echo "credential $2 was not accepted by the server" >&2
  return 1
}

# k8s_secrets: the Secrets the chart references (created by the operator).
k8s_secrets() {
  kc create namespace "$NS" --dry-run=client -o yaml | kc apply -f - >/dev/null
  push_registry
  kc -n "$NS" create secret generic aheadloop-exec-credential --from-file="$K/k8s-exec/ca.pem" --from-file="$K/k8s-exec/cert.pem" \
    --from-file="$K/k8s-exec/key.pem" --dry-run=client -o yaml | kc apply -f - >/dev/null
  [ -f "$K/metrics-token" ] || head -c 32 /dev/urandom | xxd -p -c 64 >"$K/metrics-token"
  kc -n "$NS" create secret generic aheadloop-metrics --from-file=token="$K/metrics-token" --dry-run=client -o yaml | kc apply -f - >/dev/null
}

k8s_values() {
  local arch
  arch=$(kc get nodes -o jsonpath='{.items[0].status.nodeInfo.architecture}')
  cat >"$K/values.yaml" <<EOF
image:
  repository: $IMAGE_REPO
  tag: $IMAGE_TAG
server:
  pkiSecret: aheadloop-pki
  persistence: {size: 2Gi}
  config: {leaseSeconds: 10, heartbeatSeconds: 2}
metrics:
  enabled: true
  tokenSecret: aheadloop-metrics
executor:
  credentialSecret: aheadloop-exec-credential
  platform: linux/$arch
  cluster: $KIND_CLUSTER
  slots: ${AL_EXEC_SLOTS:-4}
  cpus: ${AL_EXEC_CPUS:-4}
  memoryMB: ${AL_EXEC_MEMORY_MB:-6144}
  maxPending: ${AL_EXEC_MAX_PENDING:-4}
  unschedulableTimeoutSeconds: ${AL_UNSCHEDULABLE_SECONDS:-60}
  imagePullTimeoutSeconds: ${AL_IMAGE_PULL_SECONDS:-60}
  execution:
    # kind's nodes run the same node image, kernel and containerd
    equivalentNodes: true
  buildkit:
    enabled: true
    image: $BUILDKIT_IMAGE
    version: $BUILDKIT_VERSION
    cacheSizeMB: 2048
    outputMB: 1024
EOF
}

# k8s_install: install or upgrade the release and wait for it.
k8s_install() {
  k8s_pki
  k8s_secrets
  k8s_values
  helmc upgrade --install aheadloop "$ROOT/deploy/helm/aheadloop" -n "$NS" -f "$K/values.yaml" --set image.digest="$(cat "$K/digest")" "$@" >/dev/null
  kc -n "$NS" rollout status sts/aheadloop-server --timeout=180s >/dev/null
  kc -n "$NS" rollout status deploy/aheadloop-executor --timeout=180s >/dev/null
}

# k8s_connect: a port-forward that survives server Pod restarts.
k8s_connect() {
  pkill -f "port-forward svc/aheadloop $PORT:8443" 2>/dev/null || true
  touch "$K/connect.on"
  (while [ -f "$K/connect.on" ]; do kc -n "$NS" port-forward svc/aheadloop "$PORT:8443" >>"$K/port-forward.log" 2>&1 || true; sleep 1; done) &
  PIDS+=("$!")
  wait_server
  as ops-admin remote status | sed 's/^/  /'
  wait_executor
}

# wait_server: the server answers through the port-forward (twice in a
# row: a port-forward to a replaced Pod can accept one connection).
wait_server() {
  local ok=0
  for _ in $(seq 1 180); do
    if as ops-admin remote status >/dev/null 2>&1; then ok=$((ok + 1)); [ $ok -ge 2 ] && return 0; else ok=0; fi
    sleep 1
  done
  echo "the server is not reachable" >&2
  return 1
}

wait_executor() {
  for _ in $(seq 1 120); do
    as ops-admin --json worker list 2>/dev/null | python3 -c 'import json,sys; sys.exit(0 if any(w["state"]=="healthy" for w in json.load(sys.stdin)) else 1)' && return 0
    sleep 1
  done
  echo "the executor did not become healthy" >&2
  return 1
}

as() { local who=$1; shift; AHEADLOOP_HOME="$K/$who" "$BIN" "$@"; }

approve_fixture() { # approve_fixture WS (administrator; synthetic demo project)
  (cd "$1" && as ops-admin policy approve --yes --allow-weakening --note "demo fixture (throwaway cluster)" >/dev/null)
}

# rverify WHO WS [flags]: submit, wait until the request ended; JSON in $K/last.json; prints wall ms
rverify() {
  local who=$1 ws=$2 t0 id
  shift 2
  t0=$(now_ms)
  (cd "$ws" && as "$who" --json verify --async "$@" >"$K/last.json")
  id=$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("request",d)["id"])' "$K/last.json")
  echo "$id" >"$K/last.id"
  for _ in $(seq 1 2400); do
    (cd "$ws" && as "$who" --json status --request "$id" >"$K/last.json") || true
    python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("state") != "active" else 1)' "$K/last.json" && break
    sleep 0.5
  done
  echo $(($(now_ms) - t0))
}

rsummary() {
  python3 - "${1:-$K/last.json}" <<'PY'
import json, sys
r = json.load(open(sys.argv[1])); r = r.get("request", r)
print(f"  request {r['id']}  {r['state']}  result={r.get('result','-')}  snapshot {r['snapshot'][:12]}")
for c in r["checks"]:
    outs = ",".join(f"{o['name']}={o['digest'].replace('sha256:','')[:12]}" for o in c.get("outputs") or [])
    cons = ",".join(f"{u['producer']}.{u['output']}={u['digest'].replace('sha256:','')[:12]}" for u in c.get("consumes") or [])
    print(f"    {c['check']:<12} {c['status']:<11} {c.get('disposition','-'):<9} worker={c.get('worker','-')}"
          + (f" gen {c['generation']}" if c.get("generation") else "")
          + (f"  outputs {outs}" if outs else "") + (f"  consumes {cons}" if cons else "") + (f"  ({c['reason'][:110]})" if c.get("reason") else ""))
PY
}

# expect DESCRIPTION PYTHON-EXPR over the last request (r) and its checks (c)
expect() {
  python3 - "$K/last.json" "$2" <<'PY' || { echo "FAILED: $1" >&2; exit 1; }
import json, sys
r = json.load(open(sys.argv[1])); r = r.get("request", r)
c = {x["check"]: x for x in r["checks"]}
sys.exit(0 if eval(sys.argv[2]) else 1)
PY
  echo "  ok: $1"
}

# kstatus: the executor's Kubernetes status as the server reports it.
kstatus() {
  as ops-admin --json worker list >"$K/workers.json"
  python3 - "$K/workers.json" <<'PY'
import json, sys
for w in json.load(open(sys.argv[1])):
    k = w["capabilities"].get("kubernetes")
    if not k:
        continue
    print(f"  {w['id']}: {k['cluster']} {k['api_version']} ns={k['namespace']} states={k['states']} slots={w['capabilities']['slots']}/{k['max_jobs']}"
          f" withheld={k.get('withheld', 0)} created={k['created']} deleted={k['deleted']} api_requests={k.get('api_requests', 0)} api_errors={k['api_errors']}")
    lat = " ".join(f"{n}={v['p50_ms']:.0f}/{v['p95_ms']:.0f}ms(n={v['n']})" for n, v in sorted((k.get("latency") or {}).items()))
    if lat:
        print(f"    latency p50/p95: {lat}")
PY
}

# metrics: the server's Prometheus metrics (bearer token), filtered.
metrics() {
  local pod
  pod=$(kc -n "$NS" get pod -l app.kubernetes.io/component=server -o jsonpath='{.items[0].metadata.name}')
  (kc -n "$NS" port-forward "$pod" 19090:9090 >/dev/null 2>&1 &
    echo $! >"$K/mpf.pid")
  sleep 1.5
  curl -sf -H "Authorization: Bearer $(cat "$K/metrics-token")" http://127.0.0.1:19090/metrics | grep -E "${1:-^aheadloop_}" | grep -v '^#' || true
  kill "$(cat "$K/mpf.pid")" 2>/dev/null || true
}
