//go:build linux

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
	return st.Dev, st.Ino, true
}
