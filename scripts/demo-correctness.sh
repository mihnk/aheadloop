#!/usr/bin/env bash
# Verification correctness matrix (real Docker): for each scenario the gate
# of the workspace is compared with an independent fresh-execution oracle
# (a new daemon home: no stored results, no shared executions, empty
# caches). A passed gate the oracle rejects is a false acceptance and fails
# the script. Policy approvals approve the synthetic project of this
# throwaway home only.
. "$(dirname "$0")/demo-lib.sh"
demo_setup correctness
WS=$(workspace "$ROOT/examples/go-service" ws)
policy() { # policy EXTRA_CHECKS_JSON
  cat >"$WS/aheadloop.json" <<JSON
{"version": 2, "project": {"id": "correctness"},
 "defaults": {"image": "$GOIMAGE", "timeout_seconds": 600, "cpus": 2, "memory_mb": 2048, "network": "none"},
 "caches": [{"name": "go-build", "path": "/cache/go-build", "scope": "execution"}],
 "checks": [
  {"name": "build", "run": ["go", "build", "./..."], "env": $goenv, "caches": ["go-build"], "reuse": "result"},
  {"name": "test", "run": ["go", "test", "./..."], "env": $goenv, "caches": ["go-build"], "depends_on": ["build"], "reuse": "result"},
  {"name": "test-uncached", "run": ["go", "test", "-count=1", "./..."], "env": $goenv, "caches": ["go-build"], "reuse": "none"}$1
 ]}
JSON
}
policy ""
(cd "$WS" && git add -A && git -c user.name=demo -c user.email=demo@example.invalid commit -qm config && al init --approve >/dev/null && al session start --agent matrix >/dev/null)
ROWS="$TMP/rows.txt"; : >"$ROWS"
false_accepts=0
row() { # row SCENARIO EXPECTED_GATE_NOTE
  local g o
  g=$(gate_state "$WS")
  o=$(oracle "$WS")
  local verdict=ok
  if [ "$g" = passed ] && [ "$o" != passed ]; then verdict="FALSE ACCEPTANCE"; false_accepts=$((false_accepts + 1)); fi
  printf '%-34s gate=%-8s oracle=%-8s %s  [%s]\n' "$1" "$g" "$o" "$verdict" "$(dispositions 2>/dev/null)" | tee -a "$ROWS"
}

verify_json "$WS" >/dev/null
row "1 valid inputs (cold)"
verify_json "$WS" >/dev/null
row "2 valid unchanged inputs (reuse)"

sed -i.bak 's/return /return 1 + /' "$WS/pricing/pricing.go" && rm -f "$WS/pricing/pricing.go.bak"
verify_json "$WS" >/dev/null
row "3 changed source (test breaks)"

(cd "$WS" && git checkout -q pricing/pricing.go)
verify_json "$WS" >/dev/null
row "4 source restored (reuse again)"

printf '\nrequire example.invalid/missing v1.0.0\n' >>"$WS/go.mod"
verify_json "$WS" >/dev/null
row "5 changed dependencies (go.mod)"
(cd "$WS" && git checkout -q go.mod)
verify_json "$WS" >/dev/null

echo "// edited after the last verification" >>"$WS/api/handler.go"
row "6 stale evidence (not re-verified)"
(cd "$WS" && git checkout -q api/handler.go)

policy ', {"name": "policy-added", "run": ["sh", "-c", "exit 1"]}'
(cd "$WS" && al policy approve --yes >/dev/null)
row "7a changed policy (before verify)"
verify_json "$WS" >/dev/null
row "7b changed policy (verified)"
policy ""
(cd "$WS" && al policy approve --yes --allow-weakening >/dev/null)
verify_json "$WS" >/dev/null
row "8 policy restored (re-verified)"
expect "non-reusable check executed again" "$(dispositions | tr ',' '\n' | grep '^test-uncached=')" "test-uncached=executed:passed"

# 9: two sessions, same content, verified concurrently
WS2="$TMP/ws2"; cp -R "$WS" "$WS2"
(cd "$WS2" && al session start --agent matrix-b >/dev/null)
echo "// the same change in both sessions" | tee -a "$WS/pricing/pricing.go" >>"$WS2/pricing/pricing.go"
(verify_json "$WS" >/dev/null) & (cd "$WS2" && al --json verify >/dev/null 2>&1) & wait
row "9 concurrent sessions (session A)"
WSA=$WS; WS=$WS2; row "9 concurrent sessions (session B)"; WS=$WSA

echo
echo "false acceptances: $false_accepts"
[ "$false_accepts" = 0 ] || exit 1
