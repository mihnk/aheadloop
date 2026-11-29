// Command aheadloop is the Aheadloop CLI and daemon.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	kubeexec "github.com/mihnk/aheadloop/internal/executor/kube"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/daemon"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/events"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/feedback"
	"github.com/mihnk/aheadloop/internal/gate"
	"github.com/mihnk/aheadloop/internal/remote"
)

// version is set at build time with -ldflags "-X main.version=..."
// (version.go: the other build metadata).
var version = "0.1.0-dev"

// Exit codes (stable; documented in README).
const (
	exitOK          = 0
	exitFailed      = 1   // a check or the gate failed
	exitUsage       = 2   // invalid arguments or configuration
	exitUnavailable = 3   // daemon not running / unreachable
	exitIncomplete  = 4   // gate unknown or pending, request incomplete, wait timed out
	exitInternal    = 5   // unexpected error
	exitEnded       = 6   // request cancelled, superseded or interrupted
	exitRejected    = 7   // queue full, limit reached, session ended, daemon stopping
	exitPolicy      = 8   // no approved policy for the project
	exitInterrupted = 130 // CLI interrupted (the request continues)
)

const usage = `aheadloop — agentic verification infrastructure (local)

Usage: aheadloop <command> [flags]

Setup
  init [--approve]         create aheadloop.json; approve it as the first policy only when confirmed
  doctor                   check Docker, the daemon, the policy and agent integrations
  daemon start|stop|status start, stop (--drain, --force) or inspect the daemon
  daemon run               run the daemon in the foreground
  ui [--port 7420]         open the local web UI (loopback, read-only)

Policy (the approved aheadloop.json; agents cannot approve)
  policy show|diff|history     show the approved policy and how the workspace differs
  policy approve               review and approve the workspace aheadloop.json

Agent integrations
  integration list             supported agents, detected versions, capabilities
  integration install NAME     install hooks for claude-code or codex, or generic instructions
  integration status|uninstall NAME

Sessions
  session start --agent NAME   start a session for this workspace
  session list                 list sessions
  session end                  end the current session

Verification
  verify [--async] [--checks a,b]   snapshot the workspace and verify it
         [--no-reuse] [--fresh-caches] [--no-cache]
                                    fresh execution: no completed-result reuse / empty
                                    dependency caches / both
  wait [--request ID] [--all]       block until the required checks resolve
  status [--request ID]             show session and request state
  feedback [--request ID]           agent feedback (aheadloop.feedback/v1 with --json)
  logs --request ID [--check NAME]  show execution output
  cancel --request ID               cancel a request
  gate [--wait] [--request ID]      evaluate the gate for the current workspace (or one request)
  events [--request ID] [--after N] show lifecycle events
  version                           print the version
  licenses                          print the license and the third-party notices of this binary

CI (noninteractive; docs/ci.md)
  ci verify [--timeout 1h] [--report FILE] [--summary FILE]
                               verify the checked-out commit with the project's CI gate;
                               exit 0 only if the gate passed (codes: docs/ci.md)

Caches
  cache status                 storage, entries and bounds of every cache layer
  cache ls [--kind results|deps]  list completed-result entries or dependency caches
  cache prune [--dry-run]      apply retention; --all-results / --all-deps remove more
  config migrate [--write]     convert aheadloop.json version 1 to version 2 (same meaning)

Distributed operation
  server init --dir D [--hosts h1,h2]     create a server PKI and server.json
  server start --config server.json       run the central server (no Docker needed)
  server credential issue|list|revoke --config server.json [--role R --name N --project P --out DIR]
  worker start --config worker.json       run a worker (connects to the server; needs Docker)
  worker list | worker status [ID]        registered workers (remote mode)
  remote status                           client mode, server, identity and protocol compatibility
  Remote mode: <home>/client.json (or $AHEADLOOP_CLIENT_CONFIG) with "mode": "remote"; every
  command above then talks to the central server; nothing falls back to local execution.

Artifacts
  artifacts ls [--project P] [--check C]   artifacts published by passed executions
  artifacts inspect ID                     identity, provenance, consumers, files
  artifacts export ID --output PATH        write it to a new path (never overwrites)
  artifacts prune [--dry-run]              remove artifacts no retained evidence produced

Global flags (before or after the command): --home DIR, --json
Run "aheadloop <command> -h" for command flags.`

type cli struct {
	home   string
	json   bool
	paths  daemon.Paths
	client doer // the local daemon, or the central server in remote mode
	out    io.Writer
	errOut io.Writer

	remote    *remote.Client
	remoteCfg remote.ClientConfig
}

// doer is the local API as the CLI uses it.
type doer interface {
	Do(ctx context.Context, method, path string, in, out any) error
	Ping(ctx context.Context) error
}

type exitErr struct {
	code int
	msg  string
}

func (e *exitErr) Error() string { return e.msg }

func fail(code int, f string, a ...any) error { return &exitErr{code, fmt.Sprintf(f, a...)} }

