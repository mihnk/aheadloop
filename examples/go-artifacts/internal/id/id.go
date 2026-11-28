// Package id issues request identifiers (uses a third-party module, so the
// example has a real dependency to prepare).
package id

import (
	"strings"

	"github.com/google/uuid"
)

// New returns a request id with a prefix.
func New(prefix string) string {
	return prefix + "-" + uuid.NewString()
}

// Valid reports whether s is an id with the prefix.
func Valid(prefix, s string) bool {
	rest, ok := strings.CutPrefix(s, prefix+"-")
	if !ok {
		return false
	}
	_, err := uuid.Parse(rest)
	return err == nil
}
