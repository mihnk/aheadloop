package feedback

import (
	"encoding/json"
	"strings"
	"testing"
)

const goTestFail = `--- FAIL: TestTax (0.00s)
    pricing_test.go:20: Tax(105, 1000) = 10, want 11
FAIL
FAIL	example.com/goservice/pricing	0.004s
FAIL
`

var paths = []string{"go.mod", "pricing/pricing.go", "pricing/pricing_test.go", "api/handler.go", "api/handler_test.go"}

func TestBuildFailedRequiredWithLocations(t *testing.T) {
	f := Build(Input{Session: "sess_a", Request: "req_1", Snapshot: "aa", Current: "aa", RequestState: "completed",
		Checks: []CheckInput{
			{Name: "build", Required: true, Status: "passed"},
			{Name: "test", Required: true, Status: "failed", ExitCode: 1, Tail: goTestFail},
			{Name: "lint", Required: false, Status: "failed", ExitCode: 1, Tail: "x"},
		}, SnapshotPaths: paths}, Limits{})
	if f.Result != "failed" || f.NextAction != ActionFix || f.AppliesToCurrent == nil || !*f.AppliesToCurrent {
		t.Fatalf("%+v", f)
	}
	if len(f.FailedRequired) != 1 || f.FailedRequired[0].Class != "test_failure" {
		t.Fatalf("%+v", f.FailedRequired)
	}
	locs := f.FailedRequired[0].Locations
	if len(locs) != 1 || locs[0].File != "pricing/pricing_test.go" || locs[0].Line != 20 {
		t.Fatalf("locations %+v", locs)
	}
	if len(f.FailedOptional) != 1 || f.FailedOptional[0].Check != "lint" {
		t.Fatalf("optional %+v", f.FailedOptional)
	}
	txt := f.Text(4000)
	for _, want := range []string{"FAILED", "test: failed (test_failure, exit 1) at pricing/pricing_test.go:20", "untrusted", "aheadloop logs --request req_1 --check test", "do not fail the gate"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("text missing %q:\n%s", want, txt)
		}
	}
	b, _ := json.Marshal(f)
	if !strings.Contains(string(b), `"schema":"aheadloop.feedback/v1"`) {
		t.Fatal(string(b))
	}
}

func TestOptionalFailureDoesNotFailResult(t *testing.T) {
	f := Build(Input{Session: "s", Request: "r", Snapshot: "a", RequestState: "completed", Checks: []CheckInput{
		{Name: "build", Required: true, Status: "passed"},
		{Name: "slow", Required: false, Status: "failed"},
	}}, Limits{})
	if f.Result != "passed" || f.NextAction != ActionNone || len(f.FailedOptional) != 1 {
		t.Fatalf("%+v", f)
	}
}

func TestStaleAndPendingAndInfra(t *testing.T) {
	f := Build(Input{Session: "s", Request: "r", Snapshot: "a", Current: "b", RequestState: "completed", Checks: []CheckInput{
		{Name: "test", Required: true, Status: "failed", Tail: goTestFail},
	}}, Limits{})
	if *f.AppliesToCurrent || f.NextAction != ActionVerifyCurrent {
		t.Fatalf("stale: %+v", f)
	}
	f = Build(Input{Session: "s", Request: "r", Snapshot: "a", RequestState: "active", Checks: []CheckInput{
		{Name: "build", Required: true, Status: "passed"}, {Name: "test", Required: true, Status: "running"},
	}}, Limits{})
	if f.Result != "pending" || f.NextAction != ActionWait || len(f.Pending) != 1 {
		t.Fatalf("pending: %+v", f)
	}
	f = Build(Input{Session: "s", Request: "r", Snapshot: "a", RequestState: "completed", Checks: []CheckInput{
		{Name: "build", Required: true, Status: "error", Reason: "docker unavailable"},
	}}, Limits{})
	if f.Result != "incomplete" || f.NextAction != ActionRerun || f.FailedRequired[0].Class != "infrastructure" {
		t.Fatalf("infra: %+v", f)
	}
	f = Build(Input{Session: "s", RequestState: "", NoApprovedPolicy: true}, Limits{})
	if f.Result != "none" || f.NextAction != ActionAskDeveloper {
		t.Fatalf("no policy: %+v", f)
	}
}

func TestLocationsOnlyExistingFiles(t *testing.T) {
	out := "/etc/passwd:1\n../../outside.go:3\n/workspace/api/handler.go:12:5: undefined: x\nhandler_test.go:9\nmissing.go:4\nhttp://host.example:8080/x\n"
	locs := Locations(out, paths, 10)
	if len(locs) != 2 || locs[0] != (Location{File: "api/handler.go", Line: 12, Column: 5}) || locs[1].File != "api/handler_test.go" {
		t.Fatalf("%+v", locs)
	}
	// Ambiguous suffixes are not reported.
	if l := Locations("x.go:1", []string{"a/x.go", "b/x.go"}, 5); len(l) != 0 {
		t.Fatalf("ambiguous reported: %+v", l)
	}
}

