package config

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Check kinds.
const (
	// KindCommand runs a command in a container (the default).
	KindCommand = "command"
	// KindDependencies is a dependency-preparation phase: a command that may
	// use the network (to download dependencies pinned by a lockfile) and
	// whose declared outputs are published as immutable artifacts that
	// later checks consume read-only, without network access.
	KindDependencies = "dependencies"
	// KindImage builds a container image with the Docker/BuildKit builder.
	KindImage = "image"
)

// Output kinds of image builds.
const (
	ImageOutputImage = "image" // loaded into the local Docker image store
	ImageOutputOCI   = "oci"   // an OCI image layout tarball stored as a file artifact
)

// Limits of artifacts.
const (
	MaxOutputs        = 16
	MaxUses           = 16
	DefaultOutputMB   = 1024
	MaxOutputMB       = 16 << 10
	MaxBuildArgs      = 64
	MaxOutputExcludes = 32
)

// Output declares a path an execution produces, published as an immutable
// artifact after the execution passed.
type Output struct {
	Name    string   `json:"name"`
	Path    string   `json:"path"`              // relative to the workspace: a file, or a directory ("dist/")
	MaxMB   int      `json:"max_mb,omitempty"`  // size bound (default 1024)
	Exclude []string `json:"exclude,omitempty"` // patterns left out of the artifact (volatile metadata)
}

// Use declares an artifact a check consumes. It is mounted read-only at
// Path: relative paths are inside /workspace, absolute paths outside it.
type Use struct {
	Artifact string `json:"artifact"` // "<check>.<output>"
	Path     string `json:"path"`
}

// Build configures an image build (kind "image").
type Build struct {
	Context    string            `json:"context,omitempty"`    // directory in the snapshot (default ".")
	Dockerfile string            `json:"dockerfile,omitempty"` // relative to the context (default "Dockerfile")
	Target     string            `json:"target,omitempty"`
	Args       map[string]string `json:"args,omitempty"`
	Platform   string            `json:"platform,omitempty"` // e.g. linux/arm64; default: the builder's
	Output     string            `json:"output,omitempty"`   // image (default) | oci
	// Limits "enforced" requires that the check's cpus and memory_mb
	// bound the build: only a builder that enforces at most those limits
	// runs it (a resource-limited builder); otherwise the build is refused,
	// never run unbounded. Empty: limits are not enforced for builds.
	Limits string `json:"limits,omitempty"`
}

// BuildLimitsEnforced is the only value of build.limits.
const BuildLimitsEnforced = "enforced"

// ResolvedUse is a consumed artifact with its producer split out.
type ResolvedUse struct {
	Producer string `json:"producer"`
	Output   string `json:"output"`
	Path     string `json:"path"`
}

// ContainerPath is where the artifact appears inside the container.
func (u ResolvedUse) ContainerPath() string {
	if strings.HasPrefix(u.Path, "/") {
		return u.Path
	}
	return "/workspace/" + strings.TrimSuffix(u.Path, "/")
}

