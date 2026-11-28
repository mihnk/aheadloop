package kube

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/kube"
)

func testBackend(t *testing.T, mut func(*Config)) *Backend {
	cfg := Config{Namespace: "aheadloop-exec", BuildNamespace: "aheadloop-build", Platform: "linux/amd64", Image: "aheadloop@" + testDigest,
		BuildKit: &BuildKitConfig{Image: "moby/buildkit:rootless@" + testDigest, Version: "v0", ProcessSandbox: true}}
	if mut != nil {
		mut(&cfg)
	}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	return &Backend{cfg: cfg, worker: "w1", instance: "wi-1"}
}

func runWorkload() *workload {
	return &workload{kind: "run", name: "al-asg-1-g1", namespace: "aheadloop-exec", assignment: "asg_1", generation: 1, image: "golang@" + testDigest,
		command: []string{"go", "test", "./..."}, env: map[string]string{"GOFLAGS": "-mod=readonly"}, workingDir: "/workspace", cpus: 1.5, memMB: 512,
		user: &uidgid{65532, 65532}, deadline: 600, readOnlyFS: true,
		artifacts: []artifactMount{{index: 0, target: "/gomod"}, {index: 1, target: "/artifacts/svc", file: true, name: "svc"}},
		caches:    []config.CacheMount{{Name: "go", Path: "/cache/go"}}}
}

// The generated execution Pod meets the Pod Security "restricted" profile
// and Aheadloop's own rules: no retries, no token, no service links,
// non-root, all capabilities dropped, seccomp RuntimeDefault, limits equal
// to requests, the Pod Secret only in the trusted containers.
func TestGeneratedRunPodIsRestricted(t *testing.T) {
	b := testBackend(t, nil)
	j, err := b.job(runWorkload())
	if err != nil {
		t.Fatal(err)
	}
	ps := j.Spec.Template.Spec
	if *j.Spec.BackoffLimit != 0 || j.Spec.PodReplacementPolicy != "Failed" || ps.RestartPolicy != "Never" {
		t.Fatal("Kubernetes retries must be disabled")
	}
	if *ps.AutomountServiceAccountToken || *ps.EnableServiceLinks || ps.ServiceAccountName != "aheadloop-exec" {
		t.Fatal("service account token or links")
	}
	if ps.NodeSelector["kubernetes.io/arch"] != "amd64" || ps.NodeSelector["kubernetes.io/os"] != "linux" {
		t.Fatalf("platform selector %v", ps.NodeSelector)
	}
	main := ps.Containers[0]
	if main.Name != cMain || main.Resources.Limits["cpu"] != "1500m" || main.Resources.Requests["memory"] != "512Mi" || main.Resources.Limits["memory"] != "512Mi" {
		t.Fatalf("resources %+v", main.Resources)
	}
	sc := main.SecurityContext
	if !*sc.RunAsNonRoot || *sc.RunAsUser != 65532 || *sc.AllowPrivilegeEscalation || *sc.Privileged || sc.Capabilities.Drop[0] != "ALL" ||
		sc.SeccompProfile.Type != "RuntimeDefault" || !*sc.ReadOnlyRootFilesystem {
		t.Fatalf("security context %+v", sc)
	}
	for _, m := range main.VolumeMounts {
		if m.Name == "secret" {
			t.Fatal("the check container mounts the Pod secret")
		}
		if m.Name == "artifacts" && !m.ReadOnly {
			t.Fatal("artifacts must be read-only")
		}
	}
	for _, v := range ps.Volumes {
		if v.EmptyDir == nil && v.Secret == nil {
			t.Fatalf("volume %s is neither emptyDir nor Secret", v.Name)
		}
	}
	b2, _ := json.Marshal(j)
	for _, bad := range []string{"hostPath", "hostNetwork", "privileged\":true", "hostPID", "SYS_ADMIN"} {
		if strings.Contains(string(b2), bad) {
			t.Fatalf("generated Job contains %s", bad)
		}
	}
}

