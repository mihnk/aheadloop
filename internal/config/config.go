// Package config loads and validates the versioned project configuration
// (aheadloop.json). The format is plain JSON (standard library parser),
// unknown fields are rejected and every value is validated before use.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// FileName is the project configuration file at the workspace root.
const FileName = "aheadloop.json"

// Versions. Version 1 is still read; Version 2 adds explicit
// reuse semantics, declared check inputs and cache scopes. New projects get
// Version 2. See docs/architecture/VERIFICATION_IDENTITY.md.
const (
	Version1 = 1
	Version2 = 2
	Version  = Version2
)

// Reuse modes of a check (Version 2; Version 1 "cacheable" maps onto them).
const (
	// ReuseNone: every request executes the check itself; its result
	// satisfies only that request (v1 "cacheable": false).
	ReuseNone = "none"
	// ReuseInFlight: identical executions that are queued or running are
	// shared between requests; completed results are never reused to skip
	// an execution (v1 "cacheable": true, the default).
	ReuseInFlight = "in_flight"
	// ReuseResult: additionally, a completed *passed* result with an
	// identical verification identity may be reused instead of executing
	// (explicit opt-in; eligibility is validated, see ReuseProblems).
	ReuseResult = "result"
)

// Cache scopes and writer models (Version 2).
const (
	// ScopeProject: a persistent directory shared by the project's
	// executions that use the cache (mutable; never identified, so a check
	// that mounts it is not eligible for result reuse).
	ScopeProject = "project"
	// ScopeExecution: an empty directory created for one execution and
	// deleted afterwards (no state carried between executions).
	ScopeExecution = "execution"
	// WritersShared: the tool supports concurrent writers (Go build and
	// module caches, for example).
	WritersShared = "shared"
	// WritersExclusive: at most one writer at a time; read-only users may
	// run concurrently with each other but not with a writer.
	WritersExclusive = "exclusive"
)

// Config is a project configuration.
type Config struct {
	Version     int          `json:"version"`
	Project     Project      `json:"project"`
	Defaults    Defaults     `json:"defaults"`
	Concurrency Concurrency  `json:"concurrency"`
	Snapshot    SnapshotOpts `json:"snapshot"`
	Caches      []Cache      `json:"caches,omitempty"`
	Checks      []Check      `json:"checks"`
	// CI is the merge policy: what a CI session's gate requires. It is part
	// of the approved policy like everything else in this file.
	CI *CIPolicy `json:"ci,omitempty"`
}

// CIPolicy is the gate of CI sessions (aheadloop ci verify).
type CIPolicy struct {
	// Required replaces the checks' "required" flags for CI sessions
	// (default: the same required checks as every other session).
	Required []string `json:"required,omitempty"`
	// Fresh checks must be executed for the CI request itself: neither a
	// reused result nor an execution shared with another request satisfies
	// them. Every fresh check is required.
	Fresh []string `json:"fresh,omitempty"`
	// AllowExcluded lists snapshot-exclusion patterns (same syntax as
	// snapshot.exclude) whose committed paths a CI request accepts although
	// checks never see them (for example ".env.example"). Without it, a
	// commit that contains any excluded path is not verifiable (fail
	// closed). Adding a pattern weakens the CI gate (policy diff).
	AllowExcluded []string `json:"allow_excluded,omitempty"`
}

// CIRequirement says whether a check is required, and must be executed
// fresh, in a CI session.
func (c *Config) CIRequirement(r Resolved) (required, fresh bool) {
	if c.CI == nil {
		return r.Required, false
	}
	fresh = slices.Contains(c.CI.Fresh, r.Name)
	required = r.Required
	if len(c.CI.Required) > 0 {
		required = slices.Contains(c.CI.Required, r.Name)
	}
	return required || fresh, fresh
}

// Project identity.
type Project struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// Defaults apply to every check that does not override them.
type Defaults struct {
	Image          string  `json:"image"`
	TimeoutSeconds int     `json:"timeout_seconds,omitempty"`
	CPUs           float64 `json:"cpus,omitempty"`
	MemoryMB       int     `json:"memory_mb,omitempty"`
	Network        string  `json:"network,omitempty"`
	User           string  `json:"user,omitempty"`
	ReadOnlyRootFS *bool   `json:"read_only_rootfs,omitempty"`
	Platform       string  `json:"platform,omitempty"`
}

// Concurrency limits for this project.
type Concurrency struct {
	MaxParallel int `json:"max_parallel,omitempty"`
	// FailFast: once a required check of a request fails (the request can
	// no longer pass), its checks that have not finished are cancelled,
	// except checks with complete_on_failure; an execution shared with
	// another request keeps running for it. Off by default.
	FailFast bool `json:"fail_fast,omitempty"`
}

// SnapshotOpts control workspace capture.
type SnapshotOpts struct {
	Exclude    []string `json:"exclude,omitempty"`
	MaxFileMB  int      `json:"max_file_mb,omitempty"`
	MaxTotalMB int      `json:"max_total_mb,omitempty"`
	MaxFiles   int      `json:"max_files,omitempty"`
}

