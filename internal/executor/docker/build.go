package docker

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
)

// BuildProfile versions how image builds are invoked. v2: BuildKit
// provenance attestations are kept where the builder supports them, and the
// image's content identity is the platform manifest (or configuration)
// digest instead of the local image ID.
const BuildProfile = "docker-build/v2"

// Build builds an image with the Docker CLI's BuildKit builder. The
// daemon, not a check container, talks to Docker: the socket is never
// mounted anywhere. The context is a private copy of the snapshot; build
// steps run without network unless the check opts into "bridge"; no host
// credentials, SSH agents or secrets are forwarded (pulling a missing base
// image uses the Docker daemon's own registry credentials). CPU and memory
// limits are enforced only by a resource-limited builder (Limits); a
// build that requires enforced limits is refused by any other builder. The
// timeout and cancellation are always enforced.
func (e *Executor) Build(ctx context.Context, s executor.BuildSpec) executor.BuildResult {
	res := executor.BuildResult{Result: executor.Result{StartedAt: time.Now().UTC(), ExitCode: -1}}
	finish := func(o evidence.Outcome, reason string) executor.BuildResult {
		res.Outcome, res.Reason, res.FinishedAt = o, reason, time.Now().UTC()
		return res
	}
	b := s.Check.Build
	if b == nil {
		return finish(evidence.Errored, "not an image build")
	}
	if err := validHostPath(s.Context); err != nil {
		return finish(evidence.Errored, err.Error())
	}
	if err := executor.CheckBuildFrontend(s.Context, b.Dockerfile, b.Args); err != nil {
		return finish(evidence.Errored, err.Error())
	}
	rt, err := e.runtimeID(ctx)
	if err != nil {
		return finish(evidence.Errored, err.Error())
	}
	if b.Limits == config.BuildLimitsEnforced && !e.Limits.Satisfies(s.Check.CPUs, s.Check.MemoryMB) {
		return finish(evidence.Errored, fmt.Sprintf("this build requires enforced limits (cpus %g, memory %d MB); %s", s.Check.CPUs, s.Check.MemoryMB, e.limitsText()))
	}
	res.Builder = rt + " (" + BuildProfile + ") " + e.limitsText()
	iid := s.Context + ".iid"
	meta := s.Context + ".meta.json"
	// No per-attempt label: it would change the image configuration of
	// every build of identical input. The local tag names the attempt.
	args := []string{"buildx", "build", "--progress=plain", "--label", "aheadloop.managed=true",
		"--metadata-file", meta, "-f", filepath.Join(s.Context, filepath.FromSlash(b.Dockerfile))}
	if e.Limits.Name != "" {
		if _, err := e.EnsureBuilder(ctx); err != nil {
			return finish(evidence.Errored, err.Error())
		}
		args = append(args, "--builder", e.Limits.Name)
	}
	attest := e.attestations(ctx)
	if attest {
		// Keep BuildKit's provenance (minimal mode: no build arguments'
		// values beyond what the definition already holds). It changes the
		// image index on every build, so the content identity is the
		// platform manifest, not the index.
		args = append(args, "--provenance=mode=min")
	} else {
		args = append(args, "--provenance=false")
	}
	if s.Check.Network != "bridge" {
		args = append(args, "--network", "none") // RUN steps get no network
	}
	if b.Target != "" {
		args = append(args, "--target", b.Target)
	}
	if b.Platform != "" {
		args = append(args, "--platform", b.Platform)
	}
	keys := make([]string, 0, len(b.Args))
	for k := range b.Args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--build-arg", k+"="+b.Args[k])
	}
	switch b.Output {
	case config.ImageOutputOCI:
		if err := validHostPath(s.OCIDest); err != nil {
			return finish(evidence.Errored, err.Error())
		}
		args = append(args, "--output", "type=oci,dest="+s.OCIDest)
	default:
		args = append(args, "--iidfile", iid, "--tag", s.Tag)
		if e.Limits.Name != "" {
			args = append(args, "--load") // the container driver keeps results in its own store
		}
	}
	args = append(args, s.Context)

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
	cmd := exec.Command(e.bin(), args...)
	cmd.Env = append(dockerEnv(), "DOCKER_BUILDKIT=1", "BUILDKIT_PROGRESS=plain")
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return finish(evidence.Errored, "start docker build: "+err.Error())
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-runCtx.Done():
		// The CLI cancels the BuildKit solve on SIGINT; kill it if it does not.
		syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-done
		}
	}
	res.LogBytes, res.LogTruncated, res.Tail = out.written, out.truncated, string(out.tail)
	res.LogDigest = hex.EncodeToString(out.h.Sum(nil))
	switch {
	case ctx.Err() != nil:
		return finish(evidence.Cancelled, "cancelled")
	case runCtx.Err() != nil:
		return finish(evidence.TimedOut, fmt.Sprintf("build exceeded timeout of %ds", s.Check.TimeoutSeconds))
	case waitErr != nil:
		if ee, ok := waitErr.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		}
		if strings.Contains(res.Tail, "Cannot connect to the Docker daemon") || strings.Contains(res.Tail, "failed to connect to the docker API") {
			return finish(evidence.Errored, "the Docker daemon is not available")
		}
		if builderLost(res.Tail) {
			// The builder itself went away (its connection broke, for
			// example BuildKit killed by its container's memory limit):
			// infrastructure, not a verdict on this build.
			return finish(evidence.Errored, "the builder stopped during the build: "+lastLine(res.Tail))
		}
		if strings.Contains(res.Tail, "cannot allocate memory") || strings.Contains(res.Tail, "ResourceExhausted") {
			return finish(evidence.Failed, "image build failed: the build exceeded the builder's memory limit ("+lastLine(res.Tail)+")")
		}
		if strings.Contains(res.Tail, "exit code: 137") {
			// SIGKILL of a RUN step: the kernel's OOM killer when the step
			// exceeds the builder's memory limit (the same limit can also
			// surface as a failed allocation, above).
			return finish(evidence.Failed, "image build failed: a build step was killed (exit code 137, usually the builder's memory limit): "+lastLine(res.Tail))
		}
		return finish(evidence.Failed, "image build failed: "+lastLine(res.Tail))
	}
	res.ExitCode = 0
	res.BaseImages = e.baseImages(filepath.Join(s.Context, filepath.FromSlash(b.Dockerfile)))
	md := readMetadata(meta)
	res.Provenance = md.provenance
	if b.Output == config.ImageOutputOCI {
		res.Platform = firstNonEmpty(b.Platform, platformOf(rt))
		res.Identity = &executor.ImageIdentity{Kind: "oci-layout", IndexDigest: md.digest, Attestations: attestText(attest, md)}
		return finish(evidence.Passed, "")
	}
	idb, err := os.ReadFile(iid)
	local := strings.TrimSpace(string(idb))
	if err != nil || !strings.HasPrefix(local, "sha256:") {
		return finish(evidence.Errored, "the builder reported no image id")
	}
	if pl, _, err := e.cmd(context.Background(), "image", "inspect", "--format", `{{.Os}}/{{.Architecture}}{{with index . "Variant"}}/{{.}}{{end}}`, local); err == nil {
		res.Platform = pl
	}
	id, err := e.ImageIdentity(context.Background(), local, res.Platform)
	if err != nil {
		return finish(evidence.Errored, err.Error())
	}
	if md.mediaType == mediaIndex {
		id.IndexDigest = md.digest
	}
	id.Attestations = attestText(attest, md)
	res.Identity = &id
	if id.Kind == executor.IdentityManifest {
		res.ImageID = id.ManifestDigest
	} else {
		res.ImageID = id.ConfigDigest
	}
	return finish(evidence.Passed, "")
}

