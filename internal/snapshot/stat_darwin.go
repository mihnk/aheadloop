//go:build darwin

package snapshot

import (
	"os"
	"syscall"
	"time"
)

// statExtra returns the change time, inode and device of a file.
// ctime is updated by the kernel on every content or metadata change,
// including when a tool restores the modification time.
func statExtra(fi os.FileInfo) (time.Time, uint64, uint64) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, 0, 0
	}
	return time.Unix(st.Ctimespec.Sec, st.Ctimespec.Nsec), st.Ino, uint64(st.Dev)
}
