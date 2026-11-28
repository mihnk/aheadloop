#!/usr/bin/env bash
# Demo A — independent workers: the server and the developer client on
# this Mac, worker w1 in VM al-w1 and worker w2 in VM al-w2 (separate
# kernels, filesystems and Docker engines; the client has no Docker).
# Validates: registration over a network boundary, remote verification
# without Docker on the client, cross-worker file, directory and image
# transfer (the consuming worker provably lacks the image beforehand),
# worker failure and reassignment, network interruption and reconnection,
# independent worker caches, server restart, authentication and
# authorization.
source "$(dirname "$0")/multihost-lib.sh"
mh_setup mh-a 6
mh_worker w1 al-w1 '{"slots": 2, "cpus": 2, "memory_mb": 1536}'
mh_worker w2 al-w2 '{"slots": 2, "cpus": 2, "memory_mb": 1024, "no_builder": true}'
issue developer alice mh
NOW=$(date +%s)
WS=$(project_ws ws mh '[
 {"name": "file", "inputs": ["app.txt"], "reuse": "result", "outputs": [{"name": "bin", "path": "out/app.sh"}],
  "run": ["sh", "-c", "mkdir -p out && printf \"#!/bin/sh\\necho built:$(cat app.txt)\\n\" > out/app.sh && chmod +x out/app.sh && uname -n"]},
 {"name": "tree", "inputs": ["docs/"], "reuse": "result", "outputs": [{"name": "site", "path": "site/"}],
  "run": ["sh", "-c", "mkdir -p site && cp docs/*.md site/ && cd site && sha256sum *.md > SUMS"]},
 {"name": "use", "inputs": ["use.txt"], "reuse": "none", "uses": [{"artifact": "file.bin", "path": "/a/app.sh"}, {"artifact": "tree.site", "path": "/a/site"}],
  "run": ["sh", "-c", "/a/app.sh | grep -q built:ok && cd /a/site && sha256sum -c SUMS && ! touch /a/site/x 2>/dev/null && uname -n"]},
 {"name": "hog", "memory_mb": 1200, "reuse": "none", "required": false, "run": ["sh", "-c", "sleep 12"]},
 {"name": "image", "kind": "image", "build": {"context": "img"}},
 {"name": "smoke", "image_from": "image", "reuse": "none", "run": ["sh", "-c", "grep -q '"$NOW"' /msg.txt && uname -n"]}]')