const (
	mediaIndex    = "application/vnd.oci.image.index.v1+json"
	mediaManifest = "application/vnd.oci.image.manifest.v1+json"
)

type buildMetadata struct {
	digest, mediaType string
	provenance        []byte
}

// readMetadata reads the builder's result metadata (--metadata-file).
func readMetadata(name string) buildMetadata {
	var md buildMetadata
	b, err := os.ReadFile(name)
	if err != nil || len(b) > 4<<20 {
		return md
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return md
	}
	var desc struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
	}
	if json.Unmarshal(raw["containerimage.descriptor"], &desc) == nil {
		md.digest, md.mediaType = desc.Digest, desc.MediaType
	}
	if p := raw["buildx.build.provenance"]; len(p) > 0 && len(p) <= 1<<20 {
		md.provenance = []byte(p)
	}
	return md
}

func attestText(requested bool, md buildMetadata) string {
	switch {
	case !requested:
		return "not supported by this builder (classic image store)"
	case len(md.provenance) > 0:
		return "provenance (mode=min)"
	default:
		return "provenance requested; the builder reported none"
	}
}

// attestations reports whether the builder keeps attestations with locally
// stored images: the containerd image store does, as does a container
// builder loading into it; the classic store drops them.
func (e *Executor) attestations(ctx context.Context) bool {
	e.rmu.Lock()
	defer e.rmu.Unlock()
	if e.store == "" {
		out, _, err := e.cmd(ctx, "info", "--format", "{{json .DriverStatus}}")
		switch {
		case err != nil:
			return false
		case strings.Contains(out, "io.containerd.snapshotter"):
			e.store = "containerd"
		default:
			e.store = "classic"
		}
	}
	return e.store == "containerd"
}

