#!/usr/bin/env bash
# Demo A — real remote execution: one central server, two worker
# processes and a separate developer client (distinct state directories,
# no shared input directories: the client uploads its workspace content).
# The examples/go-artifacts pipeline runs on the workers with real Docker.
source "$(dirname "$0")/remote-lib.sh"
cluster_setup remote-a 5
worker_start w1 '{"slots": 2, "cpus": 4, "memory_mb": 4096}'
worker_start w2 '{"slots": 2, "cpus": 4, "memory_mb": 4096}'
issue developer alice go-artifacts
cp -R "$ROOT/examples/go-artifacts" "$T/ws"
WS="$T/ws"
approve_fixture "$WS"
echo
echo "== the client: remote mode, no Docker needed"
as alice remote status
(cd "$WS" && as alice session start --agent demo-a >/dev/null)
echo
echo "== first verification (deps downloads modules on a worker; build, test, vet consume the module artifact)"
ms=$(rverify alice "$WS")
echo "  wall ${ms} ms"
rsummary
expect "remote verification passed on the workers" 'r["result"] == "passed" and all(x.get("worker") for x in c.values())'
echo
echo "== the same content again (network preparation re-executes; its consumers are reused when its artifact is identical)"
ms=$(rverify alice "$WS")
echo "  wall ${ms} ms"
rsummary
expect "deps executed again, consumers reused" 'c["deps"]["disposition"] == "executed" and all(c[n]["disposition"] == "reused" for n in ("build", "test", "vet", "smoke"))'
echo
echo "== workers and assignments"
assignments
as admin --json events --type assignment --limit 1000 | python3 -c '
import json, sys, collections
evs = json.load(sys.stdin)
c = collections.Counter((e["type"], (e.get("data") or {}).get("worker")) for e in evs)
for (t, w), n in sorted(c.items()):
    print(f"    {t:<24} worker={w}: {n}")'
echo
echo "== gate of the client's current workspace (the client hashes every file; the server checks applicability)"
(cd "$WS" && as alice gate)
echo
echo "== a client without Docker on PATH or a Docker socket"
(cd "$WS" && env -i HOME="$HOME" PATH=/usr/bin:/bin DOCKER_HOST=unix:///nonexistent AHEADLOOP_HOME="$T/alice" "$BIN" status | head -3)
echo
echo "demo A passed. state: $T"
