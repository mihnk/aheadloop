package kube

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/kube"
)

// Container names and fixed paths inside execution Pods.
const (
	cStage   = "stage"
	cMain    = "main"
	cCollect = "collect"

	secretDir   = "/var/run/aheadloop"
	stageRoot   = "/stage"
	outRoot     = "/out"
	maxEnvBytes = 64 << 10
)

type workload struct {
	kind       string // run | build
	name       string
	namespace  string
	assignment string
	generation int
	image      string // main container image
	command    []string
	args       []string
	env        map[string]string
	workingDir string
	cpus       float64
	memMB      int
	deadline   int64
	network    bool // egress allowed (label for NetworkPolicy)
	readOnlyWS bool
	readOnlyFS bool
	user       *uidgid
	artifacts  []artifactMount
	caches     []config.CacheMount
	tmpMB      int // the check's tmp_mb (0: the executor's tmp size)
	// build Pods
	buildkit bool
}

// tmpSize is the /tmp size of the workload: the check's tmp_mb, else the
// executor's default.
func (w *workload) tmpSize(def int) int {
	if w.tmpMB > 0 {
		return w.tmpMB
	}
	return def
}

type artifactMount struct {
	index  int
	target string // container path
	file   bool   // a single file (mounted with subPath)
	name   string // file name for single files
}

type uidgid struct{ uid, gid int64 }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseUser accepts only numeric non-root "uid" or "uid:gid".
func parseUser(u string, def int64) (*uidgid, error) {
	if u == "" {
		return &uidgid{def, def}, nil
	}
	a, b, hasGid := strings.Cut(u, ":")
	uid, err := strconv.ParseInt(a, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("user %q: the Kubernetes executor needs a numeric uid[:gid]", u)
	}
	gid := uid
	if hasGid {
		if gid, err = strconv.ParseInt(b, 10, 64); err != nil {
			return nil, fmt.Errorf("user %q: the Kubernetes executor needs a numeric uid[:gid]", u)
		}
	}
	if uid <= 0 || gid < 0 {
		return nil, fmt.Errorf("user %q: verification containers never run as root on Kubernetes", u)
	}
	return &uidgid{uid, gid}, nil
}

func quantityCPU(c float64) string { return strconv.FormatInt(int64(c*1000+0.5), 10) + "m" }
func quantityMB(mb int) string     { return strconv.Itoa(mb) + "Mi" }