// ImageIdentity reads the identifiers of a local image. With the containerd
// image store the content identity is the platform manifest digest (stable
// when attestations change); with the classic store the image ID is the
// configuration digest.
func (e *Executor) ImageIdentity(ctx context.Context, ref, platform string) (executor.ImageIdentity, error) {
	id := executor.ImageIdentity{}
	local, _, err := e.cmd(ctx, "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		return id, fmt.Errorf("inspect built image: %v", err)
	}
	id.LocalID = local
	if platform != "" {
		if out, _, err := e.cmd(ctx, "image", "inspect", "--platform", platform, "--format", "{{json .Descriptor}}", ref); err == nil {
			var d struct {
				MediaType string `json:"mediaType"`
				Digest    string `json:"digest"`
			}
			if json.Unmarshal([]byte(out), &d) == nil && strings.HasPrefix(d.Digest, "sha256:") && d.MediaType != mediaIndex {
				id.Kind, id.ManifestDigest = executor.IdentityManifest, d.Digest
				return id, nil
			}
		}
	}
	// Classic image store: the image ID is the configuration digest.
	id.Kind, id.ConfigDigest = executor.IdentityConfig, local
	return id, nil
}

func (e *Executor) limitsText() string {
	if e.Limits.Name == "" {
		return "default builder: CPU and memory limits are not enforced"
	}
	return fmt.Sprintf("resource-limited builder %s: cpus %g, memory %d MB (enforced by its container)", e.Limits.Name, e.Limits.CPUs, e.Limits.MemoryMB)
}

// EnsureBuilder creates (once) and verifies the resource-limited builder: a
// BuildKit instance with the docker-container driver whose container has
// exactly the configured CPU quota and memory limit (swap disabled). It
// never uses a builder of that name with other limits.
func (e *Executor) EnsureBuilder(ctx context.Context) (executor.BuilderLimits, error) {
	l := e.Limits
	if l.Name == "" {
		return l, nil
	}
	if !l.Enforced() {
		return l, fmt.Errorf("resource-limited builder %s needs both cpus and memory limits", l.Name)
	}
	e.bmu.Lock()
	defer e.bmu.Unlock()
	if e.builderOK {
		return l, nil
	}
	if !builderName.MatchString(l.Name) {
		return l, fmt.Errorf("invalid builder name %q", l.Name)
	}
	mem := fmt.Sprintf("%dm", l.MemoryMB)
	quota := int64(l.CPUs * 100000)
	if _, _, err := e.cmd(ctx, "buildx", "inspect", l.Name); err != nil {
		opts := fmt.Sprintf("memory=%s,memory-swap=%s,cpu-quota=%d,cpu-period=100000", mem, mem, quota)
		cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		_, se, err := e.cmd(cctx, "buildx", "create", "--name", l.Name, "--driver", "docker-container", "--driver-opt", opts, "--bootstrap")
		cancel()
		if err != nil {
			return l, fmt.Errorf("create resource-limited builder %s: %s", l.Name, lastLine(se))
		}
	} else if _, se, err := e.cmd(ctx, "buildx", "inspect", "--bootstrap", l.Name); err != nil {
		return l, fmt.Errorf("start builder %s: %s", l.Name, lastLine(se))
	}
	out, _, err := e.cmd(ctx, "inspect", "buildx_buildkit_"+l.Name+"0", "--format", "{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.CpuQuota}} {{.HostConfig.CpuPeriod}}")
	if err != nil {
		return l, fmt.Errorf("builder %s: cannot verify its limits (%v)", l.Name, err)
	}
	want := fmt.Sprintf("%d %d %d 100000", int64(l.MemoryMB)<<20, int64(l.MemoryMB)<<20, quota)
	if strings.TrimSpace(out) != want {
		return l, fmt.Errorf("builder %s exists with other limits (%s; want %s): remove it (docker buildx rm %s) or choose another name", l.Name, out, want, l.Name)
	}
	e.builderOK = true
	return l, nil
}

