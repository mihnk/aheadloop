// Package docker is Aheadloop's native Docker executor. It drives the Docker
// CLI (a standard, user-installed interface); it does not use any
// container SDK.
//
// Least-privilege defaults for every check container:
//   - runs as the daemon's uid:gid unless the check sets "user";
//   - --cap-drop ALL, --security-opt no-new-privileges, --pids-limit;
//   - read-only root filesystem (unless disabled per check) with a tmpfs /tmp;
//   - network "none" unless the check opts into "bridge";
//   - CPU and memory limits from the configuration;
//   - only the private workspace copy and opted-in Aheadloop cache
//     directories are mounted; never the Docker socket or other host paths;
//   - no host environment variables are forwarded; only the check's env plus
//     HOME/TMPDIR.
//
// Containers are not a sufficient isolation boundary between mutually
// untrusted tenants (shared kernel); see docs/security.md.
package docker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
)

// Profile versions the execution profile (isolation flags, mounts, working
// directory, environment). It is part of every verification identity: bump
// it whenever Args changes in a way that can change what a check computes.
// v3: the default user (the daemon's uid:gid, used by checks without
// "user") is part of the profile.
// v4: /tmp is sized per check (tmp_mb); with CacheVolumes, dependency caches
// are Docker named volumes (RunProfile adds "caches=volume").
const Profile = "docker/v4"

// Executor runs checks with the docker CLI.
type Executor struct {
	Binary    string // default "docker"
	Instance  string // label value identifying this Aheadloop home (cleanup scope)
	AllowPull bool
	PidsLimit int
	// Limits selects a resource-limited builder for image builds.
	// Empty Name: the default builder, which enforces no CPU
	// or memory limits for builds.
	Limits executor.BuilderLimits
	// CacheVolumes keeps dependency caches in Docker named volumes instead
	// of bind-mounted host directories. On Docker Desktop (macOS, Windows)
	// a host directory reaches the containers through the VM's file
	// sharing, which made a warm Go build cache about 75% slower per check
	// (and more under concurrency); a volume stays inside the VM. Each
	// host cache directory maps to one volume (CacheVolume); the directory
	// stays the engine's bookkeeping anchor (keys, writers, pruning).
	CacheVolumes bool

	rmu     sync.Mutex
	runtime string
	rtAt    time.Time
	store   string // image store: containerd | classic

	bmu       sync.Mutex
	builderOK bool

	vmu     sync.Mutex
	volumes map[string]*cacheVolume // cache volumes of this process: prepared once, one preparation at a time
}

func (e *Executor) pids() int {
	if e.PidsLimit == 0 {
		return 1024
	}
	return e.PidsLimit
}

// runtimeID identifies the Docker engine (server version and platform),
// cached briefly so request submission does not ask Docker every time.
func (e *Executor) runtimeID(ctx context.Context) (string, error) {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	if e.runtime != "" && time.Since(e.rtAt) < 30*time.Second {
		return e.runtime, nil
	}
	out, se, err := e.cmd(ctx, "version", "--format", "docker {{.Server.Version}} {{.Server.Os}}/{{.Server.Arch}}")
	if err != nil || !strings.HasPrefix(out, "docker ") {
		return "", fmt.Errorf("docker is not available: %s", se)
	}
	e.runtime, e.rtAt = out, time.Now()
	return out, nil
}

// Name implements executor.Executor.
func (e *Executor) Name() string { return "docker" }

func (e *Executor) bin() string {
	if e.Binary == "" {
		return "docker"
	}
	return e.Binary
}

func (e *Executor) cmd(ctx context.Context, args ...string) (string, string, error) {
	c := exec.CommandContext(ctx, e.bin(), args...)
	c.Env = dockerEnv()
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	return strings.TrimSpace(out.String()), strings.TrimSpace(errb.String()), err
}

// dockerEnv passes through only what the docker CLI needs to find its daemon.
func dockerEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "XDG_RUNTIME_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// Available reports whether the docker daemon is reachable.
func (e *Executor) Available(ctx context.Context) error {
	_, se, err := e.cmd(ctx, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return fmt.Errorf("docker is not available: %v: %s", err, se)
	}
	return nil
}

