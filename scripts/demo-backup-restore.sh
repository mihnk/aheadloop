#!/usr/bin/env bash
# Backup and restore of a central server (docs/architecture/PERSISTENCE.md,
# "Backup and restore"): a throwaway server with an approved policy, an
# organization, quotas, credentials (one revoked), a verified request and a
# published artifact is stopped, backed up cold (state and object store in
# one archive, the CA private key in a separate one), restored into a new
# directory on another port, and checked: policy, sessions, requests,
# evidence (the gate still passes), objects (re-hashed), artifact references,
# memberships, quotas, the audit chain and the credential registry (the
# revoked credential stays revoked). Synthetic fixtures of a throwaway server
# only; nothing in this repository or ~/.aheadloop is touched.
source "$(dirname "$0")/remote-lib.sh"
umask 077
cluster_setup backup 5
worker_start w1
issue developer dev1 inventory
issue developer temp inventory
WS=$(project_ws ws inventory dev1 '[
 {"name": "build", "inputs": ["app.txt"], "outputs": [{"name": "dist", "path": "dist/"}],
  "run": ["sh", "-c", "mkdir -p dist && cp app.txt dist/app.txt"]},
 {"name": "test", "inputs": ["app.txt"], "uses": [{"artifact": "build.dist", "path": "/artifacts/dist"}],
  "run": ["sh", "-c", "grep -q status=ok /artifacts/dist/app.txt"]}]')
echo "status=ok" > "$WS/app.txt"
approve_fixture "$WS"
as admin team create core >/dev/null
as admin project assign-team inventory core >/dev/null
as admin team add-member core dev1 >/dev/null
as admin quota set --team core --sessions 7 --slots 3 >/dev/null
"$BIN" server credential revoke --config "$T/server/server.json" --name temp >/dev/null
(cd "$WS" && as dev1 session start --agent backup-demo >/dev/null)
rverify dev1 "$WS" >/dev/null
expect "verified before the backup" 'r["result"] == "passed"'
REQ=$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); print(r.get("request",r)["id"])' "$T/last.json")
ART=$(python3 -c 'import json,sys; r=json.load(open(sys.argv[1])); r=r.get("request",r); print([c for c in r["checks"] if c["check"]=="build"][0]["outputs"][0]["digest"])' "$T/last.json")

snap() { # snap NAME: what must survive, as JSON lines
  {
    (cd "$WS" && as admin --json policy show) | python3 -c 'import json,sys; d=json.load(sys.stdin); print("policy", d["project_id"], d["approved"])'
    as admin --json org show | python3 -c 'import json,sys; d=json.load(sys.stdin); [p.pop("capacity", None) for p in d.get("pools", [])]; print("org", json.dumps(d, sort_keys=True))'  # capacity is live worker health, not state
    as admin --json quota show --team core | python3 -c 'import json,sys; print("quota", json.dumps(json.load(sys.stdin), sort_keys=True))'
    as dev1 --json status --request "$REQ" | python3 -c 'import json,sys; r=json.load(sys.stdin); r=r.get("request",r); print("request", r["id"], r["state"], r["result"], r["snapshot"])'
    as dev1 --json artifacts ls --project inventory | python3 -c 'import json,sys; d=json.load(sys.stdin); d=d.get("artifacts",d) if isinstance(d,dict) else d; print("artifacts", sorted(a["digest"] for a in d))'
    "$BIN" --json server credential list --config "$1/server.json" | python3 -c 'import json,sys; d=json.load(sys.stdin); d=d.get("identities",d) if isinstance(d,dict) else d; print("credentials", sorted((i["name"], i["role"], bool(i.get("revoked"))) for i in d))'
  } >"$T/$2.txt"
}
snap "$T/server" before
AUDIT_BEFORE=$(as admin --json audit --limit 1000 | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["records"]))')

echo
echo "== 1. cold backup: stop the server (the journal is checkpointed), archive"
kill "$PID_w1"; wait "$PID_w1" 2>/dev/null || true
kill "$SERVER_PID"; wait "$SERVER_PID" 2>/dev/null || true
BK="$T/backup" && mkdir -p "$BK"
# state, object store, ACLs, credential registry and public certificates;
# never the CA private key (separate archive) and never transient directories
tar -C "$T/server" --exclude ./pki/ca-key.pem --exclude ./state/run --exclude ./state/work \
  --exclude ./state/trash --exclude ./state/caches -czf "$BK/server.tgz" .
