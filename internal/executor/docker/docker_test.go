package docker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
	"github.com/mihnk/aheadloop/internal/ids"
)

const alpine = "alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"

func setup(t *testing.T) (*Executor, evidence.Environment) {
	t.Helper()
	if testing.Short() {
		t.Skip("requires docker")
	}
	e := &Executor{Instance: "test-" + ids.New("t")[2:14], AllowPull: true}
	ctx := context.Background()
	if err := e.Available(ctx); err != nil {
		t.Skip(err)
	}
	env, err := e.Resolve(ctx, alpine)
	if err != nil {
		t.Fatal(err)
	}
	return e, env
}

func spec(t *testing.T, env evidence.Environment, run ...string) executor.Spec {
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	os.MkdirAll(ws, 0o755)
	os.WriteFile(filepath.Join(ws, "file.txt"), []byte("hello"), 0o644)
	return executor.Spec{AttemptID: ids.New("att"), Env: env, Workspace: ws, LogPath: filepath.Join(dir, "log"),
		Check: config.Resolved{Name: "c", Run: run, Image: alpine, TimeoutSeconds: 30, CPUs: 1, MemoryMB: 128, Network: "none", ReadOnlyRootFS: true}}
}

func containerGone(t *testing.T, e *Executor, attempt string) {
	t.Helper()
	out, _, _ := e.cmd(context.Background(), "ps", "-aq", "--filter", "name="+containerName(attempt))
	if out != "" {
		t.Fatalf("container %s not cleaned up", attempt)
	}
}

func TestPassFailAndOutput(t *testing.T) {
	e, env := setup(t)
	s := spec(t, env, "sh", "-c", "cat file.txt; echo err >&2")
	r := e.Run(context.Background(), s)
	if r.Outcome != evidence.Passed || r.ExitCode != 0 || !strings.Contains(r.Tail, "hello") || !strings.Contains(r.Tail, "err") || r.LogDigest == "" {
		t.Fatalf("%+v", r)
	}
	containerGone(t, e, s.AttemptID)
	s = spec(t, env, "sh", "-c", "exit 3")
	if r := e.Run(context.Background(), s); r.Outcome != evidence.Failed || r.ExitCode != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestLeastPrivilegeDefaults(t *testing.T) {
	e, env := setup(t)
	os.Setenv("AHEADLOOP_TEST_SECRET", "leak")
	defer os.Unsetenv("AHEADLOOP_TEST_SECRET")
	script := `set -e
test "$(id -u)" != "0"
! touch /etc/x 2>/dev/null
touch /tmp/ok
touch /workspace/written
test -z "$AHEADLOOP_TEST_SECRET"
! wget -q -T 2 -O /dev/null http://example.com 2>/dev/null
test "$(cat /sys/fs/cgroup/memory.max)" = "134217728"
grep -q "^CapEff:.*0000000000000000" /proc/self/status
! test -e /var/run/docker.sock`
	s := spec(t, env, "sh", "-c", script)
	if r := e.Run(context.Background(), s); r.Outcome != evidence.Passed {
		t.Fatalf("least-privilege expectation failed: %+v", r)
	}
}

func TestTimeoutAndCleanup(t *testing.T) {
	e, env := setup(t)
	s := spec(t, env, "sleep", "60")
	s.Check.TimeoutSeconds = 2
	t0 := time.Now()
	r := e.Run(context.Background(), s)
	if r.Outcome != evidence.TimedOut || time.Since(t0) > 20*time.Second {
		t.Fatalf("%+v after %v", r, time.Since(t0))
	}
	containerGone(t, e, s.AttemptID)
}

func TestCancelStopsContainer(t *testing.T) {
	e, env := setup(t)
	s := spec(t, env, "sleep", "60")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(1500 * time.Millisecond); cancel() }()
	r := e.Run(ctx, s)
	if r.Outcome != evidence.Cancelled {
		t.Fatalf("%+v", r)
	}
	containerGone(t, e, s.AttemptID)
}

