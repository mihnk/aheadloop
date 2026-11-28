//go:build linux

package worker

import (
	"io"
	"io/fs"
	"os"
	"syscall"
)

const ficlone = 0x40049409 // FICLONE ioctl: reflink, copy-on-write (btrfs, xfs with reflink)

// cloneFile copies src to a new dst: a reflink where the filesystem
// supports it (the copy shares extents copy-on-write; writes to dst never
// reach src), else an in-kernel copy.
func cloneFile(src, dst string, perm fs.FileMode) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return "", err
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, out.Fd(), ficlone, in.Fd()); e == 0 {
		return "reflink", out.Close()
	}
	_, err = io.Copy(out, in) // copy_file_range
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return "copy", err
}