tar -C "$T/server" -czf "$BK/ca-key.tgz" ./pki/ca-key.pem
if tar -tzf "$BK/server.tgz" | grep -q 'ca-key.pem'; then echo "FAILED: the CA key is in the state archive" >&2; exit 1; fi
echo "  ok: server.tgz $(du -h "$BK/server.tgz" | cut -f1) (no CA private key), ca-key.tgz kept apart (mode $(stat -f %Lp "$BK/ca-key.tgz" 2>/dev/null || stat -c %a "$BK/ca-key.tgz"))"

echo
echo "== 2. restore into a new directory, new port"
R="$T/restored" && mkdir -p "$R"
tar -C "$R" -xzf "$BK/server.tgz"
tar -C "$R" -xzf "$BK/ca-key.tgz"
NEWPORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
python3 - "$R/server.json" "$NEWPORT" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p)); c["listen"] = "127.0.0.1:" + sys.argv[2]; json.dump(c, open(p, "w"), indent=2)
PY
"$BIN" server start --config "$R/server.json" >"$T/restored.log" 2>&1 & SERVER_PID=$!; PIDS+=("$SERVER_PID")
for _ in $(seq 1 100); do (exec 3<>"/dev/tcp/127.0.0.1/$NEWPORT") 2>/dev/null && break; sleep 0.1; done
for who in admin dev1 temp w1; do
  [ -f "$T/$who/client.json" ] && python3 - "$T/$who/client.json" "$NEWPORT" <<'PY'
import json, sys, re
p = sys.argv[1]; c = json.load(open(p)); c["server"] = re.sub(r":\d+$", ":" + sys.argv[2], c["server"]); json.dump(c, open(p, "w"), indent=2)
PY
  [ -f "$T/$who/worker.json" ] && python3 - "$T/$who/worker.json" "$NEWPORT" <<'PY'
import json, sys, re
p = sys.argv[1]; c = json.load(open(p)); c["server"] = re.sub(r":\d+$", ":" + sys.argv[2], c["server"]); json.dump(c, open(p, "w"), indent=2)
PY
done
echo "  restored server: https://127.0.0.1:$NEWPORT (state $R/state)"

echo
echo "== 3. what was restored"
snap "$R" after
if diff "$T/before.txt" "$T/after.txt"; then echo "  ok: policy, organization, quota, request, artifacts and credential registry are identical"; else echo "FAILED: restored state differs" >&2; exit 1; fi
AUDIT_AFTER=$(as admin --json audit --limit 1000 | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["records"]))')
[ "$AUDIT_AFTER" -ge "$AUDIT_BEFORE" ] || { echo "FAILED: audit records lost ($AUDIT_BEFORE -> $AUDIT_AFTER)" >&2; exit 1; }
as admin audit --verify --limit 1 | grep -q "chain verified" || { echo "FAILED: audit chain" >&2; exit 1; }
echo "  ok: audit history: $AUDIT_AFTER records, hash chain verified"
if AHEADLOOP_HOME="$T/temp" "$BIN" remote status >/dev/null 2>&1 && AHEADLOOP_HOME="$T/temp" "$BIN" --json session list >/dev/null 2>&1; then
  echo "FAILED: the revoked credential works after the restore" >&2; exit 1
fi
echo "  ok: the revoked credential is still refused"
# a gate identifies the image on a worker the project may use: without a
# healthy worker it is unknown (fail closed), so the worker reconnects first
worker_start w1 >/dev/null
(cd "$WS" && as dev1 --json gate >"$T/gate.json" 2>"$T/gate.err") || true
G=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["state"])' "$T/gate.json" 2>/dev/null || echo "none")
[ "$G" = passed ] || { echo "FAILED: gate after restore: $G" >&2; cat "$T/gate.err" "$T/gate.json" >&2; exit 1; }
echo "  ok: the gate of the workspace still passes from the restored evidence (no new execution)"
n=0; bad=0
while IFS= read -r f; do
  n=$((n + 1))
  want=$(basename "$f"); got=$(shasum -a 256 "$f" 2>/dev/null | cut -d' ' -f1 || sha256sum "$f" | cut -d' ' -f1)
  [ "$want" = "$got" ] || bad=$((bad + 1))
done < <(find "$R/state/snapshots/.cas/objects" -type f)
[ "$bad" = 0 ] && [ "$n" -gt 0 ] || { echo "FAILED: $bad of $n restored objects do not match their digest" >&2; exit 1; }
echo "  ok: $n restored objects re-hashed, all match their digest (artifact ${ART#sha256:} among the references)"
echo "status=ok" >> "$WS/app.txt"
rverify dev1 "$WS" >/dev/null
expect "the restored server verifies new work" 'r["result"] == "passed"'
"$BIN" server credential issue --config "$R/server.json" --role developer --name dev2 --project inventory --out "$T/dev2" >/dev/null
echo "  ok: the restored CA key issues new credentials"
echo
echo "backup and restore: ok (archives in $BK)"
