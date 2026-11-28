package worker

import (
	"testing"
	"time"
)

// Reconnect delays are spread over [d/2, d), never synchronized.
func TestJitterStaysWithinHalfToFull(t *testing.T) {
	seen := map[time.Duration]bool{}
	for i := 0; i < 200; i++ {
		j := jitter(8 * time.Second)
		if j < 4*time.Second || j >= 8*time.Second {
			t.Fatalf("jitter(8s) = %s", j)
		}
		seen[j] = true
	}
	if len(seen) < 100 {
		t.Fatalf("only %d distinct delays", len(seen))
	}
}
