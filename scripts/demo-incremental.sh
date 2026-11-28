#!/usr/bin/env bash
# Demo B — incremental verification of a real multi-component Go
# repository (examples/go-monorepo), real Docker.
#   1. verify everything
#   2. change one service: only its checks execute; unaffected checks are
#      reused (they have valid evidence for unchanged declared inputs)
#   3. change the shared library (compatible): its dependants are invalidated
#   4. break the shared library: the dependent service catches it; the
#      unaffected service is still reused; the gate fails
#   5. revert: identical content again, everything reused, gate passes
# After 1, 4 and 5 the gate is compared with an independent fresh execution.
. "$(dirname "$0")/demo-lib.sh"
demo_setup incremental
WS=$(workspace "$ROOT/examples/go-monorepo" mono)
(cd "$WS" && al init --approve >/dev/null && al session start --agent demo-b >/dev/null)
disp() { dispositions | tr ',' '\n' | grep "^$1=" | cut -d= -f2; }
check_oracle() {
  local g o
  g=$(gate_state "$WS"); o=$(oracle "$WS")
  echo "  gate=$g oracle=$o"
  if [ "$g" = "passed" ] && [ "$o" != "passed" ]; then echo "FALSE GATE ACCEPTANCE" >&2; exit 1; fi
  expect "$1: gate agrees with the independent oracle" "$g" "$o"
}

echo "== 1. full verification"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "all executed" "$(disp test-billing) $(disp test-catalog) $(disp test-money)" "executed:passed executed:passed executed:passed"
check_oracle "baseline"

echo "== 2. change one service (catalog)"
sed -i.bak 's/{"pn-2", "Pen"}}/{"pn-2", "Pen"}, {"pc-3", "Pencil"}}/' "$WS/services/catalog/catalog.go" && rm "$WS/services/catalog/catalog.go.bak"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "catalog executes" "$(disp test-catalog)" "executed:passed"
expect "billing and money reused" "$(disp test-billing) $(disp test-money)" "reused:passed reused:passed"

echo "== 3. compatible change in the shared library (libs/money)"
cat >>"$WS/libs/money/money.go" <<'GO'

// Max returns the larger amount.
func Max(a, b Cents) Cents {
	if a > b {
		return a
	}
	return b
}
GO
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "money and billing invalidated" "$(disp test-money) $(disp test-billing)" "executed:passed executed:passed"
expect "catalog reused" "$(disp test-catalog)" "reused:passed"

echo "== 4. breaking change in the shared library (Sum drops the first amount)"
cp "$WS/libs/money/money.go" "$TMP/money.go.good"
sed -i.bak 's/for _, x := range xs {/for _, x := range xs[1:] {/' "$WS/libs/money/money.go" && rm "$WS/libs/money/money.go.bak"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "billing catches the shared change" "$(disp test-billing)" "executed:failed"
expect "catalog still reused" "$(disp test-catalog)" "reused:passed"
check_oracle "breaking change"

echo "== 5. revert the shared library"
cp "$TMP/money.go.good" "$WS/libs/money/money.go"
t=$(verify_json "$WS"); summary; echo "  took ${t} ms"
expect "everything reused (identical to step 3)" "$(disp test-money) $(disp test-billing) $(disp test-catalog)" "reused:passed reused:passed reused:passed"
check_oracle "final"
echo "demo-incremental: passed (home $H, workspace $WS)"
