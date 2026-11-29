// Package e2e runs the real aheadloop binary against a real Docker daemon.
// Tests are skipped with -short or when Docker is unavailable.
package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const alpine = "alpine:3@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "aheadloop-e2e-bin")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "aheadloop")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/aheadloop").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type env struct {
	t    *testing.T
	home string
}

func newEnv(t *testing.T, daemonArgs ...string) *env {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e requires docker")
	}
	if err := exec.Command("docker", "version").Run(); err != nil {
		t.Skip("docker unavailable")
	}
	if msg := dockerImages(); msg != "" {
		t.Fatal(msg) // fail fast and say why; never skip a real failure
	}
	home, err := os.MkdirTemp("/tmp", "al-e2e-") // short path: Unix socket length limit
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, home: home}
	if _, se, code := e.run("", append([]string{"daemon", "start"}, daemonArgs...)...); code != 0 {
		t.Fatalf("daemon start: %s", se)
	}
	t.Cleanup(func() {
		// Dependency caches are Docker named volumes on Docker Desktop:
		// removing the home would leave them behind.
		e.run("", "cache", "prune", "--all-deps")
		e.run("", "daemon", "stop")
		removeCacheVolumes(home) // a test may have stopped the daemon itself
		os.RemoveAll(home)
	})
	return e
}

// The images every Docker test needs, present before the first test: one
// bounded pull each, so an unreachable registry fails all tests at once with
// one clear message instead of making every submit wait on its own pull.
var (
	imagesOnce sync.Once
	imagesMsg  string
)

const pullTimeout = 3 * time.Minute

func dockerImages() string {
	imagesOnce.Do(func() {
		for _, ref := range []string{alpine} {
			if exec.Command("docker", "image", "inspect", ref).Run() == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), pullTimeout)
			out, err := exec.CommandContext(ctx, "docker", "pull", "--quiet", ref).CombinedOutput()
			cancel()
			if err != nil {
				imagesMsg = fmt.Sprintf("the test image %s is not present and could not be pulled within %s (registry unreachable?): %v: %s; pull it first (docker pull %s)",
					ref, pullTimeout, err, bytes.TrimSpace(out), ref)
				return
			}
		}
	})
	return imagesMsg
}

// cmdTimeout bounds one CLI invocation: the test's own deadline (minus a
// margin for cleanup) or 10 minutes.
func (e *env) cmdTimeout() time.Duration {
	if d, ok := e.t.Deadline(); ok {
		if left := time.Until(d) - 30*time.Second; left > 0 && left < 10*time.Minute {
			return left
		}
	}
	return 10 * time.Minute
}

func (e *env) run(dir string, args ...string) (string, string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), e.cmdTimeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "AHEADLOOP_HOME="+e.home)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() != nil {
		log, _ := os.ReadFile(filepath.Join(e.home, "daemon.log"))
		if len(log) > 4000 {
			log = log[len(log)-4000:]
		}
		e.t.Fatalf("aheadloop %s did not finish within %s\nstderr: %s\ndaemon.log (tail):\n%s", strings.Join(args, " "), e.cmdTimeout(), errb.String(), log)
	}
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func (e *env) must(dir string, want int, args ...string) string {
	e.t.Helper()
	out, se, code := e.run(dir, args...)
	if code != want {
		log := ""
		if m := regexp.MustCompile(`see (\S+daemon\.log)`).FindStringSubmatch(se); m != nil {
			if b, err := os.ReadFile(m[1]); err == nil {
				log = "\ndaemon log:\n" + string(b[max(0, len(b)-3000):])
			}
		}
		e.t.Fatalf("aheadloop %v: exit %d (want %d)\nstdout: %s\nstderr: %s%s", args, code, want, out, se, log)
	}
	return out
}

// approve approves the workspace configuration as the project policy (as
// the developer would after reviewing `aheadloop policy diff`).
func (e *env) approve(ws string) {
	e.t.Helper()
	e.must(ws, 0, "policy", "approve", "--yes", "--allow-weakening", "--actor", "e2e")
}

