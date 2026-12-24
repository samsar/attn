package platform

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
)

const pidVnodePathInfo = 9 // PROC_PIDVNODEPATHINFO

// vnodePathInfo is struct vnode_info_path, as vnodeFDInfoWithPath has it.
type vnodePathInfo struct {
	Dev  uint32
	Mode uint16
	_    uint16
	Ino  uint64
	Rest [136]byte
	Path [maxPathLen]byte
}

// ProcDir returns the folder pid works in, by its path now: resolved, and as
// the volume stores it. It is "" for a folder no path this user may take leads
// to any more. A process this user has no permission for is ErrNotPermitted, a
// gone one ErrNoProcess.
//
// It asks the folder's volume about it, so it can block for as long as that is
// stalled, and can't be cancelled: a caller needs a time limit of its own.
func ProcDir(pid int) (string, error) {
	var dirs [2]vnodePathInfo                                                                                             // struct proc_vnodepathinfo: its folder, then its root
	size, err := procInfo(procInfoCallPIDInfo, pid, pidVnodePathInfo, 0, unsafe.Pointer(&dirs), int(unsafe.Sizeof(dirs))) //nolint:gosec // G103: the kernel fills the struct <sys/proc_info.h> defines
	if err != nil {
		return "", fmt.Errorf("find the folder of process %d: %w", pid, err)
	}
	if size < int(unsafe.Sizeof(dirs)) {
		return "", fmt.Errorf("find the folder of process %d: %d bytes of %d", pid, size, unsafe.Sizeof(dirs))
	}
	dir := &dirs[0]
	path := unix.ByteSliceToString(dir.Path[:])
	var there unix.Stat_t
	if err := unix.Lstat(path, &there); err != nil || uint32(there.Dev) != dir.Dev || there.Ino != dir.Ino { //nolint:gosec // G115: the kernel gives one device number, signed here and unsigned there
		return "", nil //nolint:nilerr // a path that leads nowhere is the answer
	}
	return path, nil
}
