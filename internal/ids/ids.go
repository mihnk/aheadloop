// Package ids generates opaque, prefixed identifiers.
package ids

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
)

// New returns prefix_<24 hex chars> from a cryptographic random source.
func New(prefix string) string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic("ids: crypto/rand failed: " + err.Error())
	}
	return prefix + "_" + hex.EncodeToString(b)
}

var valid = regexp.MustCompile(`^[a-z]{2,8}_[0-9a-f]{24}$`)

// Valid reports whether s has the identifier shape (used to reject path
// traversal through identifiers used as file names).
func Valid(s string) bool { return valid.MatchString(s) }