func (e *env) start(ws, agent string) {
	e.t.Helper()
	e.approve(ws)
	e.must(ws, 0, "session", "start", "--agent", agent)
}

func (e *env) jsonOut(dir string, want int, v any, args ...string) {
	e.t.Helper()
	out := e.must(dir, want, append([]string{"--json"}, args...)...)
	if err := json.Unmarshal([]byte(out), v); err != nil {
		e.t.Fatalf("decode %v: %v\n%s", args, err, out)
	}
}

type check struct {
	Name      string   `json:"name"`
	Run       []string `json:"run"`
	DependsOn []string `json:"depends_on,omitempty"`
	Cacheable *bool    `json:"cacheable,omitempty"`
	Required  *bool    `json:"required,omitempty"`
	Timeout   int      `json:"timeout_seconds,omitempty"`
	Image     string   `json:"image,omitempty"`
}

func defaultChecks() []check {
	f := false
	return []check{
		{Name: "lint", Run: []string{"sh", "-c", "grep -q '^status=ok' app.txt || { echo 'lint: app.txt status is not ok'; exit 1; }"}},
		{Name: "test", Run: []string{"sh", "-c", "sleep 1; grep -q '^status=ok' app.txt && grep -q '^dep=v1' deps.lock || { echo 'test: expected status=ok and dep=v1'; exit 1; }"}, DependsOn: []string{"lint"}},
		{Name: "integration", Run: []string{"sh", "-c", "sleep 1; test -f app.txt"}, Cacheable: &f},
	}
}

func workspace(t *testing.T, image string, checks []check, content string) string {
	t.Helper()
	ws := t.TempDir()
	cfg := map[string]any{"version": 1, "project": map[string]string{"id": "e2e"},
		"defaults": map[string]any{"image": image, "timeout_seconds": 60, "cpus": 1, "memory_mb": 256}, "checks": checks}
	b, _ := json.MarshalIndent(cfg, "", " ")
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), b, 0o644)
	os.WriteFile(filepath.Join(ws, "app.txt"), []byte(content), 0o644)
	os.WriteFile(filepath.Join(ws, "deps.lock"), []byte("dep=v1\n"), 0o644)
	return ws
}

func write(t *testing.T, ws, name, content string) {
	if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

type gateResult struct {
	State    string `json:"state"`
	Snapshot string `json:"snapshot"`
	Verdicts []struct {
		Check, Status string
	} `json:"verdicts"`
}

type request struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Result string `json:"result"`
	Checks []struct {
		Check     string `json:"check"`
		Status    string `json:"status"`
		AttemptID string `json:"attempt_id"`
		Shared    bool   `json:"shared"`
		Reason    string `json:"reason"`
	} `json:"checks"`
}

func (r request) status(check string) string {
	for _, c := range r.Checks {
		if c.Check == check {
			return c.Status
		}
	}
	return ""
}

func (r request) attempt(check string) string {
	for _, c := range r.Checks {
		if c.Check == check {
			return c.AttemptID
		}
	}
	return ""
}

func gateCode(state string) int {
	switch state {
	case "passed":
		return 0
	case "failed":
		return 1
	}
	return 4
}

func (e *env) gate(ws, want string) gateResult {
	e.t.Helper()
	var g gateResult
	e.jsonOut(ws, gateCode(want), &g, "gate", "--wait")
	if g.State != want {
		e.t.Fatalf("gate %s, want %s: %+v", g.State, want, g.Verdicts)
	}
	if want == "passed" {
		oracle(e.t, ws)
	}
	return g
}

