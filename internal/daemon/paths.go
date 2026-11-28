// Package daemon runs the long-lived Aheadloop daemon: it owns the engine,
// serves the local API on a Unix domain socket and manages its lifecycle.
package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Paths of one Aheadloop home.
type Paths struct {
	Home string
}

// DefaultHome returns $AHEADLOOP_HOME or ~/.aheadloop.
func DefaultHome() (string, error) {
	if h := os.Getenv("AHEADLOOP_HOME"); h != "" {
		return filepath.Abs(h)
	}
	u, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("cannot determine home directory; set AHEADLOOP_HOME")
	}
	return filepath.Join(u, ".aheadloop"), nil
}

func (p Paths) Run() string       { return filepath.Join(p.Home, "run") }
func (p Paths) Socket() string    { return filepath.Join(p.Run(), "aheadloop.sock") }
func (p Paths) Lock() string      { return filepath.Join(p.Run(), "daemon.lock") }
func (p Paths) PID() string       { return filepath.Join(p.Run(), "daemon.pid") }
func (p Paths) DaemonLog() string { return filepath.Join(p.Home, "daemon.log") }
func (p Paths) State() string     { return filepath.Join(p.Home, "state") }
func (p Paths) Snapshots() string { return filepath.Join(p.Home, "snapshots") }
func (p Paths) Events() string    { return filepath.Join(p.Home, "events") }

// maxSocketPath is the longest Unix socket path every supported platform
// accepts (sun_path is 104 bytes on macOS, 108 on Linux, NUL included).
const maxSocketPath = 103

// CheckSocketPath refuses a home whose socket paths would be too long to
// bind, with a message that names the cause.
func (p Paths) CheckSocketPath() error {
	for _, s := range []string{p.Socket(), filepath.Join(p.Run(), "ui.sock")} {
		if len(s) > maxSocketPath {
			return fmt.Errorf("the home directory %s is too long for its Unix socket (%s is %d bytes, at most %d): use a shorter --home or AHEADLOOP_HOME", p.Home, s, len(s), maxSocketPath)
		}
	}
	return nil
}

// Instance is a stable label value scoping container cleanup to this home.
func (p Paths) Instance() string {
	s := sha256.Sum256([]byte(p.Home))
	return hex.EncodeToString(s[:8])
}
