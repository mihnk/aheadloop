package policy

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mihnk/aheadloop/internal/config"
)

const base = `{"version":1,"project":{"id":"p"},"defaults":{"image":"img@sha256:1"},
"snapshot":{"exclude":["tmp/"]},
"checks":[{"name":"build","run":["make"]},{"name":"test","run":["make","test"],"env":{"TOKEN":"a"}},{"name":"slow","run":["x"],"required":false}]}`

func parse(t *testing.T, s string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRevisionIsContentAddressedAndVerified(t *testing.T) {
	a, err := NewRevision([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewRevision([]byte(base))
	if a.ID != b.ID || !strings.HasPrefix(a.ID, "pol_") || len(a.ID) != 28 {
		t.Fatalf("ids %s %s", a.ID, b.ID)
	}
	c, _ := NewRevision([]byte(strings.Replace(base, `"make","test"`, `"make","check"`, 1)))
	if c.ID == a.ID {
		t.Fatal("different content, same id")
	}
	// A stored revision whose content was edited is rejected.
	tampered := &Revision{ID: a.ID, ProjectID: a.ProjectID, Digest: a.Digest, Raw: strings.Replace(a.Raw, "make", "true", 1)}
	if _, err := tampered.Config(); err == nil {
		t.Fatal("tampered revision accepted")
	}
	fresh := &Revision{ID: a.ID, ProjectID: a.ProjectID, Digest: a.Digest, Raw: a.Raw}
	if _, err := fresh.Config(); err != nil {
		t.Fatal(err)
	}
}

func TestCompareFlagsWeakening(t *testing.T) {
	old := parse(t, base)
	cases := []struct {
		name, from, to string
		weak           bool
	}{
		{"remove required", `{"name":"build","run":["make"]},`, ``, true},
		{"required to optional", `{"name":"build","run":["make"]}`, `{"name":"build","run":["make"],"required":false}`, true},
		{"remove optional", `,{"name":"slow","run":["x"],"required":false}`, ``, false},
		{"network", `{"name":"build","run":["make"]}`, `{"name":"build","run":["make"],"network":"bridge"}`, true},
		{"writable rootfs", `{"name":"build","run":["make"]}`, `{"name":"build","run":["make"],"read_only_rootfs":false}`, true},
		{"exclude more", `"exclude":["tmp/"]`, `"exclude":["tmp/","src/"]`, true},
		{"command change", `"make","test"`, `"make","check"`, false},
		{"add check", `"required":false}]}`, `"required":false},{"name":"new","run":["y"]}]}`, false},
		{"stricter optional", `{"name":"slow","run":["x"],"required":false}`, `{"name":"slow","run":["x"]}`, false},
	}
	for _, tc := range cases {
		n := parse(t, strings.Replace(base, tc.from, tc.to, 1))
		d := Compare(old, n)
		if d.Identical() {
			t.Fatalf("%s: no change detected", tc.name)
		}
		if (len(d.Weakening) > 0) != tc.weak {
			t.Fatalf("%s: weakening=%v want %v: %v", tc.name, d.Weakening, tc.weak, d.Summary(10))
		}
	}
	if d := Compare(old, parse(t, base)); !d.Identical() {
		t.Fatalf("identical configs differ: %v", d.Summary(10))
	}
}

func TestEnvValuesNeverEchoed(t *testing.T) {
	old := parse(t, base)
	n := parse(t, strings.Replace(base, `"TOKEN":"a"`, `"TOKEN":"supersecret"`, 1))
	d := Compare(old, n)
	if d.Identical() {
		t.Fatal("env change not detected")
	}
	for _, l := range d.Summary(10) {
		if strings.Contains(l, "supersecret") {
			t.Fatalf("env value echoed: %s", l)
		}
	}
}

func TestHistoryBounded(t *testing.T) {
	var p Project
	for i := 0; i < MaxHistory+20; i++ {
		p.Record(Approval{Revision: RevisionID("p", strings.Repeat("a", i%7))})
	}
	if len(p.History) != MaxHistory || p.History[len(p.History)-1].Revision != p.Approved {
		t.Fatalf("history %d", len(p.History))
	}
}

// Dropping a CI-required or fresh check weakens the CI gate.
func TestCIGateWeakeningIsReported(t *testing.T) {
	tmpl := `{"version": 2, "project": {"id": "p"}, "defaults": {"image": "i"}, "checks": [{"name": "a", "run": ["x"]}, {"name": "b", "run": ["x"], "required": false}], "ci": %s}`
	parse := func(ci string) *config.Config {
		c, err := config.Parse([]byte(fmt.Sprintf(tmpl, ci)))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	strict := parse(`{"required": ["a", "b"], "fresh": ["b"]}`)
	if d := Compare(strict, parse(`{"required": ["a"]}`)); len(d.Weakening) != 2 {
		t.Fatalf("weakening: %v", d.Weakening)
	}
	if d := Compare(parse(`{"required": ["a"]}`), strict); len(d.Weakening) != 0 || len(d.Changes) != 2 {
		t.Fatalf("strengthening: %+v", d)
	} // accepting a committed path that checks never see weakens the CI gate
	if d := Compare(parse(`{"required": ["a"]}`), parse(`{"required": ["a"], "allow_excluded": [".env.example"]}`)); len(d.Weakening) != 1 {
		t.Fatalf("allow_excluded added: %+v", d)
	}
	if d := Compare(parse(`{"required": ["a"], "allow_excluded": [".env.example"]}`), parse(`{"required": ["a"]}`)); len(d.Weakening) != 0 {
		t.Fatalf("allow_excluded removed: %+v", d)
	}
}
