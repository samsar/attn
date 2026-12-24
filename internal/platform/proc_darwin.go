package platform

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// ProcStart returns when pid started, to the microsecond. A pid plus its
// start time names one process for good, since pids are reused and start
// times aren't. It calls sysctl directly, without a subprocess (about 50µs).
func ProcStart(pid int) (time.Time, error) {
	p, err := ProcInfo(pid)
	if err != nil {
		return time.Time{}, err
	}
	return p.Start, nil
}

// ProcInfo returns the kernel's view of pid, via sysctl.
func ProcInfo(pid int) (Proc, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	switch {
	// For a missing pid the kernel returns an empty result, which x/sys
	// reports as EIO.
	case errors.Is(err, unix.EIO), errors.Is(err, unix.ESRCH):
		return Proc{}, fmt.Errorf("pid %d: %w", pid, ErrNoProcess)
	case err != nil:
		return Proc{}, fmt.Errorf("read process %d: %w", pid, err)
	}
	p := procOf(kp)
	p.TTY = ttyName(kp.Eproc.Tdev)
	return p, nil
}

// Processes lists every process in one sysctl (kern.proc.all), about
// 0.3 ms for 900 processes. TTY is left empty, since it would take a stat
// each.
func Processes() ([]Proc, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	out := make([]Proc, 0, len(kps))
	for i := range kps {
		out = append(out, procOf(&kps[i]))
	}
	return out, nil
}

func procOf(kp *unix.KinfoProc) Proc {
	st := kp.Proc.P_starttime
	p := Proc{
		PID:   int(kp.Proc.P_pid),
		PPID:  int(kp.Eproc.Ppid),
		UID:   int(kp.Eproc.Ucred.Uid),
		PGID:  int(kp.Eproc.Pgid),
		Comm:  unix.ByteSliceToString(kp.Proc.P_comm[:]),
		Start: time.Unix(st.Sec, int64(st.Usec)*1000),
		Dead:  kp.Proc.P_stat == zombie,
	}
	if kp.Eproc.Tdev != noDevice {
		p.TPGID = int(kp.Eproc.Tpgid)
	}
	return p
}

// zombie is the kernel's SZOMB, the state of a process that has ended and waits
// to be collected.
const zombie = 5

// noDevice is the kernel's NODEV, the terminal of a process without one.
const noDevice = -1

// ttyName returns /dev/ttysNNN for a pseudo-terminal device, as used by
// terminal apps, tmux and ssh. The name is checked against the device, so
// other terminals (a serial line, the console) are left unnamed rather
// than misnamed.
func ttyName(dev int32) string {
	if dev == noDevice {
		return ""
	}
	// A dev_t keeps the minor number in its low 24 bits.
	name := fmt.Sprintf("/dev/ttys%03d", dev&0xffffff)
	var st unix.Stat_t
	if err := unix.Stat(name, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR || st.Rdev != dev {
		return ""
	}
	return name
}