// oracle independently re-verifies the workspace: a plain copy (no Aheadloop
// snapshot code), every required check in a fresh container with no caches.
// Any disagreement with a passed gate is a release-blocking defect.
func oracle(t *testing.T, ws string) {
	t.Helper()
	var cfg struct {
		Defaults struct{ Image string } `json:"defaults"`
		Checks   []check                `json:"checks"`
	}
	b, _ := os.ReadFile(filepath.Join(ws, "aheadloop.json"))
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	cp := t.TempDir()
	if out, err := exec.Command("sh", "-c", fmt.Sprintf("cd %q && tar --exclude=./.aheadloop --exclude=./.git -cf - . | (cd %q && tar -xf -)", ws, cp)).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	for _, c := range cfg.Checks {
		if c.Required != nil && !*c.Required {
			continue
		}
		img := c.Image
		if img == "" {
			img = cfg.Defaults.Image
		}
		args := append([]string{"run", "--rm", "--network", "none", "-v", cp + ":/workspace", "-w", "/workspace", "--entrypoint", c.Run[0], img}, c.Run[1:]...)
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("FALSE GATE ACCEPTANCE: oracle failed check %s: %v\n%s", c.Name, err, out)
		}
	}
}

func TestWorkflowSnapshotsFeedbackAndGates(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, defaultChecks(), "status=ok\n")
	e.start(ws, "claude-code")
	e.gate(ws, "unknown") // missing evidence
	e.must(ws, 0, "verify")
	e.gate(ws, "passed")

	// Old successful snapshot, current failing snapshot.
	write(t, ws, "app.txt", "status=broken\n")
	e.gate(ws, "unknown") // the changed workspace is not authorised by old evidence
	out := e.must(ws, 1, "verify")
	if !strings.Contains(out, "lint") || !strings.Contains(out, "status is not ok") || !strings.Contains(out, "aheadloop logs --request") {
		t.Fatalf("feedback not actionable:\n%s", out)
	}
	e.gate(ws, "failed")
	var st struct{ Requests []request }
	e.jsonOut(ws, 0, &st, "status")
	if st.Requests[0].status("test") != "skipped" {
		t.Fatalf("dependent check should be skipped: %+v", st.Requests[0].Checks)
	}
	logs := e.must(ws, 0, "logs", "--request", st.Requests[0].ID, "--check", "lint")
	if !strings.Contains(logs, "status is not ok") {
		t.Fatalf("logs: %q", logs)
	}

	// Corrective change.
	write(t, ws, "app.txt", "status=ok\n")
	e.must(ws, 0, "verify")
	e.gate(ws, "passed")

	// Changed dependency input with no source change.
	write(t, ws, "deps.lock", "dep=v2\n")
	e.gate(ws, "unknown")
	e.must(ws, 1, "verify")
	e.gate(ws, "failed")

	evs := e.must(ws, 0, "events", "--limit", "500")
	for _, typ := range []string{"session.started", "snapshot.created", "verification.requested", "verification.queued", "verification.started", "verification.completed", "verification.failed", "agent.wait.started", "agent.wait.ended", "gate.evaluated"} {
		if !strings.Contains(evs, typ) {
			t.Errorf("event %s not visible", typ)
		}
	}
}

func TestEnvironmentChangeInvalidatesEvidence(t *testing.T) {
	e := newEnv(t)
	tag := fmt.Sprintf("aheadloop-e2e-env:%d", time.Now().UnixNano())
	if out, err := exec.Command("docker", "tag", alpine, tag).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	defer exec.Command("docker", "rmi", "-f", tag).Run()
	ws := workspace(t, tag, defaultChecks(), "status=ok\n")
	e.start(ws, "codex")
	e.must(ws, 0, "verify")
	e.gate(ws, "passed")
	// Same tag, different image content.
	build := exec.Command("docker", "build", "-q", "-t", tag, "-")
	build.Stdin = strings.NewReader("FROM " + alpine + "\nLABEL changed=" + strconv.FormatInt(time.Now().UnixNano(), 10) + "\n")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	e.gate(ws, "unknown")
	e.must(ws, 0, "verify")
	e.gate(ws, "passed")
}

