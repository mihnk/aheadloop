#!/usr/bin/env bash
# Shared helpers of the distributed demonstrations: one central
# server, worker processes and developer clients, each with its own state
# directory under a temporary root. They talk only through mutually
# authenticated HTTPS on loopback (local multi-process topology: one
# machine, one Docker engine shared by the workers). Policy approvals below
# approve the synthetic projects of this throwaway server with its
# administrator credential (demo fixtures); nothing in this repository,
# ~/.aheadloop or global agent configuration is touched.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
BIN="${AL_BIN:-$ROOT/bin/aheadloop}"
ALPINE="alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"
[ -x "$BIN" ] || { echo "build first: make build-ui (or make build)" >&2; exit 2; }
docker info >/dev/null 2>&1 || { echo "Docker is not running (workers need it; the client does not)" >&2; exit 2; }

PIDS=()

cluster_setup() { # cluster_setup NAME [LEASE_SECONDS]
  T=$(mktemp -d "/tmp/al-$1.XXXXXX")
  PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
  "$BIN" server init --dir "$T/server" --listen "127.0.0.1:$PORT" >/dev/null
  python3 - "$T/server/server.json" "${2:-5}" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p))
c.update({"lease_seconds": int(sys.argv[2]), "heartbeat_seconds": 1, "ack_seconds": 5})
json.dump(c, open(p, "w"), indent=2)
PY
  trap cluster_cleanup EXIT
  "$BIN" server start --config "$T/server/server.json" >"$T/server.log" 2>&1 &
  SERVER_PID=$!
  PIDS+=("$SERVER_PID")
  for _ in $(seq 1 100); do (exec 3<>"/dev/tcp/127.0.0.1/$PORT") 2>/dev/null && break; sleep 0.1; done
  echo "server: https://127.0.0.1:$PORT (pid $SERVER_PID, state $T/server/state)"
  issue admin admin
}

# expect DESCRIPTION PYTHON-EXPR: asserts on the last request ($T/last.json as r)
expect() {
  python3 - "$T/last.json" "$2" <<'PY' || { echo "FAILED: $1" >&2; exit 1; }
import json, sys
r = json.load(open(sys.argv[1])); r = r.get("request", r)
c = {x["check"]: x for x in r["checks"]}
sys.exit(0 if eval(sys.argv[2]) else 1)
PY
  echo "  ok: $1"
}

cluster_cleanup() {
  for p in "${PIDS[@]}"; do kill -CONT "$p" 2>/dev/null || true; kill "$p" 2>/dev/null || true; done
  for p in "${PIDS[@]}"; do wait "$p" 2>/dev/null || true; done
  docker image ls --format '{{.Repository}}:{{.Tag}}' | grep '^aheadloop.local/' | xargs -r docker image rm >/dev/null 2>&1 || true
}

issue() { # issue ROLE NAME [PROJECTS] -> credential bundle in $T/NAME
  local extra=()
  [ -n "${3:-}" ] && extra=(--project "$3")
  "$BIN" server credential issue --config "$T/server/server.json" --role "$1" --name "$2" ${extra[@]+"${extra[@]}"} --out "$T/$2" >/dev/null
}

worker_start() { # worker_start NAME [JSON overrides]
  [ -f "$T/$1/cert.pem" ] || issue worker "$1"
  local ov="${2:-}"
  [ -n "$ov" ] || ov='{}'
  python3 - "$T/$1/worker.json" "$ov" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p)); c.update(json.loads(sys.argv[2])); json.dump(c, open(p, "w"), indent=2)
PY
  "$BIN" worker start --config "$T/$1/worker.json" >"$T/$1.log" 2>&1 &
  local pid=$!
  PIDS+=("$pid")
  eval "PID_$1=$pid"
  for _ in $(seq 1 300); do
    as admin --json worker list 2>/dev/null | python3 -c 'import json,sys; ws=json.load(sys.stdin); sys.exit(0 if any(w["id"]==sys.argv[1] and w["state"]=="healthy" for w in ws) else 1)' "$1" && break
    sleep 0.2
  done
  echo "worker $1: pid $pid, state $T/$1/state"
}

# as IDENTITY ARGS... runs the CLI with that identity's client home
as() { local who=$1; shift; AHEADLOOP_HOME="$T/$who" "$BIN" "$@"; }

# project ID DEV CHECKS_JSON [files...]: writes a workspace for DEV, fixture
# approval with the administrator credential, starts DEV's session.
project_ws() { # project_ws DIRNAME ID DEV CHECKS_JSON
  local ws="$T/$1"
  mkdir -p "$ws"
  python3 - "$ws/aheadloop.json" "$2" "$4" "$ALPINE" <<'PY'
import json, sys
p, pid, checks, img = sys.argv[1:5]
json.dump({"version": 2, "project": {"id": pid}, "defaults": {"image": img, "timeout_seconds": 300, "cpus": 1, "memory_mb": 512},
           "checks": json.loads(checks)}, open(p, "w"), indent=1)
PY
  echo "$ws"
}

approve_fixture() { # approve_fixture WS (administrator; synthetic demo project)
  (cd "$1" && as admin policy approve --yes --allow-weakening --note "demo fixture" >/dev/null)
}

now_ms() { python3 -c 'import time; print(int(time.time()*1000))'; }

# rverify WHO WS [flags] -> waits until every check ended; request JSON in $T/last.json; prints wall ms
rverify() {
  local who=$1 ws=$2
  shift 2
  local t0 t1 id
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
  t1=$(now_ms)
  echo $((t1 - t0))
}

rsummary() {
  python3 - "${1:-$T/last.json}" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
r = r.get("request", r)
print(f"  request {r['id']}  {r['state']}  result={r.get('result','-')}  snapshot {r['snapshot'][:12]}  session {r['session_id']}")
for c in r["checks"]:
    outs = ",".join(f"{o['name']}={o['digest'].replace('sha256:','')[:12]}" for o in c.get("outputs") or [])
    cons = ",".join(f"{u['producer']}.{u['output']}={u['digest'].replace('sha256:','')[:12]}" for u in c.get("consumes") or [])
    gen = f" gen {c['generation']}" if c.get("generation") else ""
    print(f"    {c['check']:<10} {c['status']:<11} {c.get('disposition','-'):<9} worker={c.get('worker','-')}{gen}"
          + (f"  outputs {outs}" if outs else "") + (f"  consumes {cons}" if cons else "") + (f"  ({c['reason'][:90]})" if c.get("reason") else ""))
PY
}

assignments() { # assignments [N]
  as admin --json events --limit 2000 >/dev/null
  python3 - "$(AHEADLOOP_HOME="$T/admin" "$BIN" --json worker list)" <<'PY'
import json, sys
for w in json.loads(sys.argv[1]):
    c = w["capabilities"]
    print(f"    worker {w['id']:<4} {w['state']:<9} slots {w['used_slots']}/{c['slots']}  done {w['completed']}  lost {w['lost']}  stale rejected {w['stale_rejected']}  runtime {c['environment'].get('runtime','-')}")
PY
}
