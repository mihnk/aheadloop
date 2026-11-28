package main

// Distributed operation commands: server, worker, remote.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
	"github.com/mihnk/aheadloop/internal/remote"
	"github.com/mihnk/aheadloop/internal/server"
	"github.com/mihnk/aheadloop/internal/worker"
)

const exitAuth = 9 // remote: authentication or authorization refused

// setupClient selects standalone (local daemon socket) or remote (central
// server) operation from the client configuration.
func (c *cli) setupClient() error {
	name := remote.ConfigPath(c.paths.Home)
	cfg, found, err := remote.LoadClientConfig(name)
	if err != nil {
		return fail(exitUsage, "client configuration: %v", err)
	}
	if !found || cfg.Mode == remote.ModeStandalone {
		return nil
	}
	conn, err := remote.Dial(cfg)
	if err != nil {
		return fail(exitAuth, "%v", err)
	}
	c.remote = remote.NewClient(conn)
	c.remote.IndexDir = filepath.Join(c.paths.Home, "sync")
	c.remoteCfg = cfg
	c.client = c.remote
	return nil
}

func (c *cli) requireLocal(what string) error {
	if c.remote != nil {
		return fail(exitUsage, "%s is not available in remote mode (client configuration %s); the central server owns it", what, c.remoteCfg.Path())
	}
	return nil
}

// ---------- server ----------

func (c *cli) cmdServer(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop server init|start|credential|status")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "init":
		fs := newFlags("server init")
		dir := fs.String("dir", "", "directory for the server's PKI, state and configuration (created)")
		hosts := fs.String("hosts", "localhost,127.0.0.1", "comma-separated DNS names and IP addresses clients and workers use")
		listen := fs.String("listen", "127.0.0.1:8443", "listen address")
		if err := parse(fs, rest); err != nil {
			return err
		}
		if *dir == "" {
			return fail(exitUsage, "--dir is required")
		}
		abs, _ := filepath.Abs(*dir)
		if err := pki.Init(filepath.Join(abs, "pki"), splitList(*hosts), 397); err != nil {
			return fail(exitUsage, "%v", err)
		}
		cfg := map[string]any{"listen": *listen, "home": "state", "pki": "pki"}
		b, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(filepath.Join(abs, "server.json"), append(b, '\n'), 0o600); err != nil {
			return err
		}
		return c.print(map[string]string{"config": filepath.Join(abs, "server.json"), "pki": filepath.Join(abs, "pki")}, func() {
			fmt.Fprintf(c.out, "server initialised in %s\n  configuration: server.json (listen %s)\n  PKI:           pki/ (CA key: pki/%s — keep it off agent machines)\n", abs, *listen, pki.CAKey)
			fmt.Fprintf(c.out, "next: issue credentials, e.g.\n  aheadloop server credential issue --config %s --role worker --name w1 --out DIR\n", filepath.Join(abs, "server.json"))
		})
	case "start", "run":
		fs := newFlags("server start")
		cfgPath := fs.String("config", "", "server.json")
		if err := parse(fs, rest); err != nil {
			return err
		}
		cfg, err := server.LoadConfig(*cfgPath)
		if err != nil {
			return fail(exitUsage, "%v", err)
		}
		logger := log.New(c.errOut, "aheadloop-server ", log.LstdFlags)
		return server.Run(cfg, version, logger)
	case "credential", "credentials":
		return c.cmdCredential(rest)
	case "status":
		return c.cmdRemote([]string{"status"})
	}
	return fail(exitUsage, "unknown server command %q", sub)
}