var (
	buildArgRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	targetRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	platformRE = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9_]+(/[a-z0-9]+)?$`)
)

// validateArtifacts checks kinds, outputs, uses, builds and image_from.
func (c *Config) validateArtifacts(v2 bool, add func(string, ...any)) {
	byName := map[string]Check{}
	for _, ch := range c.Checks {
		byName[ch.Name] = ch
	}
	for i, ch := range c.Checks {
		where := fmt.Sprintf("checks[%d] (%s)", i, ch.Name)
		uses := len(ch.Outputs) > 0 || len(ch.Uses) > 0 || ch.Build != nil || ch.ImageFrom != "" || ch.Kind != ""
		if uses && !v2 {
			add("%s: kind, outputs, uses, build and image_from need \"version\": 2", where)
			continue
		}
		kind := firstStr(ch.Kind, KindCommand)
		switch kind {
		case KindCommand, KindDependencies:
			if ch.Build != nil {
				add("%s: build is only valid for kind %q", where, KindImage)
			}
		case KindImage:
			if ch.Build == nil {
				add("%s: kind %q needs a build section", where, KindImage)
			}
			if len(ch.Run) > 0 || len(ch.Outputs) > 0 || len(ch.Uses) > 0 || len(ch.Caches) > 0 || ch.ImageFrom != "" || ch.Image != "" {
				add("%s: kind %q takes no run, outputs, uses, caches, image or image_from (the built image is the output)", where, KindImage)
			}
			if ch.Reuse == ReuseResult {
				add("%s: image builds are never reused (base images and build steps are not identified before the build)", where)
			}
		default:
			add("%s: kind must be %q, %q or %q", where, KindCommand, KindDependencies, KindImage)
		}
		if kind == KindDependencies {
			if len(ch.Outputs) == 0 {
				add("%s: kind %q needs at least one output (the prepared dependencies)", where, KindDependencies)
			}
			if len(ch.Inputs) == 0 {
				add("%s: kind %q needs declared inputs (the manifest and lockfile it installs from)", where, KindDependencies)
			}
		}
		if len(ch.Outputs) > MaxOutputs {
			add("%s: at most %d outputs", where, MaxOutputs)
		}
		outNames := map[string]bool{}
		for _, o := range ch.Outputs {
			if !idRE.MatchString(o.Name) || outNames[o.Name] {
				add("%s: output name %q is invalid or duplicated", where, o.Name)
			}
			outNames[o.Name] = true
			if !validRelPath(o.Path) || strings.ContainsAny(o.Path, "*?[") {
				add("%s: output %q path %q must be a relative file or directory path (no globs, no \"..\")", where, o.Name, o.Path)
			}
			if o.MaxMB < 0 || o.MaxMB > MaxOutputMB {
				add("%s: output %q max_mb must be between 1 and %d", where, o.Name, MaxOutputMB)
			}
			if len(o.Exclude) > MaxOutputExcludes {
				add("%s: output %q: at most %d exclude patterns", where, o.Name, MaxOutputExcludes)
			}
			for _, x := range o.Exclude {
				if _, err := path.Match(strings.TrimSuffix(x, "/"), "x"); err != nil || x == "" || strings.HasPrefix(x, "/") {
					add("%s: output %q exclude pattern %q is invalid", where, o.Name, x)
				} else if msg := recursiveGlob(x); msg != "" {
					add("%s: output %q exclude pattern %q: %s", where, o.Name, x, msg)
				}
			}
		}
		if len(ch.Uses) > MaxUses {
			add("%s: at most %d uses", where, MaxUses)
		}
		mounts := map[string]bool{}
		for _, u := range ch.Uses {
			prod, out, ok := strings.Cut(u.Artifact, ".")
			p, exists := byName[prod]
			switch {
			case !ok || !exists:
				add("%s: uses artifact %q: expected \"<check>.<output>\" of a declared check", where, u.Artifact)
			case prod == ch.Name:
				add("%s: uses its own output %q", where, u.Artifact)
			default:
				found := false
				for _, o := range p.Outputs {
					found = found || o.Name == out
				}
				if !found {
					add("%s: check %q declares no output %q", where, prod, out)
				}
			}
			rel := !strings.HasPrefix(u.Path, "/")
			if (rel && (!validRelPath(u.Path) || !validMountChars(u.Path))) || (!rel && !validMountPath(u.Path)) {
				add("%s: uses %q: path %q must be a relative workspace path or an absolute path outside /workspace and system directories, of letters, digits and . _ @ + - / only", where, u.Artifact, u.Path)
			}
			key := strings.TrimSuffix(u.Path, "/")
			if mounts[key] {
				add("%s: two artifacts mounted at %q", where, u.Path)
			}
			mounts[key] = true
		}
		if ch.ImageFrom != "" {
			p, ok := byName[ch.ImageFrom]
			if !ok || firstStr(p.Kind, KindCommand) != KindImage {
				add("%s: image_from %q must name a check of kind %q", where, ch.ImageFrom, KindImage)
			}
			if ch.Image != "" {
				add("%s: image and image_from are exclusive", where)
			}
		}
		if b := ch.Build; b != nil {
			ctx := firstStr(b.Context, ".")
			if ctx != "." && !validRelPath(ctx) {
				add("%s: build.context %q must be a relative directory", where, b.Context)
			}
			if df := firstStr(b.Dockerfile, "Dockerfile"); !validRelPath(df) || strings.HasSuffix(df, "/") {
				add("%s: build.dockerfile %q must be a relative file path", where, b.Dockerfile)
			}
			if b.Target != "" && !targetRE.MatchString(b.Target) {
				add("%s: build.target %q is invalid", where, b.Target)
			}
			if b.Platform != "" && !platformRE.MatchString(b.Platform) {
				add("%s: build.platform %q must look like os/arch[/variant]", where, b.Platform)
			}
			if b.Limits != "" && b.Limits != BuildLimitsEnforced {
				add("%s: build.limits must be %q or empty", where, BuildLimitsEnforced)
			}
			if b.Output != "" && b.Output != ImageOutputImage && b.Output != ImageOutputOCI {
				add("%s: build.output must be %q or %q", where, ImageOutputImage, ImageOutputOCI)
			}
			if len(b.Args) > MaxBuildArgs {
				add("%s: at most %d build args", where, MaxBuildArgs)
			}
			for k := range b.Args {
				if !buildArgRE.MatchString(k) {
					add("%s: build arg name %q is invalid", where, k)
				}
				if credentialName.MatchString(k) {
					add("%s: build arg %s looks like a credential; secrets are not passed to builds", where, k)
				}
			}
		}
	}
}

// producers returns the checks a check must run after: its depends_on,
// the producers of the artifacts it uses and the image it runs in.
func producers(ch Check) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, d := range ch.DependsOn {
		add(d)
	}
	for _, u := range ch.Uses {
		p, _, _ := strings.Cut(u.Artifact, ".")
		add(p)
	}
	add(ch.ImageFrom)
	return out
}

func resolveUses(ch Check) []ResolvedUse {
	var out []ResolvedUse
	for _, u := range ch.Uses {
		p, o, _ := strings.Cut(u.Artifact, ".")
		out = append(out, ResolvedUse{Producer: p, Output: o, Path: u.Path})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// IsImage reports an image build.
func (r Resolved) IsImage() bool { return r.Kind == KindImage }

// Pending reports whether the check's identity depends on what another
// check produces (an artifact or an image), so it is final only when the
// producer has finished.
func (r Resolved) Pending() bool { return len(r.Uses) > 0 || r.ImageFrom != "" }
