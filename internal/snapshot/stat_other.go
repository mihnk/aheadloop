//go:build !darwin && !linux

package snapshot

import (
	"os"
	"time"
)

// statExtra is unavailable here: the zero values make every file look
// changed, so nothing is ever reused from an index (always rehashed).
func statExtra(fi os.FileInfo) (time.Time, uint64, uint64) { return time.Time{}, 0, 0 }