func main() {
	if len(os.Args) > 1 && os.Args[1] == "kube-pod" {
		// The trusted helper inside Kubernetes execution Pods: no
		// client configuration, no daemon, only the Pod's own Secret.
		os.Exit(kubeexec.PodMain(os.Args[2:]))
	}
	c := &cli{out: os.Stdout, errOut: os.Stderr}
	args, err := c.globals(os.Args[1:])
	if err == nil {
		err = c.run(args)
	}
	if err != nil {
		code := exitInternal
		var ee *exitErr
		var ae *api.Error
		switch {
		case errors.As(err, &ee):
			code = ee.code
		case errors.Is(err, api.ErrUnavailable), errors.Is(err, api.ErrSocketDenied):
			code = exitUnavailable
		case func() bool { var ok bool; code, ok = remoteExit(err); return ok }():
		case errors.As(err, &ae):
			switch ae.Code {
			case api.CodeInvalid, api.CodeNotFound:
				code = exitUsage
			case api.CodeQueueFull, api.CodeLimit, api.CodeSessionEnded, api.CodeStopping:
				code = exitRejected
			case api.CodePolicy:
				code = exitPolicy
			case api.CodeProvenance:
				code = exitProvenance
			}
		}
		if msg := err.Error(); msg != "" {
			fmt.Fprintln(c.errOut, "aheadloop: "+msg)
			if h := hint(err); h != "" {
				fmt.Fprintln(c.errOut, "hint: "+h)
			}
		}
		os.Exit(code)
	}
}

// globals extracts --home and --json wherever they appear.
func (c *cli) globals(args []string) ([]string, error) {
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--json":
			c.json = true
		case a == "--home" && i+1 < len(args):
			c.home = args[i+1]
			i++
		case strings.HasPrefix(a, "--home="):
			c.home = strings.TrimPrefix(a, "--home=")
		default:
			rest = append(rest, a)
		}
	}
	if c.home == "" {
		h, err := daemon.DefaultHome()
		if err != nil {
			return nil, fail(exitUsage, "%v", err)
		}
		c.home = h
	}
	abs, err := filepath.Abs(c.home)
	if err != nil {
		return nil, fail(exitUsage, "%v", err)
	}
	c.paths = daemon.Paths{Home: abs}
	c.client = api.NewClient(c.paths.Socket())
	if len(rest) > 0 && (rest[0] == "server" || rest[0] == "worker" && len(rest) > 1 && rest[1] == "start") {
		return rest, nil // infrastructure processes never act as clients
	}
	if err := c.setupClient(); err != nil {
		return nil, err
	}
	return rest, nil
}

func (c *cli) run(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(c.out, usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "version":
		return c.cmdVersion()
	case "licenses", "license":
		return c.cmdLicenses()
	case "init":
		return c.cmdInit(rest)
	case "daemon":
		return c.cmdDaemon(rest)
	case "session":
		return c.cmdSession(rest)
	case "ci":
		return c.cmdCI(rest)
	case "verify":
		return c.cmdVerify(rest)
	case "wait":
		return c.cmdWait(rest)
	case "status":
		return c.cmdStatus(rest)
	case "logs":
		return c.cmdLogs(rest)
	case "cancel":
		return c.cmdCancel(rest)
	case "gate":
		return c.cmdGate(rest)
	case "events":
		return c.cmdEvents(rest)
	case "policy":
		return c.cmdPolicy(rest)
	case "feedback":
		return c.cmdFeedback(rest)
	case "hook":
		return c.cmdHook(rest)
	case "integration", "integrations":
		return c.cmdIntegration(rest)
	case "doctor":
		return c.cmdDoctor(rest)
	case "ui":
		return c.cmdUI(rest)
	case "cache":
		return c.cmdCache(rest)
	case "config":
		return c.cmdConfig(rest)
	case "artifacts", "artifact":
		return c.cmdArtifacts(rest)
	case "server":
		return c.cmdServer(rest)
	case "worker", "workers":
		return c.cmdWorker(rest)
	case "remote":
		return c.cmdRemote(rest)
	// Organization administration (central server)
	case "org":
		return c.cmdOrg(rest)
	case "team", "teams":
		return c.cmdTeam(rest)
	case "project", "projects":
		return c.cmdProject(rest)
	case "identity", "identities":
		return c.cmdIdentity(rest)
	case "quota", "quotas":
		return c.cmdQuota(rest)
	case "pool", "pools":
		return c.cmdPool(rest)
	case "audit":
		return c.cmdAudit(rest)
	}
	return fail(exitUsage, "unknown command %q (see: aheadloop help)", cmd)
}