// job builds the Job for a workload. Everything in it is derived from the
// operator's configuration and the resolved check: repository configuration
// contributes only the image, command, environment values, resources,
// timeout, network opt-in and mount targets, each validated here.
func (b *Backend) job(w *workload) (*kube.Job, error) {
	if len(w.command) == 0 {
		return nil, errors.New("no command")
	}
	env := []kube.EnvVar{{Name: "HOME", Value: "/tmp"}, {Name: "TMPDIR", Value: "/tmp"}}
	keys := make([]string, 0, len(w.env))
	for k := range w.env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	size := 0
	for _, k := range keys {
		if !envName.MatchString(k) {
			return nil, fmt.Errorf("environment variable name %q is not valid", k)
		}
		if k == "HOME" || k == "TMPDIR" {
			continue
		}
		size += len(k) + len(w.env[k])
		env = append(env, kube.EnvVar{Name: k, Value: w.env[k]})
	}
	if size > maxEnvBytes {
		return nil, errors.New("environment too large")
	}
	labels := map[string]string{labelManaged: "aheadloop", labelWorker: b.worker, labelInstance: b.instance, labelAssignment: labelValue(w.assignment),
		labelGeneration: strconv.Itoa(w.generation), labelJob: w.name, labelKind: w.kind, labelNetwork: "none"}
	if w.network {
		labels[labelNetwork] = "egress"
	}
	trusted := func(name string, args ...string) kube.Container {
		return kube.Container{Name: name, Image: b.cfg.Image, ImagePullPolicy: "IfNotPresent", Command: append([]string{"/aheadloop"}, args...),
			Resources: kube.ResourceRequirements{Requests: map[string]string{"cpu": "50m", "memory": "64Mi"}, Limits: map[string]string{"cpu": "500m", "memory": "256Mi"}},
			Env:       []kube.EnvVar{{Name: "AHEADLOOP_POD_SECRET", Value: secretDir}},
			SecurityContext: &kube.SecurityContext{RunAsNonRoot: kube.Ptr(true), RunAsUser: kube.Ptr(b.cfg.RunAsUser), RunAsGroup: kube.Ptr(b.cfg.RunAsUser),
				ReadOnlyRootFilesystem: kube.Ptr(true), AllowPrivilegeEscalation: kube.Ptr(false), Privileged: kube.Ptr(false),
				Capabilities: &kube.Capabilities{Drop: []string{"ALL"}}, SeccompProfile: &kube.SeccompProfile{Type: "RuntimeDefault"}}}
	}
	stage := trusted(cStage, "kube-pod", "stage")
	stage.VolumeMounts = []kube.VolumeMount{{Name: "secret", MountPath: secretDir, ReadOnly: true}, {Name: "workspace", MountPath: stageRoot + "/workspace"},
		{Name: "artifacts", MountPath: stageRoot + "/artifacts"}}
	collect := trusted(cCollect, "kube-pod", "collect")
	vols := []kube.Volume{
		{Name: "secret", Secret: &kube.SecretVolumeSource{SecretName: w.name, DefaultMode: kube.Ptr(int32(0o440))}},
		{Name: "workspace", EmptyDir: &kube.EmptyDirVolumeSource{SizeLimit: quantityMB(b.cfg.WorkspaceSizeMB)}},
		{Name: "artifacts", EmptyDir: &kube.EmptyDirVolumeSource{SizeLimit: quantityMB(b.cfg.WorkspaceSizeMB)}},
		{Name: "tmp", EmptyDir: &kube.EmptyDirVolumeSource{SizeLimit: quantityMB(w.tmpSize(b.cfg.TmpSizeMB))}},
	}
	user := w.user
	main := kube.Container{Name: cMain, Image: w.image, ImagePullPolicy: "IfNotPresent", Command: w.command, Args: w.args, WorkingDir: w.workingDir, Env: env,
		Resources: kube.ResourceRequirements{
			Requests: map[string]string{"cpu": quantityCPU(w.cpus), "memory": quantityMB(w.memMB)},
			Limits:   map[string]string{"cpu": quantityCPU(w.cpus), "memory": quantityMB(w.memMB)}},
		SecurityContext: &kube.SecurityContext{RunAsNonRoot: kube.Ptr(true), RunAsUser: kube.Ptr(user.uid), RunAsGroup: kube.Ptr(user.gid),
			ReadOnlyRootFilesystem: kube.Ptr(w.readOnlyFS), AllowPrivilegeEscalation: kube.Ptr(false), Privileged: kube.Ptr(false),
			Capabilities: &kube.Capabilities{Drop: []string{"ALL"}}, SeccompProfile: &kube.SeccompProfile{Type: "RuntimeDefault"}},
		VolumeMounts: []kube.VolumeMount{{Name: "tmp", MountPath: "/tmp"}}}
	if w.kind == "build" {
		// The BuildKit container: rootless, unprivileged, its own user
		// namespace (newuidmap is setuid), seccomp and AppArmor unconfined
		// so that it can create the user and mount namespaces of the build
		// sandbox. Only in the dedicated build namespace (documented).
		bk := b.cfg.BuildKit
		main.SecurityContext = &kube.SecurityContext{RunAsNonRoot: kube.Ptr(true), RunAsUser: kube.Ptr(int64(1000)), RunAsGroup: kube.Ptr(int64(1000)),
			ReadOnlyRootFilesystem: kube.Ptr(false), AllowPrivilegeEscalation: kube.Ptr(true), Privileged: kube.Ptr(false),
			SeccompProfile: &kube.SeccompProfile{Type: "Unconfined"}, AppArmorProfile: &kube.AppArmorProfile{Type: "Unconfined"}}
		if bk.ProcessSandbox {
			// The sandbox mounts a fresh /proc for RUN steps: an unmasked
			// /proc, allowed only inside a Pod user namespace. rootlesskit's
			// subordinate ids must lie inside the Pod's 65536 ids: only the
			// idmap keys of the Pod Secret are projected (never the token).
			main.SecurityContext.ProcMount = kube.Ptr("Unmasked")
			vols = append(vols, kube.Volume{Name: "idmap", Secret: &kube.SecretVolumeSource{SecretName: w.name, DefaultMode: kube.Ptr(int32(0o444)),
				Items: []kube.KeyToPath{{Key: "subuid", Path: "subuid"}, {Key: "subgid", Path: "subgid"}}}})
			main.VolumeMounts = append(main.VolumeMounts, kube.VolumeMount{Name: "idmap", MountPath: "/etc/subuid", SubPath: "subuid", ReadOnly: true},
				kube.VolumeMount{Name: "idmap", MountPath: "/etc/subgid", SubPath: "subgid", ReadOnly: true})
		}
		main.VolumeMounts = append(main.VolumeMounts,
			kube.VolumeMount{Name: "workspace", MountPath: "/workspace", ReadOnly: true},
			kube.VolumeMount{Name: "out", MountPath: outRoot},
			kube.VolumeMount{Name: "buildkit", MountPath: "/home/user/.local/share/buildkit"},
			kube.VolumeMount{Name: "run", MountPath: "/run/user/1000"})
		main.Env = append(main.Env, kube.EnvVar{Name: "XDG_RUNTIME_DIR", Value: "/run/user/1000"}, kube.EnvVar{Name: "BUILDKITD_FLAGS", Value: buildkitdFlags(bk)})
		for i := range main.Env {
			if main.Env[i].Name == "HOME" {
				main.Env[i].Value = "/home/user"
			}
		}
		vols = append(vols,
			kube.Volume{Name: "out", EmptyDir: &kube.EmptyDirVolumeSource{SizeLimit: quantityMB(bk.OutputMB)}},
			kube.Volume{Name: "buildkit", EmptyDir: &kube.EmptyDirVolumeSource{SizeLimit: quantityMB(bk.CacheSizeMB)}},
			kube.Volume{Name: "run", EmptyDir: &kube.EmptyDirVolumeSource{Medium: "Memory", SizeLimit: "64Mi"}})
		collect.VolumeMounts = []kube.VolumeMount{{Name: "secret", MountPath: secretDir, ReadOnly: true}, {Name: "out", MountPath: outRoot, ReadOnly: true}}
		collect.Args = []string{"--root", outRoot}
	} else {
		main.VolumeMounts = append(main.VolumeMounts, kube.VolumeMount{Name: "workspace", MountPath: "/workspace", ReadOnly: w.readOnlyWS})
		for _, a := range w.artifacts {
			if !path.IsAbs(a.target) || path.Clean(a.target) != a.target || strings.HasPrefix(a.target, secretDir) || a.target == "/tmp" || a.target == "/workspace" {
				return nil, fmt.Errorf("unsupported artifact mount target %q", a.target)
			}
			m := kube.VolumeMount{Name: "artifacts", MountPath: a.target, ReadOnly: true, SubPath: strconv.Itoa(a.index)}
			if a.file {
				m.SubPath = strconv.Itoa(a.index) + "/" + a.name
			}
			main.VolumeMounts = append(main.VolumeMounts, m)
		}
		for i, c := range w.caches {
			// Dependency caches are not persisted on Kubernetes: each
			// execution gets an empty, private scratch directory.
			if !path.IsAbs(c.Path) || path.Clean(c.Path) != c.Path || c.Path == "/tmp" || strings.HasPrefix(c.Path, secretDir) {
				return nil, fmt.Errorf("unsupported cache path %q", c.Path)
			}
			name := "cache-" + strconv.Itoa(i)
			vols = append(vols, kube.Volume{Name: name, EmptyDir: &kube.EmptyDirVolumeSource{SizeLimit: quantityMB(b.cfg.TmpSizeMB)}})
			main.VolumeMounts = append(main.VolumeMounts, kube.VolumeMount{Name: name, MountPath: c.Path, ReadOnly: c.ReadOnly})
		}
		collect.VolumeMounts = []kube.VolumeMount{{Name: "secret", MountPath: secretDir, ReadOnly: true}, {Name: "workspace", MountPath: "/workspace", ReadOnly: true}}
		collect.Args = []string{"--root", "/workspace"}
	}
	collect.Command = append(collect.Command, collect.Args...)
	collect.Args = nil
	sel := map[string]string{"kubernetes.io/os": "linux", "kubernetes.io/arch": strings.Split(b.cfg.Platform, "/")[1]}
	for k, v := range b.cfg.NodeSelector {
		sel[k] = v
	}
	spec := kube.PodSpec{RestartPolicy: "Never", ServiceAccountName: b.cfg.ServiceAccount, AutomountServiceAccountToken: kube.Ptr(false),
		EnableServiceLinks: kube.Ptr(false),
		SecurityContext: &kube.PodSecurityContext{RunAsNonRoot: kube.Ptr(true), FSGroup: kube.Ptr(user.gid),
			SeccompProfile: &kube.SeccompProfile{Type: "RuntimeDefault"}},
		InitContainers: []kube.Container{stage}, Containers: []kube.Container{main, collect}, Volumes: vols, NodeSelector: sel,
		Tolerations: b.cfg.Tolerations, Affinity: b.cfg.Affinity, PriorityClassName: b.cfg.PriorityClass,
		TerminationGracePeriodSeconds: kube.Ptr(int64(10))}
	if w.kind == "build" {
		spec.SecurityContext.FSGroup = kube.Ptr(int64(1000))
		if b.cfg.BuildKit.ProcessSandbox {
			spec.HostUsers = kube.Ptr(false) // user namespace: container uids are unprivileged on the node
		}
	}
	if b.cfg.RuntimeClass != "" {
		spec.RuntimeClassName = kube.Ptr(b.cfg.RuntimeClass)
	}
	for _, s := range b.cfg.ImagePullSecrets {
		spec.ImagePullSecrets = append(spec.ImagePullSecrets, kube.LocalObjectReference{Name: s})
	}
	j := &kube.Job{Metadata: kube.ObjectMeta{Name: w.name, Namespace: w.namespace, Labels: labels},
		Spec: kube.JobSpec{Parallelism: kube.Ptr(int32(1)), Completions: kube.Ptr(int32(1)),
			// Kubernetes never retries: Aheadloop's retry policy (reassignment
			// of a lost generation) is the only one. A replaced Pod is a loss.
			BackoffLimit: kube.Ptr(int32(0)), PodReplacementPolicy: "Failed",
			ActiveDeadlineSeconds:   kube.Ptr(w.deadline),
			TTLSecondsAfterFinished: kube.Ptr(int32(3600)), // safety net; normal cleanup is immediate
			Template:                kube.PodTemplateSpec{Metadata: kube.ObjectMeta{Labels: labels}, Spec: spec}}}
	if err := validate(&j.Spec.Template.Spec, w.kind == "build", b.cfg.ServiceAccount); err != nil {
		return nil, fmt.Errorf("refusing the generated Pod template: %w", err)
	}
	return j, nil
}

