//go:build darwin || linux

package platform

import (
	"errors"
	"io/fs"
	"syscall"
)

// outOfReach reports whether err, met looking at a path, says that nothing is
// there, or that this user may not enter the folder it is in. A name can be too
// long to be there: Linux adds " (deleted)" to that of a file since deleted.
func outOfReach(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, fs.ErrPermission)
}