func (c *cli) print(v any, human func()) error {
	if c.json {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	human()
	return nil
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		return fail(exitUsage, "")
	}
	if fs.NArg() > 0 {
		return fail(exitUsage, "unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// interruptible returns a context cancelled on SIGINT/SIGTERM.
func interruptible() (context.Context, func()) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// ---------- workspace and session resolution ----------

// projectRoot walks up from dir to the nearest aheadloop.json.
func projectRoot(dir string) (string, error) {
	d, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(d, config.FileName)); err == nil {
			return d, nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", fail(exitUsage, "no %s found in %s or its parents (run: aheadloop init)", config.FileName, dir)
		}
		d = parent
	}
}

func sessionFile(root string) string { return filepath.Join(root, ".aheadloop", "session") }

// resolveSession: --session, then $AHEADLOOP_SESSION, then the workspace's
// .aheadloop/session file.
func (c *cli) resolveSession(flagVal string) (string, error) {
	if flagVal != "" {
		return flagVal, nil
	}
	if v := os.Getenv("AHEADLOOP_SESSION"); v != "" {
		return v, nil
	}
	root, err := projectRoot(".")
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(sessionFile(root))
	if err != nil {
		return "", fail(exitUsage, "no active session for %s (run: aheadloop session start --agent NAME)", root)
	}
	return strings.TrimSpace(string(b)), nil
}

// ---------- init ----------

func (c *cli) cmdInit(args []string) error {
	fs := newFlags("init")
	dir := fs.String("dir", ".", "project directory")
	force := fs.Bool("force", false, "overwrite an existing aheadloop.json")
	projectID := fs.String("project-id", "", "project identity (default: directory name); clones of one repository should share it")
	noApprove := fs.Bool("no-approve", false, "do not offer to approve the configuration")
	approve := fs.Bool("approve", false, "approve the configuration as the project's first policy without asking (after reviewing it)")
	if err := parse(fs, args); err != nil {
		return err
	}
	root, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	file := filepath.Join(root, config.FileName)
	if _, err := os.Stat(file); err == nil && !*force {
		if _, _, err := config.Load(file); err != nil {
			return fail(exitUsage, "%v", err)
		}
		fmt.Fprintf(c.out, "%s already exists and is valid (use --force to overwrite)\n", file)
	} else {
		cfg := config.Template(root)
		if *projectID != "" {
			cfg.Project.ID = *projectID
			if err := cfg.Validate(); err != nil {
				return fail(exitUsage, "%v", err)
			}
		}
		if err := os.WriteFile(file, config.Marshal(cfg), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "created %s (project %q, %d checks)\n", file, cfg.Project.ID, len(cfg.Checks))
	}
	dot := filepath.Join(root, ".aheadloop")
	if err := os.MkdirAll(dot, 0o755); err != nil {
		return err
	}
	// Self-ignoring directory: nothing inside is ever committed or snapshotted.
	if err := os.WriteFile(filepath.Join(dot, ".gitignore"), []byte("*\n"), 0o644); err != nil {
		return err
	}
	// Bootstrap (deliberate): the first policy is approved only
	// by an explicit --approve or a confirmation in a terminal, after the
	// checks are shown. An existing approved policy is never replaced here
	// (that needs: aheadloop policy approve).
	if *noApprove {
		return nil
	}
	cfg, _, err := config.Load(file)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if !*approve {
		if !isTerminal(os.Stdin) || c.json {
			fmt.Fprintln(c.out, "the verification policy is NOT approved yet; review it, then approve it yourself:")
			fmt.Fprintln(c.out, "  aheadloop policy show && aheadloop policy approve")
			return nil
		}
		fmt.Fprintf(c.out, "\nchecks in %s (project %q):\n", config.FileName, cfg.Project.ID)
		for _, ch := range cfg.Resolve() {
			kind := "required"
			if !ch.Required {
				kind = "optional"
			}
			cache := ", reuse " + ch.Reuse
			if len(ch.Inputs) > 0 {
				cache += ", inputs " + strings.Join(ch.Inputs, " ")
			}
			fmt.Fprintf(c.out, "  %-16s %s%s  %s\n", ch.Name, kind, cache, strings.Join(ch.Run, " "))
		}
		fmt.Fprint(c.out, "Approve this as the project's first verification policy? [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintln(c.out, "not approved; approve later with: aheadloop policy approve")
			return nil
		}
	}
	var res engine.ApproveResult
	err = c.client.Do(context.Background(), "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: root, Source: "init", Actor: os.Getenv("USER"), OnlyIfUnset: true}, &res)
	switch {
	case errors.Is(err, api.ErrUnavailable):
		fmt.Fprintln(c.out, "daemon not running: start it and approve the policy with: aheadloop daemon start && aheadloop policy approve")
	case err != nil:
		return err
	case res.Changed:
		fmt.Fprintf(c.out, "approved %s as the first policy of project %q (revision %s, %d checks)\n", config.FileName, res.ProjectID, res.Revision, len(cfg.Checks))
	default:
		fmt.Fprintf(c.out, "project %q already has an approved policy (%s); review changes with: aheadloop policy diff\n", res.ProjectID, res.Revision)
	}
	return nil
}

// ---------- daemon ----------

func (c *cli) cmdDaemon(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop daemon start|stop|status|run")
	}
	sub, rest := args[0], args[1:]
	// The daemon commands always address the local daemon, also when the
	// client is configured for a central server: `daemon stop` must
	// never reach the server.
	if c.remote != nil {
		saved := c.client
		c.client = api.NewClient(c.paths.Socket())
		defer func() { c.client = saved }()
	}
	fs := newFlags("daemon " + sub)
	maxPar := fs.Int("max-parallel", 4, "maximum concurrent check executions")
	maxQueue := fs.Int("max-queue", 512, "maximum queued executions")
	retention := fs.Duration("retention", 7*24*time.Hour, "how long finished records, logs and snapshots are kept")
	timeout := fs.Duration("timeout", 30*time.Second, "how long start/stop waits (with --drain: how long active requests may finish)")
	debounce := fs.Duration("debounce", 1500*time.Millisecond, "quiet period before agent changes are verified")
	debounceMax := fs.Duration("debounce-max", 10*time.Second, "maximum delay after the first change of a burst")
	maxSessions := fs.Int("max-sessions", 64, "maximum active sessions")
	maxSnapshots := fs.Int("max-snapshots", 500, "maximum stored snapshots")
	cacheMB := fs.Int64("cache-max-mb", 20480, "bound of all dependency caches together (enforced by cache pruning)")
	objectsMB := fs.Int64("objects-max-mb", 20480, "hard bound of the object store (snapshots and artifacts); admission fails above it")
	durable := fs.Bool("durable-objects", false, "fsync every stored object (slower; default: objects are verified on every read)")
	bCPUs := fs.Float64("builder-cpus", 0, "image builds: use a resource-limited BuildKit builder with this CPU limit (with --builder-memory-mb)")
	bMem := fs.Int("builder-memory-mb", 0, "image builds: memory limit of the resource-limited builder (swap disabled)")
	bName := fs.String("builder-name", "aheadloop-limited", "name of the resource-limited builder (docker buildx)")
	drain := fs.Bool("drain", false, "stop: let active requests finish first (up to --timeout); new requests are rejected")
	force := fs.Bool("force", false, "stop: kill the daemon if it does not stop in time (unfinished work becomes interrupted)")
	if err := parse(fs, rest); err != nil {
		return err
	}
	ctx := context.Background()
	switch sub {
	case "run":
		logger := log.New(os.Stderr, "aheadloop-daemon ", log.LstdFlags)
		err := daemon.RunForeground(daemon.Options{Paths: c.paths, Version: version, MaxParallel: *maxPar, MaxQueue: *maxQueue, Retention: *retention, Logger: logger,
			Debounce: *debounce, DebounceMax: *debounceMax, Limits: engine.Limits{MaxActiveSessions: *maxSessions, MaxSnapshots: *maxSnapshots},
			CacheMaxBytes: *cacheMB << 20, ObjectsMaxBytes: *objectsMB << 20, DurableObjects: *durable, Builder: builderLimits(*bName, *bCPUs, *bMem)})
		if errors.Is(err, daemon.ErrAlreadyRunning) {
			return fail(exitRejected, "%v", err)
		}
		return err
	case "start":
		if c.client.Ping(ctx) == nil {
			fmt.Fprintf(c.out, "daemon already running (%s)\n", c.paths.Socket())
			return nil
		}
		if err := c.paths.CheckSocketPath(); err != nil {
			return fail(exitUsage, "%v", err)
		}
		if err := os.MkdirAll(c.paths.Home, 0o700); err != nil {
			return err
		}
		logf, err := os.OpenFile(c.paths.DaemonLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer logf.Close()
		self, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.Command(self, "--home", c.paths.Home, "daemon", "run", "--max-parallel", fmt.Sprint(*maxPar), "--max-queue", fmt.Sprint(*maxQueue), "--retention", retention.String(),
			"--debounce", debounce.String(), "--debounce-max", debounceMax.String(), "--max-sessions", fmt.Sprint(*maxSessions), "--max-snapshots", fmt.Sprint(*maxSnapshots),
			"--cache-max-mb", fmt.Sprint(*cacheMB), "--objects-max-mb", fmt.Sprint(*objectsMB), "--durable-objects="+fmt.Sprint(*durable),
			"--builder-cpus", fmt.Sprint(*bCPUs), "--builder-memory-mb", fmt.Sprint(*bMem), "--builder-name", *bName)
		cmd.Stdout, cmd.Stderr, cmd.Stdin = logf, logf, nil
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // survive the CLI and its terminal
		if err := cmd.Start(); err != nil {
			return err
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		deadline := time.Now().Add(*timeout)
		for time.Now().Before(deadline) {
			if c.client.Ping(ctx) == nil {
				fmt.Fprintf(c.out, "daemon started (pid %d, socket %s, log %s)\n", cmd.Process.Pid, c.paths.Socket(), c.paths.DaemonLog())
				return nil
			}
			select {
			case err := <-exited:
				return fail(exitInternal, "daemon exited during startup (%v); see %s", err, c.paths.DaemonLog())
			case <-time.After(100 * time.Millisecond):
			}
		}
		return fail(exitInternal, "daemon did not become ready within %s; see %s", *timeout, c.paths.DaemonLog())
	case "stop":
		body := api.ShutdownBody{}
		wait := *timeout
		if *drain {
			body.DrainSeconds = int(timeout.Seconds())
			wait = *timeout + 15*time.Second
		}
		pid := readPID(c.paths.PID())
		if err := c.client.Do(ctx, "POST", "/v1/shutdown", body, nil); err != nil {
			if errors.Is(err, api.ErrUnavailable) {
				fmt.Fprintln(c.out, "daemon is not running")
				return nil
			}
			if !*force {
				return err
			}
		}
		if *drain {
			fmt.Fprintf(c.out, "draining: new requests are rejected; active requests may finish for up to %s\n", *timeout)
		}
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			// The socket disappears when the listener closes; the daemon then
			// still checkpoints its journal and releases the home's lock.
			// Stopped means the process has exited.
			_, err := os.Stat(c.paths.Socket())
			if errors.Is(err, os.ErrNotExist) && (pid <= 0 || syscall.Kill(pid, 0) != nil) {
				fmt.Fprintln(c.out, "daemon stopped")
				return nil
			}
			time.Sleep(100 * time.Millisecond)
		}
		if *force && pid > 0 {
			if err := syscall.Kill(pid, syscall.SIGKILL); err == nil {
				fmt.Fprintf(c.out, "daemon (pid %d) killed; unfinished work becomes interrupted at the next start\n", pid)
				return nil
			}
		}
		return fail(exitInternal, "daemon did not stop within %s (use --force to kill it)", wait)
	case "status":
		var st engine.Status
		if err := c.client.Do(ctx, "GET", "/v1/status", nil, &st); err != nil {
			return err
		}
		return c.print(st, func() {
			tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
			state := "running"
			if st.Draining {
				state = "draining"
			}
			fmt.Fprintf(tw, "status\t%s\nversion\t%s (api %d)\npid\t%d\nuptime\t%s\nhome\t%s\nexecutions\t%d running, %d queued (max %d parallel, %d queued)\nsessions\t%d active (max %d)\nrequests\t%d active (max %d)\n",
				state, st.Version, st.API, st.PID, time.Since(st.StartedAt).Round(time.Second), st.Home, st.Running, st.Queued, st.MaxParallel, st.MaxQueue, st.ActiveSessions, st.Limits.MaxActiveSessions, st.ActiveRequests, st.Limits.MaxActiveRequests)
			tw.Flush()
		})
	}
	return fail(exitUsage, "unknown daemon command %q", sub)
}

// ---------- sessions ----------

func (c *cli) cmdSession(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop session start|list|end|update-config")
	}
	sub, rest := args[0], args[1:]
	ctx := context.Background()
	fs := newFlags("session " + sub)
	switch sub {
	case "start":
		agent := fs.String("agent", "", "agent name (e.g. claude-code, codex)")
		dev := fs.String("developer", os.Getenv("USER"), "developer identity")
		team := fs.String("team", "default", "team identity")
		ws := fs.String("workspace", ".", "workspace (project root or any directory below it)")
		if err := parse(fs, rest); err != nil {
			return err
		}
		if *agent == "" {
			return fail(exitUsage, "--agent is required")
		}
		root, err := projectRoot(*ws)
		if err != nil {
			return err
		}
		var s engine.Session
		if err := c.client.Do(ctx, "POST", "/v1/sessions", engine.StartSessionInput{Workspace: root, Agent: *agent, Developer: *dev, Team: *team}, &s); err != nil {
			return err
		}
		os.MkdirAll(filepath.Join(root, ".aheadloop"), 0o755)
		os.WriteFile(filepath.Join(root, ".aheadloop", ".gitignore"), []byte("*\n"), 0o644)
		if err := os.WriteFile(sessionFile(root), []byte(s.ID+"\n"), 0o600); err != nil {
			return err
		}
		return c.print(s, func() {
			fmt.Fprintf(c.out, "session %s started (agent %s, project %s)\nworkspace %s\n", s.ID, s.Agent, s.ProjectID, s.Workspace)
			if s.PolicyAtStart == "" {
				fmt.Fprintln(c.out, "warning: the project has no approved policy; verification is refused until a developer runs: aheadloop policy approve")
			} else {
				fmt.Fprintf(c.out, "policy %s\n", s.PolicyAtStart)
			}
		})
	case "list":
		if err := parse(fs, rest); err != nil {
			return err
		}
		var list []engine.Session
		if err := c.client.Do(ctx, "GET", "/v1/sessions", nil, &list); err != nil {
			return err
		}
		return c.print(list, func() {
			tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "SESSION\tSTATE\tAGENT\tDEVELOPER\tTEAM\tPROJECT\tBLOCKED\tWORKSPACE")
			for _, s := range list {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.State, s.Agent, s.Developer, s.Team, s.ProjectID, blocked(&s), s.Workspace)
			}
			tw.Flush()
		})
	case "update-config":
		return fail(exitUsage, "session update-config was removed: review with `aheadloop policy diff`, approve with `aheadloop policy approve`")
	case "end":
		id := fs.String("session", "", "session id (default: current workspace session)")
		cancelPending := fs.Bool("cancel-pending", false, "cancel the session's unfinished requests")
		if err := parse(fs, rest); err != nil {
			return err
		}
		sid, err := c.resolveSession(*id)
		if err != nil {
			return err
		}
		var s engine.Session
		if err := c.client.Do(ctx, "POST", "/v1/sessions/"+sid+"/end", api.SessionEnd{CancelPending: *cancelPending}, &s); err != nil {
			return err
		}
		if root, err := projectRoot(s.Workspace); err == nil {
			if b, _ := os.ReadFile(sessionFile(root)); strings.TrimSpace(string(b)) == s.ID {
				os.Remove(sessionFile(root))
			}
		}
		return c.print(s, func() {
			fmt.Fprintf(c.out, "session %s ended (blocked on verification: %s)\n", s.ID, blocked(&s))
		})
	}
	return fail(exitUsage, "unknown session command %q", sub)
}