func TestRequiredCheckConfigurationChange(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, defaultChecks(), "status=ok\n")
	e.start(ws, "a")
	e.must(ws, 0, "verify")
	e.gate(ws, "passed")
	checks := defaultChecks()
	checks[0].Run = []string{"sh", "-c", "grep -q '^status=ok' app.txt && test -s deps.lock"}
	b, _ := os.ReadFile(filepath.Join(ws, "aheadloop.json"))
	var cfg map[string]any
	json.Unmarshal(b, &cfg)
	cfg["checks"] = checks
	nb, _ := json.MarshalIndent(cfg, "", " ")
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), nb, 0o644)
	out := e.must(ws, 0, "verify", "--async")
	if !strings.Contains(out, "differs from the approved policy") {
		t.Fatalf("policy mismatch not reported:\n%s", out)
	}
	e.must(ws, 0, "wait")
	diff := e.must(ws, 0, "policy", "diff")
	if !strings.Contains(diff, "~ check lint: run") {
		t.Fatalf("diff does not show the changed command:\n%s", diff)
	}
	_, se, code := e.run(ws, "session", "update-config")
	if code != 2 || !strings.Contains(se, "policy approve") {
		t.Fatalf("update-config: %d %s", code, se)
	}
	e.must(ws, 0, "policy", "approve", "--yes")
	e.gate(ws, "unknown") // evidence was produced under the old definition
	e.must(ws, 0, "verify")
	e.gate(ws, "passed")
}

func TestSharedExecutionNonCacheableAndConsumerCancellation(t *testing.T) {
	e := newEnv(t)
	checks := defaultChecks()
	checks[1].Run = []string{"sh", "-c", "sleep 4; grep -q '^status=ok' app.txt"}
	a := workspace(t, alpine, checks, "status=ok\n")
	b := workspace(t, alpine, checks, "status=ok\n")
	e.start(a, "agent-a")
	e.start(b, "agent-b")
	var ra, rb request
	e.jsonOut(a, 0, &ra, "verify", "--async")
	e.jsonOut(b, 0, &rb, "verify", "--async")
	var wa, wb struct{ Request request }
	e.jsonOut(a, 0, &wa, "wait", "--request", ra.ID)
	e.jsonOut(b, 0, &wb, "wait", "--request", rb.ID)
	if wa.Request.attempt("test") != wb.Request.attempt("test") {
		t.Fatalf("identical cacheable check was not shared: %s vs %s", wa.Request.attempt("test"), wb.Request.attempt("test"))
	}
	if wa.Request.attempt("integration") == wb.Request.attempt("integration") {
		t.Fatal("non-cacheable check was shared")
	}
	e.gate(a, "passed")
	e.gate(b, "passed")

	// Cancel one consumer of a shared execution: the other still completes.
	write(t, a, "app.txt", "status=ok\nrev=2\n")
	write(t, b, "app.txt", "status=ok\nrev=2\n")
	e.jsonOut(a, 0, &ra, "verify", "--async")
	e.jsonOut(b, 0, &rb, "verify", "--async")
	time.Sleep(2 * time.Second)
	e.must(a, 0, "cancel", "--request", ra.ID)
	e.jsonOut(b, 0, &wb, "wait", "--request", rb.ID)
	var ca request
	e.jsonOut(a, 0, &ca, "status", "--request", ra.ID)
	if ca.State != "cancelled" {
		t.Fatalf("cancelled request state %s", ca.State)
	}
	if wb.Request.status("test") != "passed" || wb.Request.attempt("test") != ca.attempt("test") {
		t.Fatalf("shared consumer lost its result: %+v (cancelled request used %s)", wb.Request.Checks, ca.attempt("test"))
	}
	e.gate(b, "passed")
	// A third, byte-identical workspace whose session never verified: no
	// completed result of another session applies to it (the gate is
	// bound to the session's own request; completed results are reused only
	// through an eligible, recorded cache hit), so the gate is unknown until
	// c verifies itself.
	c := workspace(t, alpine, checks, "status=ok\nrev=2\n")
	e.start(c, "agent-c")
	var g gateResult
	e.jsonOut(c, 4, &g, "gate")
	for _, v := range g.Verdicts {
		if v.Status != "missing" {
			t.Fatalf("verdicts %+v", g.Verdicts)
		}
	}
	e.must(c, 0, "verify")
	e.gate(c, "passed")
}

