#!/usr/bin/env bash
# Multi-host helpers: the central server and the developer client run
# on this Mac; each worker runs inside its own Linux VM (Colima, Apple
# Virtualization) with its own kernel, filesystem (no shared mounts:
# colima start --mount none) and Docker engine, connecting to the server
# over the VM network (host.lima.internal → the Mac's loopback; the server
# listens on 127.0.0.1 only and is not exposed to the LAN).
#
# Prerequisites (see docs/distributed-deployment.md):
#   brew install colima
#   colima start -p al-w1 --cpu 2 --memory 2 --disk 12 --mount none --vm-type vz --runtime docker
#   colima start -p al-w2 --cpu 2 --memory 2 --disk 12 --mount none --vm-type vz --runtime docker
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
BIN="${AL_BIN:-$ROOT/bin/aheadloop}"
export LIMA_HOME="${LIMA_HOME:-$HOME/.colima/_lima}"
ALPINE="alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"
[ -x "$BIN" ] || { echo "build first: make build-ui" >&2; exit 2; }
command -v limactl >/dev/null || { echo "limactl (colima) not found" >&2; exit 2; }

PIDS=()
VMS=()

vm() { limactl shell "colima-$1" "${@:2}"; }

mh_setup() { # mh_setup NAME [LEASE]
  T=$(mktemp -d "/tmp/al-mh-$1.XXXXXX")
  PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
  "$BIN" server init --dir "$T/server" --listen "127.0.0.1:$PORT" --hosts "127.0.0.1,localhost,host.lima.internal" >/dev/null
  python3 - "$T/server/server.json" "${2:-6}" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p))
c.update({"lease_seconds": int(sys.argv[2]), "heartbeat_seconds": 2, "ack_seconds": 10})
json.dump(c, open(p, "w"), indent=2)
PY
  trap mh_cleanup EXIT
  mh_install
  "$BIN" server start --config "$T/server/server.json" >"$T/server.log" 2>&1 &
  SERVER_PID=$!
  PIDS+=("$SERVER_PID")
  for _ in $(seq 1 100); do (exec 3<>"/dev/tcp/127.0.0.1/$PORT") 2>/dev/null && break; sleep 0.1; done
  "$BIN" server credential issue --config "$T/server/server.json" --role admin --name admin --out "$T/admin" >/dev/null
  echo "server: https://127.0.0.1:$PORT on this Mac (state $T/server/state); workers reach it as https://host.lima.internal:$PORT"
}

# mh_install: build the Linux worker binary from this tree and install it in
# both VMs (the demos always test the current code).
mh_install() {
  local v arch
  for v in al-w1 al-w2; do
    case "$(vm "$v" uname -m)" in aarch64) arch=arm64 ;; x86_64) arch=amd64 ;; *) echo "unsupported VM arch" >&2; exit 2 ;; esac
    [ -f "$T/aheadloop-linux-$arch" ] || (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -o "$T/aheadloop-linux-$arch" ./cmd/aheadloop)
    vm "$v" mkdir -p al
    limactl copy --backend=scp "$T/aheadloop-linux-$arch" "colima-${v}:al/aheadloop.new" >/dev/null
    vm "$v" sh -c 'chmod +x al/aheadloop.new && mv al/aheadloop.new al/aheadloop'
  done
}

mh_cleanup() {
  for v in ${VMS[@]+"${VMS[@]}"}; do
    vm "$v" sh -c 'pkill -f "[a]l/aheadloop worker" 2>/dev/null; sudo iptables -D OUTPUT -p tcp -d 192.168.5.2 --dport '"$PORT"' -j DROP 2>/dev/null; docker image ls --format "{{.Repository}}:{{.Tag}}" | grep "^aheadloop.local/" | xargs -r docker image rm >/dev/null 2>&1; true' || true
  done
  for p in ${PIDS[@]+"${PIDS[@]}"}; do kill "$p" 2>/dev/null || true; done
  for p in ${PIDS[@]+"${PIDS[@]}"}; do wait "$p" 2>/dev/null || true; done
}

as() { local who=$1; shift; AHEADLOOP_HOME="$T/$who" "$BIN" "$@"; }

issue() { # issue ROLE NAME [PROJECTS]
  local extra=()
  [ -n "${3:-}" ] && extra=(--project "$3")
  local url="https://127.0.0.1:$PORT" # clients on this Mac
  [ "$1" = worker ] && url="https://host.lima.internal:$PORT" # workers inside the VMs
  "$BIN" server credential issue --config "$T/server/server.json" --role "$1" --name "$2" ${extra[@]+"${extra[@]}"} --out "$T/$2" \
    --server "$url" >/dev/null
}

