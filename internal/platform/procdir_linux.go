package platform

import "os"

// ProcDir returns the folder pid works in, by its path now: resolved. It is ""
// for a folder no path this user may take leads to any more. A process this
// user has no permission for is ErrNotPermitted, a gone one ErrNoProcess.
//
// It asks the folder's volume about it, so it can block for as long as that is
// stalled, and can't be cancelled: a caller needs a time limit of its own.
func ProcDir(pid int) (string, error) {
	link := procPath(pid, "cwd")
	path, err := os.Readlink(link)
	if err != nil {
		return "", procErr(pid, err)
	}
	dir, err := os.Stat(link)
	if err != nil {
		return "", procErr(pid, err)
	}
	// Of a folder since removed /proc gives the old path and " (deleted)".
	if there, err := os.Lstat(path); err != nil || !os.SameFile(there, dir) {
		return "", nil //nolint:nilerr // a path that leads nowhere is the answer
	}
	return path, nil
}
