package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/engine"
)

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// cmdArtifacts: ls, inspect, export, prune. Everything goes through
// the daemon, which owns the object store and knows what is referenced.
func (c *cli) cmdArtifacts(args []string) error {
	if len(args) == 0 {
		return fail(exitUsage, "usage: aheadloop artifacts ls|inspect|export|prune")
	}
	sub, rest := args[0], args[1:]
	ctx := context.Background()
	switch sub {
	case "ls", "list":
		fs := newFlags("artifacts ls")
		project := fs.String("project", "", "only this project")
		check := fs.String("check", "", "only artifacts of this check")
		limit := fs.Int("limit", 50, "maximum entries")
		if err := parse(fs, rest); err != nil {
			return err
		}
		var as []engine.ArtifactRecord
		if err := c.client.Do(ctx, "GET", "/v1/artifacts"+api.Query("project", *project, "check", *check, "limit", fmt.Sprint(*limit)), nil, &as); err != nil {
			return err
		}
		return c.print(as, func() {
			if len(as) == 0 {
				fmt.Fprintln(c.out, "no artifacts (a check publishes its declared outputs when it passes)")
				return
			}
			tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tPROJECT\tCHECK\tOUTPUT\tKIND\tDIGEST\tSIZE\tFILES\tCREATED")
			for _, a := range as {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n", a.ID, a.ProjectID, a.Check, a.Name, a.Kind, shortDigest(a.Digest), human(a.Size), a.Files, ago(a.CreatedAt))
			}
			tw.Flush()
		})
	case "inspect", "show":
		if len(rest) != 1 {
			return fail(exitUsage, "usage: aheadloop artifacts inspect ID")
		}
		var d engine.ArtifactDetail
		if err := c.client.Do(ctx, "GET", "/v1/artifacts/"+rest[0], nil, &d); err != nil {
			return err
		}
		return c.print(d, func() {
			rows := [][2]string{
				{"artifact", d.ID}, {"output", d.Check + "." + d.Name + " (" + d.Kind + ")"}, {"digest", d.Digest},
				{"size", fmt.Sprintf("%s, %d files", human(d.Size), d.Files)}, {"present", fmt.Sprint(d.Present)},
				{"project", d.ProjectID}, {"policy", d.Policy}, {"platform", d.Platform},
				{"produced by", "execution " + d.Attempt + " (evidence " + d.Evidence + ")"}, {"created", d.CreatedAt.Local().Format(time.RFC3339)},
			}
			if d.Kind == "image" || d.Image != "" {
				if d.Image != "" {
					rows = append(rows, [2]string{"local tag", d.Image})
				}
				rows = append(rows, [2]string{"builder", d.Builder})
				if d.Worker != "" {
					rows = append(rows, [2]string{"built on worker", d.Worker})
				}
				if id := d.ImageIdentity; id != nil {
					rows = append(rows, [2]string{"identity kind", id.Kind})
					for _, kv := range [][2]string{{"local image id", id.LocalID}, {"index digest", id.IndexDigest}, {"manifest digest", id.ManifestDigest}, {"config digest", id.ConfigDigest}, {"attestations", id.Attestations}} {
						if kv[1] != "" {
							rows = append(rows, kv)
						}
					}
				}
				if d.ProvenanceObject != "" {
					rows = append(rows, [2]string{"provenance", "object " + shortDigest(d.ProvenanceObject) + " (metadata, not identity)"})
				}
				if d.TransferObject != "" {
					rows = append(rows, [2]string{"portable copy", "image archive " + shortDigest(d.TransferDigest) + " in the object store"})
				}
				for _, b := range d.BaseImages {
					rows = append(rows, [2]string{"base image", b.Ref + " " + shortDigest(b.ID)})
				}
			}
			rows = append(rows, [2]string{"consumed by", fmt.Sprintf("%d requests %s", len(d.Consumers), strings.Join(d.Consumers, " "))})
			tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
			for _, r := range rows {
				fmt.Fprintf(tw, "%s\t%s\n", r[0], r[1])
			}
			tw.Flush()
			if len(d.Entries) > 0 {
				fmt.Fprintln(c.out, "\nfiles:")
				for _, e := range d.Entries {
					fmt.Fprintln(c.out, "  "+e)
				}
				if d.More > 0 {
					fmt.Fprintf(c.out, "  … and %d more\n", d.More)
				}
			}
		})
	case "export":
		fs := newFlags("artifacts export")
		out := fs.String("output", "", "new file or directory path (must not exist)")
		if len(rest) == 0 {
			return fail(exitUsage, "usage: aheadloop artifacts export ID --output PATH")
		}
		id := rest[0]
		if err := parse(fs, rest[1:]); err != nil {
			return err
		}
		if *out == "" {
			return fail(exitUsage, "--output is required")
		}
		abs, err := filepath.Abs(*out)
		if err != nil {
			return err
		}
		if err := c.client.Do(ctx, "POST", "/v1/artifacts/"+id+"/export", api.ExportBody{Output: abs}, nil); err != nil {
			return err
		}
		return c.print(map[string]string{"artifact": id, "exported": abs}, func() { fmt.Fprintf(c.out, "exported %s to %s\n", id, abs) })
	case "prune":
		fs := newFlags("artifacts prune")
		dry := fs.Bool("dry-run", false, "show what would be removed")
		if err := parse(fs, rest); err != nil {
			return err
		}
		var items []engine.ArtifactPruneItem
		if err := c.client.Do(ctx, "POST", "/v1/artifacts/prune", api.PruneBody{DryRun: *dry}, &items); err != nil {
			return err
		}
		return c.print(items, func() {
			verb := "removed"
			if *dry {
				verb = "would remove"
			}
			for _, it := range items {
				fmt.Fprintf(c.out, "%s %s %s.%s (%s, %s): %s\n", verb, it.ID, it.Check, it.Name, it.Kind, human(it.Size), it.Reason)
			}
			fmt.Fprintf(c.out, "%s %d artifacts (artifacts still referenced by retained requests or stored results are kept)\n", verb, len(items))
		})
	}
	return fail(exitUsage, "unknown artifacts command %q (ls, inspect, export, prune)", sub)
}
