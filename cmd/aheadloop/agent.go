package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/executor/docker"
	"github.com/mihnk/aheadloop/internal/feedback"
	"github.com/mihnk/aheadloop/internal/integrations"
)

// hint suggests a next step for common failures (printed after the error).
func hint(err error) string {
	var ae *api.Error
	switch {
	case errors.Is(err, api.ErrUnavailable):
		if strings.Contains(err.Error(), "Aheadloop server") {
			return "check the server address and that the server runs (aheadloop remote status); remote mode never falls back to local execution"
		}
		return "start the daemon with: aheadloop daemon start (logs: ~/.aheadloop/daemon.log)"
	case errors.As(err, &ae):
		msg := strings.ToLower(ae.Message)
		switch ae.Code {
		case api.CodePolicy:
			return "review the configuration with `aheadloop policy diff`; a developer approves it with `aheadloop policy approve`"
		case api.CodeQueueFull:
			if strings.Contains(msg, "backlog") {
				return "the server is overloaded: retry later (a retry with the same --idempotency-key never creates a second request)"
			}
			return "wait for running verification to finish, or restart the daemon with a larger --max-queue"
		case api.CodeLimit:
			if strings.Contains(msg, "team/") || strings.Contains(msg, "developer/") || strings.Contains(msg, "project/") || strings.HasPrefix(msg, "limit reached: org") || strings.Contains(msg, "rate limit") {
				return "an organization quota applies (aheadloop quota show); end unused sessions or ask an organization administrator"
			}
			return "end unused sessions (aheadloop session list; aheadloop session end --session ID) or restart the daemon with higher limits"
		case api.CodeStopping:
			return "the daemon is stopping or draining; start it again with: aheadloop daemon start"
		case api.CodeSessionEnded:
			return "start a new session: aheadloop session start --agent NAME"
		}
		switch {
		case strings.Contains(msg, "docker"):
			return "make sure Docker is running (docker info) and the image can be pulled"
		case strings.Contains(msg, "no longer exists"):
			return "start a new session from the current workspace: aheadloop session start --agent NAME"
		case strings.Contains(msg, "aheadloop.json"):
			return "fix aheadloop.json (see the problems above); then review it with: aheadloop policy diff"
		}
	}
	return ""
}

// isTerminal approximates isatty with the standard library: a character
// device that is not the null device.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if dn, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, dn) {
		return false
	}
	return true
}

// ---------- policy ----------