func TestOutputIsBounded(t *testing.T) {
	e, env := setup(t)
	s := spec(t, env, "sh", "-c", "head -c 200000 /dev/zero | tr '\\0' 'x'")
	s.LogLimit = 1000
	r := e.Run(context.Background(), s)
	fi, _ := os.Stat(s.LogPath)
	if r.Outcome != evidence.Passed || !r.LogTruncated || fi.Size() != 1000 || len(r.Tail) > 16<<10 {
		t.Fatalf("%+v size=%d", r, fi.Size())
	}
}

func TestMissingImageIsAnErrorNotAFailure(t *testing.T) {
	e, _ := setup(t)
	e2 := &Executor{Instance: e.Instance}
	if _, err := e2.Resolve(context.Background(), "aheadloop/does-not-exist:never"); err == nil {
		t.Fatal("resolved a missing image")
	}
}

func TestCleanupRemovesLeftovers(t *testing.T) {
	e, env := setup(t)
	name := containerName(ids.New("att"))
	if _, se, err := e.cmd(context.Background(), "create", "--name", name, "--label", "aheadloop.managed=true", "--label", "aheadloop.instance="+e.Instance, env.ImageID, "true"); err != nil {
		t.Fatal(se)
	}
	n, err := e.Cleanup(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("cleanup removed %d: %v", n, err)
	}
}

// A cache path or mount target with a CSV separator must never reach
// docker's --mount value: "src=/tmp,dst=/c,src=/etc" makes Docker bind /etc
// read-write. Args refuses every unsafe mount field (configuration
// validation refuses them first; this is defense in depth).
func TestArgsRefusesMountOptionInjection(t *testing.T) {
	e := &Executor{Instance: "t"}
	base := func() executor.Spec {
		return executor.Spec{AttemptID: "att_1", Workspace: "/tmp/ws", CacheDirs: map[string]string{"c": "/home/al/caches/c"},
			Env:   evidence.Environment{ImageID: "sha256:x"},
			Check: config.Resolved{Name: "x", Run: []string{"true"}, Network: "none", CPUs: 1, MemoryMB: 64}}
	}
	if _, err := e.Args(base()); err != nil {
		t.Fatal(err)
	}
	bad := []string{"/cache,src=/var/run/docker.sock", "/cache,readonly=false", "/c=d", `/c"d`, "/c\nd", "/c\x00d", "/c\x01d", "/c\x7fd", "relative", "/a/../b"}
	for _, p := range bad {
		cases := map[string]executor.Spec{}
		s := base()
		s.Check.Caches = []config.CacheMount{{Name: "c", Path: p}}
		cases["cache path"] = s
		s = base()
		s.CacheDirs = map[string]string{"c": "/home/al" + strings.TrimPrefix(p, "/") + "/c"}
		s.Check.Caches = []config.CacheMount{{Name: "c", Path: "/cache"}}
		cases["cache host dir"] = s
		s = base()
		s.Mounts = []executor.Mount{{Source: "/home/al/a", Target: p}}
		cases["mount target"] = s
		s = base()
		s.Mounts = []executor.Mount{{Source: "/home/al/" + p, Target: "/gomod"}}
		cases["mount source"] = s
		s = base()
		s.Workspace = "/tmp/ws" + p
		cases["workspace"] = s
		for what, s := range cases {
			if strings.HasPrefix(what, "cache host") || what == "mount source" || what == "workspace" {
				if !strings.ContainsAny(p, ",=\"\n\x00\x01\x7f") {
					continue // only separators make a host path unsafe
				}
			}
			args, err := e.Args(s)
			if err == nil {
				t.Errorf("%s %q accepted: %q", what, p, args)
			}
		}
	}
}

// The default user of checks without "user" (the daemon's uid:gid) is part
// of the execution profile: it changes file ownership and permission checks.
func TestRunProfileNamesTheDefaultUser(t *testing.T) {
	e := &Executor{}
	want := fmt.Sprintf("docker/v4;pids=1024;user=%d:%d", os.Getuid(), os.Getgid())
	if got := e.RunProfile(); got != want || Profile != "docker/v4" {
		t.Fatalf("profile %q, want %q", got, want)
	}
	e.CacheVolumes = true
	if got := e.RunProfile(); got != want+";caches=volume" {
		t.Fatalf("volume caches: profile %q", got)
	}
}