// ---------- verification ----------

func (c *cli) cmdVerify(args []string) error {
	fs := newFlags("verify")
	sess := fs.String("session", "", "session id (default: current workspace session)")
	async := fs.Bool("async", false, "return immediately with the request id")
	checks := fs.String("checks", "", "comma-separated checks (default: all; dependencies are added)")
	timeout := fs.Duration("timeout", 0, "maximum time to wait for results (synchronous mode)")
	noReuse := fs.Bool("no-reuse", false, "execute every check: do not reuse completed results (in-flight sharing still applies)")
	fresh := fs.Bool("fresh-caches", false, "mount empty dependency caches for this request's executions (cold caches)")
	noCache := fs.Bool("no-cache", false, "both --no-reuse and --fresh-caches")
	key := fs.String("idempotency-key", "", "retry key (8-64 of [A-Za-z0-9_-]): a repeated submission with the same key returns the request the first one created")
	if err := parse(fs, args); err != nil {
		return err
	}
	sid, err := c.resolveSession(*sess)
	if err != nil {
		return err
	}
	var req engine.Request
	in := engine.SubmitInput{Session: sid, Checks: splitList(*checks), NoReuse: *noReuse || *noCache, FreshCaches: *fresh || *noCache, IdempotencyKey: *key}
	if err := c.client.Do(context.Background(), "POST", "/v1/requests", in, &req); err != nil {
		return err
	}
	if *async {
		return c.print(req, func() {
			fmt.Fprintf(c.out, "request %s accepted: snapshot %s (%d files), %d checks\n", req.ID, short(req.Snapshot), req.SnapshotFiles, len(req.Checks))
			c.policyWarning(&req)
			fmt.Fprintf(c.out, "wait with: aheadloop wait --request %s\n", req.ID)
		})
	}
	if !c.json {
		fmt.Fprintf(c.errOut, "request %s: snapshot %s, %d checks (policy %s)\n", req.ID, short(req.Snapshot), len(req.Checks), req.PolicyRevision)
		if req.PolicyMismatch {
			fmt.Fprintln(c.errOut, "warning: aheadloop.json differs from the approved policy; the approved checks were used (see: aheadloop policy diff)")
		}
	}
	return c.waitAndReport(req.ID, nil, false, *timeout)
}

