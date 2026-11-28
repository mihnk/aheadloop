package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
)

func human(b int64) string {
	const k = 1024
	switch {
	case b >= k*k*k:
		return fmt.Sprintf("%.1f GiB", float64(b)/(k*k*k))
	case b >= k*k:
		return fmt.Sprintf("%.1f MiB", float64(b)/(k*k))
	case b >= k:
		return fmt.Sprintf("%.1f KiB", float64(b)/k)
	}
	return fmt.Sprintf("%d B", b)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return time.Since(t).Round(time.Second).String() + " ago"
}

// cmdCache: status, ls, prune. Prune runs in the daemon, which knows
// what running executions use.
func (c *cli) cmdCache(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop cache status|ls|prune")
	}
	sub, rest := args[0], args[1:]
	ctx := context.Background()
	switch sub {
	case "status":
		if err := parse(newFlags("cache status"), rest); err != nil {
			return err
		}
		var st engine.CacheStorage
		if err := c.client.Do(ctx, "GET", "/v1/cache", nil, &st); err != nil {
			return err
		}
		return c.print(st, func() {
			l := st.Limits
			fmt.Fprintf(c.out, "Measured %s\n\n", st.MeasuredAt.Local().Format(time.RFC3339))
			tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "LAYER\tKIND\tCOUNT\tSIZE\tBOUND")
			fmt.Fprintf(tw, "snapshot objects\timmutable, content-addressed\t%d objects / %d snapshots\t%s\t%s\n", st.Objects.Objects, st.Snapshots, human(st.Objects.Bytes), human(l.ObjectsMaxBytes))
			fmt.Fprintf(tw, "completed results\timmutable evidence index (passed, reuse-eligible)\t%d entries (%d hits)\t-\t%d entries, %s\n", st.Results, st.ResultHits, l.MaxResults, l.ResultTTL)
			fmt.Fprintf(tw, "dependency caches\tmutable, project-scoped (never evidence)\t%d instances\t%s\t%s, unused > %s\n", st.DepCount, human(st.DepBytes), human(l.DependencyMaxBytes), l.DependencyTTL)
			tw.Flush()
			if st.Legacy > 0 {
				fmt.Fprintf(c.out, "\n%d snapshots use the legacy full-copy layout (read normally; removed by retention)\n", st.Legacy)
			}
			if st.Objects.Quarantined > 0 {
				fmt.Fprintf(c.out, "%d corrupted objects were quarantined since the daemon started (they are never used)\n", st.Objects.Quarantined)
			}
		})
	case "ls":
		fs := newFlags("cache ls")
		kind := fs.String("kind", "results", "results | deps")
		project := fs.String("project", "", "only this project")
		limit := fs.Int("limit", 50, "maximum entries")
		if err := parse(fs, rest); err != nil {
			return err
		}
		switch *kind {
		case "results":
			var rs []engine.ResultEntry
			if err := c.client.Do(ctx, "GET", "/v1/cache/results"+api.Query("project", *project, "limit", fmt.Sprint(*limit)), nil, &rs); err != nil {
				return err
			}
			return c.print(rs, func() {
				if len(rs) == 0 {
					fmt.Fprintln(c.out, "no completed-result entries (only checks with \"reuse\": \"result\" that passed are stored)")
					return
				}
				tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "PROJECT\tCHECK\tIDENTITY\tEXECUTION\tSTORED\tHITS\tLAST HIT\tEXPIRES")
				for _, r := range rs {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", r.ProjectID, r.Check, r.Identity[:12], short(r.Attempt), ago(r.CreatedAt), r.Hits, ago(r.LastHit), r.ExpiresAt.Local().Format("2006-01-02 15:04"))
				}
				tw.Flush()
			})
		case "deps":
			var st engine.CacheStorage
			if err := c.client.Do(ctx, "GET", "/v1/cache", nil, &st); err != nil {
				return err
			}
			return c.print(st.Instances, func() {
				if len(st.Instances) == 0 {
					fmt.Fprintln(c.out, "no dependency cache directories")
					return
				}
				tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "PROJECT\tCACHE\tINSTANCE\tWRITERS\tSIZE\tFILES\tLAST USED\tUSES\tSTATE")
				for _, i := range st.Instances {
					state := "idle"
					switch {
					case i.Legacy:
						state = "legacy (unused)"
					case i.InUse:
						state = "in use"
					}
					inst := i.Instance
					if inst == "" {
						inst = "-"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%s\t%d\t%s\n", i.Project, i.Cache, inst, i.Writers, human(i.Bytes), i.Files, ago(i.LastUsed), i.Uses, state)
				}
				tw.Flush()
			})
		}
		return fail(exitUsage, "--kind must be results or deps")
	case "prune":
		fs := newFlags("cache prune")
		dry := fs.Bool("dry-run", false, "show what would be removed; remove nothing")
		allResults := fs.Bool("all-results", false, "also remove every completed-result entry (evidence and history are kept)")
		allDeps := fs.Bool("all-deps", false, "also remove every dependency cache not in use (the next executions start cold)")
		if err := parse(fs, rest); err != nil {
			return err
		}
		var rep engine.PruneReport
		if err := c.client.Do(ctx, "POST", "/v1/cache/prune", engine.PruneInput{DryRun: *dry, AllResults: *allResults, AllDependencies: *allDeps}, &rep); err != nil {
			return err
		}
		return c.print(rep, func() {
			verb := "removed"
			if rep.DryRun {
				verb = "would remove"
			}
			if len(rep.Items) == 0 {
				fmt.Fprintf(c.out, "nothing to prune (%d objects scanned, %d referenced, %d newer than the grace period)\n", rep.Objects.Scanned, rep.Objects.Live, rep.Objects.Young)
			} else {
				tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "KIND\tNAME\tSIZE\tREASON")
				for _, it := range rep.Items {
					size := "-"
					if it.Bytes > 0 {
						size = human(it.Bytes)
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", it.Kind, it.Name, size, it.Reason)
				}
				tw.Flush()
				fmt.Fprintf(c.out, "%s %d items, %s\n", verb, len(rep.Items), human(rep.Bytes))
			}
			for _, k := range rep.Kept {
				fmt.Fprintf(c.out, "kept %s: %s\n", k.Name, k.Reason)
			}
			for _, e := range rep.Errors {
				fmt.Fprintf(c.errOut, "error: %s\n", e)
			}
		})
	}
	return fail(exitUsage, "unknown cache command %q (status, ls, prune)", sub)
}

