package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Register verifies every object's presence and size (concurrently since) and reports problems deterministically, in manifest order.
func TestRegisterVerifiesObjectsInOrder(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	for i := 0; i < 200; i++ { // above the sequential threshold
		c := fmt.Sprintf("content %d", i)
		d, n, _, err := st.Objects().Put(strings.NewReader(c), "")
		if err != nil {
			t.Fatal(err)
		}
		m.Entries = append(m.Entries, Entry{Path: fmt.Sprintf("f%03d", i), Type: "file", Size: n, Digest: d})
		m.Bytes += n
	}
	if _, err := st.Register(m); err != nil {
		t.Fatalf("complete manifest refused: %v", err)
	}
	// Two absent objects: the first in manifest order is reported.
	bad := m
	bad.Entries = append([]Entry(nil), m.Entries...)
	for _, i := range []int{150, 40} {
		h := sha256.Sum256([]byte(fmt.Sprint("absent", i)))
		bad.Entries[i].Digest = hex.EncodeToString(h[:])
	}
	_, err = st.Register(bad)
	if !errors.Is(err, ErrMissingObject) || !strings.Contains(err.Error(), "(f040)") {
		t.Fatalf("missing object: %v", err)
	}
	// A wrong size is refused.
	bad = m
	bad.Entries = append([]Entry(nil), m.Entries...)
	bad.Entries[7].Size++
	bad.Bytes++
	if _, err := st.Register(bad); err == nil || errors.Is(err, ErrMissingObject) {
		t.Fatalf("wrong size: %v", err)
	}
}