// fakeDocker is a docker CLI stand-in that logs its arguments.
func fakeDocker(t *testing.T, script string) (bin, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls.log")
	bin = filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> "+calls+"\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, calls
}

// Gate evaluation and read-only views resolve images with WithoutPull: a
// missing image is then "not available", and docker pull never runs, even
// on an executor that may pull.
func TestResolveWithoutPullNeverPulls(t *testing.T) {
	bin, calls := fakeDocker(t, `case "$1" in
  version) echo "docker 1.0 linux/arm64"; exit 0;;
  pull) exit 0;;
esac
exit 1
`)
	e := &Executor{Binary: bin, AllowPull: true, Instance: "t"}
	_, err := e.Resolve(executor.WithoutPull(context.Background()), "aheadloop/missing:1")
	if err == nil || !strings.Contains(err.Error(), "not available locally") {
		t.Fatalf("got %v", err)
	}
	b, _ := os.ReadFile(calls)
	if strings.Contains(string(b), "pull") {
		t.Fatalf("docker pull ran:\n%s", b)
	}
	// Without the marker the same executor still pulls.
	e.Resolve(context.Background(), "aheadloop/missing:1")
	if b, _ := os.ReadFile(calls); !strings.Contains(string(b), "pull --quiet aheadloop/missing:1") {
		t.Fatalf("an executor that may pull did not:\n%s", b)
	}
}

// A Dockerfile "syntax" directive or the BUILDKIT_SYNTAX build argument
// would let the repository choose the BuildKit frontend (which decides how
// RUN steps run, network included): the build is refused before docker is
// invoked.
func TestBuildRefusesFrontendSelection(t *testing.T) {
	bin, calls := fakeDocker(t, "exit 1\n")
	e := &Executor{Binary: bin, Instance: "t"}
	for name, c := range map[string]struct {
		dockerfile string
		args       map[string]string
	}{
		"directive":       {"# syntax=evil/frontend:1\nFROM alpine\n", nil},
		"directive space": {"\xef\xbb\xbf#  Syntax = evil/frontend\nFROM alpine\n", nil},
		"build arg":       {"FROM alpine\n", map[string]string{"BUILDKIT_SYNTAX": "evil/frontend"}},
	} {
		ctxDir := filepath.Join(t.TempDir(), "ctx")
		os.MkdirAll(ctxDir, 0o755)
		os.WriteFile(filepath.Join(ctxDir, "Dockerfile"), []byte(c.dockerfile), 0o644)
		r := e.Build(context.Background(), executor.BuildSpec{AttemptID: "att_1", Context: ctxDir, Tag: "t", LogPath: filepath.Join(t.TempDir(), "log"),
			Check: config.Resolved{Name: "img", TimeoutSeconds: 30, Network: "none", Build: &config.Build{Dockerfile: "Dockerfile", Args: c.args}}})
		if r.Outcome != evidence.Errored || !strings.Contains(r.Reason, "frontend") {
			t.Errorf("%s: %+v", name, r.Result)
		}
	}
	if b, _ := os.ReadFile(calls); len(b) != 0 {
		t.Fatalf("docker was invoked:\n%s", b)
	}
}

// In cache-volume mode a cache is a Docker volume (never the host
// directory), named deterministically from its bookkeeping directory.
func TestCacheVolumesMountVolumes(t *testing.T) {
	e := &Executor{Instance: "t", CacheVolumes: true}
	s := executor.Spec{AttemptID: "att_1", Workspace: "/tmp/ws", CacheDirs: map[string]string{"c": "/home/al/caches/v2/p/c/i1"},
		Env:   evidence.Environment{ImageID: "sha256:x"},
		Check: config.Resolved{Name: "x", Run: []string{"true"}, Network: "none", CPUs: 1, MemoryMB: 64, Caches: []config.CacheMount{{Name: "c", Path: "/cache", ReadOnly: true}}}}
	args, err := e.Args(s)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	want := "type=volume,src=" + CacheVolume("/home/al/caches/v2/p/c/i1") + ",dst=/cache,readonly"
	if !strings.Contains(joined, want) || strings.Contains(joined, "src=/home/al/caches") {
		t.Fatalf("args: %s", joined)
	}
	if CacheVolume("/a/b") != CacheVolume("/a/b/") || CacheVolume("/a/b") == CacheVolume("/a/c") {
		t.Fatal("volume names")
	}
	for in, want := range map[string]int64{"0B": 0, "12B": 12, "1.5kB": 1500, "110MB": 110e6, "2.1GB": 2.1e9, "junk": 0} {
		if got := parseSize(in); got != want {
			t.Fatalf("parseSize(%q) = %d", in, got)
		}
	}
}

