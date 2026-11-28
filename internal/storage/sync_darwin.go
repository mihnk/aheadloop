package storage

import (
	"os"
	"syscall"
)

// On macOS, Go's File.Sync issues F_FULLFSYNC: it writes the file and then
// flushes the whole device cache. Checkpoints write many files, so each is
// written to the device with a plain fsync and one barrier flushes the
// device cache afterwards (the approach SQLite uses with fullfsync).
func dataSync(f *os.File) error { return syscall.Fsync(int(f.Fd())) }

// barrier makes everything previously fsynced on the device durable.
func barrier(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync() // F_FULLFSYNC
}
