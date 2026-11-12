//go:build !darwin && !linux

package platform

import "os"

// FileID returns the device and inode of info's file, or ok false when the
// platform doesn't report them.
func FileID(os.FileInfo) (dev, ino uint64, ok bool) { return 0, 0, false }
