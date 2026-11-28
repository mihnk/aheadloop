#!/usr/bin/env bash
# Reproducible end-to-end demo of Aheadloop (standalone) with real Docker verification.
#
# Requirements: Go 1.27+, git, Docker (running), the image
# golang:1.27-alpine (pulled automatically if missing).
# Everything happens in a temporary directory; nothing outside it is changed
# except Docker containers/images that Aheadloop manages and removes.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DEMO="$(mktemp -d /tmp/aheadloop-demo.XXXXXX)"   # short path: Unix socket limit
export AHEADLOOP_HOME="$DEMO/home"
BIN="$DEMO/bin/aheadloop"
A="$DEMO/agent-a"
B="$DEMO/agent-b"

bold() { printf '\n\033[1m%s\033[0m\n' "$*"; }
run() { # run DIR CMD... : print the command, run it, print the exit code
  local dir="$1"; shift
  printf '\n\033[2m[%s]$\033[0m %s\n' "$(basename "$dir")" "$*"
  (cd "$dir" && "$@"); local code=$?
  printf '\033[2m(exit %d)\033[0m\n' "$code"
  return 0
}
capture_request() { # capture_request DIR -> prints request id of verify --async
  (cd "$1" && "$BIN" --json verify --async) | sed -n 's/^  "id": "\(req_[0-9a-f]*\)".*/\1/p' | head -1
}

cleanup() { "$BIN" daemon stop >/dev/null 2>&1; }
trap cleanup EXIT

bold "0. Build aheadloop"
mkdir -p "$DEMO/bin"
(cd "$ROOT" && go build -o "$BIN" ./cmd/aheadloop) || exit 1
"$BIN" version

bold "1. Two clones of a real example repository; start the daemon; initialise Aheadloop"
for ws in "$A" "$B"; do
  cp -R "$ROOT/examples/go-service" "$ws"
  (cd "$ws" && git init -q && git add -A && git -c user.name=demo -c user.email=demo@example.invalid commit -qm "initial")
done
run "$DEMO" "$BIN" daemon start --max-parallel 4
# init --approve approves the configuration as the project's first policy
# (deliberate); the second clone has identical content, so it
# matches that policy.
run "$A" "$BIN" init --project-id go-service --approve
run "$B" "$BIN" init --project-id go-service --approve
cat "$A/aheadloop.json"

bold "2. Two sessions"
run "$A" "$BIN" session start --agent claude-code --developer alice --team payments
run "$B" "$BIN" session start --agent codex --developer bob --team payments

bold "3. Both sessions submit verification (asynchronously); identical inputs share executions"
REQ_B=$(capture_request "$B"); echo "session B request: $REQ_B"
REQ_A=$(capture_request "$A"); echo "session A request: $REQ_A"

bold "4. Session B keeps working while its verification runs (new file, new snapshot later)"
cat > "$B/pricing/discount.go" <<'GO'
package pricing

// Discount applies a percentage discount in basis points, rounded down.
func Discount(amount, bps int64) int64 { return amount - amount*bps/10000 }
GO
run "$B" "$BIN" status

bold "5. Session A explicitly waits for its result (blocked time is recorded)"
run "$A" "$BIN" wait --request "$REQ_A"
run "$A" "$BIN" gate

bold "6. Session B: its earlier evidence does not cover the changed workspace"
run "$B" "$BIN" wait --request "$REQ_B"
run "$B" "$BIN" gate
run "$B" "$BIN" verify
run "$B" "$BIN" gate

bold "7. Session A introduces a bug: old evidence cannot satisfy the new gate"
sed -i.bak 's|(amount\*bps + 5000) / 10000|amount * bps / 10000|' "$A/pricing/pricing.go" && rm "$A/pricing/pricing.go.bak"
run "$A" "$BIN" gate
run "$A" "$BIN" verify
run "$A" "$BIN" gate

bold "8. Actionable feedback for the failed check"
LAST_A=$(cd "$A" && "$BIN" --json status | sed -n 's/^ *"id": "\(req_[0-9a-f]*\)".*/\1/p' | head -1)
run "$A" "$BIN" logs --request "$LAST_A" --check test

bold "9. Corrective change: a new successful verification"
(cd "$A" && git checkout -q -- pricing/pricing.go)
run "$A" "$BIN" verify
run "$A" "$BIN" gate

bold "10. All activity through the CLI"
run "$DEMO" "$BIN" session list
run "$A" "$BIN" events --limit 25
run "$DEMO" "$BIN" daemon status
run "$A" "$BIN" session end
run "$DEMO" "$BIN" daemon stop
echo
echo "demo directory (workspaces, daemon state, logs): $DEMO"