// A cache volume keeps its content across executions (the check runs as a
// non-root user), reports its size, and is removed with its directory.
func TestCacheVolumePersistsAndIsRemoved(t *testing.T) {
	e, env := setup(t)
	e.CacheVolumes = true
	dir := filepath.Join(t.TempDir(), "cache-instance")
	os.MkdirAll(dir, 0o700)
	t.Cleanup(func() { e.RemoveCache(dir) })
	write := spec(t, env, "sh", "-c", "head -c 200000 /dev/zero > /cache/blob && id -u")
	write.CacheDirs = map[string]string{"c": dir}
	write.Check.Caches = []config.CacheMount{{Name: "c", Path: "/cache"}}
	if r := e.Run(context.Background(), write); r.Outcome != evidence.Passed {
		t.Fatalf("write: %+v", r)
	}
	read := spec(t, env, "sh", "-c", "test -s /cache/blob")
	read.CacheDirs, read.Check.Caches = write.CacheDirs, write.Check.Caches
	if r := e.Run(context.Background(), read); r.Outcome != evidence.Passed {
		t.Fatalf("read: %+v", r)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("the host directory holds data: %v", entries)
	}
	if sizes, ok := e.CacheSizes(context.Background(), []string{dir}); !ok || sizes[dir] < 200000 {
		t.Fatalf("sizes: %v %v", sizes, ok)
	}
	if err := e.RemoveCache(dir); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := e.cmd(context.Background(), "volume", "ls", "-q", "--filter", "name="+CacheVolume(dir)); strings.TrimSpace(out) != "" {
		t.Fatal("volume not removed")
	}
}

// A check that runs in a built image (image_from) prepares its cache volume
// with that image: its content identity is a manifest digest, not a local
// image ID.
func TestCacheVolumeForABuiltImage(t *testing.T) {
	e, env := setup(t)
	e.CacheVolumes = true
	ref := "aheadloop.local/test/" + strings.ToLower(e.Instance) + ":1"
	if _, se, err := e.cmd(context.Background(), "tag", env.ImageID, ref); err != nil {
		t.Fatal(se)
	}
	t.Cleanup(func() { e.cmd(context.Background(), "rmi", ref) })
	dir := filepath.Join(t.TempDir(), "cache-instance")
	os.MkdirAll(dir, 0o700)
	t.Cleanup(func() { e.RemoveCache(dir) })
	s := spec(t, env, "sh", "-c", "touch /cache/ok")
	s.RunImage = ref
	s.Env.ImageID = "sha256:" + strings.Repeat("0", 64) // a manifest digest, absent locally
	s.CacheDirs = map[string]string{"c": dir}
	s.Check.Caches = []config.CacheMount{{Name: "c", Path: "/cache"}}
	if r := e.Run(context.Background(), s); r.Outcome != evidence.Passed {
		t.Fatalf("image_from with a cache volume: %+v", r)
	}
}

