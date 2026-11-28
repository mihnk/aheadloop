package daemon

import (
	"strings"
	"testing"
)

func TestTooLongHomeIsRefusedWithItsCause(t *testing.T) {
	if err := (Paths{Home: "/tmp/al"}).CheckSocketPath(); err != nil {
		t.Fatal(err)
	}
	err := (Paths{Home: "/tmp/" + strings.Repeat("x", 90)}).CheckSocketPath()
	if err == nil || !strings.Contains(err.Error(), "too long for its Unix socket") {
		t.Fatalf("long home: %v", err)
	}
}