func managedContainers(t *testing.T) string {
	out, _ := exec.Command("docker", "ps", "-a", "--filter", "label=aheadloop.managed=true", "--format", "{{.Names}} {{.Label \"aheadloop.instance\"}}").Output()
	return string(out)
}

func TestTimeoutAndCleanup(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, []check{{Name: "slow", Run: []string{"sleep", "60"}, Timeout: 3}}, "x")
	e.start(ws, "a")
	t0 := time.Now()
	out := e.must(ws, 1, "verify")
	if !strings.Contains(out, "timed_out") || time.Since(t0) > 30*time.Second {
		t.Fatalf("%s after %v", out, time.Since(t0))
	}
	e.gate(ws, "failed")
	if strings.Contains(managedContainers(t), "aheadloop-att_") {
		var st struct{ Requests []request }
		e.jsonOut(ws, 0, &st, "status")
		if strings.Contains(managedContainers(t), st.Requests[0].attempt("slow")) {
			t.Fatal("timed-out container not removed")
		}
	}
}

func TestContainerFailureIsNotAVerdict(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, []check{{Name: "broken", Run: []string{"/no/such/binary"}}}, "x")
	e.start(ws, "a")
	out := e.must(ws, 4, "verify")
	if !strings.Contains(out, "error") || !strings.Contains(out, "could not be executed") {
		t.Fatalf("expected an infrastructure error:\n%s", out)
	}
	e.gate(ws, "unknown")

	// A container killed externally while running.
	ws2 := workspace(t, alpine, []check{{Name: "long", Run: []string{"sleep", "30"}}}, "y")
	e.start(ws2, "b")
	var r request
	e.jsonOut(ws2, 0, &r, "verify", "--async")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		e.jsonOut(ws2, 0, &r, "status", "--request", r.ID)
		if r.status("long") == "running" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	if out, err := exec.Command("docker", "kill", "aheadloop-"+r.attempt("long")).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	var w struct{ Request request }
	e.jsonOut(ws2, 4, &w, "wait", "--request", r.ID)
	if w.Request.status("long") != "error" {
		t.Fatalf("killed container: %+v", w.Request.Checks)
	}
	e.gate(ws2, "unknown")
}

func TestDaemonCrashDuringVerification(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, []check{{Name: "long", Run: []string{"sleep", "30"}}}, "x")
	e.start(ws, "a")
	var r request
	e.jsonOut(ws, 0, &r, "verify", "--async")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var st request
		e.jsonOut(ws, 0, &st, "status", "--request", r.ID)
		if st.status("long") == "running" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	pidb, err := os.ReadFile(filepath.Join(e.home, "run", "daemon.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(pidb)))
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil { // crash, no graceful shutdown
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if !strings.Contains(managedContainers(t), "aheadloop-"+r.attempt("long")) {
		t.Log("container already gone before restart")
	}
	e.must("", 0, "daemon", "start")
	var got request
	e.jsonOut(ws, 0, &got, "status", "--request", r.ID)
	if got.State != "interrupted" || got.status("long") != "interrupted" {
		t.Fatalf("after crash: %+v", got)
	}
	if strings.Contains(managedContainers(t), "aheadloop-"+r.attempt("long")) {
		t.Fatal("orphaned container not cleaned up after restart")
	}
	e.gate(ws, "unknown")
	// Verification works right after recovery (recovery used to
	// recreate the work directory, which Docker Desktop could briefly see
	// as missing).
	ws2 := workspace(t, alpine, defaultChecks(), "status=ok\n")
	e.start(ws2, "after-crash")
	e.must(ws2, 0, "verify")
	e.gate(ws2, "passed")
}

func TestGracefulStopInterrupts(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, []check{{Name: "long", Run: []string{"sleep", "30"}}}, "x")
	e.start(ws, "a")
	var r request
	e.jsonOut(ws, 0, &r, "verify", "--async")
	time.Sleep(3 * time.Second)
	e.must("", 0, "daemon", "stop")
	e.must("", 0, "daemon", "start")
	var got request
	e.jsonOut(ws, 0, &got, "status", "--request", r.ID)
	if got.State != "interrupted" {
		t.Fatalf("%+v", got)
	}
	e.gate(ws, "unknown")
}

func TestQueueSaturationIsRejected(t *testing.T) {
	e := newEnv(t, "--max-parallel", "1", "--max-queue", "2")
	ws := workspace(t, alpine, defaultChecks(), "status=ok\n")
	e.start(ws, "a")
	_, se, code := e.run(ws, "verify", "--async")
	if code != 7 || !strings.Contains(se, "queue is full") {
		t.Fatalf("exit %d: %s", code, se)
	}
}

func TestCompletedSessionWithFailedGate(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, defaultChecks(), "status=bad\n")
	var s struct{ ID string }
	e.approve(ws)
	e.jsonOut(ws, 0, &s, "session", "start", "--agent", "a")
	e.must(ws, 1, "verify")
	e.must(ws, 0, "session", "end")
	var g gateResult
	e.jsonOut(ws, 1, &g, "gate", "--session", s.ID)
	if g.State != "failed" {
		t.Fatal(g.State)
	}
}