// Resolve returns the execution environment for an image reference: the
// image content digest and platform, the Docker engine and the execution
// profile. It pulls only if the executor allows pulling and the context
// does not forbid it (executor.WithoutPull: gate evaluation, read-only
// views).
func (e *Executor) Resolve(ctx context.Context, ref string) (evidence.Environment, error) {
	env := evidence.Environment{Executor: "docker", ImageRef: ref, Profile: e.RunProfile()}
	// Variant is absent on some images (a missing key is an error for "."; index is not).
	const format = `{{.Id}} {{.Os}}/{{.Architecture}}{{with index . "Variant"}}/{{.}}{{end}}`
	out, _, err := e.cmd(ctx, "image", "inspect", "--format", format, ref)
	if err != nil && e.AllowPull && executor.PullAllowed(ctx) {
		if _, se, perr := e.cmd(ctx, "pull", "--quiet", ref); perr != nil {
			return env, fmt.Errorf("pull %s: %s", ref, se)
		}
		out, _, err = e.cmd(ctx, "image", "inspect", "--format", format, ref)
	}
	f := strings.Fields(out)
	if err != nil || len(f) != 2 || !strings.HasPrefix(f[0], "sha256:") {
		return env, fmt.Errorf("image %s is not available locally (pulling disabled or failed)", ref)
	}
	env.ImageID, env.Platform = f[0], f[1]
	rt, err := e.runtimeID(ctx)
	if err != nil {
		return env, err
	}
	env.Runtime = rt
	return env, nil
}

func containerName(attempt string) string { return "aheadloop-" + attempt }

// defaultUser is the uid:gid of checks that set no "user": the daemon's
// own (part of the execution profile, since file ownership and permission
// checks depend on it).
func defaultUser() string { return fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()) }

// mountUnsafe reports a character that could change the meaning of a
// Docker --mount (or --output) value: it is comma-separated key=value CSV,
// so a separator, a quote or a control character could add options (another
// source, read-write). Such paths are refused, never escaped.
func mountUnsafe(p string) bool {
	for _, r := range p {
		if r == ',' || r == '=' || r == '"' || r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validHostPath(p string) error {
	if !strings.HasPrefix(p, "/") || mountUnsafe(p) {
		return fmt.Errorf("unsupported host path %q", p)
	}
	return nil
}

// validTarget checks a container path of a mount (defense in depth: the
// configuration already accepts only a strict character set).
func validTarget(p string) error {
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p || mountUnsafe(p) {
		return fmt.Errorf("unsupported mount target %q", p)
	}
	return nil
}

// Args builds the docker run arguments (exported for tests and audit).
func (e *Executor) Args(s executor.Spec) ([]string, error) {
	c := s.Check
	if err := validHostPath(s.Workspace); err != nil {
		return nil, err
	}
	user := c.User
	if user == "" {
		user = defaultUser()
	}
	pids := e.pids()
	args := []string{"run", "--name", containerName(s.AttemptID),
		"--label", "aheadloop.managed=true", "--label", "aheadloop.instance=" + e.Instance, "--label", "aheadloop.attempt=" + s.AttemptID,
		"--network", c.Network, "--cpus", strconv.FormatFloat(c.CPUs, 'f', -1, 64),
		"--memory", fmt.Sprintf("%dm", c.MemoryMB), "--memory-swap", fmt.Sprintf("%dm", c.MemoryMB),
		"--pids-limit", strconv.Itoa(pids), "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--user", user, "--init", "--workdir", "/workspace",
		"--mount", "type=bind,src=" + s.Workspace + ",dst=/workspace" + roSuffix(s.ReadOnlyWorkspace),
		"--tmpfs", fmt.Sprintf("/tmp:rw,exec,nosuid,nodev,size=%dm", tmpMB(c.TmpMB)),
		"--env", "HOME=/tmp", "--env", "TMPDIR=/tmp",
	}
	if c.ReadOnlyRootFS {
		args = append(args, "--read-only")
	}
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--env", k+"="+c.Env[k])
	}
	for _, k := range c.Caches {
		dir, ok := s.CacheDirs[k.Name]
		if !ok {
			return nil, fmt.Errorf("cache %q has no host directory", k.Name)
		}
		if err := validHostPath(dir); err != nil {
			return nil, err
		}
		if err := validTarget(k.Path); err != nil {
			return nil, fmt.Errorf("cache %q: %w", k.Name, err)
		}
		m := "type=bind,src=" + dir + ",dst=" + k.Path
		if e.CacheVolumes {
			m = "type=volume,src=" + CacheVolume(dir) + ",dst=" + k.Path
		}
		if k.ReadOnly {
			m += ",readonly"
		}
		args = append(args, "--mount", m)
	}
	for _, m := range s.Mounts {
		if err := validHostPath(m.Source); err != nil {
			return nil, err
		}
		if err := validTarget(m.Target); err != nil {
			return nil, err
		}
		args = append(args, "--mount", "type=bind,src="+m.Source+",dst="+m.Target+",readonly")
	}
	args = append(args, "--entrypoint", c.Run[0], runImage(s))
	return append(args, c.Run[1:]...), nil
}

// boundedLog writes at most limit bytes to w, hashes what it wrote and
// keeps the last tailSize bytes in memory.
type boundedLog struct {
	mu        sync.Mutex
	w         io.Writer
	h         hash.Hash
	limit     int64
	written   int64
	truncated bool
	tail      []byte
	tailSize  int
}

func (b *boundedLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if room := b.limit - b.written; room > 0 {
		q := p
		if int64(len(q)) > room {
			q = q[:room]
			b.truncated = true
		}
		if _, err := b.w.Write(q); err != nil {
			return 0, err
		}
		b.h.Write(q)
		b.written += int64(len(q))
	} else if len(p) > 0 {
		b.truncated = true
	}
	b.tail = append(b.tail, p...)
	if len(b.tail) > b.tailSize {
		b.tail = append([]byte(nil), b.tail[len(b.tail)-b.tailSize:]...)
	}
	return n, nil
}

func (e *Executor) remove(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	e.cmd(ctx, "rm", "--force", "--volumes", name)
}

// Run executes one check.
//
// A container that could not start because Docker reported the bind-mount
// source missing while it exists on the host is retried (at most twice,
// with backoff): Docker Desktop's file sharing can briefly serve a stale
// view of a directory that was recreated. Every other start failure is
// reported as an error (never a verdict).
func (e *Executor) Run(ctx context.Context, s executor.Spec) executor.Result {
	started := time.Now().UTC()
	var res executor.Result
	for try := 0; try < 3; try++ {
		res = e.runOnce(ctx, s)
		if !staleMount(res, s) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(try+1) * 500 * time.Millisecond):
		}
	}
	res.StartedAt = started
	// Scratch caches end with the execution; their volumes too.
	for name := range s.ScratchCaches {
		if dir, ok := s.CacheDirs[name]; ok {
			e.RemoveCache(dir)
		}
	}
	return res
}