func TestRedaction(t *testing.T) {
	in := strings.Join([]string{
		"key AKIAABCDEFGHIJKLMNOP here",
		"token ghp_" + strings.Repeat("a", 36),
		"Authorization: Bearer abcdefghijklmnop",
		"password=hunter22",
		"export API_KEY: 'sk-" + strings.Repeat("x", 30) + "'",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n-----END RSA PRIVATE KEY-----",
		"url https://user:s3cret@example.com/x",
		"jwt eyJhbGciOiJIUzI1.eyJzdWIiOiIxMjM0.abcdefghijkl",
	}, "\n")
	out, n := Redact(in)
	for _, leak := range []string{"AKIAABCDEFGHIJKLMNOP", "ghp_aaaa", "abcdefghijklmnop", "hunter22", "sk-xxxx", "MIIabc", "s3cret", "eyJhbGci"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q in:\n%s", leak, out)
		}
	}
	if n < 8 || !strings.Contains(out, "password=[REDACTED]") || !strings.Contains(out, "Bearer [REDACTED]") {
		t.Fatalf("n=%d\n%s", n, out)
	}
}

func TestSanitizeAndBounds(t *testing.T) {
	tail := strings.Repeat("noise line\n", 500) + "\x1b[31mFAIL\x1b[0m\x07 boom\n"
	f := Build(Input{Session: "s", Request: "r", Snapshot: "a", RequestState: "completed", Checks: []CheckInput{
		{Name: "test", Required: true, Status: "failed", Tail: tail},
	}}, Limits{})
	ex := f.FailedRequired[0].Excerpt
	if strings.ContainsAny(ex, "\x1b\x07") || len(ex) > 1600 || !strings.Contains(ex, "FAIL boom") {
		t.Fatalf("excerpt %q", ex)
	}
	if txt := f.Text(600); len(txt) > 600 {
		t.Fatalf("text %d chars", len(txt))
	}
	many := []CheckInput{}
	for i := 0; i < 20; i++ {
		many = append(many, CheckInput{Name: "c" + string(rune('a'+i)), Required: true, Status: "failed", Tail: strings.Repeat("y", 5000)})
	}
	f = Build(Input{Session: "s", Request: "r", Snapshot: "a", RequestState: "completed", Checks: many}, Limits{})
	if len(f.FailedRequired) != 5 || !f.Truncated {
		t.Fatalf("not bounded: %d", len(f.FailedRequired))
	}
	if txt := f.Text(4000); len(txt) > 4000 {
		t.Fatalf("text %d", len(txt))
	}
}

func TestClassify(t *testing.T) {
	cases := map[string][3]string{
		"compile_error": {"build", "failed", "./x.go:3:2: undefined: Foo"},
		"test_failure":  {"test", "failed", goTestFail},
		"format":        {"fmt", "failed", "pricing/pricing.go"},
		"lint":          {"vet", "failed", "x.go:1: suspicious"},
		"timeout":       {"test", "timed_out", ""},
		"check_failed":  {"custom", "failed", "nope"},
	}
	for want, c := range cases {
		if got := Classify(c[0], c[1], c[2]); got != want {
			t.Errorf("%v: got %s want %s", c, got, want)
		}
	}
}

// A network-less check that needed dependencies gets an actionable hint.
func TestOfflineDependencyFailuresGetAHint(t *testing.T) {
	for _, out := range []string{
		"go: could not create module cache: mkdir /go/pkg: read-only file system",
		"go: github.com/x/y@v1.0.0: module lookup disabled by GOPROXY=off",
		"npm error code ENOTFOUND",
		"W: Failed to fetch http://deb.debian.org/debian/dists/bookworm-updates/InRelease  Temporary failure resolving 'deb.debian.org'",
	} {
		if Classify("build", "failed", out) != "offline_dependency" || OfflineHint(out) == "" {
			t.Fatalf("%q: %s", out, Classify("build", "failed", out))
		}
	}
	if OfflineHint("--- FAIL: TestX") != "" {
		t.Fatal("hint for an ordinary test failure")
	}
	f := Build(Input{Checks: []CheckInput{{Name: "build", Required: true, Status: "failed", ExitCode: 1, Tail: "go: could not create module cache: mkdir /go/pkg: read-only file system"}}}, Limits{})
	if !strings.Contains(f.Text(4000), `hint: the check runs without network`) {
		t.Fatalf("%s", f.Text(4000))
	}
}

// A full /tmp names tmp_mb.
func TestFullTmpGetsAHint(t *testing.T) {
	out := "/usr/local/go/pkg/tool/linux_arm64/link: mapping output file failed: no space left on device"
	if h := Hint(out); !strings.Contains(h, "tmp_mb") {
		t.Fatalf("hint %q", h)
	}
	if Hint("--- FAIL: TestX") != "" {
		t.Fatal("hint for an ordinary failure")
	}
}
