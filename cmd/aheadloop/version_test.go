package main

import "testing"

// A build is labelled a release only when it was built as one, of a
// release version, from a known commit without uncommitted changes.
func TestBuildKindIsReleaseOnlyForCleanReleaseBuilds(t *testing.T) {
	yes, no := true, false
	defer func(r string) { release = r }(release)
	cases := []struct {
		release string
		b       buildInfo
		want    string
	}{
		{"true", buildInfo{Version: "0.1.0-alpha.1", Commit: "abc", Modified: &no}, "release"},
		{"", buildInfo{Version: "0.1.0-alpha.1", Commit: "abc", Modified: &no}, "development"},
		{"true", buildInfo{Version: "0.1.0-dev", Commit: "abc", Modified: &no}, "development"},
		{"true", buildInfo{Version: "0.1.0-alpha.1", Modified: &no}, "development"},
		{"true", buildInfo{Version: "0.1.0-alpha.1", Commit: "abc"}, "development"},
		{"true", buildInfo{Version: "0.1.0-alpha.1", Commit: "abc", Modified: &yes}, "development"},
	}
	for i, c := range cases {
		release = c.release
		if got, why := buildKind(c.b); got != c.want || (got == "development" && why == "") {
			t.Errorf("case %d: got %q (%q), want %q", i, got, why, c.want)
		}
	}
}

// Without version control information from the toolchain, the commit and
// tree state given at build time are reported; without either, none is
// invented.
func TestCommitIsNeverInvented(t *testing.T) {
	defer func(c, s string) { commit, treeState = c, s }(commit, treeState)
	commit, treeState = "", ""
	b := currentBuild()
	if b.Commit == "" && b.Modified != nil {
		t.Fatalf("tree state reported without a commit: %+v", b)
	}
	if b.Build == "release" {
		t.Fatalf("a test binary is not a release build: %+v", b)
	}
}