echo ok > "$WS/app.txt"; echo u1 > "$WS/use.txt"; mkdir -p "$WS/docs" "$WS/img"
for i in 1 2 3 4 5; do echo "page $i" > "$WS/docs/p$i.md"; done
echo "unique $NOW" > "$WS/img/msg.txt"
printf 'FROM %s\nCOPY msg.txt /msg.txt\n' "$ALPINE" > "$WS/img/Dockerfile"
approve_fixture "$WS"
echo
echo "== 10a. authentication and authorization"
if as alice policy approve --yes >/dev/null 2>&1; then echo "FAILED: developer approved"; exit 1; fi
echo "  ok: the developer (agent) credential cannot approve (exit 9)"
if as alice worker drain w1 >/dev/null 2>&1; then echo "FAILED: developer drained"; exit 1; fi
echo "  ok: the developer credential cannot drain workers"
echo
echo "== 1–2. remote verification; the client runs without Docker on PATH"
(cd "$WS" && env -i HOME="$HOME" PATH=/usr/bin:/bin DOCKER_HOST=unix:///nonexistent AHEADLOOP_HOME="$T/alice" "$BIN" session start --agent demo-mh >/dev/null)
for v in al-w1 al-w2; do vm "$v" sh -c "docker image ls --format '{{.Repository}}:{{.Tag}}' | grep '^aheadloop.local/' | xargs -r docker image rm >/dev/null 2>&1; true"; done
BEFORE=$(vm al-w2 sh -c "docker image ls --format '{{.Repository}}' | grep -c '^aheadloop.local/' || true")
echo "  aheadloop images on w2 before the run: $BEFORE (must be 0: the consumer cannot already hold the image)"
[ "$BEFORE" = 0 ] || { echo "  FAILED: w2 already holds an aheadloop image"; exit 1; }
export PATH_NODOCKER=/usr/bin:/bin
ms=$(PATH=$PATH_NODOCKER rverify alice "$WS"); echo "  wall ${ms} ms"
rsummary
expect "file, directory and image artifacts consumed on the other worker" \
  'r["result"] == "passed" and c["image"]["worker"] == "w1" and c["smoke"]["worker"] == "w2" and c["file"]["worker"] != "" and c["use"]["status"] == "passed"'
IMG=$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); print([c for c in r["checks"] if c["check"]=="image"][0]["outputs"][0]["artifact"])' "$T/last.json")
echo "  image artifact provenance and identity:"
as alice artifacts inspect "$IMG" | grep -E "identity kind|manifest digest|config digest|local image|attestations|provenance|portable copy|built on" | sed 's/^/    /'
echo "  image on w2 after: $(vm al-w2 sh -c "docker image ls --format '{{.Repository}}:{{.Tag}}' | grep '^aheadloop.local/' || true")"
echo "  w1 kept no tag: $(vm al-w1 sh -c "docker image ls --format '{{.Repository}}' | grep -c '^aheadloop.local/' || true")"
echo
echo "== 8. independent worker caches (separate disks)"
for w in w1 w2; do eval "v=\$VM_$w"; echo "  $w ($v): $(vm "$v" sh -c "du -sh al/$w/state/objects 2>/dev/null | cut -f1") objects, $(vm "$v" sh -c "ls al/$w/state/trees 2>/dev/null | grep -vc json || true") trees"; done
echo
echo "== 6. worker failure: kill -9 the worker running a retry-eligible check"
python3 - "$WS/aheadloop.json" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p))
c["checks"].append({"name": "slow", "inputs": ["slow.txt"], "retry": "lost", "reuse": "none", "run": ["sh", "-c", "sleep 8; uname -n"]})
json.dump(c, open(p, "w"), indent=1)
PY
echo s1 > "$WS/slow.txt"; approve_fixture "$WS"
id=$(cd "$WS" && as alice --json verify --async --checks slow | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
for _ in $(seq 1 100); do w=$(cd "$WS" && as alice --json status --request "$id" | python3 -c 'import json,sys; c=json.load(sys.stdin)["checks"][0]; print(c.get("worker","") if c["status"]=="running" else "")'); [ -n "$w" ] && break; sleep 0.3; done
echo "  slow runs on $w: kill -9 its worker process"
mh_worker_signal "$w" KILL
for _ in $(seq 1 200); do (cd "$WS" && as alice --json status --request "$id" > "$T/last.json"); python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["state"]!="active" else 1)' "$T/last.json" && break; sleep 0.3; done
rsummary
expect "reassigned to the other VM (generation 2)" 'c["slow"]["status"] == "passed" and c["slow"]["generation"] == 2 and c["slow"]["worker"] != "'"$w"'"'
eval "v=\$VM_$w"; mh_worker "$w" "$v" >/dev/null; echo "  $w restarted in $v"
echo
echo "== 7. network interruption: block the VM's traffic to the server during a run, then heal"
echo s2 > "$WS/slow.txt"
id=$(cd "$WS" && as alice --json verify --async --checks slow | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
for _ in $(seq 1 100); do w=$(cd "$WS" && as alice --json status --request "$id" | python3 -c 'import json,sys; c=json.load(sys.stdin)["checks"][0]; print(c.get("worker","") if c["status"]=="running" else "")'); [ -n "$w" ] && break; sleep 0.3; done
echo "  slow runs on $w: iptables DROP from its VM to the server"
mh_partition "$w"
for _ in $(seq 1 200); do (cd "$WS" && as alice --json status --request "$id" > "$T/last.json"); python3 -c 'import json,sys; sys.exit(0 if json.load(open(sys.argv[1]))["state"]!="active" else 1)' "$T/last.json" && break; sleep 0.3; done
rsummary
expect "the partitioned generation was replaced" 'c["slow"]["status"] == "passed" and c["slow"]["worker"] != "'"$w"'"'
mh_heal "$w"; echo "  network healed; waiting for $w to reconnect"
for _ in $(seq 1 100); do as admin --json worker list | python3 -c 'import json,sys; sys.exit(0 if any(x["id"]==sys.argv[1] and x["state"]=="healthy" for x in json.load(sys.stdin)) else 1)' "$w" && break; sleep 0.5; done
eval "v=\$VM_$w"; vm "$v" sh -c "grep -E 'discarded|stopped|refused|registered' al/$w.log | tail -3" | sed 's/^/    /'
echo
echo "== 9. server restart"
kill "$SERVER_PID"; wait "$SERVER_PID" 2>/dev/null || true
"$BIN" server start --config "$T/server/server.json" >>"$T/server.log" 2>&1 &
SERVER_PID=$!; PIDS+=("$SERVER_PID")
for _ in $(seq 1 100); do as admin --json worker list 2>/dev/null | python3 -c 'import json,sys; ws=json.load(sys.stdin); sys.exit(0 if sum(1 for w in ws if w["state"]=="healthy")==2 else 1)' 2>/dev/null && break; sleep 0.5; done
echo "  workers after restart: $(as admin --json worker list | python3 -c 'import json,sys; print(", ".join(w["id"]+"="+w["state"] for w in json.load(sys.stdin)))')"
echo u2 > "$WS/use.txt"
rverify alice "$WS" --checks use >/dev/null; rsummary
expect "verification after the restart" 'r["result"] == "passed"'
echo
echo "== 10b. revoked worker credential"
"$BIN" server credential revoke --config "$T/server/server.json" --name w2 >/dev/null
sleep 3
echo "  w2: $(as admin --json worker status w2 | python3 -c 'import json,sys; w=json.load(sys.stdin); print(w["state"], "-", w.get("reason",""))')"
vm al-w2 sh -c "tail -2 al/w2.log" | sed 's/^/    /'
echo "  full verification after the revocation (only w1 can take work):"
echo s3 > "$WS/slow.txt"
rverify alice "$WS" >/dev/null; rsummary
expect "every check passed and nothing new ran on the revoked worker" 'r["result"] == "passed" and all(x.get("worker") == "w1" for x in c.values() if x.get("disposition") == "executed")'
echo
(cd "$WS" && as alice gate | head -1)
echo "demo A (multi-host) passed. state: $T"