func staleMount(res executor.Result, s executor.Spec) bool {
	if res.Outcome != evidence.Errored || !strings.Contains(res.Tail, "bind source path does not exist") {
		return false
	}
	_, err := os.Stat(s.Workspace)
	return err == nil
}

func (e *Executor) runOnce(ctx context.Context, s executor.Spec) executor.Result {
	res := executor.Result{StartedAt: time.Now().UTC(), ExitCode: -1}
	finish := func(o evidence.Outcome, reason string) executor.Result {
		res.Outcome, res.Reason, res.FinishedAt = o, reason, time.Now().UTC()
		return res
	}
	args, err := e.Args(s)
	if err != nil {
		return finish(evidence.Errored, err.Error())
	}
	if err := e.ensureCacheVolumes(ctx, s); err != nil {
		return finish(evidence.Errored, err.Error())
	}
	logf, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return finish(evidence.Errored, "open log: "+err.Error())
	}
	defer logf.Close()
	limit := s.LogLimit
	if limit <= 0 {
		limit = 8 << 20
	}
	out := &boundedLog{w: logf, h: sha256.New(), limit: limit, tailSize: 16 << 10}
	timeout := time.Duration(s.Check.TimeoutSeconds) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name := containerName(s.AttemptID)
	defer e.remove(name)

	cmd := exec.Command(e.bin(), args...) // not CommandContext: we stop the container, not just the CLI
	cmd.Env = dockerEnv()
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return finish(evidence.Errored, "start docker: "+err.Error())
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-runCtx.Done():
		e.remove(name) // kills the container; the attached CLI then exits
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	}
	res.LogBytes, res.LogTruncated, res.Tail = out.written, out.truncated, string(out.tail)
	res.LogDigest = hex.EncodeToString(out.h.Sum(nil))
	if ctx.Err() != nil {
		return finish(evidence.Cancelled, "cancelled")
	}
	if runCtx.Err() != nil {
		return finish(evidence.TimedOut, fmt.Sprintf("exceeded timeout of %ds", s.Check.TimeoutSeconds))
	}
	state, _, ierr := e.cmd(context.Background(), "inspect", "--format", "{{.State.ExitCode}} {{.State.OOMKilled}} {{.State.StartedAt}}", name)
	f := strings.Fields(state)
	if ierr != nil || len(f) < 3 || strings.HasPrefix(f[2], "0001-01-01") {
		reason := "container did not start"
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			reason += fmt.Sprintf(" (docker exit %d): %s", ee.ExitCode(), lastLine(res.Tail))
		}
		return finish(evidence.Errored, reason)
	}
	res.ExitCode, _ = strconv.Atoi(f[0])
	switch {
	case f[1] == "true":
		return finish(evidence.Failed, fmt.Sprintf("killed: out of memory (limit %d MiB)", s.Check.MemoryMB))
	case res.ExitCode == 127 && strings.Contains(res.Tail, "[FATAL tini"):
		// The entrypoint could not be executed: a configuration or image
		// problem, not a verdict about the code.
		return finish(evidence.Errored, "command could not be executed in the image: "+lastLine(res.Tail))
	case res.ExitCode == 137:
		// SIGKILL that was neither our timeout/cancel nor an OOM kill: the
		// container was killed externally (runtime or operator).
		return finish(evidence.Errored, "container was killed externally (SIGKILL)")
	case res.ExitCode == 0:
		return finish(evidence.Passed, "")
	default:
		return finish(evidence.Failed, fmt.Sprintf("exit code %d", res.ExitCode))
	}
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// Cleanup removes containers left by this instance (e.g. after a crash).
func (e *Executor) Cleanup(ctx context.Context) (int, error) {
	out, se, err := e.cmd(ctx, "ps", "--all", "--quiet", "--filter", "label=aheadloop.managed=true", "--filter", "label=aheadloop.instance="+e.Instance)
	if err != nil {
		return 0, fmt.Errorf("docker ps: %s", se)
	}
	ids := strings.Fields(out)
	if len(ids) > 0 {
		if _, se, err = e.cmd(ctx, append([]string{"rm", "--force", "--volumes"}, ids...)...); err != nil {
			return 0, fmt.Errorf("docker rm: %s", se)
		}
	}
	// Scratch cache volumes of executions a crash interrupted (they are
	// removed after every completed execution; none runs during recovery).
	out, se, err = e.cmd(ctx, "volume", "ls", "--quiet", "--filter", "label=aheadloop.instance="+e.Instance, "--filter", "label=aheadloop.scratch=true")
	if err != nil {
		return len(ids), fmt.Errorf("docker volume ls: %s", se)
	}
	if vols := strings.Fields(out); len(vols) > 0 {
		if _, se, err = e.cmd(ctx, append([]string{"volume", "rm", "--force"}, vols...)...); err != nil {
			return len(ids), fmt.Errorf("docker volume rm: %s", se)
		}
	}
	return len(ids), nil
}

