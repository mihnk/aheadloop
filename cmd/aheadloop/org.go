package main

// Organization administration commands (remote mode). Every change is
// authorized and audited by the server; these commands only call its API.

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/server"
)

func (c *cli) needServer(what string) error {
	if c.remote == nil {
		return fail(exitUsage, "%s needs remote mode: organizations, teams, quotas, pools and audit exist on a central server (standalone mode has one implicit local owner)", what)
	}
	return nil
}

func (c *cli) call(method, path string, in, out any) error {
	return c.client.Do(context.Background(), method, path, in, out)
}

// positional splits n leading positional arguments from flags.
func positional(args []string, n int, usage string) ([]string, []string, error) {
	if len(args) < n {
		return nil, nil, fail(exitUsage, "usage: %s", usage)
	}
	for _, a := range args[:n] {
		if strings.HasPrefix(a, "-") {
			return nil, nil, fail(exitUsage, "usage: %s", usage)
		}
	}
	return args[:n], args[n:], nil
}

func (c *cli) cmdOrg(args []string) error {
	if err := c.needServer("aheadloop org"); err != nil {
		return err
	}
	if len(args) > 0 && args[0] != "show" {
		return fail(exitUsage, "usage: aheadloop org show")
	}
	var v server.OrgView
	if err := c.call("GET", "/v1/org", nil, &v); err != nil {
		return err
	}
	return c.print(v, func() {
		fmt.Fprintf(c.out, "organization %s (revision %d; you: %s, %s, %s view)\n", v.Name, v.Revision, v.You.Name, v.You.Role, v.Scope)
		fmt.Fprintf(c.out, "teams (%d):\n", len(v.Teams))
		for _, t := range v.Teams {
			fmt.Fprintf(c.out, "  %-16s weight %-4g members %-3d projects %s\n", t.Name, t.Weight, len(t.Members), strings.Join(t.Projects, ","))
		}
		fmt.Fprintf(c.out, "projects (%d):\n", len(v.Projects))
		for _, p := range v.Projects {
			pool := "any permitted pool"
			if p.Pool != "" {
				pool = "pool " + p.Pool
				if p.Fallback != "" {
					pool += " (fallback " + p.Fallback + ")"
				}
			}
			fmt.Fprintf(c.out, "  %-20s team %-14s %s\n", p.ID, p.Team, pool)
		}
		printPools(c, v.Pools)
	})
}

func printPools(c *cli, ps []server.PoolView) {
	fmt.Fprintf(c.out, "worker pools (%d):\n", len(ps))
	for _, p := range ps {
		access := "shared"
		if p.Restricted {
			access = "restricted to teams " + strings.Join(p.Teams, ",") + " projects " + strings.Join(p.Projects, ",")
		}
		cp := p.Capacity
		fmt.Fprintf(c.out, "  %-12s %s\n      workers %d (%d available): %s; slots %d/%d, CPUs %g/%g, memory %d/%d MB reserved; platforms %s; builders %d\n",
			p.Name, access, cp.Workers, cp.Healthy, strings.Join(p.Workers, ","), cp.UsedSlots, cp.Slots, cp.UsedCPUs, cp.CPUs, cp.UsedMemory, cp.MemoryMB,
			strings.Join(cp.Platforms, ","), cp.Builders)
	}
}

