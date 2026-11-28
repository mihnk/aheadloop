package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// End-to-end tests on a real Kubernetes cluster (opt-in): they run the
// Kubernetes demonstrations against the cluster of AL_KUBE_CONTEXT
// (default: the local kind cluster scripts/k8s-kind-up.sh creates), with
// the Helm chart installed by scripts/demo-k8s-install.sh. Set
// AHEADLOOP_K8S_E2E=1; run uncached: go test -count=1 -run K8s ./test/e2e.
// The agent demo (model quota) is not part of these tests.
func runK8sScript(t *testing.T, name, want string) {
	t.Helper()
	if os.Getenv("AHEADLOOP_K8S_E2E") != "1" {
		t.Skip("set AHEADLOOP_K8S_E2E=1 (needs a Kubernetes cluster, kubectl, helm and kind or AL_KUBE_CONTEXT)")
	}
	root, _ := filepath.Abs("../..")
	cmd := exec.Command("bash", filepath.Join(root, "scripts", name))
	cmd.Dir = root
	cmd.Env = os.Environ()
	t0 := time.Now()
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), want) {
		t.Fatalf("%s failed after %s: %v\n%s", name, time.Since(t0).Round(time.Second), err, tail(string(out), 60))
	}
	t.Logf("%s passed in %s", name, time.Since(t0).Round(time.Second))
}

func tail(s string, n int) string {
	l := strings.Split(s, "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

func TestK8sHelmInstall(t *testing.T)        { runK8sScript(t, "demo-k8s-install.sh", "demo A passed") }
func TestK8sNativeVerification(t *testing.T) { runK8sScript(t, "demo-k8s-verify.sh", "demo B passed") }
func TestK8sContention(t *testing.T)         { runK8sScript(t, "demo-k8s-contention.sh", "demo D passed") }
func TestK8sBuildKit(t *testing.T)           { runK8sScript(t, "demo-k8s-buildkit.sh", "demo E passed") }
func TestK8sFailureRecovery(t *testing.T)    { runK8sScript(t, "demo-k8s-failure.sh", "demo F passed") }
func TestK8sTrustSeparation(t *testing.T) {
	runK8sScript(t, "demo-k8s-trust.sh", "trust probe finished")
}
func TestK8sCI(t *testing.T) { runK8sScript(t, "demo-k8s-ci.sh", "Kubernetes CI demonstration passed") }