// roSuffix makes a bind mount read-only (shared verified input trees).
func roSuffix(ro bool) string {
	if ro {
		return ",readonly"
	}
	return ""
}

// CacheVolume names the Docker volume that holds the cache whose
// bookkeeping directory is dir (CacheVolumes mode).
func CacheVolume(dir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return "aheadloop-cache-" + hex.EncodeToString(sum[:12])
}

// ensureCacheVolumes creates the volumes of a check's caches, labelled with
// this home's instance, owned by the user the check runs as (a new volume's
// root belongs to root; checks run non-root). Created once per volume.
func (e *Executor) ensureCacheVolumes(ctx context.Context, s executor.Spec) error {
	if !e.CacheVolumes {
		return nil
	}
	user := s.Check.User
	if user == "" {
		user = defaultUser()
	}
	for _, k := range s.Check.Caches {
		dir, ok := s.CacheDirs[k.Name]
		if !ok {
			continue
		}
		if err := e.prepareVolume(ctx, s, CacheVolume(dir), filepath.Base(dir), user, s.ScratchCaches[k.Name]); err != nil {
			return err
		}
	}
	return nil
}

// cacheVolume serializes the preparation of one cache volume: executions
// that share a cache start together, and only one of them creates and
// chowns it.
type cacheVolume struct {
	mu   sync.Mutex
	done bool
}