func buildkitdFlags(bk *BuildKitConfig) string {
	f := "--oci-worker-snapshotter=native"
	if !bk.ProcessSandbox {
		f += " --oci-worker-no-process-sandbox"
	}
	return f
}

// validate checks a Pod template against the server-controlled policy
// before it is sent (defense in depth: the template is generated, but a
// future change or configuration must never produce one of these).
// Build Pods have the documented BuildKit exceptions on the main container
// only.
func validate(p *kube.PodSpec, build bool, sa string) error {
	if p.HostNetwork || p.HostPID || p.HostIPC {
		return errors.New("host namespaces are not allowed")
	}
	if !build && p.HostUsers != nil {
		return errors.New("hostUsers is set only for build Pods")
	}
	if build {
		for _, c := range p.Containers {
			if c.SecurityContext != nil && c.SecurityContext.ProcMount != nil && *c.SecurityContext.ProcMount == "Unmasked" && (p.HostUsers == nil || *p.HostUsers) {
				return errors.New("an unmasked /proc needs a Pod user namespace (hostUsers: false)")
			}
		}
	}
	if p.NodeName != "" {
		return errors.New("nodeName is not allowed (Kubernetes schedules)")
	}
	if p.AutomountServiceAccountToken == nil || *p.AutomountServiceAccountToken {
		return errors.New("the service account token must not be mounted")
	}
	if p.ServiceAccountName != sa {
		return fmt.Errorf("service account must be %q", sa)
	}
	if p.RestartPolicy != "Never" {
		return errors.New("restartPolicy must be Never")
	}
	if p.SecurityContext == nil || p.SecurityContext.RunAsNonRoot == nil || !*p.SecurityContext.RunAsNonRoot {
		return errors.New("runAsNonRoot is required")
	}
	for _, v := range p.Volumes {
		if len(v.HostPath) > 0 || (v.EmptyDir == nil) == (v.Secret == nil) {
			return fmt.Errorf("volume %q: only emptyDir and Secret volumes are allowed", v.Name)
		}
		if v.EmptyDir != nil && v.EmptyDir.SizeLimit == "" {
			return fmt.Errorf("volume %q: emptyDir needs a size limit", v.Name)
		}
	}
	all := append(append([]kube.Container{}, p.InitContainers...), p.Containers...)
	for _, c := range all {
		if c.RestartPolicy != "" {
			return fmt.Errorf("container %q: sidecar restart policies are not allowed", c.Name)
		}
		sc := c.SecurityContext
		if sc == nil {
			return fmt.Errorf("container %q: a security context is required", c.Name)
		}
		if sc.Privileged != nil && *sc.Privileged {
			return fmt.Errorf("container %q: privileged is not allowed", c.Name)
		}
		if sc.Capabilities != nil && len(sc.Capabilities.Add) > 0 {
			return fmt.Errorf("container %q: adding capabilities is not allowed", c.Name)
		}
		if sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot || sc.RunAsUser == nil || *sc.RunAsUser == 0 {
			return fmt.Errorf("container %q: must run as a non-root uid", c.Name)
		}
		if c.Resources.Limits["cpu"] == "" || c.Resources.Limits["memory"] == "" {
			return fmt.Errorf("container %q: CPU and memory limits are required", c.Name)
		}
		buildkit := build && c.Name == cMain
		if !buildkit {
			if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
				return fmt.Errorf("container %q: privilege escalation must be disabled", c.Name)
			}
			if sc.Capabilities == nil || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
				return fmt.Errorf("container %q: all capabilities must be dropped", c.Name)
			}
			if sc.SeccompProfile == nil || sc.SeccompProfile.Type != "RuntimeDefault" {
				return fmt.Errorf("container %q: seccomp RuntimeDefault is required", c.Name)
			}
			if sc.AppArmorProfile != nil && sc.AppArmorProfile.Type == "Unconfined" {
				return fmt.Errorf("container %q: AppArmor must not be unconfined", c.Name)
			}
			if sc.ProcMount != nil && *sc.ProcMount != "Default" {
				return fmt.Errorf("container %q: an unmasked /proc is not allowed", c.Name)
			}
		}
		for _, m := range c.VolumeMounts {
			if m.Name == "secret" && c.Name == cMain {
				return errors.New("the check container must not mount the Pod secret")
			}
			if m.Name == "idmap" && !buildkit {
				return errors.New("only the BuildKit container mounts the id map")
			}
		}
	}
	for _, v := range p.Volumes {
		if v.Secret != nil && v.Name == "idmap" {
			for _, it := range v.Secret.Items {
				if it.Key != "subuid" && it.Key != "subgid" {
					return errors.New("the id map projects only subuid and subgid")
				}
			}
			if len(v.Secret.Items) == 0 {
				return errors.New("the id map must project only subuid and subgid")
			}
		}
	}
	return nil
}
