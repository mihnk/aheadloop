//go:build linux

package snapshot

import (
	"os"
	"syscall"
	"time"
)

// statExtra returns the change time, inode and device of a file.
func statExtra(fi os.FileInfo) (time.Time, uint64, uint64) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, 0, 0
	}
	return time.Unix(st.Ctim.Sec, st.Ctim.Nsec), st.Ino, uint64(st.Dev)
}