func (e *Executor) prepareVolume(ctx context.Context, s executor.Spec, name, cache, user string, scratch bool) error {
	e.vmu.Lock()
	if e.volumes == nil {
		e.volumes = map[string]*cacheVolume{}
	}
	v := e.volumes[name]
	if v == nil {
		v = &cacheVolume{}
		e.volumes[name] = v
	}
	e.vmu.Unlock()
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.done {
		return nil
	}
	labels := []string{"--label", "aheadloop.instance=" + e.Instance, "--label", "aheadloop.cache=" + cache}
	if scratch {
		labels = append(labels, "--label", "aheadloop.scratch=true") // removed after the execution, or by Cleanup
	}
	if _, se, err := e.cmd(ctx, append(append([]string{"volume", "create"}, labels...), name)...); err != nil {
		return fmt.Errorf("create cache volume: %v: %s", err, se)
	}
	owner := strings.SplitN(user, ":", 2)
	if len(owner) == 1 {
		owner = append(owner, owner[0])
	}
	// A named, managed container: one a cancelled preparation left behind
	// (created, never started, so --rm never ran) is removed here, and by
	// the daemon's sweep of its managed containers. It runs CacheHelperImage
	// (never the check's image, which image_from builds from workspace
	// content) as root with only the capability chown needs, no network, a
	// read-only root file system and only this volume, and changes the
	// owner of the volume's root directory alone (not recursive).
	prep := "aheadloop-cacheprep-" + strings.TrimPrefix(name, "aheadloop-cache-")
	e.cmd(ctx, "rm", "--force", prep)
	if _, se, err := e.cmd(ctx, "run", "--rm", "--name", prep, "--network", "none", "--user", "0:0", "--cap-drop", "ALL", "--cap-add", "CHOWN",
		"--security-opt", "no-new-privileges:true", "--read-only", "--entrypoint", "chown",
		"--label", "aheadloop.managed=true", "--label", "aheadloop.instance="+e.Instance,
		"--mount", "type=volume,src="+name+",dst=/c", CacheHelperImage, owner[0]+":"+owner[1], "/c"); err != nil {
		rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		e.cmd(rctx, "rm", "--force", prep)
		cancel()
		return fmt.Errorf("prepare cache volume: %v: %s", err, se)
	}
	v.done = true
	return nil
}

// CacheHelperImage makes a new cache volume writable for the check's user
// (busybox 1.37.0, pinned by its image index digest; pulled once if
// missing). A volume is created owned by root, so changing its owner needs
// root with CAP_CHOWN; the helper never runs project content.
const CacheHelperImage = "busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"

// RemoveCache removes the volume of a cache directory the engine prunes
// (CacheVolumes mode; nothing to do otherwise).
func (e *Executor) RemoveCache(dir string) error {
	if !e.CacheVolumes {
		return nil
	}
	name := CacheVolume(dir)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, se, err := e.cmd(ctx, "volume", "rm", "--force", name); err != nil {
		return fmt.Errorf("remove cache volume %s: %v: %s", name, err, se)
	}
	e.vmu.Lock()
	delete(e.volumes, name)
	e.vmu.Unlock()
	return nil
}

// CacheSizes reports the size of each cache directory's volume as Docker
// measures it (CacheVolumes mode); ok is false when sizes are not
// available, and the engine then measures the directories themselves.
func (e *Executor) CacheSizes(ctx context.Context, dirs []string) (sizes map[string]int64, ok bool) {
	if !e.CacheVolumes {
		return nil, false
	}
	out, _, err := e.cmd(ctx, "system", "df", "-v", "--format", "{{json .Volumes}}")
	if err != nil {
		return nil, false
	}
	var vols []struct{ Name, Size string }
	if json.Unmarshal([]byte(out), &vols) != nil {
		return nil, false
	}
	byName := map[string]int64{}
	for _, v := range vols {
		byName[v.Name] = parseSize(v.Size)
	}
	sizes = map[string]int64{}
	for _, d := range dirs {
		sizes[d] = byName[CacheVolume(d)]
	}
	return sizes, true
}

// parseSize reads Docker's human-readable sizes ("0B", "1.5kB", "110MB",
// "2.1GB"; decimal units). An unreadable size counts as 0.
func parseSize(s string) int64 {
	units := []struct {
		suffix string
		mult   float64
	}{{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"kB", 1e3}, {"B", 1}}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			v, err := strconv.ParseFloat(strings.TrimSuffix(s, u.suffix), 64)
			if err != nil {
				return 0
			}
			return int64(v * u.mult)
		}
	}
	return 0
}

func tmpMB(n int) int {
	if n <= 0 {
		return config.DefaultTmpMB
	}
	return n
}

// runImage is the image a check runs in: the image built for it
// (image_from), otherwise its resolved image.
func runImage(s executor.Spec) string {
	if s.RunImage != "" {
		return s.RunImage
	}
	return s.Env.ImageID
}
