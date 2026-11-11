package platform

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The proc_info call behind libproc's proc_pid_rusage (<sys/proc_info.h>,
// <sys/resource.h>). Without cgo, attn makes the system call itself.
const (
	sysProcInfo          = 336 // SYS_proc_info
	procInfoCallPIDUsage = 9   // PROC_INFO_CALL_PIDRUSAGE
	rusageInfoV2         = 2   // RUSAGE_INFO_V2
)

// rusageInfoV2Buf is struct rusage_info_v2. Its times are in Mach
// absolute time units, which on Apple silicon aren't nanoseconds.
type rusageInfoV2Buf struct {
	UUID              [16]byte
	UserTime          uint64
	SystemTime        uint64
	PkgIdleWkups      uint64
	InterruptWkups    uint64
	Pageins           uint64
	WiredSize         uint64
	ResidentSize      uint64
	PhysFootprint     uint64
	ProcStartAbstime  uint64
	ProcExitAbstime   uint64
	ChildUserTime     uint64
	ChildSystemTime   uint64
	ChildPkgIdleWkups uint64
	ChildInterruptWk  uint64
	ChildPageins      uint64
	ChildElapsed      uint64
	DiskioBytesRead   uint64
	DiskioBytesWrite  uint64
}

// ticksPerSecond is the Mach clock frequency rusage times count in: 24 MHz
// on Apple silicon, 1 GHz on Intel.
var ticksPerSecond = sync.OnceValues(func() (uint64, error) {
	f, err := unix.SysctlUint64("hw.tbfrequency")
	switch {
	case err != nil:
		return 0, fmt.Errorf("read the Mach clock's frequency: %w", err)
	case f == 0:
		return 0, errors.New("read the Mach clock's frequency: zero")
	}
	return f, nil
})

// ProcUsage returns what pid has used (proc_pid_rusage), in about 20 µs.
// Another user's process is EPERM; a gone one is ErrNoProcess.
func ProcUsage(pid int) (Usage, error) {
	freq, err := ticksPerSecond()
	if err != nil {
		return Usage{}, err
	}
	var ru rusageInfoV2Buf
	_, _, errno := syscall.Syscall6(sysProcInfo, procInfoCallPIDUsage, uintptr(pid), rusageInfoV2, 0,
		uintptr(unsafe.Pointer(&ru)), 0) //nolint:gosec // G103: the kernel fills the struct <sys/resource.h> defines, as libproc's wrapper has it do

	switch {
	case errno == syscall.ESRCH:
		return Usage{}, fmt.Errorf("pid %d: %w", pid, ErrNoProcess)
	case errno != 0:
		return Usage{}, fmt.Errorf("read the usage of process %d: %w", pid, errno)
	}
	ticks := ru.UserTime + ru.SystemTime + ru.ChildUserTime + ru.ChildSystemTime
	return Usage{CPU: ticksToDuration(ticks, freq), Memory: ru.PhysFootprint}, nil
}
