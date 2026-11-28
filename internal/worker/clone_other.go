//go:build !linux

package worker

import "io/fs"

// cloneFile copies src to a new dst (no portable copy-on-write without
// extra dependencies on this platform).
func cloneFile(src, dst string, perm fs.FileMode) (string, error) {
	return "copy", plainCopy(src, dst, perm)
}
