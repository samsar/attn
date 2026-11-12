//go:build darwin

package platform

import (
	"os"
	"syscall"
)

// FileID returns the device and inode of info's file, or ok false when the
// platform doesn't report them.
func FileID(info os.FileInfo) (dev, ino uint64, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, false
	}
	return uint64(st.Dev), st.Ino, true //nolint:gosec // G115: a device number is never negative
}
