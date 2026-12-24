package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The proc_info calls behind libproc's proc_pidinfo and proc_pidfdinfo
// (<sys/proc_info.h>, <libproc.h>), made as ProcUsage makes its own.
const (
	procInfoCallPIDInfo   = 2    // PROC_INFO_CALL_PIDINFO
	procInfoCallPIDFDInfo = 3    // PROC_INFO_CALL_PIDFDINFO
	pidListFDs            = 1    // PROC_PIDLISTFDS
	fdVnodePathInfo       = 2    // PROC_PIDFDVNODEPATHINFO
	fdTypeVnode           = 1    // PROX_FDTYPE_VNODE
	vnodeRegular          = 1    // VREG
	openForWriting        = 2    // FWRITE
	maxPathLen            = 1024 // MAXPATHLEN
)

// procFDInfo is struct proc_fdinfo.
type procFDInfo struct {
	FD   int32
	Type uint32
}

// vnodeFDInfoWithPath is struct vnode_fdinfowithpath: how the file is open
// (struct proc_fileinfo), then what it is (struct vnode_info_path).
type vnodeFDInfoWithPath struct {
	OpenFlags  uint32
	Status     uint32
	Offset     int64
	FileType   int32
	GuardFlags uint32

	Dev    int32
	Mode   uint16
	Links  uint16
	Ino    uint64
	Owner  [2]uint32
	Times  [8]int64
	Size   int64
	Blocks int64
	Rest   [4]uint32
	Spare  [2]int64
	Type   int32
	Pad    int32
	FSID   [2]int32
	Path   [maxPathLen]byte
}

// OpenFiles lists the regular files pid holds open, in descriptor order, one
// entry for each descriptor. A file is listed only while the path the system
// gives for it leads to that very file: one deleted since is left out, though
// another has been made at its path or it has a second name elsewhere, and so
// is one in a folder this user may not enter. macOS keeps one path a file:
// of one with several names, it can be the one removed, and the file is left
// out. So is one whose path is over 1023 bytes, which macOS doesn't give.
//
// Whatever else keeps a file from being looked at is an error, never a shorter
// list: one file on a volume that no longer answers, or that macOS's privacy
// settings keep from attn, fails the whole call. A process this user may not
// look into is ErrNotPermitted, as is that last; one that is gone, or ends
// meanwhile, ErrNoProcess.
//
// It asks each file's volume about it, so it can block for as long as one of
// them is stalled, a network mount above all, and can't be cancelled. A caller
// needs a time limit of its own, and must not ask about pid again while a call
// about it is still out.
//
// It takes a few microseconds a descriptor, and starts no lsof.
func OpenFiles(pid int) ([]OpenFile, error) {
	fds, err := descriptors(pid)
	if err != nil {
		return nil, fmt.Errorf("list the open files of process %d: %w", pid, err)
	}
	files, err := openAmong(pid, fds)
	if err != nil {
		return nil, fmt.Errorf("list the open files of process %d: %w", pid, err)
	}
	return files, nil
}

// openAmong lists the files pid holds open by the descriptors fds it had. Every
// call about a process that has begun to end says it is gone.
func openAmong(pid int, fds []procFDInfo) ([]OpenFile, error) {
	var out []OpenFile
	for _, fd := range fds {
		if fd.Type != fdTypeVnode {
			continue
		}
		var v vnodeFDInfoWithPath
		size, err := procInfo(procInfoCallPIDFDInfo, pid, fdVnodePathInfo, uint64(fd.FD), unsafe.Pointer(&v), int(unsafe.Sizeof(v))) //nolint:gosec // G103, G115: the kernel fills the struct <sys/proc_info.h> defines, and a descriptor's number is never negative
		switch {
		case errors.Is(err, syscall.EBADF), errors.Is(err, fs.ErrNotExist):
			continue // closed since it was listed, or a file with no path left
		case err != nil:
			return nil, err
		case size < int(unsafe.Sizeof(v)):
			return nil, fmt.Errorf("descriptor %d: %d bytes of %d", fd.FD, size, unsafe.Sizeof(v))
		}
		if v.Type != vnodeRegular {
			continue
		}
		// Of a name since removed the kernel can still give the old path, or
		// one without its folder.
		path := unix.ByteSliceToString(v.Path[:])
		var there unix.Stat_t
		if err := unix.Lstat(path, &there); outOfReach(err) {
			continue
		} else if err != nil {
			return nil, &fs.PathError{Op: "lstat", Path: path, Err: err}
		}
		if there.Dev == v.Dev && there.Ino == v.Ino {
			out = append(out, OpenFile{Path: path, Write: v.OpenFlags&openForWriting != 0})
		}
	}
	return out, nil
}

// descriptors lists every descriptor pid has, in order.
func descriptors(pid int) ([]procFDInfo, error) {
	size, err := procInfo(procInfoCallPIDInfo, pid, pidListFDs, 0, nil, 0)
	if err != nil {
		return nil, err
	}
	return descriptorsFrom(pid, size/int(unsafe.Sizeof(procFDInfo{}))+1)
}

// descriptorsFrom is descriptors given a guess at how many there are. The
// kernel fills what room it is given and says no more, so a full buffer is
// tried again, larger.
func descriptorsFrom(pid, guess int) ([]procFDInfo, error) {
	const each = int(unsafe.Sizeof(procFDInfo{}))
	for n := guess; ; n *= 2 {
		fds := make([]procFDInfo, n)
		size, err := procInfo(procInfoCallPIDInfo, pid, pidListFDs, 0, unsafe.Pointer(&fds[0]), n*each) //nolint:gosec // G103: the kernel fills the array of proc_fdinfo it is given the size of
		if err != nil {
			return nil, err
		}
		if size < n*each {
			return fds[:size/each], nil
		}
	}
}

// procInfo makes one proc_info call, returning how many bytes it filled in,
// or, given no buffer, how many it would.
func procInfo(call, pid, flavor int, arg uint64, buf unsafe.Pointer, size int) (int, error) {
	n, _, errno := syscall.Syscall6(sysProcInfo, uintptr(call), uintptr(pid), uintptr(flavor), uintptr(arg), uintptr(buf), uintptr(size))
	if errno == 0 {
		return int(n), nil
	}
	if errno == syscall.ESRCH {
		return 0, ErrNoProcess
	}
	if errno == syscall.EPERM {
		return 0, ErrNotPermitted
	}
	return 0, errno
}