// Cache is an Aheadloop-managed directory mounted into checks that opt in
// (for example a Go build or module cache). Caches accelerate tools; their
// contents are never verification evidence and are not part of any
// verification identity. A project-scoped cache is mutable state shared
// between executions: it may be contaminated by code under test, which is
// why a check mounting one cannot opt into result reuse.
type Cache struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Version 2 only.
	Scope    string   `json:"scope,omitempty"`     // project (default) | execution
	Writers  string   `json:"writers,omitempty"`   // shared (default) | exclusive
	KeyFiles []string `json:"key_files,omitempty"` // snapshot files whose content selects the cache instance (e.g. go.sum)
	MaxMB    int      `json:"max_mb,omitempty"`    // per-instance size bound enforced by cache pruning (0: global bound only)
}

// Check is one verification check.
type Check struct {
	Name           string            `json:"name"`
	Run            []string          `json:"run,omitempty"`
	Image          string            `json:"image,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	DependsOn      []string          `json:"depends_on,omitempty"`
	Required       *bool             `json:"required,omitempty"`
	Cacheable      *bool             `json:"cacheable,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
	CPUs           float64           `json:"cpus,omitempty"`
	MemoryMB       int               `json:"memory_mb,omitempty"`
	Network        string            `json:"network,omitempty"`
	User           string            `json:"user,omitempty"`
	ReadOnlyRootFS *bool             `json:"read_only_rootfs,omitempty"`
	// Caches names the caches the check mounts; "name:ro" mounts read-only.
	Caches []string `json:"caches,omitempty"`
	// Version 2 only.
	Reuse  string   `json:"reuse,omitempty"`  // none | in_flight (default) | result
	Inputs []string `json:"inputs,omitempty"` // declared source inputs; empty: the whole snapshot
	// Version 2: artifacts and image builds.
	Kind      string   `json:"kind,omitempty"` // command (default) | dependencies | image
	Outputs   []Output `json:"outputs,omitempty"`
	Uses      []Use    `json:"uses,omitempty"`
	Build     *Build   `json:"build,omitempty"`
	ImageFrom string   `json:"image_from,omitempty"` // run in the image built by this check
	// Platform is the requested execution platform (os/arch, e.g.
	// linux/arm64); empty: the default platform. Retry "lost" allows the
	// server to reassign the check after a lost worker (default "none").
	// Workspace "readonly" mounts the verified input tree read-only (no
	// per-execution copy).
	Platform  string `json:"platform,omitempty"`
	Retry     string `json:"retry,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	// CompleteOnFailure keeps the check running under fail-fast (a
	// diagnostic the policy wants to finish). TmpMB is the size of the
	// check's /tmp in MiB (default 1024; at most memory_mb: tmpfs pages
	// count against the memory limit).
	CompleteOnFailure bool `json:"complete_on_failure,omitempty"`
	TmpMB             int  `json:"tmp_mb,omitempty"`
	// Verify "go-modules" (kind dependencies only) makes the phase a
	// verified Go module download: Aheadloop runs a fixed command that
	// downloads exactly the modules go.sum pins, verifies them and fails if
	// go.sum would change. Such a phase may be reused (see GoModulesRun).
	Verify string `json:"verify,omitempty"`
}

// VerifyGoModules is the verified Go module download (Check.Verify).
const VerifyGoModules = "go-modules"

// GoModulesRun is the fixed command of a verify "go-modules" phase. It
// overrides every setting that could weaken module authentication or add
// credentials, whether it comes from the image's environment or a go env
// file (checksum database exemptions, insecure fetches, workspaces,
// toolchain downloads, GOAUTH, netrc, git configuration), checks with go env
// that these values are the ones in effect (an empty value would fall back
// to $GOROOT/go.env, so exemptions are set to a pattern that matches no
// module), starts from an empty module cache (nothing from the workspace can enter
// it) and downloads the main module's build list. It fails unless the
// download succeeded, every downloaded module zip and go.mod has its exact
// hash in go.sum, go mod verify passes and go.sum is unchanged: the content is then identified by
// the inputs alone, never by what the network or the checksum database served.
var GoModulesRun = []string{"sh", "-c", `set -eu
export GOENV=off GOFLAGS=-modcacherw GOTOOLCHAIN=local GOWORK=off GOSUMDB=sum.golang.org GONOSUMCHECK= GOAUTH=off NETRC=/dev/null \
  GONOSUMDB=aheadloop.invalid GOPRIVATE=aheadloop.invalid GONOPROXY=aheadloop.invalid GOINSECURE=aheadloop.invalid \
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
want=$(printf '%s\n' -modcacherw local sum.golang.org aheadloop.invalid aheadloop.invalid aheadloop.invalid aheadloop.invalid)
test "$(go env GOFLAGS GOTOOLCHAIN GOSUMDB GONOSUMDB GOPRIVATE GONOPROXY GOINSECURE)" = "$want" || { echo "the Go settings in effect are not the verified ones (go env):"; go env GOFLAGS GOTOOLCHAIN GOSUMDB GONOSUMDB GOPRIVATE GONOPROXY GOINSECURE; exit 1; }
rm -rf "$GOMODCACHE"
cp go.sum /tmp/.aheadloop-go.sum
ok=0
go mod download -json >/tmp/.aheadloop-mods.json || ok=$?
awk 'NR == FNR { s[$0] = 1; next }
/^\t"(Path|Version|Sum|GoModSum|Error)":/ { k = $1; gsub(/[":]/, "", k); v = $0; sub(/^[^:]*: "?/, "", v); sub(/"?,?$/, "", v); f[k] = v }
/^}/ { n++
  if (f["Error"] != "") { print "module download failed: " f["Path"] " " f["Version"] ": " f["Error"] " (every module must be pinned by go.sum: run go mod tidy and commit go.sum)"; bad = 1 }
  if (f["Sum"] != "" && !((f["Path"] " " f["Version"] " " f["Sum"]) in s)) { print "not pinned by go.sum: " f["Path"] " " f["Version"] " (run go mod tidy and commit go.sum)"; bad = 1 }
  if (f["GoModSum"] != "" && !((f["Path"] " " f["Version"] "/go.mod " f["GoModSum"]) in s)) { print "go.mod not pinned by go.sum: " f["Path"] " " f["Version"]; bad = 1 }
  delete f }
END { if (bad) exit 1; print n " module(s) downloaded, each pinned by go.sum" }' go.sum /tmp/.aheadloop-mods.json || ok=1
test "$ok" = 0
go mod verify
cmp -s go.sum /tmp/.aheadloop-go.sum || { echo "go.sum changed during the download: it does not pin every module (run go mod tidy and commit go.sum)"; exit 1; }`}

// DefaultGoProxy is GOPROXY of a verify "go-modules" phase whose policy does
// not set one (the Go default).
const DefaultGoProxy = "https://proxy.golang.org,direct"

// DefaultTmpMB is the size of a check's /tmp when tmp_mb is not set.
const DefaultTmpMB = 1024

// Resolved is a check with all defaults applied; it is what executes and
// what enters the input identity.
type Resolved struct {
	Name           string            `json:"name"`
	Run            []string          `json:"run"`
	Image          string            `json:"image"`
	Env            map[string]string `json:"env,omitempty"`
	DependsOn      []string          `json:"depends_on,omitempty"`
	Required       bool              `json:"required"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	CPUs           float64           `json:"cpus"`
	MemoryMB       int               `json:"memory_mb"`
	Network        string            `json:"network"`
	User           string            `json:"user,omitempty"`
	ReadOnlyRootFS bool              `json:"read_only_rootfs"`
	Caches         []CacheMount      `json:"caches,omitempty"`
	// Reuse is the effective reuse mode; Inputs the declared source inputs
	// (empty: the whole snapshot). Both are part of the check digest.
	Reuse  string   `json:"reuse"`
	Inputs []string `json:"inputs,omitempty"`
	// Kind is omitted for plain commands so check digests of
	// configurations without artifacts are unchanged.
	Kind      string        `json:"kind,omitempty"`
	Outputs   []Output      `json:"outputs,omitempty"`
	Uses      []ResolvedUse `json:"uses,omitempty"`
	Build     *Build        `json:"build,omitempty"`
	ImageFrom string        `json:"image_from,omitempty"`
	// (Omitted when unset, so earlier check digests are unchanged).
	Platform          string `json:"platform,omitempty"`
	Retry             string `json:"retry,omitempty"`
	Workspace         string `json:"workspace,omitempty"`
	CompleteOnFailure bool   `json:"complete_on_failure,omitempty"`
	TmpMB             int    `json:"tmp_mb,omitempty"` // 0: DefaultTmpMB
	Verify            string `json:"verify,omitempty"`
}

// Retry and workspace modes.
const (
	RetryNone         = "none"
	RetryLost         = "lost"
	WorkspaceReadOnly = "readonly"
	WorkspaceWritable = "writable"
)

// RetryProblems lists why a check may not be reassigned after a lost
// worker (empty: eligible). Reassignment can execute a check twice
// physically, so it needs: the explicit opt-in, no network access, no
// persistent writable cache, no credential-like environment. Image builds
// qualify under the same rules (their side effects stay in the builder).
func (r Resolved) RetryProblems() []string {
	var p []string
	if r.Retry != RetryLost {
		p = append(p, "retry is not \"lost\" (explicit opt-in)")
	}
	if r.Network != "none" {
		p = append(p, fmt.Sprintf("network %q may cause external side effects", r.Network))
	}
	for _, c := range r.Caches {
		if c.Scope != ScopeExecution && !c.ReadOnly {
			p = append(p, fmt.Sprintf("cache %q is persistent writable state", c.Name))
		}
	}
	for k := range r.Env {
		if credentialName.MatchString(k) {
			p = append(p, fmt.Sprintf("env %s looks like a credential", k))
		}
	}
	sort.Strings(p)
	return p
}

// CacheMount is a cache as one check mounts it.
type CacheMount struct {
	Cache
	ReadOnly bool `json:"read_only,omitempty"`
}

// ReuseProblems lists why a resolved check cannot have its completed
// results reused (empty: eligible). Eligibility is necessary, not
// sufficient: Aheadloop cannot prove that a command is deterministic, so
// reuse also requires the explicit "reuse": "result" opt-in, which is the
// developer's declaration that the check depends only on its identified
// inputs (no clocks, randomness or external services).
func (r Resolved) ReuseProblems() []string {
	var p []string
	if r.Reuse != ReuseResult {
		p = append(p, fmt.Sprintf("reuse is %q, not %q", r.Reuse, ReuseResult))
	}
	switch {
	case r.Kind == KindImage:
		p = append(p, "image builds are never reused (base images and build steps are not identified before the build)")
	case r.Network != "none" && r.Kind == KindDependencies && r.Verify == VerifyGoModules && slices.Equal(r.Run, GoModulesRun) && r.ImageFrom == "":
		// Validated (goModulesProblems): a fixed command that downloads
		// exactly what go.sum pins and fails otherwise; the inputs are
		// go.mod and go.sum, so the identity names the module content.
	case r.Network != "none" && r.Kind == KindDependencies:
		// a declared lockfile does not identify what the
		// network serves (install scripts, registry changes, unpinned
		// transitive content), and Aheadloop has no verifiable immutable
		// dependency input yet. Network preparation executes again on every
		// request; its artifact is verified and identified by content, and
		// consumers are reused only when those bytes are identical.
		p = append(p, fmt.Sprintf("network %q dependency preparation is not reusable: a lockfile does not prove what the network serves (it executes again; consumers are reused when the artifact is identical)", r.Network))
	case r.Network != "none":
		p = append(p, fmt.Sprintf("network %q gives access to external state", r.Network))
	}
	for _, c := range r.Caches {
		if c.Scope != ScopeExecution {
			p = append(p, fmt.Sprintf("cache %q is persistent mutable state (scope %q), not part of the identity", c.Name, c.Scope))
		}
	}
	for k := range r.Env {
		if credentialName.MatchString(k) {
			p = append(p, fmt.Sprintf("env %s looks like a credential; checks with credentials are not reusable", k))
		}
	}
	sort.Strings(p)
	return p
}

// Cacheable reports whether identical in-flight executions may be shared.
func (r Resolved) Cacheable() bool { return r.Reuse != ReuseNone }

// Digest is a stable digest of the resolved check definition.
func (r Resolved) Digest() string {
	b, _ := json.Marshal(r) // map keys are sorted by encoding/json
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Limits on configuration values.
const (
	MaxChecks         = 200
	MaxTimeoutSeconds = 24 * 3600
	MaxCPUs           = 64
	MaxMemoryMB       = 256 * 1024
	DefaultTimeout    = 600
	DefaultCPUs       = 2
	DefaultMemoryMB   = 2048
	DefaultMaxFileMB  = 50
	DefaultMaxTotalMB = 1024
	DefaultMaxFiles   = 100000
)

var (
	nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,63}$`)
	idRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	envRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	userRE = regexp.MustCompile(`^([a-z_][a-z0-9_-]{0,31}|[0-9]{1,10})(:[0-9]{1,10})?$`)
	// credentialName matches environment names that usually carry secrets.
	credentialName = regexp.MustCompile(`(?i)(TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|API_?KEY|PRIVATE_?KEY|ACCESS_?KEY)`)
)

// Limits of declared inputs.
const (
	MaxInputs   = 64
	MaxKeyFiles = 16
	MaxCacheMB  = 1 << 20
)

// Error collects validation problems.
type Error struct{ Problems []string }

func (e *Error) Error() string {
	return "invalid " + FileName + ":\n  - " + strings.Join(e.Problems, "\n  - ")
}

// Load reads and validates a configuration file.
func Load(file string) (*Config, []byte, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, err
	}
	c, err := Parse(b)
	return c, b, err
}

// Parse decodes and validates configuration bytes.
func Parse(b []byte) (*Config, error) {
	if len(b) > 1<<20 {
		return nil, errors.New("config: file larger than 1 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: %s: %w", FileName, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("config: %s: trailing data after JSON object", FileName)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Digest of canonical configuration bytes.
func Digest(raw []byte) string {
	s := sha256.Sum256(raw)
	return hex.EncodeToString(s[:])
}

// Validate checks every field and the dependency graph.
func (c *Config) Validate() error {
	var p []string
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf(f, a...)) }
	if c.Version != Version1 && c.Version != Version2 {
		add("version must be %d or %d (got %d)", Version1, Version2, c.Version)
	}
	v2 := c.Version == Version2
	if !idRE.MatchString(c.Project.ID) {
		add("project.id %q must match %s", c.Project.ID, idRE)
	}
	if c.Defaults.Image == "" {
		add("defaults.image is required")
	}
	validateNet := func(where, n string) {
		if n != "" && n != "none" && n != "bridge" {
			add("%s.network must be \"none\" or \"bridge\" (got %q)", where, n)
		}
	}
	validateLimits := func(where string, t int, cpu float64, mem int, user string) {
		if t < 0 || t > MaxTimeoutSeconds {
			add("%s.timeout_seconds must be between 1 and %d", where, MaxTimeoutSeconds)
		}
		if cpu < 0 || cpu > MaxCPUs {
			add("%s.cpus must be between 0 and %d", where, MaxCPUs)
		}
		if mem < 0 || (mem > 0 && mem < 16) || mem > MaxMemoryMB {
			add("%s.memory_mb must be between 16 and %d", where, MaxMemoryMB)
		}
		if user != "" && !userRE.MatchString(user) {
			add("%s.user %q is not a valid user[:group]", where, user)
		}
	}
	validateNet("defaults", c.Defaults.Network)
	validateLimits("defaults", c.Defaults.TimeoutSeconds, c.Defaults.CPUs, c.Defaults.MemoryMB, c.Defaults.User)
	if c.Concurrency.MaxParallel < 0 || c.Concurrency.MaxParallel > 256 {
		add("concurrency.max_parallel must be between 0 and 256")
	}
	if c.Snapshot.MaxFileMB < 0 || c.Snapshot.MaxTotalMB < 0 || c.Snapshot.MaxFiles < 0 {
		add("snapshot limits must not be negative")
	}
	for _, x := range c.Snapshot.Exclude {
		if _, err := path.Match(strings.TrimSuffix(x, "/"), "x"); err != nil || x == "" || strings.HasPrefix(x, "/") && len(x) == 1 {
			add("snapshot.exclude pattern %q is invalid", x)
		} else if msg := recursiveGlob(x); msg != "" {
			add("snapshot.exclude pattern %q: %s", x, msg)
		}
	}
	caches := map[string]bool{}
	for i, k := range c.Caches {
		if !idRE.MatchString(k.Name) {
			add("caches[%d].name %q is invalid", i, k.Name)
		}
		if caches[k.Name] {
			add("caches[%d].name %q is duplicated", i, k.Name)
		}
		caches[k.Name] = true
		if !validMountPath(k.Path) {
			add("caches[%d].path %q must be an absolute path outside /workspace and system directories, of letters, digits and . _ @ + - / only", i, k.Path)
		}
		if !v2 && (k.Scope != "" || k.Writers != "" || len(k.KeyFiles) > 0 || k.MaxMB != 0) {
			add("caches[%d]: scope, writers, key_files and max_mb need \"version\": 2", i)
		}
		if k.Scope != "" && k.Scope != ScopeProject && k.Scope != ScopeExecution {
			add("caches[%d].scope must be %q or %q", i, ScopeProject, ScopeExecution)
		}
		if k.Writers != "" && k.Writers != WritersShared && k.Writers != WritersExclusive {
			add("caches[%d].writers must be %q or %q", i, WritersShared, WritersExclusive)
		}
		if len(k.KeyFiles) > MaxKeyFiles {
			add("caches[%d]: at most %d key_files", i, MaxKeyFiles)
		}
		for _, f := range k.KeyFiles {
			if !validRelPath(f) || strings.HasSuffix(f, "/") || strings.ContainsAny(f, "*?[") {
				add("caches[%d].key_files entry %q must be a relative file path", i, f)
			}
		}
		if k.MaxMB < 0 || k.MaxMB > MaxCacheMB {
			add("caches[%d].max_mb must be between 0 and %d", i, MaxCacheMB)
		}
	}
	if len(c.Checks) == 0 {
		add("at least one check is required")
	}
	if c.CI != nil {
		known := map[string]bool{}
		for _, ch := range c.Checks {
			known[ch.Name] = true
		}
		for _, l := range []struct {
			f     string
			names []string
		}{{"ci.required", c.CI.Required}, {"ci.fresh", c.CI.Fresh}} {
			seen := map[string]bool{}
			for _, n := range l.names {
				if !known[n] {
					add("%s: unknown check %q", l.f, n)
				}
				if seen[n] {
					add("%s: %q is listed twice", l.f, n)
				}
				seen[n] = true
			}
		}
		if len(c.CI.AllowExcluded) > 100 {
			add("ci.allow_excluded: at most 100 patterns")
		}
		for _, p := range c.CI.AllowExcluded {
			if p == "" || len(p) > 256 || strings.ContainsAny(p, "\x00\n\r") || strings.HasPrefix(p, "/") {
				add("ci.allow_excluded: invalid pattern %q", p)
			} else if msg := recursiveGlob(p); msg != "" {
				add("ci.allow_excluded pattern %q: %s", p, msg)
			}
		}
	}
	if len(c.Checks) > MaxChecks {
		add("at most %d checks are allowed", MaxChecks)
	}
	names := map[string]bool{}
	for i, ch := range c.Checks {
		where := fmt.Sprintf("checks[%d] (%s)", i, ch.Name)
		if !nameRE.MatchString(ch.Name) {
			add("checks[%d].name %q must match %s", i, ch.Name, nameRE)
		}
		if names[ch.Name] {
			add("%s: duplicate check name", where)
		}
		names[ch.Name] = true
		if ch.Kind != KindImage && ch.Verify == "" && (len(ch.Run) == 0 || ch.Run[0] == "") {
			add("%s: run must be a non-empty argument list", where)
		}
		for _, p := range goModulesProblems(ch) {
			add("%s: %s", where, p)
		}
		if ch.TmpMB != 0 {
			mem := firstInt(ch.MemoryMB, c.Defaults.MemoryMB, DefaultMemoryMB)
			if ch.TmpMB < 16 || ch.TmpMB > mem {
				add("%s: tmp_mb must be between 16 and the check's memory_mb (%d): /tmp is a tmpfs that counts against the memory limit", where, mem)
			}
		}
		for k := range ch.Env {
			if !envRE.MatchString(k) {
				add("%s: env name %q is invalid", where, k)
			}
		}
		validateNet(where, ch.Network)
		validateLimits(where, ch.TimeoutSeconds, ch.CPUs, ch.MemoryMB, ch.User)
		for _, k := range ch.Caches {
			name, mode, _ := strings.Cut(k, ":")
			if !caches[name] {
				add("%s: unknown cache %q", where, name)
			}
			if mode != "" && (mode != "ro" || !v2) {
				add("%s: cache reference %q: only \"name:ro\" is supported (version 2)", where, k)
			}
		}
		if !v2 && (ch.Reuse != "" || len(ch.Inputs) > 0) {
			add("%s: reuse and inputs need \"version\": 2", where)
		}
		if v2 && ch.Cacheable != nil {
			add("%s: \"cacheable\" is replaced by \"reuse\" in version 2 (none | in_flight | result)", where)
		}
		if ch.Reuse != "" && ch.Reuse != ReuseNone && ch.Reuse != ReuseInFlight && ch.Reuse != ReuseResult {
			add("%s: reuse must be %q, %q or %q", where, ReuseNone, ReuseInFlight, ReuseResult)
		}
		if len(ch.Inputs) > MaxInputs {
			add("%s: at most %d inputs", where, MaxInputs)
		}
		for _, in := range ch.Inputs {
			if !validInput(in) {
				add("%s: input %q must be a relative path, a directory ending in \"/\" or a glob (no \"..\")", where, in)
			}
		}
	}
	c.validateArtifacts(v2, add)
	if c.Defaults.Platform != "" && !platformRE.MatchString(c.Defaults.Platform) {
		add("defaults.platform %q must be os/arch (e.g. linux/arm64)", c.Defaults.Platform)
	}
	for _, ch := range c.Checks {
		if ch.Platform != "" && !platformRE.MatchString(ch.Platform) {
			add("checks %q: platform %q must be os/arch (e.g. linux/arm64)", ch.Name, ch.Platform)
		}
		switch ch.Retry {
		case "", RetryNone, RetryLost:
		default:
			add("checks %q: retry must be %q or %q", ch.Name, RetryNone, RetryLost)
		}
		switch ch.Workspace {
		case "", WorkspaceWritable:
		case WorkspaceReadOnly:
			if len(ch.Outputs) > 0 || ch.Kind == KindImage || ch.Kind == KindDependencies {
				add("checks %q: workspace \"readonly\" cannot publish outputs or build images", ch.Name)
			}
			for _, u := range ch.Uses {
				if !strings.HasPrefix(u.Path, "/") {
					add("checks %q: workspace \"readonly\" cannot mount artifact %s inside the workspace (use an absolute path)", ch.Name, u.Artifact)
				}
			}
		default:
			add("checks %q: workspace must be %q or %q", ch.Name, WorkspaceWritable, WorkspaceReadOnly)
		}
	}
	if len(p) == 0 {
		for _, r := range c.Resolve() {
			if r.Retry != RetryLost {
				continue
			}
			for _, why := range r.RetryProblems() {
				if !strings.HasPrefix(why, "retry is not") {
					add("checks %q: retry \"lost\" is not allowed: %s", r.Name, why)
				}
			}
		}
	}
	if len(p) == 0 {
		// Reuse eligibility is validated when the configuration is loaded,
		// so an ineligible opt-in fails loudly instead of silently executing.
		for _, r := range c.Resolve() {
			if r.Reuse != ReuseResult {
				continue
			}
			for _, why := range r.ReuseProblems() {
				add("checks %q: reuse \"result\" is not allowed: %s", r.Name, why)
			}
		}
	}
	for _, ch := range c.Checks {
		for _, d := range ch.DependsOn {
			if !names[d] {
				add("checks %q: depends_on unknown check %q", ch.Name, d)
			}
			if d == ch.Name {
				add("checks %q: depends on itself", ch.Name)
			}
		}
	}
	if cyc := c.cycle(); cyc != nil {
		add("dependency cycle: %s", strings.Join(cyc, " -> "))
	}
	if len(p) > 0 {
		return &Error{Problems: p}
	}
	return nil
}

// validRelPath accepts clean, relative, slash-separated paths (an optional
// trailing slash marks a directory).
func validRelPath(p string) bool {
	q := strings.TrimSuffix(p, "/")
	if q == "" || strings.HasPrefix(q, "/") || strings.Contains(q, "\\") || strings.Contains(q, "\x00") || path.Clean(q) != q {
		return false
	}
	for _, c := range strings.Split(q, "/") {
		if c == ".." || c == "." || c == "" {
			return false
		}
	}
	return true
}

func validInput(p string) bool {
	if !validRelPath(p) {
		return false
	}
	_, err := path.Match(strings.TrimSuffix(p, "/"), "x")
	return err == nil
}

// mountPathChars is the only character set of container paths that end up
// in mount specifications (cache paths, artifact mount targets): Docker's
// --mount value is comma- and equals-separated CSV, so a path with a
// separator, quote, space or control character could inject mount options
// (another source, rw). Paths are never escaped; they are refused.
var mountPathChars = regexp.MustCompile(`^[A-Za-z0-9._@+/-]+$`)

// validMountChars reports whether p uses only mountPathChars and contains
// no ".." and no "//" (independent of path.Clean, which accepts names such
// as "a..b").
func validMountChars(p string) bool {
	return mountPathChars.MatchString(p) && !strings.Contains(p, "..") && !strings.Contains(p, "//")
}

func validMountPath(p string) bool {
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "/" || !validMountChars(p) {
		return false
	}
	for _, bad := range []string{"/workspace", "/proc", "/sys", "/dev", "/etc", "/bin", "/sbin", "/usr", "/lib", "/var/run"} {
		if p == bad || strings.HasPrefix(p, bad+"/") || strings.HasPrefix(bad, p+"/") {
			return false
		}
	}
	return true
}

// cycle returns one dependency cycle, or nil.
func (c *Config) cycle() []string {
	deps := map[string][]string{}
	for _, ch := range c.Checks {
		deps[ch.Name] = producers(ch)
	}
	state := map[string]int{} // 0 new, 1 visiting, 2 done
	var stack []string
	var found []string
	var visit func(n string) bool
	visit = func(n string) bool {
		state[n] = 1
		stack = append(stack, n)
		for _, d := range deps[n] {
			if _, ok := deps[d]; !ok {
				continue
			}
			if state[d] == 1 {
				i := len(stack) - 1
				for stack[i] != d {
					i--
				}
				found = append(append([]string(nil), stack[i:]...), d)
				return true
			}
			if state[d] == 0 && visit(d) {
				return true
			}
		}
		stack = stack[:len(stack)-1]
		state[n] = 2
		return false
	}
	names := make([]string, 0, len(deps))
	for n := range deps {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if state[n] == 0 && visit(n) {
			return found
		}
	}
	return nil
}

func boolOr(p *bool, d bool) bool {
	if p == nil {
		return d
	}
	return *p
}

// Resolve applies defaults to every check, in declaration order.
func (c *Config) Resolve() []Resolved {
	out := make([]Resolved, 0, len(c.Checks))
	caches := map[string]Cache{}
	for _, k := range c.Caches {
		caches[k.Name] = k
	}
	for _, ch := range c.Checks {
		r := Resolved{
			Name: ch.Name, Run: ch.Run, Image: ch.Image, Env: ch.Env, DependsOn: ch.DependsOn,
			Required: boolOr(ch.Required, true), Reuse: firstStr(ch.Reuse, ReuseInFlight), Inputs: ch.Inputs,
			TimeoutSeconds:    firstInt(ch.TimeoutSeconds, c.Defaults.TimeoutSeconds, DefaultTimeout),
			CPUs:              firstFloat(ch.CPUs, c.Defaults.CPUs, DefaultCPUs),
			MemoryMB:          firstInt(ch.MemoryMB, c.Defaults.MemoryMB, DefaultMemoryMB),
			Network:           firstStr(ch.Network, c.Defaults.Network, "none"),
			User:              firstStr(ch.User, c.Defaults.User, ""),
			ReadOnlyRootFS:    boolOr(ch.ReadOnlyRootFS, boolOr(c.Defaults.ReadOnlyRootFS, true)),
			Platform:          firstStr(ch.Platform, c.Defaults.Platform, ""),
			Retry:             ch.Retry,
			Workspace:         ch.Workspace,
			CompleteOnFailure: ch.CompleteOnFailure,
			TmpMB:             ch.TmpMB,
			Verify:            ch.Verify,
		}
		if ch.Verify == VerifyGoModules && len(ch.Run) == 0 {
			r.Run = GoModulesRun
			if _, ok := ch.Env["GOPROXY"]; !ok {
				// Explicit, so the image's environment cannot choose the
				// proxy (or carry credentials in it).
				env := map[string]string{"GOPROXY": DefaultGoProxy}
				for k, v := range ch.Env {
					env[k] = v
				}
				r.Env = env
			}
		}
		if r.TmpMB == DefaultTmpMB {
			r.TmpMB = 0 // the default, kept out of the digest
		}
		if r.Retry == RetryNone {
			r.Retry = "" // the default, kept out of the digest
		}
		if r.Workspace == WorkspaceWritable {
			r.Workspace = ""
		}
		if ch.Cacheable != nil && !*ch.Cacheable {
			r.Reuse = ReuseNone // version 1
		}
		if ch.Kind != "" && ch.Kind != KindCommand {
			r.Kind = ch.Kind
		}
		for _, o := range ch.Outputs {
			o.MaxMB = firstInt(o.MaxMB, DefaultOutputMB)
			r.Outputs = append(r.Outputs, o)
		}
		r.Uses = resolveUses(ch)
		r.ImageFrom = ch.ImageFrom
		if ch.Build != nil {
			b := *ch.Build
			// "dir/" names the same directory as "dir"; the source set
			// appends its own "/" (a trailing one matched nothing).
			b.Context = path.Clean(firstStr(b.Context, "."))
			b.Dockerfile = firstStr(b.Dockerfile, "Dockerfile")
			b.Output = firstStr(b.Output, ImageOutputImage)
			r.Build = &b
		}
		if len(ch.Uses) > 0 || ch.ImageFrom != "" {
			r.DependsOn = producers(ch) // artifact producers run first
		}
		if r.Image == "" && ch.ImageFrom == "" && r.Kind != KindImage {
			r.Image = c.Defaults.Image
		}
		for _, k := range ch.Caches {
			name, mode, _ := strings.Cut(k, ":")
			m := CacheMount{Cache: caches[name], ReadOnly: mode == "ro"}
			m.Scope = firstStr(m.Scope, ScopeProject)
			m.Writers = firstStr(m.Writers, WritersShared)
			r.Caches = append(r.Caches, m)
		}
		out = append(out, r)
	}
	return out
}

// Check returns the resolved check by name.
func (c *Config) Check(name string) (Resolved, bool) {
	for _, r := range c.Resolve() {
		if r.Name == name {
			return r, true
		}
	}
	return Resolved{}, false
}

// Required returns the names of required checks.
func (c *Config) Required() []string {
	var out []string
	for _, r := range c.Resolve() {
		if r.Required {
			out = append(out, r.Name)
		}
	}
	return out
}

// MaxParallel returns the project concurrency limit (0 = no project limit).
func (c *Config) MaxParallel() int { return c.Concurrency.MaxParallel }

// SnapshotLimits returns effective snapshot limits.
func (c *Config) SnapshotLimits() (maxFile, maxTotal int64, maxFiles int) {
	maxFile = int64(firstInt(c.Snapshot.MaxFileMB, DefaultMaxFileMB, DefaultMaxFileMB)) << 20
	maxTotal = int64(firstInt(c.Snapshot.MaxTotalMB, DefaultMaxTotalMB, DefaultMaxTotalMB)) << 20
	maxFiles = firstInt(c.Snapshot.MaxFiles, DefaultMaxFiles, DefaultMaxFiles)
	return
}

func firstInt(v ...int) int {
	for _, x := range v {
		if x != 0 {
			return x
		}
	}
	return 0
}

func firstFloat(v ...float64) float64 {
	for _, x := range v {
		if x != 0 {
			return x
		}
	}
	return 0
}

func firstStr(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}

// ValidProjectID reports whether s is a valid project identifier.
func ValidProjectID(s string) bool { return idRE.MatchString(s) }

// goModulesProblems validates a verify "go-modules" phase: the conditions
// under which its download is identified by go.mod and go.sum alone.
// Anything else is a configuration error (never a silently unverified
// reuse).
func goModulesProblems(ch Check) []string {
	if ch.Verify == "" {
		return nil
	}
	if ch.Verify != VerifyGoModules {
		return []string{fmt.Sprintf("verify must be %q", VerifyGoModules)}
	}
	var p []string
	if ch.Kind != KindDependencies {
		p = append(p, fmt.Sprintf("verify %q needs kind %q", VerifyGoModules, KindDependencies))
	}
	if len(ch.Run) > 0 {
		p = append(p, fmt.Sprintf("verify %q has a fixed command: remove run", VerifyGoModules))
	}
	if ch.Network != "bridge" {
		p = append(p, fmt.Sprintf("verify %q downloads modules: it needs network \"bridge\"", VerifyGoModules))
	}
	allowed := map[string]bool{"go.mod": true, "go.sum": true}
	seen := map[string]bool{}
	for _, in := range ch.Inputs {
		if !allowed[in] {
			p = append(p, fmt.Sprintf("verify %q takes only go.mod and go.sum as inputs (got %q; Go workspaces are not supported)", VerifyGoModules, in))
		}
		seen[in] = true
	}
	if !seen["go.mod"] || !seen["go.sum"] {
		p = append(p, fmt.Sprintf("verify %q needs go.mod and go.sum as inputs", VerifyGoModules))
	}
	if len(ch.Caches) > 0 || len(ch.Uses) > 0 {
		p = append(p, fmt.Sprintf("verify %q takes no caches and consumes no artifacts", VerifyGoModules))
	}
	if ch.ImageFrom != "" {
		p = append(p, fmt.Sprintf("verify %q runs only in an image named by the approved policy, not image_from (a built image comes from workspace content and would run with network access)", VerifyGoModules))
	}
	if len(ch.Outputs) != 1 {
		p = append(p, fmt.Sprintf("verify %q has exactly one output, the module cache", VerifyGoModules))
	} else if want := "/workspace/" + strings.TrimSuffix(ch.Outputs[0].Path, "/"); ch.Env["GOMODCACHE"] != want {
		p = append(p, fmt.Sprintf("verify %q needs env GOMODCACHE %q (its output)", VerifyGoModules, want))
	}
	keys := make([]string, 0, len(ch.Env))
	for k := range ch.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := ch.Env[k]
		switch k {
		case "GOMODCACHE":
		case "GOPROXY":
			if why := goProxyProblem(v); why != "" {
				p = append(p, fmt.Sprintf("verify %q: GOPROXY %s", VerifyGoModules, why))
			}
		case "GOFLAGS":
			if v != "" && v != "-modcacherw" {
				p = append(p, fmt.Sprintf("verify %q allows only GOFLAGS -modcacherw (got %q)", VerifyGoModules, v))
			}
		case "GOTOOLCHAIN":
		default:
			p = append(p, fmt.Sprintf("verify %q does not allow env %s (it could change what is downloaded or how it is verified)", VerifyGoModules, k))
		}
	}
	if ch.Env["GOTOOLCHAIN"] != "local" {
		p = append(p, fmt.Sprintf("verify %q needs env GOTOOLCHAIN local (the image's toolchain is part of the identity; a downloaded one is not)", VerifyGoModules))
	}
	return p
}

// goProxyProblem: GOPROXY of a verified module download is a list of
// "direct", "off" or http(s) proxy URLs without credentials (a reusable
// phase never holds credentials) and without query or fragment.
func goProxyProblem(v string) string {
	if v == "" {
		return "is empty"
	}
	for _, e := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '|' }) {
		if e == "direct" || e == "off" {
			continue
		}
		u, err := url.Parse(e)
		switch {
		case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "":
			return fmt.Sprintf("entry %q is not direct, off or an http(s) URL", e)
		case u.User != nil:
			return "must not contain credentials (a reusable phase never holds credentials)"
		case u.RawQuery != "" || u.Fragment != "" || u.Opaque != "":
			return fmt.Sprintf("entry %q has a query or fragment", e)
		}
	}
	return ""
}

// recursiveGlob explains a "**" in an exclusion pattern, which this syntax
// does not support (it would silently match nothing): "dir/" matches a
// directory at any depth and "*.ext" a file name at any depth.
func recursiveGlob(p string) string {
	if !strings.Contains(p, "**") {
		return ""
	}
	return `"**" is not supported: write "name/" for a directory at any depth (for example "testdata/") or "*.ext" for a file name at any depth`
}