func (c *cli) cmdTeam(args []string) error {
	if err := c.needServer("aheadloop team"); err != nil {
		return err
	}
	usage := "aheadloop team list | create NAME [--weight W] | inspect NAME | set-weight NAME W | add-member NAME IDENTITY [--admin] | remove-member NAME IDENTITY [--yes] | delete NAME --yes"
	if len(args) == 0 {
		return fail(exitUsage, "usage: %s", usage)
	}
	sub, rest := args[0], args[1:]
	var v server.OrgView
	show := func() error {
		return c.print(v, func() { printTeams(c, v.Teams) })
	}
	switch sub {
	case "list":
		if err := c.call("GET", "/v1/org", nil, &v); err != nil {
			return err
		}
		return show()
	case "create":
		pos, flags, err := positional(rest, 1, usage)
		if err != nil {
			return err
		}
		fs := newFlags("team create")
		w := fs.Float64("weight", 1, "fair-share weight")
		if err := parse(fs, flags); err != nil {
			return err
		}
		if err := c.call("POST", "/v1/org/teams", server.TeamInput{Name: pos[0], Weight: *w}, &v); err != nil {
			return err
		}
		return show()
	case "inspect":
		pos, _, err := positional(rest, 1, usage)
		if err != nil {
			return err
		}
		if err := c.call("GET", "/v1/org", nil, &v); err != nil {
			return err
		}
		for _, t := range v.Teams {
			if t.Name == pos[0] {
				var qs []server.QuotaView
				c.call("GET", "/v1/org/quotas?scope="+url.QueryEscape("team/"+t.Name), nil, &qs)
				return c.print(map[string]any{"team": t, "quotas": qs}, func() {
					printTeams(c, []server.TeamView{t})
					printQuotas(c, qs)
				})
			}
		}
		return fail(exitUsage, "no team %s visible to this identity", pos[0])
	case "set-weight":
		pos, _, err := positional(rest, 2, usage)
		if err != nil {
			return err
		}
		var w float64
		if _, err := fmt.Sscan(pos[1], &w); err != nil {
			return fail(exitUsage, "weight must be a number")
		}
		if err := c.call("PATCH", "/v1/org/teams/"+url.PathEscape(pos[0]), server.TeamInput{Weight: w}, &v); err != nil {
			return err
		}
		return show()
	case "add-member":
		pos, flags, err := positional(rest, 2, usage)
		if err != nil {
			return err
		}
		fs := newFlags("team add-member")
		admin := fs.Bool("admin", false, "make the member a team administrator (organization administrators only)")
		if err := parse(fs, flags); err != nil {
			return err
		}
		role := server.RoleMember
		if *admin {
			role = server.RoleTeamAdmin
		}
		if err := c.call("POST", "/v1/org/teams/"+url.PathEscape(pos[0])+"/members", server.MemberInput{Identity: pos[1], Role: role}, &v); err != nil {
			return err
		}
		return show()
	case "remove-member":
		pos, flags, err := positional(rest, 2, usage)
		if err != nil {
			return err
		}
		fs := newFlags("team remove-member")
		yes := fs.Bool("yes", false, "confirm: the member's sessions in the team's projects end and their pending requests are cancelled")
		if err := parse(fs, flags); err != nil {
			return err
		}
		if !*yes {
			return fail(exitUsage, "removing %s from %s ends their sessions in the team's projects (verification history is kept); confirm with --yes", pos[1], pos[0])
		}
		if err := c.call("DELETE", "/v1/org/teams/"+url.PathEscape(pos[0])+"/members/"+url.PathEscape(pos[1]), nil, &v); err != nil {
			return err
		}
		return show()
	case "delete":
		pos, flags, err := positional(rest, 1, usage)
		if err != nil {
			return err
		}
		fs := newFlags("team delete")
		yes := fs.Bool("yes", false, "confirm")
		if err := parse(fs, flags); err != nil {
			return err
		}
		if !*yes {
			return fail(exitUsage, "deleting team %s removes its memberships and quotas (verification history is kept); confirm with --yes", pos[0])
		}
		if err := c.call("DELETE", "/v1/org/teams/"+url.PathEscape(pos[0])+"?confirm="+url.QueryEscape(pos[0]), nil, &v); err != nil {
			return err
		}
		return show()
	}
	return fail(exitUsage, "usage: %s", usage)
}

func printTeams(c *cli, ts []server.TeamView) {
	for _, t := range ts {
		fmt.Fprintf(c.out, "team %s (weight %g)\n  projects: %s\n", t.Name, t.Weight, strings.Join(t.Projects, ", "))
		for _, m := range t.Members {
			fmt.Fprintf(c.out, "  %-20s %-7s %s\n", m.Identity, m.Kind, m.Role)
		}
	}
}

func (c *cli) cmdProject(args []string) error {
	if err := c.needServer("aheadloop project"); err != nil {
		return err
	}
	usage := "aheadloop project list | assign-team PROJECT TEAM | set-pool PROJECT POOL [--fallback shared] | clear-pool PROJECT"
	if len(args) == 0 {
		return fail(exitUsage, "usage: %s", usage)
	}
	var v server.OrgView
	show := func() error {
		return c.print(v.Projects, func() {
			for _, p := range v.Projects {
				pool := "any permitted pool"
				if p.Pool != "" {
					pool = "pool " + p.Pool
					if p.Fallback != "" {
						pool += " (fallback " + p.Fallback + ")"
					}
				}
				fmt.Fprintf(c.out, "%-20s team %-14s %s\n", p.ID, p.Team, pool)
			}
		})
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		if err := c.call("GET", "/v1/org", nil, &v); err != nil {
			return err
		}
		return show()
	case "assign-team":
		pos, _, err := positional(rest, 2, usage)
		if err != nil {
			return err
		}
		if err := c.call("POST", "/v1/org/projects/"+url.PathEscape(pos[0])+"/team", server.ProjectTeamInput{Team: pos[1]}, &v); err != nil {
			return err
		}
		return show()
	case "set-pool", "clear-pool":
		n := 2
		if sub == "clear-pool" {
			n = 1
		}
		pos, flags, err := positional(rest, n, usage)
		if err != nil {
			return err
		}
		fs := newFlags("project " + sub)
		fb := fs.String("fallback", "", `"shared": also run in the shared pool when the pinned pool has no capacity`)
		if err := parse(fs, flags); err != nil {
			return err
		}
		in := server.ProjectPoolInput{Fallback: *fb}
		if sub == "set-pool" {
			in.Pool = pos[1]
		}
		if err := c.call("POST", "/v1/org/projects/"+url.PathEscape(pos[0])+"/pool", in, &v); err != nil {
			return err
		}
		return show()
	}
	return fail(exitUsage, "usage: %s", usage)
}