func (c *cli) cmdWait(args []string) error {
	fs := newFlags("wait")
	sess := fs.String("session", "", "session id (default: current workspace session)")
	reqID := fs.String("request", "", "request id (default: the session's latest request)")
	checks := fs.String("checks", "", "comma-separated checks to wait for (default: all)")
	timeout := fs.Duration("timeout", 0, "give up waiting after this long (the request continues)")
	all := fs.Bool("all", false, "also wait for optional checks")
	if err := parse(fs, args); err != nil {
		return err
	}
	id := *reqID
	if id == "" {
		sid, err := c.resolveSession(*sess)
		if err != nil {
			return err
		}
		var s engine.Session
		if err := c.client.Do(context.Background(), "GET", "/v1/sessions/"+sid, nil, &s); err != nil {
			return err
		}
		if s.LastRequest == "" {
			return fail(exitUsage, "session %s has no requests (run: aheadloop verify)", sid)
		}
		id = s.LastRequest
	}
	return c.waitAndReport(id, splitList(*checks), *all, *timeout)
}

func (c *cli) waitAndReport(id string, checks []string, all bool, timeout time.Duration) error {
	ctx, stop := interruptible()
	defer stop()
	var res engine.WaitResult
	err := c.client.Do(ctx, "POST", "/v1/requests/"+id+"/wait", api.WaitBody{Checks: checks, All: all, TimeoutSeconds: int(timeout.Seconds())}, &res)
	if ctx.Err() != nil {
		fmt.Fprintf(c.errOut, "\nstopped waiting; request %s continues in the daemon (cancel with: aheadloop cancel --request %s)\n", id, id)
		return &exitErr{exitInterrupted, ""}
	}
	if err != nil {
		return err
	}
	if perr := c.print(res, func() { c.renderRequest(res.Request, checks) }); perr != nil {
		return perr
	}
	return requestExit(res, checks)
}