// cmdCredential provisions identities. It works on the server's PKI
// directory directly (offline administration on the server host), never
// over the network, so the CA key never leaves the server.
func (c *cli) cmdCredential(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop server credential issue|list|revoke --config server.json")
	}
	sub, rest := args[0], args[1:]
	fs := newFlags("server credential " + sub)
	cfgPath := fs.String("config", "", "server.json")
	role := fs.String("role", "", "admin | developer | ci | worker | observer")
	name := fs.String("name", "", "identity name (worker id, developer or agent name); a name keeps the role it was first issued with")
	projects := fs.String("project", "", "comma-separated projects (or *) the identity may access; a ci credential names exactly one project")
	approve := fs.Bool("allow-approve", false, "developer only: may approve policies of its projects (explicit exception)")
	days := fs.Int("days", 90, "validity in days")
	out := fs.String("out", "", "directory for the credential bundle (ca.pem, cert.pem, key.pem and a configuration file)")
	serverURL := fs.String("server", "", "server URL written into the bundle's configuration (default: https://<listen>)")
	if err := parse(fs, rest); err != nil {
		return err
	}
	cfg, err := server.LoadConfig(*cfgPath)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	switch sub {
	case "issue":
		var perms []string
		if *approve {
			perms = []string{pki.PermApprove}
		}
		if *out == "" {
			return fail(exitUsage, "--out is required")
		}
		dst, _ := filepath.Abs(*out)
		id, err := pki.Issue(cfg.PKI, pki.IssueInput{Role: *role, Name: *name, Projects: splitList(*projects), Permissions: perms, Days: *days, Out: dst})
		if err != nil {
			return fail(exitUsage, "%v", err)
		}
		url := *serverURL
		if url == "" {
			url = "https://" + cfg.Listen
		}
		var file string
		var doc any
		switch id.Role {
		case pki.RoleWorker:
			file = "worker.json"
			doc = map[string]any{"server": url, "ca": pki.BundleCA, "cert": pki.BundleCert, "key": pki.BundleKey, "home": "state", "slots": 2, "cpus": 2, "memory_mb": 4096}
		default:
			file = "client.json"
			doc = map[string]any{"mode": remote.ModeRemote, "server": url, "ca": pki.BundleCA, "cert": pki.BundleCert, "key": pki.BundleKey}
		}
		b, _ := json.MarshalIndent(doc, "", "  ")
		os.WriteFile(filepath.Join(dst, file), append(b, '\n'), 0o600)
		return c.print(id, func() {
			fmt.Fprintf(c.out, "issued %s credential %s (serial %s, valid until %s)\n  bundle: %s (%s)\n", id.Role, id.Name, id.Serial[:12], id.NotAfter.Format("2006-01-02"), dst, file)
			if id.Role == pki.RoleAdmin {
				fmt.Fprintln(c.out, "  this is an administrator credential: keep it out of agent workspaces and agent-readable homes")
			}
		})
	case "list":
		ids, err := pki.List(cfg.PKI)
		if err != nil {
			return err
		}
		return c.print(ids, func() {
			rows := [][]string{{"NAME", "ROLE", "PROJECTS", "SERIAL", "EXPIRES", "STATE"}}
			for _, id := range ids {
				state := "active"
				if id.Revoked {
					state = "revoked"
				} else if time.Now().After(id.NotAfter) {
					state = "expired"
				}
				rows = append(rows, []string{id.Name, id.Role, strings.Join(id.Projects, ","), id.Serial[:12], id.NotAfter.Format("2006-01-02"), state})
			}
			table(c.out, rows)
		})
	case "revoke":
		n, err := pki.Revoke(cfg.PKI, *name)
		if err != nil {
			return err
		}
		if n == 0 {
			return fail(exitUsage, "no active credential %q", *name)
		}
		return c.print(map[string]int{"revoked": n}, func() {
			fmt.Fprintf(c.out, "revoked %d credential(s) of %s (effective on the next request)\n", n, *name)
		})
	}
	return fail(exitUsage, "unknown credential command %q", sub)
}

// ---------- worker ----------

