package pki

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func cert(t *testing.T, dir string) *x509.Certificate {
	b, err := os.ReadFile(filepath.Join(dir, BundleCert))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := pem.Decode(b)
	c, err := x509.ParseCertificate(p.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestIssueAuthenticateRevokeExpire(t *testing.T) {
	dir := t.TempDir()
	if err := Init(dir, []string{"127.0.0.1"}, 1); err != nil {
		t.Fatal(err)
	}
	if err := Init(dir, nil, 1); err == nil {
		t.Fatal("Init overwrote an existing CA")
	}
	out := filepath.Join(t.TempDir(), "b")
	id, err := Issue(dir, IssueInput{Role: RoleDeveloper, Name: "alice", Projects: []string{"p"}, Days: 2, Out: out})
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(out, BundleKey)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %o", fi.Mode().Perm())
	}
	a, err := NewAuthority(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := cert(t, out)
	got, err := a.Authenticate(c)
	if err != nil || got.Name != "alice" || !got.Can("p") || got.Can("q") || got.Has(PermApprove) {
		t.Fatalf("authenticate: %+v %v", got, err)
	}
	// Expiry (registry or certificate).
	a.now = func() time.Time { return id.NotAfter.Add(time.Second) }
	if _, err := a.Authenticate(c); err != ErrExpired {
		t.Fatalf("expired: %v", err)
	}
	a.now = time.Now
	// A certificate whose registration names another identity.
	mod := *c
	mod.Subject.CommonName = "mallory"
	if _, err := a.Authenticate(&mod); err != ErrMismatch {
		t.Fatalf("mismatch: %v", err)
	}
	if n, _ := Revoke(dir, "alice"); n != 1 {
		t.Fatal("revoke")
	}
	if _, err := a.Authenticate(c); err != ErrRevoked {
		t.Fatalf("revoked: %v", err)
	}
	// Invalid issue requests.
	for _, in := range []IssueInput{
		{Role: "root", Name: "x", Out: t.TempDir() + "/1"},
		{Role: RoleWorker, Name: "w", Projects: []string{"p"}, Out: t.TempDir() + "/2"},
		{Role: RoleDeveloper, Name: "d", Permissions: []string{"quota:admin"}, Out: t.TempDir() + "/3"}, // unknown permission
		{Role: RoleWorker, Name: "w", Permissions: []string{PermApprove}, Out: t.TempDir() + "/4"},
		{Role: RoleDeveloper, Name: "../x", Projects: []string{"p"}, Out: t.TempDir() + "/5"},
	} {
		if _, err := Issue(dir, in); err == nil {
			t.Fatalf("issued %+v", in)
		}
	}
	// a credential without projects is valid; its access comes only
	// from team memberships recorded by the server.
	if _, err := Issue(dir, IssueInput{Role: RoleDeveloper, Name: "teamonly", Out: t.TempDir() + "/6"}); err != nil {
		t.Fatalf("project-less developer credential: %v", err)
	}
	// Keys readable by others are refused.
	os.Chmod(filepath.Join(out, BundleKey), 0o644)
	if _, err := ClientTLS(filepath.Join(out, BundleCA), filepath.Join(out, BundleCert), filepath.Join(out, BundleKey), "127.0.0.1"); err == nil {
		t.Fatal("world-readable key accepted")
	}
}

// A name keeps its role: issuing it under another role is refused (session
// ownership, memberships and team-administrator rights are keyed by name),
// also after the first credential was revoked. Rotation keeps the role.
func TestNameIsBoundToOneRole(t *testing.T) {
	dir := t.TempDir()
	if err := Init(dir, nil, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := Issue(dir, IssueInput{Role: RoleCI, Name: "build", Projects: []string{"p"}, Out: t.TempDir() + "/a"}); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir() + "/b"
	if _, err := Issue(dir, IssueInput{Role: RoleDeveloper, Name: "build", Projects: []string{"p"}, Out: out}); err == nil {
		t.Fatal("the name of a CI credential was issued to a developer")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a refused credential left a bundle")
	}
	if _, err := Issue(dir, IssueInput{Role: RoleCI, Name: "build", Projects: []string{"p"}, Out: t.TempDir() + "/c"}); err != nil {
		t.Fatalf("rotation under the same role: %v", err)
	}
	Revoke(dir, "build")
	if _, err := Issue(dir, IssueInput{Role: RoleObserver, Name: "build", Out: t.TempDir() + "/d"}); err == nil {
		t.Fatal("a revoked name was reissued under another role")
	}
}

// A CI credential names exactly one project.
func TestCICredentialNamesExactlyOneProject(t *testing.T) {
	dir := t.TempDir()
	if err := Init(dir, nil, 1); err != nil {
		t.Fatal(err)
	}
	for i, ps := range [][]string{nil, {AllProjects}, {"p", "q"}, {"p", AllProjects}} {
		if _, err := Issue(dir, IssueInput{Role: RoleCI, Name: "ci" + strconv.Itoa(i), Projects: ps, Out: t.TempDir() + "/x"}); err == nil {
			t.Fatalf("CI credential issued for %v", ps)
		}
	}
	if _, err := Issue(dir, IssueInput{Role: RoleCI, Name: "ci-p", Projects: []string{"p"}, Out: t.TempDir() + "/y"}); err != nil {
		t.Fatal(err)
	}
}

// TestRegistryHelperProcess is the child process of
// TestConcurrentRegistryProcessesLoseNothing (it does nothing otherwise).
func TestRegistryHelperProcess(t *testing.T) {
	dir, mode := os.Getenv("AHEADLOOP_PKI_HELPER_DIR"), os.Getenv("AHEADLOOP_PKI_HELPER_MODE")
	if dir == "" {
		return
	}
	n, _ := strconv.Atoi(os.Getenv("AHEADLOOP_PKI_HELPER_N"))
	for i := 0; i < n; i++ {
		switch mode {
		case "issue":
			name := fmt.Sprintf("new-%s-%d", os.Getenv("AHEADLOOP_PKI_HELPER_TAG"), i)
			if _, err := Issue(dir, IssueInput{Role: RoleDeveloper, Name: name, Days: 1, Out: filepath.Join(dir, "..", "bundles", name)}); err != nil {
				fmt.Println("ISSUE-ERROR", err)
			}
		case "revoke":
			name := fmt.Sprintf("victim-%d", i)
			if k, err := Revoke(dir, name); err != nil {
				fmt.Println("REVOKE-ERROR", err)
			} else if k > 0 {
				fmt.Println("REVOKED-OK", name)
			}
		}
	}
}

// Credentials are issued and revoked by separate processes: concurrent
// read-modify-writes of the registry must not lose an acknowledged
// revocation or issuance, and the registry must stay parsable.
func TestConcurrentRegistryProcessesLoseNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes")
	}
	base := t.TempDir()
	dir := filepath.Join(base, "pki")
	if err := Init(dir, nil, 1); err != nil {
		t.Fatal(err)
	}
	const n = 20
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("victim-%d", i)
		if _, err := Issue(dir, IssueInput{Role: RoleDeveloper, Name: name, Days: 1, Out: filepath.Join(base, "bundles", name)}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(mode, tag string, out *string, wg *sync.WaitGroup) {
		defer wg.Done()
		cmd := exec.Command(os.Args[0], "-test.run=^TestRegistryHelperProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(), "AHEADLOOP_PKI_HELPER_DIR="+dir, "AHEADLOOP_PKI_HELPER_MODE="+mode, "AHEADLOOP_PKI_HELPER_N="+strconv.Itoa(n), "AHEADLOOP_PKI_HELPER_TAG="+tag)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("%s helper: %v\n%s", mode, err, b)
		}
		*out = string(b)
	}
	var wg sync.WaitGroup
	outs := make([]string, 4)
	for i, mode := range []string{"issue", "revoke", "issue", "revoke"} {
		wg.Add(1)
		go run(mode, strconv.Itoa(i), &outs[i], &wg)
	}
	wg.Wait()
	b, err := os.ReadFile(filepath.Join(dir, Registry))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Identities []Identity }
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("registry unparsable after concurrent updates: %v", err)
	}
	ids, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	revoked, news := map[string]bool{}, 0
	for _, id := range ids {
		revoked[id.Name] = revoked[id.Name] || id.Revoked
		if strings.HasPrefix(id.Name, "new-") {
			news++
		}
	}
	acked := 0
	for _, o := range outs {
		for _, line := range strings.Split(o, "\n") {
			if name, ok := strings.CutPrefix(line, "REVOKED-OK "); ok {
				acked++
				if !revoked[name] {
					t.Errorf("acknowledged revocation of %s lost", name)
				}
			}
			if strings.Contains(line, "-ERROR") {
				t.Errorf("helper: %s", line)
			}
		}
	}
	for i := 0; i < n; i++ {
		if name := fmt.Sprintf("victim-%d", i); !revoked[name] {
			t.Errorf("%s not revoked", name)
		}
	}
	// Each "issue" helper issues n credentials: every issuance is recorded.
	if acked < n || news != 2*n {
		t.Fatalf("acknowledged revocations %d (want >= %d), issued credentials recorded %d (want %d)", acked, n, news, 2*n)
	}
}