// requestExit maps a wait result to an exit code. only required
// checks (or explicitly listed ones) decide it: a failed optional check is
// reported but exits 0.
func requestExit(res engine.WaitResult, checks []string) error {
	r := res.Request
	switch res.Released {
	case "timeout":
		return &exitErr{exitIncomplete, ""}
	case "request_ended":
		return &exitErr{exitEnded, ""}
	}
	want := map[string]bool{}
	for _, c := range checks {
		want[c] = true
	}
	anyRequired := false
	for _, cs := range r.Checks {
		anyRequired = anyRequired || cs.Required
	}
	incomplete := false
	for _, cs := range r.Checks {
		if len(want) > 0 && !want[cs.Check] {
			continue
		}
		if len(want) == 0 && anyRequired && !cs.Required {
			continue
		}
		o := evidence.Outcome(cs.Status)
		if o.IsFailure() {
			return &exitErr{exitFailed, ""}
		}
		if o != evidence.Passed {
			incomplete = true
		}
	}
	if incomplete {
		return &exitErr{exitIncomplete, ""}
	}
	return nil
}

func (c *cli) policyWarning(r *engine.Request) {
	if r.PolicyMismatch {
		fmt.Fprintln(c.out, "warning: aheadloop.json differs from the approved policy; the approved checks are used (review: aheadloop policy diff)")
	}
}

func blocked(s *engine.Session) string {
	d := func(ms int64) string {
		return (time.Duration(ms) * time.Millisecond).Round(100 * time.Millisecond).String()
	}
	out := d(s.BlockedMs)
	if s.BlockedIntegrationMs > 0 {
		out += fmt.Sprintf(" (declared %s, integration %s)", d(s.BlockedDeclaredMs), d(s.BlockedIntegrationMs))
	}
	if s.Instrumentation == engine.InstrDeclared {
		out += " [declared waits only]"
	}
	return out
}

