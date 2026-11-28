package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/snapshot"
)

// planned is one check's verification identity for a snapshot under an
// approved policy revision (docs/architecture/VERIFICATION_IDENTITY.md).
// A pending check (it consumes an artifact or runs in a built image) has no
// identity until its producers finished: it is finalised from what they
// published (finalize).
type planned struct {
	def      config.Resolved
	env      evidence.Environment
	inputs   evidence.Inputs
	identity string // empty while pending
	pending  bool
	mounts   []CacheUse
	reusable bool  // eligible for completed-result reuse
	bytes    int64 // content bytes in the check's source scope (placement hint)
}

// producerSet returns the checks whose published artifacts (or image) the
// check consumes: they enter its identity by content, not by identity.
func producerSet(def config.Resolved) map[string]bool {
	out := map[string]bool{}
	for _, u := range def.Uses {
		out[u.Producer] = true
	}
	if def.ImageFrom != "" {
		out[def.ImageFrom] = true
	}
	return out
}

// sourceSet is the part of the snapshot a check can read: its declared
// inputs; for an image build without declared inputs, its build context.
func sourceSet(def config.Resolved) []string {
	if len(def.Inputs) > 0 {
		return def.Inputs
	}
	if def.IsImage() && def.Build.Context != "." {
		return []string{def.Build.Context + "/"}
	}
	return nil
}

// plan computes the identity of every check in checks (which must contain
// the transitive dependencies of each). The identity covers the project,
// the approved revision, the resolved check definition, the source inputs
// (the whole snapshot, or the declared inputs only), the execution
// environment and the identities of its ordering dependencies; consumers of
// artifacts are pending until their producers finish. Image environments
// come from envs (resolved outside the loop); builds use buildEnv. A check
// whose environment is missing gets no plan.
func plan(project, revision string, checks []config.Resolved, m snapshot.Manifest, snap string, envs map[string]evidence.Environment, buildEnv *evidence.Environment) map[string]*planned {
	return planWith(project, revision, checks, m, snap, func(def config.Resolved) (evidence.Environment, bool) {
		switch {
		case def.IsImage():
			if buildEnv == nil {
				return evidence.Environment{}, false
			}
			return *buildEnv, true
		case def.ImageFrom != "":
			return evidence.Environment{ImageRef: "image_from:" + def.ImageFrom}, true
		}
		e, ok := envs[def.Image]
		return e, ok
	})
}

// envFunc gives a check's execution environment (per check, from the
// environment class chosen for its platform requirement).
type envFunc func(def config.Resolved) (evidence.Environment, bool)

// planWith is plan with an explicit environment per check.
func planWith(project, revision string, checks []config.Resolved, m snapshot.Manifest, snap string, envOf envFunc) map[string]*planned {
	byName := map[string]config.Resolved{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	out := map[string]*planned{}
	visiting := map[string]bool{}
	var visit func(name string) *planned
	visit = func(name string) *planned {
		if p, ok := out[name]; ok {
			return p
		}
		def, ok := byName[name]
		if !ok || visiting[name] {
			return nil // unknown check or a cycle (rejected by config validation)
		}
		// image_from: the image is the producer's output, known when it
		// finished (the environment carries the runtime class, if known).
		env, eok := envOf(def)
		if !eok {
			return nil
		}
		visiting[name] = true
		defer delete(visiting, name)
		in := evidence.Inputs{Schema: evidence.IdentitySchema, Project: project, Policy: revision, Check: def.Name,
			CheckDigest: def.Digest(), Environment: env}
		var scopeBytes int64
		if set := sourceSet(def); len(set) == 0 {
			in.Source, in.SourceDigest, in.SourceFiles = evidence.SourceSnapshot, snap, len(m.Entries)
			scopeBytes = m.Bytes
		} else {
			is := snapshot.NewInputSet(set)
			in.Source = evidence.SourceDeclared
			in.SourceDigest, in.SourceFiles = is.Digest(m)
			for _, en := range m.Entries {
				if is.Match(en.Path) {
					scopeBytes += en.Size
				}
			}
		}
		pending := def.Pending()
		prods := producerSet(def)
		for _, d := range def.DependsOn {
			up := visit(d)
			if up == nil {
				return nil // a dependency cannot be identified: neither can this check
			}
			if prods[d] {
				continue // enters by content when finalised
			}
			if up.pending {
				pending = true
				continue
			}
			if in.Upstream == nil {
				in.Upstream = map[string]string{}
			}
			in.Upstream[d] = up.identity
		}
		p := &planned{def: def, env: env, inputs: in, pending: pending, reusable: len(def.ReuseProblems()) == 0 && executor.ProfileReusable(env.Profile), bytes: scopeBytes}
		if !pending {
			p.identity = in.Identity()
			p.mounts = cacheUses(project, def, env, m)
		}
		out[name] = p
		return p
	}
	for _, c := range checks {
		visit(c.Name)
	}
	return out
}

// cacheUses resolves the caches a check mounts. A project-scoped cache's
// instance is selected by the project, the cache declaration, the image
// (toolchain) and platform and the content of its key files, so a
// toolchain or lockfile change starts a different instance; nothing is
// shared across projects.
func cacheUses(project string, def config.Resolved, env evidence.Environment, m snapshot.Manifest) []CacheUse {
	var out []CacheUse
	for _, c := range def.Caches {
		u := CacheUse{Name: c.Name, Path: c.Path, Scope: c.Scope, Writers: c.Writers, ReadOnly: c.ReadOnly, MaxMB: c.MaxMB}
		if c.Scope == config.ScopeProject {
			h := sha256.New()
			fmt.Fprintf(h, "aheadloop/cache/v1\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00", project, c.Name, c.Path, c.Writers, env.Executor, env.ImageID, env.Platform)
			for _, f := range c.KeyFiles {
				d := "absent"
				for _, e := range m.Entries {
					if e.Path == f && e.Type == "file" {
						d = e.Digest
					}
				}
				fmt.Fprintf(h, "%s=%s\x00", f, d)
			}
			u.Instance = hex.EncodeToString(h.Sum(nil))[:24]
		}
		out = append(out, u)
	}
	return out
}

// cacheDir is the host directory of a project-scoped cache instance. Every
// component is validated (project and cache names by the configuration,
// the instance is hex), so the path stays under home/caches/v2.
func (e *Engine) cacheDir(project string, u CacheUse) string {
	return filepath.Join(e.o.Home, "caches", cacheLayout, project, u.Name, u.Instance)
}

// cacheLayout is the directory of the current cache layout under home/caches;
// anything else there is a legacy cache directory.
const cacheLayout = "v2"