func (c *cli) cmdWorker(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop worker start --config worker.json | worker list | worker status [ID]")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "start", "run":
		fs := newFlags("worker start")
		cfgPath := fs.String("config", "", "worker.json")
		if err := parse(fs, rest); err != nil {
			return err
		}
		cfg, err := worker.LoadConfig(*cfgPath)
		if err != nil {
			return fail(exitUsage, "%v", err)
		}
		logger := log.New(c.errOut, "aheadloop-worker ", log.LstdFlags)
		w, err := worker.New(cfg, version, logger)
		if err != nil {
			return fail(exitUsage, "%v", err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		if err := w.Run(ctx); err != nil {
			if remote.IsAuth(err) || strings.Contains(err.Error(), "refused") {
				return fail(exitAuth, "%v", err)
			}
			return err
		}
		return nil
	case "drain", "disable", "enable":
		if c.remote == nil {
			return fail(exitUsage, "worker %s needs remote mode (an administrator credential for the central server)", sub)
		}
		fs := newFlags("worker " + sub)
		reason := fs.String("reason", "", "recorded with the change")
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return fail(exitUsage, "usage: aheadloop worker %s WORKER [--reason TEXT]", sub)
		}
		id := rest[0]
		if err := parse(fs, rest[1:]); err != nil {
			return err
		}
		var w protocol.WorkerInfo
		if err := c.client.Do(context.Background(), "POST", "/v1/workers/"+id+"/"+sub, map[string]string{"reason": *reason}, &w); err != nil {
			return err
		}
		return c.print(w, func() { printWorker(c, w) })
	case "inspect":
		sub = "status"
		fallthrough
	case "list", "status":
		if c.remote == nil {
			return fail(exitUsage, "worker %s needs remote mode (a client configuration for the central server)", sub)
		}
		var ws []protocol.WorkerInfo
		if err := c.client.Do(context.Background(), "GET", "/v1/workers", nil, &ws); err != nil {
			return err
		}
		if sub == "status" && len(rest) > 0 {
			for _, w := range ws {
				if w.ID == rest[0] {
					return c.print(w, func() { printWorker(c, w) })
				}
			}
			return fail(exitUsage, "no worker %q", rest[0])
		}
		return c.print(ws, func() {
			rows := [][]string{{"WORKER", "STATE", "RESERVED SLOTS", "RESERVED CPUS", "RESERVED MEMORY", "PLATFORM", "RUNTIME", "BUILDER", "DONE", "LOST", "LAST HEARTBEAT"}}
			for _, w := range ws {
				b := "-"
				if w.Capabilities.Build.Executor != "" {
					b = "yes"
					if w.Capabilities.BuilderLimits.Enforced() {
						b = fmt.Sprintf("limited (%g cpu, %d MB)", w.Capabilities.BuilderLimits.CPUs, w.Capabilities.BuilderLimits.MemoryMB)
					}
				}
				rows = append(rows, []string{w.ID, w.State, fmt.Sprintf("%d/%d", w.UsedSlots, w.Capabilities.Slots), fmt.Sprintf("%.1f/%.1f", w.UsedCPUs, w.Capabilities.CPUs),
					fmt.Sprintf("%d/%d MB", w.UsedMemoryMB, w.Capabilities.MemoryMB), strings.Join(w.Capabilities.Platforms, ","), w.Capabilities.Environment.Runtime, b,
					fmt.Sprint(w.Completed), fmt.Sprint(w.Lost), ago(w.LastHeartbeat)})
			}
			table(c.out, rows)
		})
	}
	return fail(exitUsage, "unknown worker command %q", sub)
}

func printWorker(c *cli, w protocol.WorkerInfo) {
	fmt.Fprintf(c.out, "worker %s: %s %s\n  instance %s, version %s, protocol %s\n  reserved: slots %d/%d, cpus %.1f/%.1f, memory %d/%d MB (configured allocatable capacity)\n  platforms %s, runtime %s, profile %s\n  environment class %s\n",
		w.ID, w.State, w.Reason, w.Instance, w.Version, w.Protocol, w.UsedSlots, w.Capabilities.Slots, w.UsedCPUs, w.Capabilities.CPUs, w.UsedMemoryMB, w.Capabilities.MemoryMB,
		strings.Join(w.Capabilities.Platforms, ","), w.Capabilities.Environment.Runtime, w.Capabilities.Environment.Profile, w.Class)
	if o := w.Capabilities.Observed; o != nil {
		fmt.Fprintf(c.out, "  observed host: load1 %.2f, memory available %d MB (measured %s)\n", o.Load1, o.MemAvailableMB, ago(o.MeasuredAt))
	} else {
		fmt.Fprintln(c.out, "  observed host utilization: not measurable on this worker")
	}
	if w.Admin != "" {
		fmt.Fprintf(c.out, "  administrative state: %s (%s)\n", w.Admin, w.AdminReason)
	}
	fmt.Fprintf(c.out, "  store free %s, caches %s of %s, locality: %d input trees advertised\n", humanBytes(w.Capabilities.StoreFreeBytes), humanBytes(w.Capabilities.CacheBytes), humanBytes(w.Capabilities.CacheMaxBytes), w.LocalityTrees)
	if w.Capabilities.Build.Executor != "" {
		fmt.Fprintf(c.out, "  builder %s (%s), limits %+v\n", w.Capabilities.Build.Runtime, w.Capabilities.Build.Profile, w.Capabilities.BuilderLimits)
	} else {
		fmt.Fprintln(c.out, "  builder: none")
	}
	fmt.Fprintf(c.out, "  completed %d, lost %d, stale results rejected %d, active %v\n", w.Completed, w.Lost, w.StaleRejected, w.Active)
}