// cmdConfig: migrate a version 1 aheadloop.json to version 2. Writing the
// file does not approve it: the approved policy changes only through
// aheadloop policy approve.
func (c *cli) cmdConfig(args []string) error {
	if len(args) == 0 || args[0] != "migrate" {
		return fail(exitUsage, "usage: aheadloop config migrate [--write] [--file aheadloop.json]")
	}
	fs := newFlags("config migrate")
	write := fs.Bool("write", false, "rewrite the file (default: print the migrated configuration)")
	file := fs.String("file", config.FileName, "configuration file")
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	cfg, _, err := config.Load(*file)
	if err != nil {
		return fail(exitUsage, "%v", err)
	}
	if cfg.Version == config.Version2 {
		fmt.Fprintf(c.errOut, "%s is already version 2\n", *file)
		return nil
	}
	out := config.Marshal(config.Migrate(*cfg))
	if _, err := config.Parse(out); err != nil {
		return fail(exitInternal, "migration produced an invalid configuration: %v", err)
	}
	if !*write {
		_, err := os.Stdout.Write(out)
		return err
	}
	if b, _ := os.ReadFile(*file); bytes.Equal(b, out) {
		return nil
	}
	tmp := *file + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, *file); err != nil {
		return err
	}
	abs, _ := filepath.Abs(*file)
	fmt.Fprintf(c.out, "migrated %s to version 2 (same meaning: no check opts into result reuse)\nreview and approve it: aheadloop policy diff && aheadloop policy approve\n", abs)
	return nil
}
