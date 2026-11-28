//go:build !darwin

package storage

import "os"

// Elsewhere fsync makes a file durable on its own.
func dataSync(f *os.File) error { return f.Sync() }

// barrier syncs the state directory itself; its error fails the checkpoint.
func barrier(dir string) error { return syncDir(dir) }