func table(w io.Writer, rows [][]string) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
}

// ---------- remote ----------

func (c *cli) cmdRemote(args []string) error {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	if sub == "sync" {
		// Diagnostics: capture, upload what is missing and register the
		// current workspace snapshot for the session; prints the transfer.
		if c.remote == nil {
			return fail(exitUsage, "remote sync needs remote mode")
		}
		fs := newFlags("remote sync")
		id := fs.String("session", "", "session id (default: current workspace session)")
		full := fs.Bool("full", false, "read every file (authoritative; default: reuse indexed digests of unchanged files)")
		if err := parse(fs, args[1:]); err != nil {
			return err
		}
		sid, err := c.resolveSession(*id)
		if err != nil {
			return err
		}
		st, err := c.remote.SyncWith(context.Background(), sid, *full)
		if err != nil {
			return err
		}
		return c.print(st, func() {
			fmt.Fprintf(c.out, "snapshot %s: %d files (%d read), %d bytes, %d objects; %d missing, %d bytes uploaded (hash %.1f ms, transfer %.1f ms)\n",
				st.Snapshot[:12], st.Files, st.FilesRead, st.Bytes, st.Objects, st.Missing, st.UploadedBytes, st.HashMs, st.TransferMs)
		})
	}
	if sub != "status" {
		return fail(exitUsage, "usage: aheadloop remote status | remote sync")
	}
	if c.remote == nil {
		return c.print(map[string]string{"mode": remote.ModeStandalone, "config": remote.ConfigPath(c.paths.Home)}, func() {
			fmt.Fprintf(c.out, "mode: standalone (no remote client configuration at %s)\n", remote.ConfigPath(c.paths.Home))
		})
	}
	var who protocol.WhoAmI
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := c.client.Do(ctx, "GET", "/v1/whoami", nil, &who)
	if err != nil {
		return err
	}
	var st map[string]any
	c.client.Do(ctx, "GET", "/v1/status", nil, &st) // engine status (best effort; readers only)
	out := map[string]any{"mode": remote.ModeRemote, "server": c.remoteCfg.Server, "config": c.remoteCfg.Path(), "identity": who,
		"client_protocol": protocol.ClientV1, "compatible": contains(who.Protocols, protocol.ClientV1), "server_status": st}
	return c.print(out, func() {
		fmt.Fprintf(c.out, "mode: remote (%s)\nserver: %s, version %s, protocols %s\nidentity: %s (%s), projects %s, expires %s\n",
			c.remoteCfg.Path(), c.remoteCfg.Server, who.ServerVersion, strings.Join(who.Protocols, " "), who.Name, who.Role, strings.Join(who.Projects, ","), who.NotAfter.Format("2006-01-02"))
		if !contains(who.Protocols, protocol.ClientV1) {
			fmt.Fprintf(c.out, "warning: the server does not offer %s; upgrade the client or server\n", protocol.ClientV1)
		}
	})
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// remoteExit maps remote refusals to exit codes.
func remoteExit(err error) (int, bool) {
	var ae *api.Error
	if errors.As(err, &ae) {
		switch ae.Code {
		case protocol.CodeUnauthenticated, protocol.CodeForbidden:
			return exitAuth, true
		case protocol.CodeUnsupported:
			return exitUsage, true
		case protocol.CodeCapacity:
			return exitRejected, true
		}
	}
	return 0, false
}

func humanBytes(n int64) string {
	switch {
	case n <= 0:
		return "-"
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KiB", n>>10)
}
