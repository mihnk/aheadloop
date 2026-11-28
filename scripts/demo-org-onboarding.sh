#!/usr/bin/env bash
# Demo A — organization onboarding with real processes (server,
# one Docker worker, clients) over mTLS: an organization administrator
# creates three teams and four projects, adds developers, a team
# administrator and a service identity; agents start sessions; scoped
# visibility and administrative authorization are shown; the audit chain
# is verified. Credentials and approvals belong to this throwaway server.
source "$(dirname "$0")/remote-lib.sh"
cluster_setup org-a 5
worker_start w1 '{"slots": 4, "cpus": 4, "memory_mb": 4096}' >/dev/null
for who in alice bob carol erin svc-ci; do issue developer "$who"; done # no projects: access comes from teams
CHECK='[{"name": "unit", "inputs": ["src.txt"], "run": ["sh", "-c", "grep -q ok src.txt"]}]'
for p in payments ledger web data-pipeline; do
  for who in admin alice bob erin svc-ci; do WS=$(project_ws "ws-$who-$p" "$p" "$who" "$CHECK"); echo ok > "$WS/src.txt"; done
  approve_fixture "$T/ws-admin-$p"
done
step() { echo; echo "== $*"; }

step "1. the organization administrator creates teams and assigns projects"
as admin team create backend --weight 2 >/dev/null
as admin team create frontend >/dev/null
as admin team create data >/dev/null
as admin project assign-team payments backend >/dev/null
as admin project assign-team ledger backend >/dev/null
as admin project assign-team web frontend >/dev/null
as admin project assign-team data-pipeline data >/dev/null
as admin team add-member backend carol --admin >/dev/null
as admin team add-member frontend bob >/dev/null
as admin team add-member data erin >/dev/null
as admin identity set-kind svc-ci service >/dev/null
as admin team add-member backend svc-ci >/dev/null
as carol team add-member backend alice >/dev/null && echo "  carol (backend team administrator) added alice to backend"
as admin org show | sed 's/^/  /'

step "2. agents start sessions under their developers' identities"
(cd "$T/ws-alice-payments" && as alice session start --agent claude-code >/dev/null && echo "  alice: agent session in payments (backend)")
(cd "$T/ws-alice-ledger" && as alice session start --agent codex >/dev/null && echo "  alice: second agent session, in ledger (backend)")
(cd "$T/ws-bob-web" && as bob session start --agent claude-code >/dev/null && echo "  bob: agent session in web (frontend)")
(cd "$T/ws-svc-ci-payments" && as svc-ci session start --agent ci >/dev/null && echo "  svc-ci (service identity): session in payments")
(cd "$T/ws-alice-payments" && as alice verify >/dev/null && echo "  alice's agent verified payments on worker w1")

step "3. scoped visibility"
echo "  bob's view of the organization (frontend member):"
as bob org show | sed 's/^/    /'
python3 - "$(as bob --json org show)" <<'PY'
import json, sys
v = json.loads(sys.argv[1])
teams = [t["name"] for t in v["teams"]]; projects = [p["id"] for p in v["projects"]]
assert teams == ["frontend"] and projects == ["web"], (teams, projects)
print("  ok: bob sees only team frontend and project web")
PY
if (cd "$T/ws-bob-payments" && as bob session start --agent x) 2>/dev/null; then echo "FAILED: bob started a session in payments"; exit 1; fi
echo "  ok: bob cannot start a session in payments (backend): forbidden"
if as bob --json analytics --team backend >/dev/null 2>&1; then echo "FAILED"; exit 1; fi
as bob identity list | sed 's/^/  bob: /'

step "4. administrative authorization"
# The agent changes the policy (adds a check) and tries to approve it.
python3 - "$T/ws-alice-payments/aheadloop.json" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p)); c["checks"].append({"name": "skip-me", "run": ["true"]}); json.dump(c, open(p, "w"), indent=1)
PY
set +e
(cd "$T/ws-alice-payments" && as alice policy approve --yes) >"$T/approve.out" 2>&1
rc=$?
set -e
[ "$rc" = 9 ] || { echo "FAILED: agent approval exit $rc"; cat "$T/approve.out"; exit 1; }
echo "  ok: alice's agent credential cannot approve a changed payments policy (exit 9: $(tail -1 "$T/approve.out" | cut -c1-90))"
if as alice quota set --developer alice --slots 50 >/dev/null 2>&1; then echo "FAILED: agent raised its quota"; exit 1; fi
echo "  ok: alice cannot raise her own quota"
if as carol quota set --team backend --slots 50 >/dev/null 2>&1; then echo "FAILED"; exit 1; fi
echo "  ok: carol (team administrator) cannot change quotas"
if as carol team add-member frontend alice >/dev/null 2>&1; then echo "FAILED"; exit 1; fi
echo "  ok: carol cannot administer another team"
as admin quota set --team backend --slots 2 --pending 20 >/dev/null && echo "  the organization administrator set backend's quota"
as admin identity list | sed 's/^/  /'

step "5. audit history (newest first) and chain verification"
as admin audit --limit 40 --verify | sed 's/^/  /'
echo
echo "demo A passed. state: $T"
