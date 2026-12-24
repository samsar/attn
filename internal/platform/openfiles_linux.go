package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
)

// OpenFiles lists the regular files pid holds open, in descriptor order, one
// entry for each descriptor. A file is listed only while the path the system
// gives for it leads to that very file: one deleted since is left out, though
// another has been made at its path or it has a second name elsewhere, and so
// is one in a folder this user may not enter, or one whose path is over 4095
// bytes, which Linux doesn't give.
//
// Whatever else keeps a file from being looked at is an error, never a shorter
// list: one file on a volume that no longer answers fails the whole call. A
// process this user may not look into is ErrNotPermitted; one that is gone, or
// ends meanwhile, ErrNoProcess. A live one that runs a new program from
// another thread than its first can for a moment read as gone, as one with
// nothing open, or as one this user may not look into. So a caller shouldn't
// take one ErrNoProcess, one ErrNotPermitted or one empty list as final. One
// whose first thread has ended reads as gone at every look, for as long as its
// others run (hasEnded).
//
// It asks each file's volume about it, so it can block for as long as one of
// them is stalled, a network mount above all, and can't be cancelled. A caller
// needs a time limit of its own, and must not ask about pid again while a call
// about it is still out.
func OpenFiles(pid int) ([]OpenFile, error) {
	fds, err := descriptors(pid)
	if err != nil {
		return nil, err
	}
	return openAmong(pid, fds)
}

// descriptors lists every descriptor pid has, in order.
func descriptors(pid int) ([]int, error) {
	entries, err := os.ReadDir(procPath(pid, "fd"))
	if err != nil {
		return nil, lookErr(pid, err)
	}
	fds := make([]int, 0, len(entries))
	for _, e := range entries {
		if fd, err := strconv.Atoi(e.Name()); err == nil {
			fds = append(fds, fd)
		}
	}
	slices.Sort(fds)
	return fds, nil
}

// openAmong lists the files pid holds open by the descriptors fds it had.
func openAmong(pid int, fds []int) ([]OpenFile, error) {
	var out []OpenFile
	for _, fd := range fds {
		file, ok, err := openFile(filepath.Join(procPath(pid, "fd"), strconv.Itoa(fd)))
		if errors.Is(err, fs.ErrNotExist) {
			continue // closed since it was listed
		}
		if err != nil {
			return nil, lookErr(pid, err)
		}
		if ok {
			out = append(out, file)
		}
	}
	// A process that is ending closes its files, which looks the same as their
	// having been closed by it.
	ended, err := hasEnded(pid)
	if err != nil {
		return nil, err
	}
	if ended {
		return nil, fmt.Errorf("pid %d: %w", pid, ErrNoProcess)
	}
	return out, nil
}

// openFile reads the /proc link of one descriptor, and reports whether it
// leads to a regular file that is where the link says.
func openFile(link string) (OpenFile, bool, error) {
	path, err := os.Readlink(link)
	if errors.Is(err, syscall.ENAMETOOLONG) {
		return OpenFile{}, false, nil
	}
	if err != nil {
		return OpenFile{}, false, err
	}
	if !filepath.IsAbs(path) {
		return OpenFile{}, false, nil // a pipe or a socket
	}
	// Following the link asks about the open file itself, without opening it.
	// The link's own mode says how it is open.
	file, err := os.Stat(link)
	if err != nil || !file.Mode().IsRegular() {
		return OpenFile{}, false, err
	}
	how, err := os.Lstat(link)
	if err != nil {
		return OpenFile{}, false, err
	}
	// Of a name since removed /proc gives the old path and " (deleted)", which
	// can also end a file's real name.
	there, err := os.Lstat(path)
	if outOfReach(err) {
		return OpenFile{}, false, nil
	}
	if err != nil {
		return OpenFile{}, false, err
	}
	return OpenFile{Path: path, Write: how.Mode().Perm()&0o200 != 0}, os.SameFile(there, file), nil
}
