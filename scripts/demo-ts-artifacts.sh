#!/usr/bin/env bash
# Demo B — TypeScript artifact pipeline (real Docker, examples/ts-app).
#   deps (npm ci from package-lock.json, network) publishes node_modules;
#   typecheck, test and build consume it read-only without network; build
#   publishes dist; smoke runs dist with node.
. "$(dirname "$0")/demo-lib.sh"
demo_setup tsart
WS=$(workspace "$ROOT/examples/ts-app" ws)
(cd "$WS" && al init --approve >/dev/null && al session start --agent demo-b >/dev/null)
disp() { dispositions | tr ',' '\n' | grep "^$1=" | cut -d= -f2; }

echo "== 1. first verification"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "pipeline passes" "$(result_of)" "passed"
NM=$(digest_of deps); DIST=$(digest_of build)

echo "== 2. identical content"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "everything reused" "$(disp deps) $(disp typecheck) $(disp test) $(disp build) $(disp smoke)" "reused:passed reused:passed reused:passed reused:passed reused:passed"

echo "== 3. dependencies prepared again (--no-reuse): is node_modules identical?"
t=$(verify_json "$WS" --no-reuse); summary; echo "  took ${t} ms"
if [ "$(digest_of deps)" = "$NM" ]; then echo "ok: npm ci produced an identical node_modules artifact"; else echo "note: npm ci produced a different node_modules tree (dependants re-execute; nothing is reused across it)"; fi

echo "== 4. a type error in the source"
cp "$WS/src/price.ts" "$TMP/price.ts.good"
sed -i.bak 's/export function format(cents: number): string {/export function format(cents: number): number {/' "$WS/src/price.ts" && rm "$WS/src/price.ts.bak"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "deps reused (lockfile unchanged)" "$(disp deps)" "reused:passed"
expect "typecheck fails" "$(disp typecheck)" "executed:failed"
g=$(gate_state "$WS"); o=$(oracle "$WS"); echo "  gate=$g oracle=$o"
expect "failing gate agrees with the oracle" "$g" "$o"

echo "== 5. a behaviour change caught by the unit tests"
cp "$TMP/price.ts.good" "$WS/src/price.ts"
sed -i.bak 's/Math.round(/Math.floor(/' "$WS/src/price.ts" && rm "$WS/src/price.ts.bak"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "typecheck passes" "$(disp typecheck)" "executed:passed"
expect "test fails" "$(disp test)" "executed:failed"

echo "== 6. the fix (content identical to step 2)"
cp "$TMP/price.ts.good" "$WS/src/price.ts"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "everything reused" "$(disp typecheck) $(disp test) $(disp build) $(disp smoke)" "reused:passed reused:passed reused:passed reused:passed"
expect "same dist artifact" "$(digest_of build)" "$DIST"
g=$(gate_state "$WS"); o=$(oracle "$WS"); echo "  gate=$g oracle=$o"
[ "$g" = "passed" ] && [ "$o" != "passed" ] && { echo "FALSE GATE ACCEPTANCE" >&2; exit 1; }
expect "final gate agrees with the oracle" "$g" "$o"
al artifacts ls --project ts-app
echo "demo-ts-artifacts: passed (home $H)"