// The volume is prepared by the pinned helper image, never by the check's
// image: a check image without chown (distroless, or one built from the
// workspace) can use a cache, and its own chown never runs as root.
func TestCacheVolumePreparedByTheHelperImage(t *testing.T) {
	e, env := setup(t)
	e.CacheVolumes = true
	ctx := context.Background()
	ref := "aheadloop.local/test/nochown-" + strings.ToLower(e.Instance) + ":1"
	tmp := "aheadloop-test-nochown-" + strings.ToLower(e.Instance)
	if _, se, err := e.cmd(ctx, "run", "--name", tmp, "--user", "0:0", "--entrypoint", "sh", env.ImageID, "-c",
		"rm -f /bin/chown /usr/bin/chown && ! command -v chown"); err != nil {
		e.cmd(ctx, "rm", "--force", tmp)
		t.Fatal(se)
	}
	_, se, err := e.cmd(ctx, "commit", tmp, ref)
	e.cmd(ctx, "rm", "--force", tmp)
	if err != nil {
		t.Fatal(se)
	}
	t.Cleanup(func() { e.cmd(context.Background(), "rmi", ref) })
	dir := filepath.Join(t.TempDir(), "cache-instance")
	os.MkdirAll(dir, 0o700)
	t.Cleanup(func() { e.RemoveCache(dir) })
	s := spec(t, env, "sh", "-c", "touch /cache/ok && test \"$(stat -c %u /cache)\" = \"$(id -u)\"")
	s.RunImage = ref
	s.CacheDirs = map[string]string{"c": dir}
	s.Check.Caches = []config.CacheMount{{Name: "c", Path: "/cache"}}
	if r := e.Run(ctx, s); r.Outcome != evidence.Passed {
		b, _ := os.ReadFile(s.LogPath)
		t.Fatalf("cache with an image without chown: %+v\n%s", r, b)
	}
}

// Executions that share a cache start together: the volume is prepared once
// and no preparation container is left behind.
func TestConcurrentExecutionsPrepareACacheVolumeOnce(t *testing.T) {
	e, env := setup(t)
	e.CacheVolumes = true
	dir := filepath.Join(t.TempDir(), "cache-instance")
	os.MkdirAll(dir, 0o700)
	t.Cleanup(func() { e.RemoveCache(dir) })
	res := make(chan evidence.Outcome, 3)
	for i := 0; i < 3; i++ {
		go func(i int) {
			s := spec(t, env, "sh", "-c", fmt.Sprintf("touch /cache/f%d", i))
			s.CacheDirs = map[string]string{"c": dir}
			s.Check.Caches = []config.CacheMount{{Name: "c", Path: "/cache"}}
			res <- e.Run(context.Background(), s).Outcome
		}(i)
	}
	for i := 0; i < 3; i++ {
		if o := <-res; o != evidence.Passed {
			t.Fatalf("execution %d: %s", i, o)
		}
	}
	if out, _, _ := e.cmd(context.Background(), "ps", "--all", "--quiet", "--filter", "name=aheadloop-cacheprep-"); strings.TrimSpace(out) != "" {
		t.Fatalf("preparation containers left: %s", out)
	}
}

// A cache that lives only for one execution (execution scope, --no-cache)
// does not leave its volume behind; one a crash left behind is removed by
// the recovery sweep.
func TestScratchCacheVolumesAreRemoved(t *testing.T) {
	e, env := setup(t)
	e.CacheVolumes = true
	dir := filepath.Join(t.TempDir(), "work", "att_x", "caches", "c")
	os.MkdirAll(dir, 0o700)
	s := spec(t, env, "sh", "-c", "touch /cache/f")
	s.CacheDirs = map[string]string{"c": dir}
	s.ScratchCaches = map[string]bool{"c": true}
	s.Check.Caches = []config.CacheMount{{Name: "c", Path: "/cache"}}
	if r := e.Run(context.Background(), s); r.Outcome != evidence.Passed {
		t.Fatalf("run: %+v", r)
	}
	if out, _, _ := e.cmd(context.Background(), "volume", "ls", "--quiet", "--filter", "name="+CacheVolume(dir)); strings.TrimSpace(out) != "" {
		t.Fatal("scratch cache volume left after the execution")
	}
	left := "aheadloop-cache-scratch-" + strings.ToLower(e.Instance)
	if _, se, err := e.cmd(context.Background(), "volume", "create", "--label", "aheadloop.instance="+e.Instance, "--label", "aheadloop.scratch=true", left); err != nil {
		t.Fatal(se)
	}
	if _, err := e.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := e.cmd(context.Background(), "volume", "ls", "--quiet", "--filter", "name="+left); strings.TrimSpace(out) != "" {
		e.cmd(context.Background(), "volume", "rm", left)
		t.Fatal("recovery left a scratch cache volume")
	}
}