func (c *cli) cmdPolicy(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop policy show|diff|approve|history")
	}
	sub, rest := args[0], args[1:]
	fs := newFlags("policy " + sub)
	dir := fs.String("dir", ".", "project directory")
	yes := fs.Bool("yes", false, "approve: do not ask for confirmation")
	weak := fs.Bool("allow-weakening", false, "approve: accept changes that weaken verification (e.g. removing a required check)")
	note := fs.String("note", "", "approve: note recorded with the approval")
	actor := fs.String("actor", os.Getenv("USER"), "approve: who approves (self-declared)")
	raw := fs.Bool("raw", false, "show: print the approved aheadloop.json")
	if err := parse(fs, rest); err != nil {
		return err
	}
	root, err := projectRoot(*dir)
	if err != nil {
		return err
	}
	ctx := context.Background()
	var st engine.PolicyStatus
	if err := c.client.Do(ctx, "POST", "/v1/policy", engine.PolicyInput{Workspace: root}, &st); err != nil {
		return err
	}
	switch sub {
	case "show", "status":
		if *raw {
			if st.ApprovedRaw == "" {
				return fail(exitPolicy, "project %q has no approved policy", st.ProjectID)
			}
			fmt.Fprint(c.out, st.ApprovedRaw)
			return nil
		}
		return c.print(st, func() {
			fmt.Fprintf(c.out, "project   %s\nworkspace %s\n", st.ProjectID, st.Workspace)
			if st.Approved == "" {
				fmt.Fprintln(c.out, "approved  none: verification is refused until a developer approves (aheadloop policy approve)")
			} else {
				last := st.History[len(st.History)-1]
				fmt.Fprintf(c.out, "approved  %s (by %s via %s, %s)\n", st.Approved, last.Actor, last.Source, last.At.Local().Format(time.DateTime))
			}
			switch {
			case st.ObservedError != "":
				fmt.Fprintf(c.out, "workspace aheadloop.json is invalid: %s\n", st.ObservedError)
			case st.Matches:
				fmt.Fprintln(c.out, "workspace aheadloop.json matches the approved policy")
			default:
				fmt.Fprintf(c.out, "workspace aheadloop.json differs (would be %s): see aheadloop policy diff\n", st.Observed)
			}
		})
	case "diff":
		return c.print(st, func() { c.renderPolicyDiff(&st) })
	case "history":
		return c.print(st.History, func() {
			tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "WHEN\tREVISION\tPREVIOUS\tACTOR\tSOURCE\tWEAKENING\tNOTE")
			for _, a := range st.History {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%s\n", a.At.Local().Format(time.DateTime), a.Revision, a.Previous, a.Actor, a.Source, len(a.Weakening), a.Note)
			}
			tw.Flush()
		})
	case "approve":
		if st.ObservedError != "" {
			return fail(exitUsage, "cannot approve an invalid aheadloop.json: %s", st.ObservedError)
		}
		if st.Matches {
			fmt.Fprintf(c.out, "aheadloop.json is already the approved policy (%s)\n", st.Approved)
			return nil
		}
		if !c.json {
			c.renderPolicyDiff(&st)
		}
		if !*yes {
			if !isTerminal(os.Stdin) {
				return fail(exitUsage, "approval needs confirmation: run in a terminal, or pass --yes after reviewing `aheadloop policy diff`")
			}
			fmt.Fprint(c.out, "Approve this configuration as the project's verification policy? [y/N] ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
				return fail(exitUsage, "not approved")
			}
		}
		var res engine.ApproveResult
		if err := c.client.Do(ctx, "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: root, ExpectDigest: st.ObservedDigest,
			AllowWeakening: *weak, Actor: *actor, Source: "cli", Note: *note}, &res); err != nil {
			return err
		}
		return c.print(res, func() {
			fmt.Fprintf(c.out, "approved %s for project %q (previous: %s)\n", res.Revision, res.ProjectID, orNone(res.Previous))
			fmt.Fprintln(c.out, "evidence for checks whose definition changed no longer applies; run: aheadloop verify")
		})
	}
	return fail(exitUsage, "unknown policy command %q", sub)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func (c *cli) renderPolicyDiff(st *engine.PolicyStatus) {
	switch {
	case st.ObservedError != "":
		fmt.Fprintf(c.out, "workspace aheadloop.json is invalid: %s\n", st.ObservedError)
	case st.Approved == "":
		fmt.Fprintf(c.out, "project %q has no approved policy; the workspace aheadloop.json would become %s.\n", st.ProjectID, st.Observed)
		if cfg, _, err := config.Load(filepath.Join(st.Workspace, config.FileName)); err == nil {
			for _, r := range cfg.Resolve() {
				req := "required"
				if !r.Required {
					req = "optional"
				}
				fmt.Fprintf(c.out, "  check %-16s %s  %s  image %s  network %s\n", r.Name, req, strings.Join(r.Run, " "), short(r.Image), r.Network)
			}
		}
	case st.Matches:
		fmt.Fprintln(c.out, "no differences: the workspace aheadloop.json is the approved policy")
	case st.Diff == nil || len(st.Diff.Changes) == 0:
		fmt.Fprintf(c.out, "approved %s -> workspace %s: formatting only (no change to checks or settings)\n", st.Approved, st.Observed)
	default:
		fmt.Fprintf(c.out, "approved %s -> workspace %s:\n", st.Approved, st.Observed)
		for _, l := range st.Diff.Summary(200) {
			fmt.Fprintln(c.out, "  "+l)
		}
		if len(st.Diff.Weakening) > 0 {
			fmt.Fprintf(c.out, "%d change(s) weaken verification; approving them needs --allow-weakening\n", len(st.Diff.Weakening))
		}
		fmt.Fprintln(c.out, "changed commands and images cannot be classified automatically: read them before approving")
	}
}

// ---------- feedback ----------

func (c *cli) cmdFeedback(args []string) error {
	fs := newFlags("feedback")
	sess := fs.String("session", "", "session id (default: current workspace session)")
	reqID := fs.String("request", "", "request id (default: the session's latest request)")
	withGate := fs.Bool("gate", false, "also evaluate the gate for the current workspace")
	maxChars := fs.Int("max-chars", 4000, "bound the text output")
	if err := parse(fs, args); err != nil {
		return err
	}
	sid, err := c.resolveSession(*sess)
	if err != nil {
		return err
	}
	var fb feedback.Feedback
	if err := c.client.Do(context.Background(), "POST", "/v1/feedback", engine.FeedbackInput{Session: sid, Request: *reqID, Gate: *withGate}, &fb); err != nil {
		return err
	}
	if err := c.print(fb, func() { fmt.Fprintln(c.out, fb.Text(*maxChars)) }); err != nil {
		return err
	}
	switch fb.Result {
	case "failed":
		return &exitErr{exitFailed, ""}
	case "pending", "incomplete":
		return &exitErr{exitIncomplete, ""}
	}
	return nil
}

