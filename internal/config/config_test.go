package config

import (
	"encoding/json"
	"strings"
	"testing"
)

const valid = `{
 "version": 1,
 "project": {"id": "demo"},
 "defaults": {"image": "alpine:3"},
 "caches": [{"name": "c", "path": "/cache/c"}],
 "checks": [
  {"name": "build", "run": ["make"]},
  {"name": "test", "run": ["make", "test"], "depends_on": ["build"], "caches": ["c"], "cacheable": false, "required": false}
 ]
}`

func TestParseValidAndResolve(t *testing.T) {
	c, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	rs := c.Resolve()
	if rs[0].Network != "none" || !rs[0].Required || !rs[0].Cacheable() || rs[0].TimeoutSeconds != DefaultTimeout || !rs[0].ReadOnlyRootFS {
		t.Fatalf("defaults not applied: %+v", rs[0])
	}
	if rs[1].Cacheable() || rs[1].Required || len(rs[1].Caches) != 1 {
		t.Fatalf("%+v", rs[1])
	}
	if got := c.Required(); len(got) != 1 || got[0] != "build" {
		t.Fatal(got)
	}
	if rs[0].Digest() == rs[1].Digest() {
		t.Fatal("digests collide")
	}
}

func TestRejects(t *testing.T) {
	cases := map[string]string{
		"unknown field":  `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"]}],"bogus":1}`,
		"bad version":    `{"version":3,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"]}]}`,
		"no checks":      `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[]}`,
		"empty run":      `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":[]}]}`,
		"dup":            `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"]},{"name":"b","run":["y"]}]}`,
		"unknown dep":    `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"],"depends_on":["zz"]}]}`,
		"cycle":          `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"a","run":["x"],"depends_on":["c"]},{"name":"b","run":["x"],"depends_on":["a"]},{"name":"c","run":["x"],"depends_on":["b"]}]}`,
		"self dep":       `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"a","run":["x"],"depends_on":["a"]}]}`,
		"network":        `{"version":1,"project":{"id":"d"},"defaults":{"image":"a","network":"host"},"checks":[{"name":"b","run":["x"]}]}`,
		"cache path":     `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"caches":[{"name":"c","path":"/workspace/x"}],"checks":[{"name":"b","run":["x"]}]}`,
		"unknown cache":  `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"],"caches":["nope"]}]}`,
		"bad name":       `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"../x","run":["x"]}]}`,
		"timeout":        `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"],"timeout_seconds":-1}]}`,
		"memory":         `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"],"memory_mb":4}]}`,
		"env name":       `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"],"env":{"A-B":"1"}}]}`,
		"trailing data":  `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"]}]} {}`,
		"bad project id": `{"version":1,"project":{"id":"Has Space"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"]}]}`,
		"no image":       `{"version":1,"project":{"id":"d"},"defaults":{},"checks":[{"name":"b","run":["x"]}]}`,
	}
	for name, src := range cases {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCycleIsReported(t *testing.T) {
	_, err := Parse([]byte(`{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"a","run":["x"],"depends_on":["b"]},{"name":"b","run":["x"],"depends_on":["a"]}]}`))
	if err == nil || !strings.Contains(err.Error(), "dependency cycle: a -> b -> a") {
		t.Fatal(err)
	}
}

func TestTemplatesValidate(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []Config{Template(dir)} {
		if _, err := Parse(Marshal(c)); err != nil {
			t.Fatal(err)
		}
	}
}

func FuzzParseNeverPanics(f *testing.F) {
	f.Add([]byte(valid))
	f.Fuzz(func(t *testing.T, b []byte) { Parse(b) })
}

const validV2 = `{
 "version": 2,
 "project": {"id": "demo"},
 "defaults": {"image": "alpine:3"},
 "caches": [{"name": "mods", "path": "/cache/mods", "writers": "exclusive", "key_files": ["go.sum"], "max_mb": 512},
            {"name": "tmp", "path": "/cache/tmp", "scope": "execution"}],
 "checks": [
  {"name": "deps", "run": ["go", "mod", "download"], "caches": ["mods"], "network": "bridge", "reuse": "none"},
  {"name": "test", "run": ["go", "test", "./svc/a/..."], "caches": ["tmp"], "inputs": ["go.mod", "svc/a/", "lib/*/"], "reuse": "result"},
  {"name": "vet", "run": ["go", "vet"], "caches": ["mods:ro"]}
 ]
}`

func TestParseV2(t *testing.T) {
	c, err := Parse([]byte(validV2))
	if err != nil {
		t.Fatal(err)
	}
	rs := c.Resolve()
	if rs[0].Reuse != ReuseNone || rs[0].Cacheable() || rs[1].Reuse != ReuseResult || rs[2].Reuse != ReuseInFlight {
		t.Fatalf("%+v", rs)
	}
	if len(rs[1].ReuseProblems()) != 0 {
		t.Fatal(rs[1].ReuseProblems())
	}
	if m := rs[2].Caches[0]; !m.ReadOnly || m.Scope != ScopeProject || m.Writers != WritersExclusive {
		t.Fatalf("%+v", m)
	}
	if len(rs[2].ReuseProblems()) == 0 {
		t.Fatal("a check mounting a project cache must not be reuse-eligible")
	}
	// Inputs and reuse are part of the check digest.
	c2, _ := Parse([]byte(strings.Replace(validV2, `"svc/a/", "lib/*/"`, `"svc/a/"`, 1)))
	if c2.Resolve()[1].Digest() == rs[1].Digest() {
		t.Fatal("inputs are not part of the check digest")
	}
}

func TestRejectsV2(t *testing.T) {
	base := func(check string) string {
		return `{"version":2,"project":{"id":"d"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/cache/k"}],"checks":[` + check + `]}`
	}
	cases := map[string]string{
		"cacheable in v2":   base(`{"name":"b","run":["x"],"cacheable":false}`),
		"unknown reuse":     base(`{"name":"b","run":["x"],"reuse":"always"}`),
		"traversal input":   base(`{"name":"b","run":["x"],"inputs":["../x"]}`),
		"absolute input":    base(`{"name":"b","run":["x"],"inputs":["/etc"]}`),
		"dot input":         base(`{"name":"b","run":["x"],"inputs":["./a"]}`),
		"bad glob":          base(`{"name":"b","run":["x"],"inputs":["a/["]}`),
		"reuse + network":   base(`{"name":"b","run":["x"],"network":"bridge","reuse":"result"}`),
		"reuse + cache":     base(`{"name":"b","run":["x"],"caches":["k"],"reuse":"result"}`),
		"reuse + ro cache":  base(`{"name":"b","run":["x"],"caches":["k:ro"],"reuse":"result"}`),
		"reuse + secret":    base(`{"name":"b","run":["x"],"env":{"GITHUB_TOKEN":"x"},"reuse":"result"}`),
		"cache mode":        base(`{"name":"b","run":["x"],"caches":["k:rw"]}`),
		"inputs in v1":      `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"],"inputs":["a/"]}]}`,
		"reuse in v1":       `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"checks":[{"name":"b","run":["x"],"reuse":"result"}]}`,
		"scope in v1":       `{"version":1,"project":{"id":"d"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/c","scope":"execution"}],"checks":[{"name":"b","run":["x"]}]}`,
		"cache scope":       `{"version":2,"project":{"id":"d"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/c","scope":"global"}],"checks":[{"name":"b","run":["x"]}]}`,
		"key file glob":     `{"version":2,"project":{"id":"d"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/c","key_files":["*.sum"]}],"checks":[{"name":"b","run":["x"]}]}`,
		"key file escape":   `{"version":2,"project":{"id":"d"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/c","key_files":["../go.sum"]}],"checks":[{"name":"b","run":["x"]}]}`,
		"negative max_mb":   `{"version":2,"project":{"id":"d"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/c","max_mb":-1}],"checks":[{"name":"b","run":["x"]}]}`,
		"exclusive unknown": `{"version":2,"project":{"id":"d"},"defaults":{"image":"a"},"caches":[{"name":"k","path":"/c","writers":"many"}],"checks":[{"name":"b","run":["x"]}]}`,
	}
	for name, src := range cases {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMigrateKeepsMeaning(t *testing.T) {
	v1, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	m := Migrate(*v1)
	b := Marshal(m)
	v2, err := Parse(b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if v2.Version != Version2 || strings.Contains(string(b), "cacheable") {
		t.Fatalf("%s", b)
	}
	a, c := v1.Resolve(), v2.Resolve()
	for i := range a {
		if a[i].Digest() != c[i].Digest() {
			t.Fatalf("check %s changed meaning: %+v vs %+v", a[i].Name, a[i], c[i])
		}
		if c[i].Reuse == ReuseResult {
			t.Fatal("migration opted a check into result reuse")
		}
	}
}

// Cache paths and artifact mount paths become Docker --mount fields (CSV):
// a separator, quote, space or control character could inject another
// source or drop readonly, so only a strict character set is accepted.
func TestMountPathsRejectMountOptionInjection(t *testing.T) {
	cache := func(p string) string {
		b, _ := json.Marshal(p)
		return `{"version":2,"project":{"id":"p"},"defaults":{"image":"alpine:3"},"caches":[{"name":"c","path":` + string(b) + `}],"checks":[{"name":"x","run":["true"],"caches":["c"]}]}`
	}
	use := func(p string) string {
		b, _ := json.Marshal(p)
		return `{"version":2,"project":{"id":"p"},"defaults":{"image":"alpine:3"},"checks":[{"name":"deps","run":["true"],"inputs":["go.mod"],"kind":"dependencies","outputs":[{"name":"m","path":"m/"}]},` +
			`{"name":"x","run":["true"],"uses":[{"artifact":"deps.m","path":` + string(b) + `}]}]}`
	}
	bad := []string{"/cache,src=/var/run/docker.sock", "/cache,readonly=false", "/c=d", `/c"d`, "/c d", "/c\td", "/c\nd", "/c\x00d", "/c\x7fd",
		"/c;d", "/c\\d", "/c:d", "/c$d", "/c*", "/a..b", "/a/../b", "//c", "/c//d", "/c/", "/café"}
	for _, p := range bad {
		if _, err := Parse([]byte(cache(p))); err == nil {
			t.Errorf("cache path %q accepted", p)
		}
		if _, err := Parse([]byte(use(p))); err == nil {
			t.Errorf("artifact mount path %q accepted", p)
		}
		if rel := strings.TrimPrefix(p, "/"); !strings.HasPrefix(rel, "/") && !strings.HasSuffix(rel, "/") {
			if _, err := Parse([]byte(use(rel))); err == nil {
				t.Errorf("relative artifact mount path %q accepted", rel)
			}
		}
	}
	for _, p := range []string{"/cache/go-build", "/home/user/.m2", "/opt/a_b@1+2", "/gomod"} {
		if _, err := Parse([]byte(cache(p))); err != nil {
			t.Errorf("cache path %q refused: %v", p, err)
		}
		if _, err := Parse([]byte(use(p))); err != nil {
			t.Errorf("artifact mount path %q refused: %v", p, err)
		}
	}
	if _, err := Parse([]byte(use("node_modules/"))); err != nil {
		t.Errorf("relative directory mount refused: %v", err)
	}
}
