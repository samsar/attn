package platform

import (
	"errors"
	"fmt"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The proc_info calls behind libproc's proc_pidpath and proc_pidinfo
// (<sys/proc_info.h>, <libproc.h>), made as ProcUsage makes its own.
const (
	exeInfoCall       = 2        // PROC_INFO_CALL_PIDINFO
	exePathInfo       = 11       // PROC_PIDPATHINFO
	exePathMax        = 4 * 1024 // PROC_PIDPATHINFO_MAXSIZE
	exeRegionPathInfo = 8        // PROC_PIDREGIONPATHINFO
	exeShortInfo      = 13       // PROC_PIDT_SHORTBSDINFO
)

// regionWithPathInfo is struct proc_regionwithpathinfo: a stretch of a
// process's memory (struct proc_regioninfo), then the file mapped there, if
// one is (struct vnode_info_path).
type regionWithPathInfo struct {
	Protection [4]uint32
	Offset     uint64
	Counts     [14]uint32
	Address    uint64
	Size       uint64

	Dev  int32
	Mode uint16
	Link uint16
	Ino  uint64
	Rest [136]byte
	Path [1024]byte
}

// shortInfo is struct proc_bsdshortinfo.
type shortInfo struct {
	IDs    [3]uint32
	Status uint32
	Comm   [16]byte
	Flags  uint32
	Users  [7]uint32
}

// A process that has just begun to run another program has none of its memory
// yet, and one that is ending has none left. exeSettles is how long ProcExe
// looks again because of it, exePause apart. Either is mostly over well before,
// but a process with gigabytes of memory to let go of can take longer.
const (
	exeSettles = 15 * time.Millisecond
	exePause   = 200 * time.Microsecond
)

// errUnsettled means a look found neither the file a process runs nor that it
// is gone. The next can.
var errUnsettled = errors.New("the system names no file that is the program in its memory")

// ProcExe returns the path of the file pid runs, as it is now: resolved, so
// through a symlink its target, and where it was moved to since. Of a script
// it is the interpreter's. A file deleted or replaced since is ErrExeGone,
// never the path of what took its place. Another user's process is
// ErrNotPermitted. A gone one is ErrNoProcess, as is one that has ended and
// waits for its parent to notice. A path over 1023 bytes, which macOS doesn't
// give, is an error of no such kind, as is a program whose volume was taken
// away by force.
//
// One ErrExeGone isn't final, nor is one ErrNoProcess: a live process can read
// so while it begins to run another program, and as the first while its program
// or a folder above it is being renamed. A caller acts on either only once two
// looks in a row, some time apart, say it. The second is its next look, not a
// call straight after the first, which can fall into the same exec or rename.
//
// It looks once, walking all the process has mapped if need be, and again only
// within 15 ms of having begun, so at worst it takes that and one more walk.
//
// It asks the file's volume about it, and once the file was replaced, that of
// each file the process has mapped. So it can block for as long as one of them
// is stalled, as a network mount can be, and can't be cancelled. A caller needs
// a time limit of its own, and must not ask about pid again while a call about
// it is still out.
func ProcExe(pid int) (string, error) {
	path, err := settled(func() (string, error) { return exePath(pid) })
	if err != nil {
		return "", fmt.Errorf("find the file process %d runs: %w", pid, err)
	}
	return path, nil
}

// settled looks until a look settles it, but begins no other after exeSettles.
func settled(look func() (string, error)) (string, error) {
	began := time.Now()
	path, err := look()
	for errors.Is(err, errUnsettled) {
		time.Sleep(exePause)
		if time.Since(began) >= exeSettles {
			break
		}
		path, err = look()
	}
	return path, err
}

// exePath is one look at the file pid runs.
func exePath(pid int) (string, error) {
	region := func(at uint64) (r regionWithPathInfo, err error) {
		err = exeInfo(pid, exeRegionPathInfo, at, unsafe.Pointer(&r), int(unsafe.Sizeof(r))) //nolint:gosec // G103: the kernel fills the struct <sys/proc_info.h> defines
		return r, err
	}
	// Asked first, as it alone is refused for another user's process.
	if _, err := region(0); err != nil && !errors.Is(err, errNoRegion) {
		return "", err
	}
	path, there, err := exeNamedAgain(func() (string, *unix.Stat_t, error) { return exeNamed(pid) })
	if err != nil {
		return "", err
	}
	if err := exeInMemory(region, path, there); err != nil {
		return "", err
	}
	return path, nil
}

// exeNamedAgain is what name says, asked once more, at once, where it finds no
// file: neither a path, nor anything at the one it finds. So it is for a moment
// while the file, or a folder above it, is being renamed.
func exeNamedAgain(name func() (string, *unix.Stat_t, error)) (string, *unix.Stat_t, error) {
	path, there, err := name()
	if errors.Is(err, ErrExeGone) || err == nil && there == nil {
		return name()
	}
	return path, there, err
}

// exeNamed is the path the system gives for the file pid runs, and what is
// there, nil for nothing.
func exeNamed(pid int) (string, *unix.Stat_t, error) {
	buf := make([]byte, exePathMax)
	err := exeInfo(pid, exePathInfo, 0, unsafe.Pointer(&buf[0]), len(buf)) //nolint:gosec // G103: the kernel fills the buffer it is given the size of
	switch {
	case nothingThere(err):
		return "", nil, ErrExeGone
	case errors.Is(err, ErrNoProcess):
		// Said of a live process too, once its program's volume is gone, or
		// where its path is over 4095 bytes.
		var i shortInfo
		if err := exeInfo(pid, exeShortInfo, 0, unsafe.Pointer(&i), int(unsafe.Sizeof(i))); err != nil { //nolint:gosec // G103: the kernel fills the struct <sys/proc_info.h> defines
			return "", nil, err
		}
		return "", nil, errUnsettled
	case errors.Is(err, syscall.ENAMETOOLONG):
		return "", nil, fmt.Errorf("its path is longer than macOS gives: %w", err)
	case err != nil:
		return "", nil, err
	}
	path := unix.ByteSliceToString(buf)
	there := new(unix.Stat_t)
	if err := unix.Lstat(path, there); nothingThere(err) {
		return path, nil, nil
	} else if err != nil {
		return "", nil, err
	}
	return path, there, nil
}

// exeInMemory returns nil if there, the file now at path if any, is the one that
// runs in a process, and ErrExeGone if one that was at path runs there instead. Of a
// file replaced since, the kernel gives the path all the same, so the memory
// tells: region is the first stretch of it at or after an address. Only one
// mapped as code counts, since a process can map any file to read it, the new
// one at its own path too.
func exeInMemory(region func(at uint64) (regionWithPathInfo, error), path string, there *unix.Stat_t) error {
	replaced := false
	for at := uint64(0); ; {
		r, err := region(at)
		if errors.Is(err, errNoRegion) {
			if replaced {
				return ErrExeGone
			}
			return errUnsettled
		}
		if err != nil {
			return err
		}
		if r.Protection[0]&unix.PROT_EXEC != 0 {
			if there != nil && r.Dev == there.Dev && r.Ino == there.Ino {
				return nil
			}
			replaced = replaced || unix.ByteSliceToString(r.Path[:]) == path
		}
		if r.Address+r.Size <= at {
			return fmt.Errorf("its memory at %#x can't be read past", at)
		}
		at = r.Address + r.Size
	}
}

// errNoRegion is what the kernel says past the last region of a process's
// memory, and at once of one with none.
const errNoRegion = syscall.EINVAL

// exeInfo makes one proc_info call about pid.
func exeInfo(pid, flavor int, arg uint64, buf unsafe.Pointer, size int) error {
	_, _, errno := syscall.Syscall6(sysProcInfo, exeInfoCall, uintptr(pid), uintptr(flavor), uintptr(arg), uintptr(buf), uintptr(size))
	if errno == 0 {
		return nil
	}
	if errno == syscall.ESRCH {
		return ErrNoProcess
	}
	if errno == syscall.EPERM {
		return ErrNotPermitted
	}
	return errno
}