// ---------- hook ----------

// cmdHook is invoked by agent hooks. It reads the provider's JSON from
// stdin and must never break the agent: failures are logged to
// $AHEADLOOP_HOME/hooks.log and the hook exits 0.
func (c *cli) cmdHook(args []string) error {
	if len(args) < 2 {
		return fail(exitUsage, "usage: aheadloop hook claude-code|codex <event> (invoked by agent hooks; reads JSON from stdin)")
	}
	provider, event := args[0], args[1]
	fs := newFlags("hook")
	noWatch := fs.Bool("no-watch", false, "post-tool-use: only signal the change; do not wait for the result")
	timeout := fs.Duration("timeout", 300*time.Second, "stop: how long to wait for required checks")
	watchTimeout := fs.Duration("watch-timeout", 840*time.Second, "post-tool-use: how long to watch for a failure")
	mode := fs.String("mode", "block", "stop: block (a failed gate blocks completion) or report")
	maxBlocks := fs.Int("max-blocks", 3, "stop: maximum consecutive blocks")
	if err := parse(fs, args[2:]); err != nil {
		return err
	}
	logf := hookLogger(c.paths.Home)
	code := integrations.RunHook(integrations.HookOptions{Provider: provider, Event: event, Stdin: os.Stdin, Stdout: c.out, Stderr: c.errOut,
		Client: c.client, Watch: !*noWatch, WatchTimeout: *watchTimeout, WaitTimeout: *timeout, Mode: *mode, MaxBlocks: *maxBlocks, Log: logf})
	if code != 0 {
		return &exitErr{code, ""}
	}
	return nil
}

// hookLogger appends to hooks.log (owner-only, rotated at 1 MiB).
func hookLogger(home string) func(string, ...any) {
	return func(format string, a ...any) {
		if os.MkdirAll(home, 0o700) != nil {
			return
		}
		p := filepath.Join(home, "hooks.log")
		if fi, err := os.Stat(p); err == nil && fi.Size() > 1<<20 {
			os.Rename(p, p+".1")
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		fmt.Fprintf(f, "%s pid=%d %s\n", time.Now().UTC().Format(time.RFC3339Nano), os.Getpid(), fmt.Sprintf(format, a...))
	}
}

// ---------- integrations ----------

func selfBinary() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p, nil
}

