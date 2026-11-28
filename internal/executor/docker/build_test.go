package docker

import "testing"

// A broken builder connection is infrastructure (errored), never a failed
// verdict on the build.
func TestBuilderLossIsNotAVerdict(t *testing.T) {
	for _, tail := range []string{
		"ERROR: failed to build: failed to receive status: rpc error: code = Unavailable desc = error reading from server: EOF",
		"ERROR: failed to receive status: rpc error: code = Unavailable desc = error reading from server: unexpected EOF",
	} {
		if !builderLost(tail) {
			t.Fatalf("not recognized: %s", tail)
		}
	}
	if builderLost("ERROR: process \"/bin/sh -c false\" did not complete successfully: exit code: 1") {
		t.Fatal("a failed step is a verdict")
	}
}
