package id

import "testing"

func TestNewIsValid(t *testing.T) {
	s := New("req")
	if !Valid("req", s) {
		t.Fatalf("%q", s)
	}
	if Valid("req", "req-not-a-uuid") || Valid("job", s) {
		t.Fatal("invalid ids accepted")
	}
}
