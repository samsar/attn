package platform

import (
	"errors"
	"io/fs"
	"syscall"
)

// ErrExeGone means the file a process runs is no longer at the path the system
// gives for it: it was deleted, or another was put in its place, since the
// process started. It can still have a second name, or be where only the
// process sees it, as in a container.
var ErrExeGone = errors.New("the file it runs has been deleted or replaced")

// nothingThere reports whether err, met looking at a path, says that it leads
// nowhere: the file is gone, or a folder on the way to it is.
func nothingThere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