func (c *cli) cmdIdentity(args []string) error {
	if err := c.needServer("aheadloop identity"); err != nil {
		return err
	}
	usage := "aheadloop identity list | set-kind NAME human|service"
	var ids []server.IdentityView
	show := func() error {
		return c.print(ids, func() {
			for _, i := range ids {
				state := "active"
				if !i.Active {
					state = "revoked or expired"
				}
				var teams []string
				for t, r := range i.Teams {
					teams = append(teams, t+":"+r)
				}
				sort.Strings(teams)
				fmt.Fprintf(c.out, "%-20s %-9s %-7s %-18s teams %s; projects %s\n", i.Name, i.Role, i.Kind, state, strings.Join(teams, ","), strings.Join(i.Projects, ","))
			}
		})
	}
	switch {
	case len(args) == 0 || args[0] == "list":
		if err := c.call("GET", "/v1/org/identities", nil, &ids); err != nil {
			return err
		}
		return show()
	case args[0] == "set-kind":
		pos, _, err := positional(args[1:], 2, usage)
		if err != nil {
			return err
		}
		if err := c.call("PUT", "/v1/org/identities/"+url.PathEscape(pos[0]), server.IdentityKindInput{Kind: pos[1]}, &ids); err != nil {
			return err
		}
		return show()
	}
	return fail(exitUsage, "usage: %s", usage)
}

func (c *cli) cmdQuota(args []string) error {
	if err := c.needServer("aheadloop quota"); err != nil {
		return err
	}
	usage := "aheadloop quota show [--org | --team T | --project P | --developer D] | set (--org | --team T | --project P | --developer D) [--sessions N] [--pending N] [--slots N] [--cpus N] [--memory-mb N] [--rate N]"
	if len(args) == 0 {
		return fail(exitUsage, "usage: %s", usage)
	}
	sub := args[0]
	fs := newFlags("quota " + sub)
	org := fs.Bool("org", false, "the organization")
	team := fs.String("team", "", "a team")
	project := fs.String("project", "", "a project")
	dev := fs.String("developer", "", "a developer identity (all of its agent sessions)")
	q := engine.Quota{}
	fs.IntVar(&q.Sessions, "sessions", 0, "concurrent active sessions (0: no limit)")
	fs.IntVar(&q.PendingRequests, "pending", 0, "active verification requests")
	fs.IntVar(&q.Slots, "slots", 0, "concurrent executions")
	fs.Float64Var(&q.CPUs, "cpus", 0, "reserved CPUs of running executions")
	fs.IntVar(&q.MemoryMB, "memory-mb", 0, "reserved memory of running executions")
	fs.IntVar(&q.RatePerMinute, "rate", 0, "request admissions per minute")
	fs.IntVar(&q.StorageMB, "storage-mb", 0, "logical storage (MiB) of content the scope's projects own (org, team, project)")
	fs.IntVar(&q.Results, "results", 0, "stored reusable results (oldest evicted beyond it; team, project)")
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	scope := ""
	switch {
	case *org:
		scope = "org"
	case *team != "":
		scope = "team/" + *team
	case *project != "":
		scope = "project/" + *project
	case *dev != "":
		scope = "developer/" + *dev
	}
	var qs []server.QuotaView
	switch sub {
	case "show":
		path := "/v1/org/quotas"
		if scope != "" {
			path += "?scope=" + url.QueryEscape(scope)
		}
		if err := c.call("GET", path, nil, &qs); err != nil {
			return err
		}
	case "set":
		if scope == "" {
			return fail(exitUsage, "quota set needs a scope: --org, --team, --project or --developer")
		}
		if err := c.call("PUT", "/v1/org/quotas", server.QuotaInput{Scope: scope, Quota: q}, &qs); err != nil {
			return err
		}
	default:
		return fail(exitUsage, "usage: %s", usage)
	}
	return c.print(qs, func() { printQuotas(c, qs) })
}