func TestForbiddenPodConfigurationsAreRejected(t *testing.T) {
	b := testBackend(t, nil)
	base := func() kube.PodSpec {
		j, err := b.job(runWorkload())
		if err != nil {
			t.Fatal(err)
		}
		return j.Spec.Template.Spec
	}
	cases := map[string]func(p *kube.PodSpec){
		"privileged":   func(p *kube.PodSpec) { p.Containers[0].SecurityContext.Privileged = kube.Ptr(true) },
		"host network": func(p *kube.PodSpec) { p.HostNetwork = true },
		"host PID":     func(p *kube.PodSpec) { p.HostPID = true },
		"hostPath volume": func(p *kube.PodSpec) {
			p.Volumes = append(p.Volumes, kube.Volume{Name: "h", HostPath: json.RawMessage(`{"path":"/"}`)})
		},
		"docker socket": func(p *kube.PodSpec) {
			p.Volumes = append(p.Volumes, kube.Volume{Name: "sock", HostPath: json.RawMessage(`{"path":"/var/run/docker.sock"}`)})
		},
		"added capability":   func(p *kube.PodSpec) { p.Containers[0].SecurityContext.Capabilities.Add = []string{"SYS_ADMIN"} },
		"privilege escalate": func(p *kube.PodSpec) { p.Containers[0].SecurityContext.AllowPrivilegeEscalation = kube.Ptr(true) },
		"root":               func(p *kube.PodSpec) { p.Containers[0].SecurityContext.RunAsUser = kube.Ptr(int64(0)) },
		"token mounted":      func(p *kube.PodSpec) { p.AutomountServiceAccountToken = kube.Ptr(true) },
		"other SA":           func(p *kube.PodSpec) { p.ServiceAccountName = "default" },
		"secret in check": func(p *kube.PodSpec) {
			p.Containers[0].VolumeMounts = append(p.Containers[0].VolumeMounts, kube.VolumeMount{Name: "secret", MountPath: "/s"})
		},
		"no limits":           func(p *kube.PodSpec) { delete(p.Containers[0].Resources.Limits, "memory") },
		"unconfined seccomp":  func(p *kube.PodSpec) { p.Containers[0].SecurityContext.SeccompProfile.Type = "Unconfined" },
		"unmasked proc":       func(p *kube.PodSpec) { p.Containers[0].SecurityContext.ProcMount = kube.Ptr("Unmasked") },
		"sidecar":             func(p *kube.PodSpec) { p.InitContainers[0].RestartPolicy = "Always" },
		"pinned node":         func(p *kube.PodSpec) { p.NodeName = "node-a" },
		"retries":             func(p *kube.PodSpec) { p.RestartPolicy = "OnFailure" },
		"unbounded emptyDir":  func(p *kube.PodSpec) { p.Volumes[1].EmptyDir.SizeLimit = "" },
		"user ns in run pods": func(p *kube.PodSpec) { p.HostUsers = kube.Ptr(false) },
	}
	for name, mut := range cases {
		p := base()
		mut(&p)
		if err := validate(&p, false, "aheadloop-exec"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	p := base()
	if err := validate(&p, false, "aheadloop-exec"); err != nil {
		t.Fatalf("the generated Pod is refused: %v", err)
	}
}

func TestRepositoryInputsCannotShapeThePod(t *testing.T) {
	b := testBackend(t, nil)
	for name, mut := range map[string]func(w *workload){
		"artifact over the secret": func(w *workload) { w.artifacts[0].target = "/var/run/aheadloop" },
		"artifact relative":        func(w *workload) { w.artifacts[0].target = "../x" },
		"artifact over /tmp":       func(w *workload) { w.artifacts[0].target = "/tmp" },
		"cache over the secret":    func(w *workload) { w.caches[0].Path = "/var/run/aheadloop/x" },
		"bad env name":             func(w *workload) { w.env = map[string]string{"A=B": "x"} },
		"no command":               func(w *workload) { w.command = nil },
	} {
		w := runWorkload()
		mut(w)
		if _, err := b.job(w); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseUser("0:0", 65532); err == nil {
		t.Error("root user accepted")
	}
}

// The build Pod carries exactly the documented BuildKit exceptions, on the
// BuildKit container only; the trusted containers stay restricted.
func TestBuildPodExceptionsAreConfined(t *testing.T) {
	b := testBackend(t, nil)
	w := &workload{kind: "build", name: "al-asg-2-g1", namespace: "aheadloop-build", assignment: "asg_2", generation: 1, image: b.cfg.BuildKit.Image,
		command: []string{"buildctl-daemonless.sh"}, args: []string{"build"}, cpus: 1, memMB: 1024, network: true, user: &uidgid{1000, 1000}, deadline: 600}
	j, err := b.job(w)
	if err != nil {
		t.Fatal(err)
	}
	ps := j.Spec.Template.Spec
	if ps.HostUsers == nil || *ps.HostUsers {
		t.Fatal("build Pods with the process sandbox need a user namespace")
	}
	for _, c := range append(ps.InitContainers, ps.Containers...) {
		sc := c.SecurityContext
		if c.Name == cMain {
			if *sc.Privileged || sc.SeccompProfile.Type != "Unconfined" || sc.ProcMount == nil {
				t.Fatalf("BuildKit context %+v", sc)
			}
			for _, m := range c.VolumeMounts {
				if m.Name == "secret" {
					t.Fatal("BuildKit mounts the Pod token")
				}
			}
			continue
		}
		if *sc.AllowPrivilegeEscalation || sc.SeccompProfile.Type != "RuntimeDefault" {
			t.Fatalf("%s is not restricted", c.Name)
		}
	}
	for _, v := range ps.Volumes {
		if v.Name == "idmap" && (len(v.Secret.Items) != 2 || v.Secret.Items[0].Key != "subuid") {
			t.Fatal("the id map projects more than subuid/subgid")
		}
	}
	// The same exceptions are refused in a run Pod.
	if err := validate(&ps, false, "aheadloop-exec"); err == nil {
		t.Fatal("build exceptions accepted for a run Pod")
	}
}

func TestConfigRequiresPinnedImages(t *testing.T) {
	for name, mut := range map[string]func(*Config){
		"executor image tag": func(c *Config) { c.Image = "aheadloop:latest" },
		"buildkit tag":       func(c *Config) { c.BuildKit.Image = "moby/buildkit:rootless" },
		"namespace":          func(c *Config) { c.Namespace = "Bad_NS" },
		"platform":           func(c *Config) { c.Platform = "arm64" },
	} {
		cfg := Config{Namespace: "aheadloop-exec", BuildNamespace: "b", Platform: "linux/amd64", Image: "aheadloop@" + testDigest,
			BuildKit: &BuildKitConfig{Image: "moby/buildkit@" + testDigest}}
		mut(&cfg)
		if err := cfg.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Executions on differently selected nodes (node pools, runtime classes)
// have different execution profiles, so their identities differ and their
// results are never reused for each other.
func TestNodeSelectionIsPartOfTheExecutionIdentity(t *testing.T) {
	base := testBackend(t, nil).RunProfile()
	gpu := testBackend(t, func(c *Config) { c.NodeSelector = map[string]string{"pool": "gpu", "zone": "a"} }).RunProfile()
	gpu2 := testBackend(t, func(c *Config) { c.NodeSelector = map[string]string{"zone": "a", "pool": "gpu"} }).RunProfile()
	kata := testBackend(t, func(c *Config) { c.RuntimeClass = "kata" }).RunProfile()
	if base == gpu || base == kata || gpu != gpu2 || !strings.Contains(gpu, ";node:pool=gpu;node:zone=a") {
		t.Fatalf("profiles: %q %q %q %q", base, gpu, gpu2, kata)
	}
	// The architecture is pinned on every Pod (nodeSelector kubernetes.io/arch).
	j, err := testBackend(t, nil).job(runWorkload())
	if err != nil {
		t.Fatal(err)
	}
	if j.Spec.Template.Spec.NodeSelector["kubernetes.io/arch"] != "amd64" {
		t.Fatalf("node selector: %v", j.Spec.Template.Spec.NodeSelector)
	}
}

// Node affinity, tolerations, the priority class and the emptyDir size
// limits place and bound Pods like a node selector does: they are part of
// the execution (and build) profile, canonically (JSON key order does not
// matter).
func TestPodPlacementAndSizesArePartOfTheExecutionIdentity(t *testing.T) {
	base := testBackend(t, nil)
	if !strings.HasPrefix(base.RunProfile(), "kubernetes/v3;") || Profile != "kubernetes/v3" || BuildProfile != "kubernetes-buildkit/v3" {
		t.Fatalf("profile version: %q", base.RunProfile())
	}
	aff := []byte(`{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchExpressions":[{"key":"pool","operator":"In","values":["gpu"]}]}]}}}`)
	variants := map[string]func(c *Config){
		"affinity": func(c *Config) { c.Affinity = aff },
		"tolerations": func(c *Config) {
			c.Tolerations = []json.RawMessage{[]byte(`{"key":"gpu","operator":"Exists","effect":"NoSchedule"}`)}
		},
		"priority":  func(c *Config) { c.PriorityClass = "high" },
		"workspace": func(c *Config) { c.WorkspaceSizeMB = 64 },
		"tmp":       func(c *Config) { c.TmpSizeMB = 16 },
	}
	bctx := func(b *Backend) string {
		b.version = "v1.37.0"
		b.verAt = time.Now()
		env, err := b.BuildEnvironment(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return env.Profile
	}
	baseBuild := bctx(base)
	for name, mut := range variants {
		b := testBackend(t, mut)
		if b.RunProfile() == base.RunProfile() {
			t.Errorf("%s: same execution profile", name)
		}
		if bctx(b) == baseBuild {
			t.Errorf("%s: same build profile", name)
		}
	}
	for name, mut := range map[string]func(c *Config){
		"buildkit cache":  func(c *Config) { c.BuildKit.CacheSizeMB = 8192 },
		"buildkit output": func(c *Config) { c.BuildKit.OutputMB = 8192 },
	} {
		if bctx(testBackend(t, mut)) == baseBuild {
			t.Errorf("%s: same build profile", name)
		}
	}
	// Equivalent JSON, another key order: the same profile.
	a := testBackend(t, func(c *Config) { c.Affinity = aff }).RunProfile()
	b := testBackend(t, func(c *Config) {
		c.Affinity = []byte(` {"nodeAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": {"nodeSelectorTerms": [{"matchExpressions": [{"values": ["gpu"], "operator": "In", "key": "pool"}]}]}}}`)
	}).RunProfile()
	if a != b {
		t.Fatalf("key order changed the profile: %q %q", a, b)
	}
}