func (c *cli) cmdIntegration(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop integration list|install|status|uninstall [claude-code|codex|generic]")
	}
	sub, rest := args[0], args[1:]
	var name string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name, rest = rest[0], rest[1:]
	}
	fs := newFlags("integration " + sub)
	dir := fs.String("dir", ".", "project directory")
	scope := fs.String("scope", "local", "claude-code: local (.claude/settings.local.json) or project (.claude/settings.json)")
	dry := fs.Bool("dry-run", false, "show the changes without writing anything")
	showDiff := fs.Bool("diff", false, "print the full diff of each changed file")
	binary := fs.String("binary", "", "aheadloop binary used by the hooks (default: this executable)")
	caps := fs.Bool("capabilities", false, "list: print the capability matrix")
	stopMode := fs.String("stop-mode", "block", "install: completion boundary mode, block or report (observe only)")
	stopTimeout := fs.Duration("stop-timeout", 300*time.Second, "install: how long the completion boundary waits for required checks")
	maxBlocks := fs.Int("max-blocks", 3, "install: consecutive completion blocks before the agent may finish anyway")
	if err := parse(fs, rest); err != nil {
		return err
	}
	root, rerr := projectRoot(*dir)
	bin := *binary
	if bin == "" {
		var err error
		if bin, err = selfBinary(); err != nil {
			return err
		}
	}
	o := integrations.InstallOptions{Root: root, Binary: bin, Scope: *scope, DryRun: *dry,
		Stop: integrations.StopOptions{Mode: *stopMode, Timeout: *stopTimeout, MaxBlocks: *maxBlocks}}
	providers := []string{integrations.ClaudeCode, integrations.Codex, integrations.Generic}
	switch sub {
	case "list", "status":
		type row struct {
			Provider string                  `json:"provider"`
			Detected integrations.Detected   `json:"detected"`
			Project  integrations.HookStatus `json:"project"`
		}
		var rows []row
		for _, p := range providers {
			if name != "" && p != name {
				continue
			}
			r := row{Provider: p, Detected: integrations.Detect(p)}
			if rerr == nil {
				r.Project = integrations.Status(p, o)
			}
			rows = append(rows, r)
		}
		out := map[string]any{"integrations": rows}
		if *caps || sub == "list" {
			out["capabilities"] = integrations.Capabilities
		}
		return c.print(out, func() {
			tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "AGENT\tDETECTED\tTHIS PROJECT\tFILE")
			for _, r := range rows {
				det := r.Detected.Version
				if det == "" {
					det = r.Detected.Error
				}
				if r.Provider == integrations.Generic {
					det = "any CLI agent (instructions in AGENTS.md)"
				}
				inst := r.Project.Installed
				if r.Project.Stale {
					inst += " (hooks use another aheadloop binary: reinstall)"
				}
				if rerr != nil {
					inst = "no project here"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Provider, det, inst, r.Project.File)
			}
			tw.Flush()
			if *caps || sub == "list" {
				fmt.Fprintln(c.out, "\nCAPABILITIES")
				tw = tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "CAPABILITY\tCLAUDE CODE\tCODEX\tGENERIC")
				for _, k := range integrations.Capabilities {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.Name, k.Claude, k.Codex, k.Generic)
				}
				tw.Flush()
			}
		})
	case "install", "uninstall":
		if name == "" {
			return fail(exitUsage, "usage: aheadloop integration %s claude-code|codex|generic", sub)
		}
		if rerr != nil {
			return rerr
		}
		if sub == "install" && name != integrations.Generic && (strings.Contains(bin, string(os.PathSeparator)+"go-build") || strings.HasPrefix(bin, os.TempDir())) {
			fmt.Fprintf(c.errOut, "warning: hooks would run %s, which looks temporary; install aheadloop (make install) or pass --binary\n", bin)
		}
		// Hooks run in the agent's environment, which may not carry
		// AHEADLOOP_HOME: pass a non-default home explicitly.
		if h, err := os.UserHomeDir(); err == nil && filepath.Join(h, ".aheadloop") != c.paths.Home {
			o.Home = c.paths.Home
		}
		var res *integrations.Result
		var err error
		if sub == "install" {
			res, err = integrations.Install(name, o)
		} else {
			res, err = integrations.Uninstall(name, o)
		}
		if err != nil {
			return fail(exitUsage, "%v", err)
		}
		return c.print(res, func() {
			for _, ch := range res.Changes {
				verb := ch.Action
				if res.DryRun && verb != "unchanged" {
					verb = "would " + verb
				}
				fmt.Fprintf(c.out, "%s %s: %s\n", verb, ch.File, ch.Summary)
				if ch.Backup != "" {
					fmt.Fprintf(c.out, "  backup: %s\n", ch.Backup)
				}
				if (res.DryRun || *showDiff) && ch.Diff != "" {
					fmt.Fprint(c.out, indent(ch.Diff))
				}
			}
			for _, n := range res.Notes {
				fmt.Fprintln(c.out, "note: "+n)
			}
		})
	}
	return fail(exitUsage, "unknown integration command %q", sub)
}

func indent(s string) string {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		b.WriteString("    " + l + "\n")
	}
	return b.String()
}

// ---------- doctor ----------