func printQuotas(c *cli, qs []server.QuotaView) {
	lim := func(n float64) string {
		if n == 0 {
			return "-"
		}
		return fmt.Sprintf("%g", n)
	}
	fmt.Fprintf(c.out, "%-26s %-11s %-11s %-11s %-14s %-16s %-6s %-14s %s\n", "SCOPE", "SESSIONS", "PENDING", "SLOTS", "CPUS", "MEMORY MB", "RATE", "STORAGE MB", "REFUSED")
	for _, q := range qs {
		st := "-"
		if q.Storage != nil {
			st = fmt.Sprintf("%.1f/%s", float64(q.Storage.OwnedBytes+q.Storage.ReservedBytes)/(1<<20), lim(float64(q.Limits.StorageMB)))
		}
		l := q.Limits
		var rej []string
		for k, n := range q.Rejections {
			rej = append(rej, fmt.Sprintf("%s %d", k, n))
		}
		sort.Strings(rej)
		fmt.Fprintf(c.out, "%-26s %-11s %-11s %-11s %-14s %-16s %-6s %-14s %s\n", q.Scope,
			fmt.Sprintf("%d/%s", q.Sessions, lim(float64(l.Sessions))), fmt.Sprintf("%d/%s", q.Pending, lim(float64(l.PendingRequests))),
			fmt.Sprintf("%d/%s", q.Running.Slots, lim(float64(l.Slots))), fmt.Sprintf("%g/%s", q.Running.CPUs, lim(l.CPUs)),
			fmt.Sprintf("%d/%s", q.Running.MemoryMB, lim(float64(l.MemoryMB))), lim(float64(l.RatePerMinute)), st, strings.Join(rej, ", "))
	}
	fmt.Fprintln(c.out, "(used/limit; used = sessions, active requests and reservations of running executions, and logical storage owned, measured now; '-' = no limit)")
}

func (c *cli) cmdPool(args []string) error {
	if err := c.needServer("aheadloop pool"); err != nil {
		return err
	}
	usage := "aheadloop pool list | set NAME [--teams a,b] [--projects p,q] | add-worker NAME WORKER | remove-worker NAME WORKER"
	if len(args) == 0 {
		return fail(exitUsage, "usage: %s", usage)
	}
	var ps []server.PoolView
	show := func() error { return c.print(ps, func() { printPools(c, ps) }) }
	sub, rest := args[0], args[1:]
	split := func(s string) []string {
		var out []string
		for _, x := range strings.Split(s, ",") {
			if x = strings.TrimSpace(x); x != "" {
				out = append(out, x)
			}
		}
		return out
	}
	switch sub {
	case "list":
		if err := c.call("GET", "/v1/org/pools", nil, &ps); err != nil {
			return err
		}
		return show()
	case "set":
		pos, flags, err := positional(rest, 1, usage)
		if err != nil {
			return err
		}
		fs := newFlags("pool set")
		teams := fs.String("teams", "", "teams allowed to use the pool (none and no projects: a shared pool)")
		projects := fs.String("projects", "", "projects allowed to use the pool")
		if err := parse(fs, flags); err != nil {
			return err
		}
		if err := c.call("POST", "/v1/org/pools", server.PoolInput{Name: pos[0], Teams: split(*teams), Projects: split(*projects)}, &ps); err != nil {
			return err
		}
		return show()
	case "add-worker", "remove-worker":
		pos, _, err := positional(rest, 2, usage)
		if err != nil {
			return err
		}
		if err := c.call("POST", "/v1/org/pools/"+url.PathEscape(pos[0])+"/workers", server.PoolWorkerInput{Worker: pos[1], Remove: sub == "remove-worker"}, &ps); err != nil {
			return err
		}
		return show()
	}
	return fail(exitUsage, "usage: %s", usage)
}

func (c *cli) cmdAudit(args []string) error {
	if err := c.needServer("aheadloop audit"); err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "list" {
		args = args[1:]
	}
	fs := newFlags("audit")
	limit := fs.Int("limit", 50, "newest records to show")
	scope := fs.String("scope", "", "only this scope (org, team/T, project/P, worker/W)")
	verify := fs.Bool("verify", false, "verify the retained hash chain (organization administrators)")
	if err := parse(fs, args); err != nil {
		return err
	}
	q := url.Values{"limit": {fmt.Sprint(*limit)}}
	if *scope != "" {
		q.Set("scope", *scope)
	}
	if *verify {
		q.Set("verify", "1")
	}
	var p server.AuditPage
	if err := c.call("GET", "/v1/audit?"+q.Encode(), nil, &p); err != nil {
		return err
	}
	return c.print(p, func() {
		for _, r := range p.Records {
			fmt.Fprintf(c.out, "%s  #%-5d %-8s %-16s %-22s %-22s %-14s %s\n", r.Time.Format("2006-01-02 15:04:05"), r.Seq, r.Outcome, r.Actor, r.Action, r.Target, r.Scope, r.Detail)
		}
		if p.Verified != nil {
			if *p.Verified {
				fmt.Fprintf(c.out, "chain verified (%d retained records)\n", p.Retained)
			} else {
				fmt.Fprintf(c.out, "CHAIN PROBLEM: %s\n", p.Problem)
			}
		}
		fmt.Fprintln(c.out, p.Note)
	})
}