var builderName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// BuildEnvironment identifies the builder.
func (e *Executor) BuildEnvironment(ctx context.Context) (evidence.Environment, error) {
	rt, err := e.runtimeID(ctx)
	if err != nil {
		return evidence.Environment{}, err
	}
	prof := BuildProfile
	if e.Limits.Name != "" {
		prof += fmt.Sprintf(";builder=limited;cpus=%g;memory=%d", e.Limits.CPUs, e.Limits.MemoryMB)
	}
	return evidence.Environment{Executor: "docker", Runtime: rt, Profile: prof, Platform: platformOf(rt)}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func platformOf(runtime string) string {
	if f := strings.Fields(runtime); len(f) == 3 {
		return f[2]
	}
	return ""
}

// baseImages lists the FROM references of a Dockerfile (stage names are
// skipped) and the local image IDs they resolve to now (best effort).
func (e *Executor) baseImages(dockerfile string) []executor.BaseImage {
	f, err := os.Open(dockerfile)
	if err != nil {
		return nil
	}
	defer f.Close()
	stages := map[string]bool{}
	var out []executor.BaseImage
	sc := bufio.NewScanner(f)
	for sc.Scan() && len(out) < 16 {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		ref := ""
		for i := 1; i < len(fields); i++ {
			if strings.HasPrefix(fields[i], "--") {
				continue
			}
			if ref == "" {
				ref = fields[i]
			} else if strings.EqualFold(fields[i], "AS") && i+1 < len(fields) {
				stages[strings.ToLower(fields[i+1])] = true
			}
		}
		if ref == "" || strings.EqualFold(ref, "scratch") || stages[strings.ToLower(ref)] || strings.Contains(ref, "$") {
			continue
		}
		bi := executor.BaseImage{Ref: ref}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if id, _, err := e.cmd(ctx, "image", "inspect", "--format", "{{.Id}}", ref); err == nil {
			bi.ID = id
		}
		cancel()
		out = append(out, bi)
	}
	return out
}

// RemoveImage removes a local image tag Aheadloop created (artifact
// pruning). The image itself goes when no tag or container uses it.
func (e *Executor) RemoveImage(ctx context.Context, ref string) error {
	_, se, err := e.cmd(ctx, "image", "rm", ref)
	if err != nil && !strings.Contains(se, "No such image") {
		return fmt.Errorf("docker image rm %s: %s", ref, se)
	}
	return nil
}

// RunProfile is the profile of check containers (identity component): the
// template version, the PID limit, the default user and, when caches are
// Docker named volumes, that storage (another file system than a bind mount).
func (e *Executor) RunProfile() string {
	p := fmt.Sprintf("%s;pids=%d;user=%s", Profile, e.pids(), defaultUser())
	if e.CacheVolumes {
		p += ";caches=volume"
	}
	return p
}

// SaveImage writes an image to a tar file (artifact export); dst must not
// exist (docker save would overwrite it).
func (e *Executor) SaveImage(ctx context.Context, id, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%s already exists", dst)
	}
	if _, se, err := e.cmd(ctx, "image", "save", "--output", dst, id); err != nil {
		return fmt.Errorf("docker image save: %s", se)
	}
	return nil
}

// LoadImage loads an image archive (docker save format) into the local
// image store (remote execution: a consumer's worker loads the
// verified archive its producer's worker built).
func (e *Executor) LoadImage(ctx context.Context, archive string) error {
	if err := validHostPath(archive); err != nil {
		return err
	}
	if _, se, err := e.cmd(ctx, "image", "load", "--quiet", "--input", archive); err != nil {
		return fmt.Errorf("docker image load: %s", lastLine(se))
	}
	return nil
}

// RuntimeID identifies the container engine (server version and platform).
func (e *Executor) RuntimeID(ctx context.Context) (string, error) { return e.runtimeID(ctx) }

// builderLost reports a build that ended because the connection to the
// builder broke (gRPC Unavailable: the BuildKit daemon exited or restarted),
// not because a build step failed.
func builderLost(tail string) bool {
	return strings.Contains(tail, "code = Unavailable") &&
		(strings.Contains(tail, "error reading from server") || strings.Contains(tail, "connection reset") || strings.Contains(tail, "transport is closing"))
}
