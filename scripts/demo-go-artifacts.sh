#!/usr/bin/env bash
# Demo A — Go artifact pipeline (real Docker, examples/go-artifacts).
#   deps (network, go mod download, verified against go.sum) publishes the
#   module set; build, test and vet consume it read-only without network;
#   build publishes the binary; smoke runs it in a plain Alpine image.
#   1. first verification: everything executes, artifacts are published
#   2. identical content: everything reused (artifacts by identity)
#   3. fresh execution (--no-reuse): identical artifact digests (reproducible)
#   4. a source change: deps reused, build/test/vet execute, a new binary
#   5. a test failure, then the fix; independent oracle at the end
. "$(dirname "$0")/demo-lib.sh"
demo_setup goart
WS=$(workspace "$ROOT/examples/go-artifacts" ws)
(cd "$WS" && al init --approve >/dev/null && al session start --agent demo-a >/dev/null)
disp() { dispositions | tr ',' '\n' | grep "^$1=" | cut -d= -f2; }

echo "== 1. first verification"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "pipeline passes" "$(result_of)" "passed"
MODS=$(digest_of deps); SVC=$(digest_of build)
[ -n "$MODS" ] && [ -n "$SVC" ] || { echo "FAIL: no artifacts published" >&2; exit 1; }
al artifacts ls --project go-artifacts

echo "== 2. identical content"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "everything reused" "$(disp deps) $(disp build) $(disp test) $(disp vet) $(disp smoke)" "reused:passed reused:passed reused:passed reused:passed reused:passed"

echo "== 3. fresh execution of everything (--no-reuse)"
t=$(verify_json "$WS" --no-reuse); summary; echo "  took ${t} ms"
expect "module set identical (re-downloaded)" "$(digest_of deps)" "$MODS"
expect "binary identical (reproducible build)" "$(digest_of build)" "$SVC"

echo "== 4. source change"
printf '\n// Version is the service version.\nconst Version = "1.1"\n' >>"$WS/internal/id/id.go"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "deps reused (go.mod/go.sum unchanged)" "$(disp deps)" "reused:passed"
expect "build executes" "$(disp build)" "executed:passed"
[ "$(digest_of build)" != "$SVC" ] && echo "ok: new binary artifact ($(digest_of build | cut -c1-12))"

echo "== 5. a failing change, then the fix"
cp "$WS/internal/id/id.go" "$TMP/id.go.good"
sed -i.bak 's/return prefix + "-" + uuid.NewString()/return prefix + "_" + uuid.NewString()/' "$WS/internal/id/id.go" && rm "$WS/internal/id/id.go.bak"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "test catches it" "$(disp test)" "executed:failed"
g=$(gate_state "$WS"); o=$(oracle "$WS"); echo "  gate=$g oracle=$o"
expect "failing gate agrees with the oracle" "$g" "$o"
cp "$TMP/id.go.good" "$WS/internal/id/id.go"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
g=$(gate_state "$WS"); o=$(oracle "$WS"); echo "  gate=$g oracle=$o"
[ "$g" = "passed" ] && [ "$o" != "passed" ] && { echo "FALSE GATE ACCEPTANCE" >&2; exit 1; }
expect "final gate agrees with the oracle" "$g" "$o"
al artifacts inspect "$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); r=d.get("request",d); print([c for c in r["checks"] if c["check"]=="build"][0]["outputs"][0]["artifact"])' "$TMP/last.json")" | head -14
al cache status
if [ "${AL_UI:-}" = 1 ]; then # screenshots of the pipeline in the live UI
  source "$(dirname "${BASH_SOURCE[0]}")/assets-guard.sh"
SHOTS=$(shots_dir go-artifacts) || exit 2; mkdir -p "$SHOTS"
  al ui --no-open --port 0 >"$TMP/ui.out" 2>"$TMP/ui.err" &
  UIPID=$!
  for _ in $(seq 1 50); do grep -q '#login=' "$TMP/ui.out" 2>/dev/null && break; sleep 0.1; done
  LINK=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$TMP/ui.out" | head -1)
  (cd "$ROOT/frontend" && AL_BIN="$BIN" AL_HOME="$H" AL_WS="$WS" AL_LINK="$LINK" AL_SHOTS="$SHOTS" pnpm exec playwright test e2e/pipeline.spec.ts)
  kill $UIPID 2>/dev/null || true
fi
echo "demo-go-artifacts: passed (home $H)"
