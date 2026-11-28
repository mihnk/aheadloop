#!/usr/bin/env bash
# Demo E — organizational visibility in the live console (central
# server, real Docker worker): teams, projects, identities, worker pools,
# quotas with measured use, and audit history as an organization
# administrator; the same console as an ordinary member shows only that
# member's team and refuses the audit history. Screenshots: AL_SHOTS
# (guarded) or a temporary directory.
source "$(dirname "$0")/remote-lib.sh"
source "$(dirname "$0")/assets-guard.sh"
SHOTS=$(shots_dir org-console) || exit 2
cluster_setup org-e 5
worker_start w1 '{"slots": 4, "cpus": 4, "memory_mb": 4096}' >/dev/null
worker_start w2 '{"slots": 2, "cpus": 2, "memory_mb": 2048}' >/dev/null
for who in alice bob carol erin svc-ci; do issue developer "$who"; done
CHECKS='[{"name": "unit", "inputs": ["src.txt"], "reuse": "none", "run": ["sh", "-c", "d=$(cut -d\" \" -f2 src.txt); sleep ${d:-1}; grep -q ok src.txt"]},
 {"name": "lint", "inputs": ["src.txt"], "reuse": "result", "run": ["sh", "-c", "grep -q ok src.txt"]}]'
as admin team create backend --weight 2 >/dev/null
as admin team create frontend >/dev/null
as admin team create data >/dev/null
for p in payments:backend ledger:backend web:frontend data-pipeline:data; do
  pr=${p%%:*}; tm=${p##*:}
  as admin project assign-team "$pr" "$tm" >/dev/null
  WS=$(project_ws "ws-admin-$pr" "$pr" admin "$CHECKS"); echo ok > "$WS/src.txt"; approve_fixture "$WS"
done
as admin team add-member backend carol --admin >/dev/null
as carol team add-member backend alice >/dev/null
as admin team add-member frontend bob >/dev/null
as admin team add-member data erin >/dev/null
as admin identity set-kind svc-ci service >/dev/null
as admin team add-member backend svc-ci >/dev/null
as admin pool set data-pool --teams data >/dev/null
as admin pool add-worker data-pool w2 >/dev/null
as admin quota set --org --cpus 5 >/dev/null
as admin quota set --team backend --slots 3 --pending 20 >/dev/null
as admin quota set --team frontend --slots 2 >/dev/null
as admin quota set --developer alice --sessions 3 --rate 30 >/dev/null
# Work, so quotas show measured use and the audit shows refusals.
for spec in alice:payments bob:web erin:data-pipeline svc-ci:ledger; do
  who=${spec%%:*}; pr=${spec##*:}
  WS=$(project_ws "ws-$who-$pr" "$pr" "$who" "$CHECKS"); echo ok > "$WS/src.txt"
  (cd "$WS" && as "$who" session start --agent claude-code >/dev/null && as "$who" verify >/dev/null) &
done
wait $(jobs -p | tail -4)
as alice quota set --developer alice --slots 99 >/dev/null 2>&1 || true   # refused and audited
as bob team add-member frontend alice >/dev/null 2>&1 || true            # refused and audited
for spec in alice:payments bob:web; do                                     # running while the screenshots are taken
  who=${spec%%:*}; pr=${spec##*:}; echo "ok 40" > "$T/ws-$who-$pr/src.txt"   # 40 s: reservations are visible
  (cd "$T/ws-$who-$pr" && as "$who" verify --async >/dev/null)
done
shoot() { # shoot IDENTITY VIEW
  local out="$T/ui-$1.out" up L
  AHEADLOOP_HOME="$T/$1" "$BIN" ui --no-open --port 0 >"$out" 2>"$T/ui-$1.err" &
  up=$!
  for _ in $(seq 1 100); do grep -q '#login=' "$out" 2>/dev/null && break; sleep 0.1; done
  L=$(grep -o 'http://[^ ]*#login=[A-Za-z0-9_-]*' "$out" | head -1)
  if (cd "$ROOT/frontend" && AL_ORG_VIEW="$2" AL_LINK="$L" AL_SHOTS="$SHOTS" pnpm exec playwright test e2e/org.spec.ts >"$T/pw-$1.log" 2>&1); then
    echo "  console as $1 ($2 view): checks passed, screenshots taken"
  else
    echo "  console check as $1 FAILED:"; tail -30 "$T/pw-$1.log"; kill "$up"; return 1
  fi
  kill "$up" 2>/dev/null || true
}
echo "== console as the organization administrator"
shoot admin admin
echo "== console as bob (frontend member)"
shoot bob member
echo "demo E passed. screenshots: $SHOTS ; state: $T"