func readPID(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func (c *cli) renderRequest(r *engine.Request, only []string) {
	want := map[string]bool{}
	for _, x := range only {
		want[x] = true
	}
	fmt.Fprintf(c.out, "request %s  %s", r.ID, r.State)
	if r.Result != "" {
		fmt.Fprintf(c.out, " (required checks: %s)", r.Result)
	}
	fmt.Fprintf(c.out, "  snapshot %s  policy %s\n", short(r.Snapshot), r.PolicyRevision)
	if r.PolicyMismatch {
		fmt.Fprintln(c.out, "note: aheadloop.json differs from the approved policy; the approved checks were used (aheadloop policy diff)")
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "CHECK\tSTATUS\tREQUIRED\tSOURCE\tDURATION\tDETAIL")
	for _, cs := range r.Checks {
		if len(want) > 0 && !want[cs.Check] {
			continue
		}
		dur := ""
		if cs.DurationMs > 0 {
			dur = (time.Duration(cs.DurationMs) * time.Millisecond).Round(10 * time.Millisecond).String()
		}
		detail := cs.Reason
		source := cs.Disposition
		switch cs.Disposition {
		case engine.DispShared:
			detail = strings.TrimSpace("shared execution " + short(cs.AttemptID) + " " + detail)
		case engine.DispReused:
			if cs.Cache != nil && cs.Cache.Origin != nil {
				o := cs.Cache.Origin
				detail = fmt.Sprintf("result of execution %s (finished %s, took %s; not re-executed)", short(o.Attempt), o.FinishedAt.Local().Format("15:04:05"),
					(time.Duration(o.DurationMs) * time.Millisecond).Round(10*time.Millisecond))
			}
		}
		if cs.Cache != nil && (cs.Cache.Status == engine.CacheMiss || cs.Cache.Status == engine.CacheRejected || cs.Cache.Status == engine.CacheBypassed) {
			detail = strings.TrimSpace(detail + " [cache " + cs.Cache.Status + ": " + cs.Cache.Reason + "]")
		}
		for _, o := range cs.Outputs {
			detail = strings.TrimSpace(detail + fmt.Sprintf(" [published %s: %s %s, %s]", o.Name, o.Kind, shortDigest(o.Digest), human(o.Size)))
		}
		for _, u := range cs.Consumes {
			detail = strings.TrimSpace(detail + fmt.Sprintf(" [uses %s.%s %s at %s]", u.Producer, u.Output, shortDigest(u.Digest), u.Mount))
		}
		if source == "" {
			source = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%v\t%s\t%s\t%s\n", cs.Check, cs.Status, cs.Required, source, dur, detail)
	}
	tw.Flush()
	for _, cs := range r.Checks {
		if (len(want) > 0 && !want[cs.Check]) || !evidence.Outcome(cs.Status).IsFailure() {
			continue
		}
		label := ""
		if !cs.Required {
			label = " [optional: does not fail the request]"
		}
		fmt.Fprintf(c.out, "\n--- %s %s (exit %d)%s: last output ---\n%s\n--- full log: aheadloop logs --request %s --check %s\n", cs.Check, cs.Status, cs.ExitCode, label, lastLines(cs.Tail, 25), r.ID, cs.Check)
		if h := feedback.Hint(cs.Tail); h != "" {
			fmt.Fprintf(c.out, "hint: %s\n", h)
		}
	}
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (c *cli) cmdStatus(args []string) error {
	fs := newFlags("status")
	sess := fs.String("session", "", "session id (default: current workspace session)")
	reqID := fs.String("request", "", "show one request")
	limit := fs.Int("limit", 5, "number of recent requests")
	if err := parse(fs, args); err != nil {
		return err
	}
	ctx := context.Background()
	if *reqID != "" {
		var r engine.Request
		if err := c.client.Do(ctx, "GET", "/v1/requests/"+*reqID, nil, &r); err != nil {
			return err
		}
		return c.print(r, func() { c.renderRequest(&r, nil) })
	}
	sid, err := c.resolveSession(*sess)
	if err != nil {
		return err
	}
	var s engine.Session
	if err := c.client.Do(ctx, "GET", "/v1/sessions/"+sid, nil, &s); err != nil {
		return err
	}
	var reqs []*engine.Request
	if err := c.client.Do(ctx, "GET", "/v1/requests"+api.Query("session", sid, "limit", fmt.Sprint(*limit)), nil, &reqs); err != nil {
		return err
	}
	return c.print(map[string]any{"session": s, "requests": reqs}, func() {
		fmt.Fprintf(c.out, "session %s  %s  agent %s  developer %s  team %s\nproject %s  blocked on verification %s\n",
			s.ID, s.State, s.Agent, s.Developer, s.Team, s.ProjectID, blocked(&s))
		if s.Provider != "" {
			fmt.Fprintf(c.out, "integration %s (provider session %s, %d subagents)\n", s.Provider, s.ProviderSession, len(s.Children))
		}
		fmt.Fprintln(c.out)
		if len(reqs) == 0 {
			fmt.Fprintln(c.out, "no requests yet (run: aheadloop verify)")
		}
		for i, r := range reqs {
			if i == 0 {
				c.renderRequest(r, nil)
				fmt.Fprintln(c.out)
				continue
			}
			fmt.Fprintf(c.out, "earlier: %s  %s %s  snapshot %s  %s\n", r.ID, r.State, r.Result, short(r.Snapshot), r.CreatedAt.Local().Format(time.TimeOnly))
		}
	})
}

func (c *cli) cmdLogs(args []string) error {
	fs := newFlags("logs")
	reqID := fs.String("request", "", "request id (required)")
	check := fs.String("check", "", "check name (default: every check, last output)")
	tail := fs.Int64("tail-bytes", 0, "only the last N bytes")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *reqID == "" {
		return fail(exitUsage, "--request is required")
	}
	ctx := context.Background()
	if *check != "" {
		var text string
		if err := c.client.Do(ctx, "GET", "/v1/requests/"+*reqID+"/logs"+api.Query("check", *check, "tail_bytes", fmt.Sprint(*tail)), nil, &text); err != nil {
			return err
		}
		fmt.Fprint(c.out, text)
		return nil
	}
	var r engine.Request
	if err := c.client.Do(ctx, "GET", "/v1/requests/"+*reqID, nil, &r); err != nil {
		return err
	}
	for _, cs := range r.Checks {
		fmt.Fprintf(c.out, "=== %s: %s %s\n%s\n", cs.Check, cs.Status, cs.Reason, lastLines(cs.Tail, 10))
	}
	return nil
}

func (c *cli) cmdCancel(args []string) error {
	fs := newFlags("cancel")
	reqID := fs.String("request", "", "request id (required)")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *reqID == "" {
		return fail(exitUsage, "--request is required")
	}
	var r engine.Request
	if err := c.client.Do(context.Background(), "POST", "/v1/requests/"+*reqID+"/cancel", nil, &r); err != nil {
		return err
	}
	return c.print(r, func() { fmt.Fprintf(c.out, "request %s %s\n", r.ID, r.State) })
}

func (c *cli) cmdGate(args []string) error {
	fs := newFlags("gate")
	sess := fs.String("session", "", "session id (default: current workspace session)")
	snap := fs.String("snapshot", "", "evaluate a stored snapshot hash instead of the live workspace")
	reqID := fs.String("request", "", "evaluate one verification request (its snapshot and its own non-cacheable results)")
	wait := fs.Bool("wait", false, "wait for in-flight verification of this snapshot")
	timeout := fs.Duration("timeout", 0, "maximum time to wait")
	if err := parse(fs, args); err != nil {
		return err
	}
	sid := *sess
	if *reqID == "" || sid != "" {
		var err error
		if sid, err = c.resolveSession(*sess); err != nil {
			return err
		}
	}
	ctx, stop := interruptible()
	defer stop()
	var g engine.GateResult
	if err := c.client.Do(ctx, "POST", "/v1/gate", api.GateBody{Session: sid, Snapshot: *snap, Request: *reqID, Wait: *wait, TimeoutSeconds: int(timeout.Seconds())}, &g); err != nil {
		if ctx.Err() != nil {
			return &exitErr{exitInterrupted, ""}
		}
		return err
	}
	if err := c.print(g, func() {
		what, pol := g.Mode, "policy "+g.PolicyRevision
		if g.Snapshot != "" {
			what += " " + short(g.Snapshot)
		}
		if g.PolicyRevision == "" {
			pol = "no approved policy"
		}
		fmt.Fprintf(c.out, "gate %s for %s (%s)\n", strings.ToUpper(string(g.State)), what, pol)
		for _, p := range g.Problems {
			fmt.Fprintln(c.out, "problem: "+p)
		}
		if g.PolicyMismatch {
			fmt.Fprintln(c.out, "note: aheadloop.json differs from the approved policy; the approved policy was evaluated (aheadloop policy diff)")
		}
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "REQUIRED CHECK\tSTATUS\tDETAIL")
		for _, v := range g.Verdicts {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", v.Check, v.Status, v.Reason)
		}
		tw.Flush()
		if g.State == gate.Unknown {
			fmt.Fprintln(c.out, "no complete evidence for this exact workspace state; run: aheadloop verify")
		}
		fmt.Fprintln(c.out, "note: "+g.Advisory)
	}); err != nil {
		return err
	}
	switch g.State {
	case gate.Passed:
		return nil
	case gate.Failed:
		return &exitErr{exitFailed, ""}
	}
	return &exitErr{exitIncomplete, ""}
}

func (c *cli) cmdEvents(args []string) error {
	fs := newFlags("events")
	sess := fs.String("session", "", "filter by session")
	reqID := fs.String("request", "", "filter by request")
	typ := fs.String("type", "", "filter by event type or type prefix (e.g. agent)")
	limit := fs.Int("limit", 50, "number of events")
	after := fs.Int64("after", -1, "cursor: only events with a sequence number above this (oldest first)")
	if err := parse(fs, args); err != nil {
		return err
	}
	q := api.Query("session", *sess, "request", *reqID, "type", *typ, "limit", fmt.Sprint(*limit))
	var evs []events.Event
	var page events.Page
	if *after >= 0 {
		if q == "" {
			q = "?"
		} else {
			q += "&"
		}
		q += "after=" + fmt.Sprint(*after)
		if err := c.client.Do(context.Background(), "GET", "/v1/events"+q, nil, &page); err != nil {
			return err
		}
		evs = page.Events
	} else if err := c.client.Do(context.Background(), "GET", "/v1/events"+q, nil, &evs); err != nil {
		return err
	}
	var out any = evs
	if *after >= 0 {
		out = page
	}
	return c.print(out, func() {
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		for _, e := range evs {
			detail := []string{}
			for _, k := range []string{"outcome", "released", "state", "decision", "kind", "reason", "blocked_ms", "queue_ms", "trigger"} {
				if v, ok := e.Data[k]; ok && fmt.Sprint(v) != "" {
					detail = append(detail, fmt.Sprintf("%s=%v", k, v))
				}
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Seq, e.Time.Local().Format("15:04:05.000"), e.Type, short(e.Session), short(e.Request), e.Check, strings.Join(detail, " "))
		}
		tw.Flush()
		if *after >= 0 {
			fmt.Fprintf(c.out, "next cursor: %d", page.Next)
			if page.Gap {
				fmt.Fprint(c.out, " (events before this page were already evicted)")
			}
			fmt.Fprintln(c.out)
		}
	})
}

// builderLimits returns the resource-limited builder selection: both
// limits or none.
func builderLimits(name string, cpus float64, memMB int) executor.BuilderLimits {
	if cpus <= 0 || memMB <= 0 {
		return executor.BuilderLimits{}
	}
	return executor.BuilderLimits{Name: name, CPUs: cpus, MemoryMB: memMB}
}