type finding struct {
	Check  string `json:"check"`
	Status string `json:"status"` // ok warn fail
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

func (c *cli) cmdDoctor(args []string) error {
	fs := newFlags("doctor")
	dir := fs.String("dir", ".", "project directory")
	if err := parse(fs, args); err != nil {
		return err
	}
	var out []finding
	add := func(check, status, detail, fix string) { out = append(out, finding{check, status, detail, fix}) }
	bin, _ := selfBinary()
	add("aheadloop", "ok", version+" at "+bin, "")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	dk := &docker.Executor{}
	if err := dk.Available(ctx); err != nil {
		add("docker", "fail", err.Error(), "start Docker Desktop or the Docker daemon (docker info must succeed)")
	} else {
		add("docker", "ok", "Docker daemon reachable", "")
	}
	cancel()

	var st engine.Status
	daemonUp := c.client.Do(context.Background(), "GET", "/v1/status", nil, &st) == nil
	switch {
	case !daemonUp:
		add("daemon", "fail", "not running ("+c.paths.Socket()+")", "aheadloop daemon start")
	case st.Version != version:
		add("daemon", "warn", fmt.Sprintf("running %s, CLI is %s", st.Version, version), "restart it: aheadloop daemon stop && aheadloop daemon start")
	default:
		add("daemon", "ok", fmt.Sprintf("pid %d, %d active sessions, %d running", st.PID, st.ActiveSessions, st.Running), "")
	}

	root, err := projectRoot(*dir)
	if err != nil {
		add("project", "warn", "no aheadloop.json here or in parent directories", "aheadloop init")
	} else {
		if _, _, err := config.Load(filepath.Join(root, config.FileName)); err != nil {
			add("config", "fail", err.Error(), "fix aheadloop.json")
		} else {
			add("config", "ok", filepath.Join(root, config.FileName)+" is valid", "")
		}
		if _, err := os.Stat(filepath.Join(root, ".aheadloop", ".gitignore")); err != nil {
			add("state dir", "warn", ".aheadloop/ is not self-ignoring", "aheadloop init (creates .aheadloop/.gitignore)")
		}
		if daemonUp {
			var ps engine.PolicyStatus
			if err := c.client.Do(context.Background(), "POST", "/v1/policy", engine.PolicyInput{Workspace: root}, &ps); err == nil {
				switch {
				case ps.Approved == "":
					add("policy", "fail", "no approved policy: verification is refused", "aheadloop policy diff && aheadloop policy approve")
				case !ps.Matches:
					add("policy", "warn", "aheadloop.json differs from the approved policy "+ps.Approved, "aheadloop policy diff (approve if intended)")
				default:
					add("policy", "ok", "approved "+ps.Approved, "")
				}
			}
		}
		o := integrations.InstallOptions{Root: root, Binary: bin}
		for _, p := range []string{integrations.ClaudeCode, integrations.Codex} {
			d := integrations.Detect(p)
			hs := integrations.Status(p, o)
			name := p
			switch {
			case d.Binary == "" && hs.Installed == "no":
				add(name, "ok", "not installed (optional)", "")
			case hs.Installed == "no":
				add(name, "warn", d.Version+": integration not installed in this project", "aheadloop integration install "+p)
			case hs.Installed == "partial" || hs.Installed == "error":
				add(name, "warn", "integration "+hs.Installed+" in "+hs.File+" "+hs.Error, "aheadloop integration install "+p)
			case hs.Stale:
				add(name, "warn", "hooks run "+hs.Binary+", not "+bin, "aheadloop integration install "+p)
			default:
				detail := d.Version + ": hooks installed in " + hs.File
				status := "ok"
				fix := ""
				if p == integrations.Codex {
					switch codexTrusted(root) {
					case "trusted":
						detail += "; project trusted"
					case "untrusted":
						status, fix = "warn", "Codex marks this project untrusted: project hooks do not run"
					default:
						status = "warn"
						fix = "trust the project in Codex and review the hooks with /hooks (Aheadloop does not change Codex trust settings)"
					}
				}
				add(name, status, detail, fix)
			}
		}
	}
	if s := os.Getenv("AHEADLOOP_SESSION"); s != "" {
		add("session", "ok", "AHEADLOOP_SESSION="+s, "")
	}
	failed := false
	for _, f := range out {
		failed = failed || f.Status == "fail"
	}
	if err := c.print(out, func() {
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		for _, f := range out {
			mark := map[string]string{"ok": "ok  ", "warn": "WARN", "fail": "FAIL"}[f.Status]
			fmt.Fprintf(tw, "%s\t%s\t%s\n", mark, f.Check, f.Detail)
			if f.Fix != "" {
				fmt.Fprintf(tw, "\t\t-> %s\n", f.Fix)
			}
		}
		tw.Flush()
	}); err != nil {
		return err
	}
	if failed {
		return &exitErr{exitFailed, ""}
	}
	return nil
}

// codexTrusted reads (never writes) the user's Codex config to report
// whether the project is trusted. It returns trusted, untrusted or unknown.
func codexTrusted(root string) string {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "unknown"
		}
		home = filepath.Join(h, ".codex")
	}
	b, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		return "unknown"
	}
	in := false
	for _, line := range strings.Split(string(b), "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "[") {
			in = l == `[projects."`+root+`"]` || l == "[projects.'"+root+"']"
			continue
		}
		if in && strings.HasPrefix(l, "trust_level") {
			switch {
			case strings.Contains(l, `"trusted"`):
				return "trusted"
			case strings.Contains(l, `"untrusted"`):
				return "untrusted"
			}
		}
	}
	return "unknown"
}