func TestConcurrentSessions(t *testing.T) {
	e := newEnv(t, "--max-parallel", "3")
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		ws := workspace(t, alpine, defaultChecks(), fmt.Sprintf("status=ok\nsession=%d\n", i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, se, code := e.run(ws, "policy", "approve", "--yes"); code != 0 {
				t.Error(se)
				return
			}
			if _, se, code := e.run(ws, "session", "start", "--agent", fmt.Sprint("agent-", i)); code != 0 {
				t.Error(se)
				return
			}
			if out, se, code := e.run(ws, "verify"); code != 0 {
				t.Errorf("verify %d: %s %s", i, out, se)
			}
		}()
	}
	wg.Wait()
}

func TestInterruptedWaitLeavesRequestRunning(t *testing.T) {
	e := newEnv(t)
	ws := workspace(t, alpine, []check{{Name: "slow", Run: []string{"sh", "-c", "sleep 4"}}}, "x")
	e.start(ws, "a")
	var r request
	e.jsonOut(ws, 0, &r, "verify", "--async")
	cmd := exec.Command(bin, "wait", "--request", r.ID)
	cmd.Dir, cmd.Env = ws, append(os.Environ(), "AHEADLOOP_HOME="+e.home)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	cmd.Process.Signal(os.Interrupt)
	err := cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 130 {
		t.Fatalf("interrupted wait exit: %v", err)
	}
	var w struct{ Request request }
	e.jsonOut(ws, 0, &w, "wait", "--request", r.ID)
	if w.Request.Result != "passed" {
		t.Fatalf("request did not continue: %+v", w.Request)
	}
}

func TestSingleInstanceAndSocketPermissions(t *testing.T) {
	e := newEnv(t)
	_, se, code := e.run("", "daemon", "run")
	if code != 7 || !strings.Contains(se, "already running") {
		t.Fatalf("second daemon: exit %d %s", code, se)
	}
	fi, err := os.Stat(filepath.Join(e.home, "run", "aheadloop.sock"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v %v", fi.Mode(), err)
	}
	di, _ := os.Stat(filepath.Join(e.home, "run"))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("run dir mode %v", di.Mode())
	}
}

// removeCacheVolumes removes the Docker cache volumes of a daemon home: they
// carry the home's instance label (sha256 of the absolute home path).
func removeCacheVolumes(home string) {
	sum := sha256.Sum256([]byte(home))
	out, _ := exec.Command("docker", "volume", "ls", "--quiet", "--filter", "label=aheadloop.instance="+hex.EncodeToString(sum[:8])).Output()
	if v := strings.Fields(string(out)); len(v) > 0 {
		exec.Command("docker", append([]string{"volume", "rm", "--force"}, v...)...).Run()
	}
}