# mh_worker NAME VM [JSON overrides]: a worker inside VM, state on the VM's own disk.
mh_worker() {
  local name=$1 v=$2 ov="${3:-}"
  [ -n "$ov" ] || ov='{}'
  [ -f "$T/$name/cert.pem" ] || issue worker "$name"
  [ -f "$T/$name/worker.base.json" ] || cp "$T/$name/worker.json" "$T/$name/worker.base.json"
  python3 - "$T/$name/worker.base.json" "$T/$name/worker.json" "$ov" <<'PY'
import json, sys
c = json.load(open(sys.argv[1])) # overrides apply to the issued bundle, never accumulate
c.update({"home": "state"}); c.update(json.loads(sys.argv[3])); json.dump(c, open(sys.argv[2], "w"), indent=2)
PY
  vm "$v" sh -c "pkill -f '[a]l/aheadloop worker start --config al/$name/' 2>/dev/null; chmod -R u+w al/$name 2>/dev/null; rm -rf al/$name && mkdir -p al/$name"
  for f in ca.pem cert.pem key.pem worker.json; do limactl copy --backend=scp "$T/$name/$f" "colima-${v}:al/${name}/$f" >/dev/null; done
  vm "$v" sh -c "chmod 600 al/$name/key.pem; nohup al/aheadloop worker start --config al/$name/worker.json > al/$name.log 2>&1 &"
  VMS+=("$v")
  eval "VM_$name=$v"
  for _ in $(seq 1 150); do
    as admin --json worker list 2>/dev/null | python3 -c 'import json,sys; ws=json.load(sys.stdin); sys.exit(0 if any(w["id"]==sys.argv[1] and w["state"]=="healthy" for w in ws) else 1)' "$name" && break
    sleep 0.2
  done
  echo "worker $name: in VM $v ($(vm "$v" uname -m), $(vm "$v" docker version --format 'docker {{.Server.Version}}')), state on the VM's disk"
}

mh_worker_signal() { # mh_worker_signal NAME SIGNAL
  local v
  eval "v=\$VM_$1"
  vm "$v" sh -c "pkill -$2 -f '[a]l/aheadloop worker start --config al/$1/' || true" # [a]: never matches this shell
}

# A partition drops only the worker's traffic to the server port (the VM's
# SSH control channel uses the same gateway and must keep working).
mh_partition() { local v; eval "v=\$VM_$1"; vm "$v" sudo iptables -I OUTPUT -p tcp -d 192.168.5.2 --dport "$PORT" -j DROP; }
mh_heal() { local v; eval "v=\$VM_$1"; vm "$v" sudo iptables -D OUTPUT -p tcp -d 192.168.5.2 --dport "$PORT" -j DROP; }

project_ws() { # project_ws DIRNAME ID CHECKS_JSON
  local ws="$T/$1"
  mkdir -p "$ws"
  python3 - "$ws/aheadloop.json" "$2" "$3" "$ALPINE" <<'PY'
import json, sys
p, pid, checks, img = sys.argv[1:5]
json.dump({"version": 2, "project": {"id": pid}, "defaults": {"image": img, "timeout_seconds": 300, "cpus": 1, "memory_mb": 256},
           "checks": json.loads(checks)}, open(p, "w"), indent=1)
PY
  echo "$ws"
}

approve_fixture() { (cd "$1" && as admin policy approve --yes --allow-weakening --note "multi-host demo fixture" >/dev/null); }

now_ms() { python3 -c 'import time; print(int(time.time()*1000))'; }

rverify() { # rverify WHO WS [flags] -> waits until every check ended; prints wall ms
  local who=$1 ws=$2
  shift 2
  local t0 id
  t0=$(now_ms)
  (cd "$ws" && as "$who" --json verify --async "$@" >"$T/last.json")
  id=$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("request",d)["id"])' "$T/last.json")
  local ended=""
  for _ in $(seq 1 2400); do
    (cd "$ws" && as "$who" --json status --request "$id" >"$T/last.json") || true
    python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("state") != "active" else 1)' "$T/last.json" && { ended=1; break; }
    sleep 0.25
  done
  [ -n "$ended" ] || { echo "FAIL: request $id still active after 10 minutes" >&2; exit 1; }
  echo $(($(now_ms) - t0))
}

rsummary() {
  python3 - "${1:-$T/last.json}" <<'PY'
import json, sys
r = json.load(open(sys.argv[1])); r = r.get("request", r)
print(f"  request {r['id']}  {r['state']}  result={r.get('result','-')}  snapshot {r['snapshot'][:12]}")
for c in r["checks"]:
    t = c.get("transfer") or {}
    extra = f"  fetched {t.get('objects_fetched',0)} obj / {t.get('bytes_downloaded',0)} B, reused {t.get('objects_reused',0)} obj, tree {'reused' if t.get('tree_reused') else 'built'}, {t.get('materialize_mode','-')} {t.get('materialize_ms',0):.0f} ms" if t else ""
    gen = f" gen {c['generation']}" if c.get("generation") else ""
    print(f"    {c['check']:<10} {c['status']:<11} {c.get('disposition','-'):<9} worker={c.get('worker','-')}{gen}{extra}")
    if c.get("placement"):
        print(f"               placement: {c['placement']}")
    if c.get("reason"):
        print(f"               reason: {c['reason'][:140]}")
PY
}

expect() {
  python3 - "$T/last.json" "$2" <<'PY' || { echo "FAILED: $1" >&2; exit 1; }
import json, sys
r = json.load(open(sys.argv[1])); r = r.get("request", r)
c = {x["check"]: x for x in r["checks"]}
sys.exit(0 if eval(sys.argv[2]) else 1)
PY
  echo "  ok: $1"
}
