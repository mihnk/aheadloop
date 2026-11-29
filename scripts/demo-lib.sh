#!/usr/bin/env bash
# Shared helpers of the demonstrations (real daemon, real Docker).
# Every demo uses its own temporary daemon home and workspaces; nothing in
# this repository or in ~/.aheadloop is touched.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
BIN="${AL_BIN:-$ROOT/bin/aheadloop}"
GOIMAGE="golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280"
[ -x "$BIN" ] || { echo "build first: make build-ui (or make build)" >&2; exit 2; }
docker info >/dev/null 2>&1 || { echo "Docker is not running" >&2; exit 2; }

demo_setup() { # demo_setup NAME -> sets TMP, H; starts the daemon
  TMP=$(mktemp -d "/tmp/al-$1.XXXXXX")
  H="$TMP/home"
  "$BIN" --home "$H" daemon start --max-parallel 4 >/dev/null
  trap demo_cleanup EXIT
}

demo_cleanup() { # dependency caches are Docker volumes on Docker Desktop: remove them with the demo
  "$BIN" --home "$H" cache prune --all-deps >/dev/null 2>&1 || true
  "$BIN" --home "$H" daemon stop >/dev/null 2>&1 || true
}

al() { "$BIN" --home "$H" "$@"; }

now_ms() { python3 -c 'import time; print(int(time.time()*1000))'; }

# workspace SRC NAME -> copies an example into $TMP/NAME as a git work tree
workspace() {
  cp -R "$1" "$TMP/$2"
  (cd "$TMP/$2" && git init -q && git add -A && git -c user.name=demo -c user.email=demo@example.invalid commit -qm init)
  echo "$TMP/$2"
}

# verify_json DIR [flags] -> prints the wall time (ms) of `aheadloop verify`
# (it returns when the required checks are resolved: what an agent waits
# for), then waits for every check and writes the request to $TMP/last.json.
verify_json() {
  local dir=$1
  shift
  local t0 t1 id
  t0=$(now_ms)
  (cd "$dir" && al --json verify "$@" >"$TMP/last.json") || true
  t1=$(now_ms)
  id=$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("request",d)["id"])' "$TMP/last.json")
  # wait releases on the first required failure: poll until every check
  # ended (at most 10 minutes; then fail loudly instead of going on)
  local ended=""
  for _ in $(seq 1 1200); do
    (cd "$dir" && al --json status --request "$id" >"$TMP/last.json") || true
    python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1])).get("state") != "active" else 1)' "$TMP/last.json" && { ended=1; break; }
    sleep 0.5
  done
  [ -n "$ended" ] || { echo "FAIL: request $id still active after 10 minutes" >&2; exit 1; }
  echo $((t1 - t0))
}

# summary [FILE] -> one line per check: name status source cache reason
summary() {
  python3 - "${1:-$TMP/last.json}" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
r = d.get("request", d)
print(f"  request {r['id']}  {r['state']}  result={r.get('result','-')}  snapshot {r['snapshot'][:12]}  capture {r.get('capture_ms',0):.1f} ms, {r.get('new_objects',0)} new objects")
for c in r["checks"]:
    cl = c.get("cache") or {}
    o = cl.get("origin") or {}
    extra = f"origin {o.get('attempt','')}" if o else (cl.get("reason") or "")
    ch = c.get("change") or {}
    if ch and not ch.get("unchanged"):
        extra += f" | changed: {', '.join(ch.get('components') or [])} {' '.join(ch.get('paths') or [])}"
    elif ch:
        extra += " | inputs unchanged"
    print(f"  {c['check']:<14} {c['status']:<8} {c.get('disposition','-'):<9} cache={cl.get('status','-'):<14} {extra}")
    for o in c.get("outputs") or []:
        size = "" if o["kind"] == "image" else f", {o['size']} bytes, {o.get('files', 1)} files"
        print(f"  {'':<14} published {o['name']}: {o['kind']} {o['digest'].replace('sha256:', '')[:12]}{size} ({o['artifact']})")
    for u in c.get("consumes") or []:
        print(f"  {'':<14} consumed {u['producer']}.{u['output']} {u['digest'].replace('sha256:', '')[:12]} at {u['mount']}")
    if c["status"] not in ("passed",) and c.get("reason"):
        print(f"  {'':<14} reason: {c['reason'][:160]}")
PY
}

# dispositions [FILE] -> "check=disposition,..." (for assertions)
dispositions() {
  python3 - "${1:-$TMP/last.json}" <<'PY'
import json, sys
d = json.load(open(sys.argv[1])); r = d.get("request", d)
print(",".join(f"{c['check']}={c.get('disposition','-')}:{c['status']}" for c in r["checks"]))
PY
}

result_of() { python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("request",d).get("result",""))' "${1:-$TMP/last.json}"; }

gate_state() { (cd "$1" && al --json gate | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])') || true; }

# oracle DIR -> gate state of an independent fresh verification (new daemon
# home, no stored results, no shared executions, empty caches)
oracle() {
  local oh="$TMP/oracle-$RANDOM" ows="$TMP/oracle-ws-$RANDOM"
  cp -R "$1" "$ows"
  rm -rf "$ows/.aheadloop"
  "$BIN" --home "$oh" daemon start --max-parallel 4 >/dev/null
  (cd "$ows" && "$BIN" --home "$oh" init --approve >/dev/null && "$BIN" --home "$oh" session start --agent oracle >/dev/null &&
    "$BIN" --home "$oh" --json verify --no-cache >/dev/null 2>&1 || true)
  local g
  g=$(cd "$ows" && "$BIN" --home "$oh" --json gate | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])')
  "$BIN" --home "$oh" cache prune --all-deps >/dev/null 2>&1 || true
  "$BIN" --home "$oh" daemon stop >/dev/null 2>&1 || true
  echo "$g"
}

expect() { # expect WHAT GOT WANT
  if [ "$2" != "$3" ]; then
    echo "FAIL: $1: got '$2', want '$3'" >&2
    exit 1
  fi
  echo "ok: $1"
}

goenv='{"GOCACHE": "/cache/go-build", "GOFLAGS": "-buildvcs=false -mod=readonly", "GOTOOLCHAIN": "local", "GOPROXY": "off", "CGO_ENABLED": "0"}'

# digest_of CHECK [FILE] -> the first published artifact digest of a check
digest_of() {
  python3 - "$1" "${2:-$TMP/last.json}" <<'PY'
import json, sys
d = json.load(open(sys.argv[2])); r = d.get("request", d)
for c in r["checks"]:
    if c["check"] == sys.argv[1] and c.get("outputs"):
        print(c["outputs"][0]["digest"])
PY
}
