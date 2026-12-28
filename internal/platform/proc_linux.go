package platform

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// ProcStart returns when pid started: its start in clock ticks after boot,
// added to bootTime, to the hundredth of a second. A pid plus its start
// time names one process for good, since pids are reused and start times
// aren't.
func ProcStart(pid int) (time.Time, error) {
	boot, err := bootTime()
	if err != nil {
		return time.Time{}, err
	}
	s, uid, err := readProcStat(pid)
	if err != nil {
		return time.Time{}, err
	}
	return s.proc(uid, boot).Start, nil
}

// ProcInfo returns the kernel's view of pid, from /proc.
func ProcInfo(pid int) (Proc, error) {
	p, tty, err := procBasic(pid)
	if err != nil {
		return Proc{}, err
	}
	p.TTY = ttyName(tty)
	return p, nil
}

// ProcBasic returns the kernel's view of pid without resolving TTY (avoiding
// /dev stat calls when callers discard TTY).
func ProcBasic(pid int) (Proc, error) {
	p, _, err := procBasic(pid)
	return p, err
}

func procBasic(pid int) (Proc, int, error) {
	boot, err := bootTime()
	if err != nil {
		return Proc{}, 0, err
	}
	s, uid, err := readProcStat(pid)
	if err != nil {
		return Proc{}, 0, err
	}
	return s.proc(uid, boot), s.TTY, nil
}

// pageSize is the kernel page size in bytes, used to convert /proc/<pid>/stat's
// resident set (field 24, in pages) to bytes.
var pageSize = uint64(os.Getpagesize())

// processes lists every process in /proc, read as ProcInfo does but for TTY.
func processes() ([]Proc, error) {
	boot, err := bootTime()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	buf := make([]byte, 1024)
	read := func(pid int) (procStat, int, error) {
		var s procStat
		var uid int
		var rerr error
		s, uid, _, buf, rerr = readProcStatBuf(pid, buf)
		return s, uid, rerr
	}
	return listed(names, read, boot)
}

// ProcUsage returns what pid has used: utime, stime, cutime, cstime and the
// resident set from /proc/<pid>/stat (counted as macOS's rusage counts). A
// gone process is ErrNoProcess.
func ProcUsage(pid int) (Usage, error) {
	var scratch [1024]byte
	s, _, rss, _, err := readProcStatBuf(pid, scratch[:])
	if err != nil {
		return Usage{}, err
	}
	return Usage{CPU: ticksToDuration(s.CPU, userHZ), Memory: rss * pageSize}, nil
}

// readProcStat reads /proc/<pid>/stat and whose that folder is: the user's the
// process runs as (its effective user). The files in it are root's for one that
// keeps itself private, as ssh-agent does, and for one whose first thread has
// ended.
func readProcStat(pid int) (procStat, int, error) {
	var scratch [1024]byte
	s, uid, _, _, err := readProcStatBuf(pid, scratch[:])
	return s, uid, err
}

// readProcStatBuf reads /proc/<pid>/stat into buf (reusing it across calls and
// growing it only if a stat line exceeds cap(buf)).
func readProcStatBuf(pid int, buf []byte) (procStat, int, uint64, []byte, error) {
	f, err := os.Open(procPath(pid, "stat"))
	if err != nil {
		return procStat{}, 0, 0, buf, procErr(pid, err)
	}
	defer f.Close()
	info, err := os.Stat(procPath(pid, "")) // of the process f is of, else the read fails
	if err != nil {
		return procStat{}, 0, 0, buf, procErr(pid, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return procStat{}, 0, 0, buf, fmt.Errorf("read process %d: no owner", pid)
	}
	if cap(buf) < 512 {
		buf = make([]byte, 1024)
	}
	buf = buf[:cap(buf)]
	total := 0
	for {
		n, rerr := f.Read(buf[total:])
		total += n
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return procStat{}, 0, 0, buf, procErr(pid, rerr)
		}
		if total == len(buf) {
			grown := make([]byte, len(buf)*2)
			copy(grown, buf)
			buf = grown
		}
	}
	s, rss, err := parseProcStatWithRSS(buf[:total])
	if err != nil {
		return procStat{}, 0, 0, buf, fmt.Errorf("read process %d: %w", pid, err)
	}
	return s, int(st.Uid), rss, buf, nil
}

// measureBoot reads the clocks up to bootReads times, stopping once two
// wall clock reads around one boot-time read are within tightRead.
const (
	bootReads = 16
	tightRead = 2 * time.Microsecond
)

// bootTime is the wall-clock boot time (measureBoot), measured once per
// process so its starts are consistent. Rounding usually makes it agree
// across processes too, but near a rounding edge a VM's time sync stepping
// the wall clock can push two processes a hundredth apart, so starts are
// compared within StartSlack. /proc/stat's btime would agree everywhere,
// but it is truncated to the second, putting starts up to a second early,
// and attn compares starts with daemon timestamps (to tell one run of a
// resume from the next). KeepBootTime lets a restarted node keep its
// predecessor's.
func bootTime() (time.Time, error) {
	boot.once.Do(func() { boot.at, boot.err = measureBoot() })
	return boot.at, boot.err
}

// boot is the boot time this process counts starts from, set once by
// bootTime or KeepBootTime.
var boot struct {
	once sync.Once
	at   time.Time
	err  error
}

// KeepBootTime makes this process use the boot time kept at path by an
// earlier process this boot, if within StartSlack of its own measurement,
// and otherwise keeps its own there. Processes sharing the file then agree
// on every start, where independent measurements could differ by a
// hundredth (a VM's time sync steps the wall clock by a millisecond or so
// every half minute, across the rounding edge). It fails once a start has
// been read, since the boot time is fixed then; if the file can't be read
// or written, the measured time is used and the error says why.
func KeepBootTime(path string) error {
	first := false
	var keepErr error
	boot.once.Do(func() {
		first = true
		boot.at, boot.err = measureBoot()
		if boot.err == nil {
			boot.at, keepErr = keptBoot(path, boot.at)
		}
	})
	switch {
	case !first:
		return errors.New("keep the boot time: a start was read before it")
	case boot.err != nil:
		return boot.err
	}
	return keepErr
}

// ClockMoved returns how far the wall clock has moved since this process
// measured its boot time, by hand or as a VM resumes; CLOCK_BOOTTIME
// counts neither. A process started since then reads as starting that far
// off. Under a hundredth of a second, within rounding, it reads as zero.
func ClockMoved() (time.Duration, error) {
	boot, err := bootTime()
	if err != nil {
		return 0, err
	}
	now, err := measureBoot()
	if err != nil {
		return 0, err
	}
	return now.Sub(boot), nil
}

// measureBoot returns the wall-clock boot time: now less CLOCK_BOOTTIME
// (which counts sleep, as /proc's start times do), rounded to the
// hundredth (bootFrom), from the tightest of several clock reads.
func measureBoot() (time.Time, error) {
	var (
		best          time.Duration = -1
		before, after time.Time
		since         time.Duration
	)
	for range bootReads {
		b, a, s, err := readClocks()
		if err != nil {
			return time.Time{}, err
		}
		// A wall clock going backwards means it was set between the reads.
		if spread := a.Sub(b); spread >= 0 && (best < 0 || spread < best) {
			best, before, after, since = spread, b, a, s
		}
		if best >= 0 && best <= tightRead {
			break
		}
	}
	if best < 0 {
		return time.Time{}, errors.New("read the boot time: the wall clock went back at every read")
	}
	return bootFrom(before, after, since), nil
}

// readClocks reads the wall clock, the time since boot, then the wall
// clock again, straight from the kernel: time.Now is fake inside a
// testing/synctest bubble, where the first boot-time read lasts the
// process.
func readClocks() (before, after time.Time, since time.Duration, err error) {
	var b, s, a unix.Timespec
	if err = unix.ClockGettime(unix.CLOCK_REALTIME, &b); err != nil {
		return time.Time{}, time.Time{}, 0, fmt.Errorf("read the wall clock: %w", err)
	}
	if err = unix.ClockGettime(unix.CLOCK_BOOTTIME, &s); err != nil {
		return time.Time{}, time.Time{}, 0, fmt.Errorf("read the time since boot: %w", err)
	}
	if err = unix.ClockGettime(unix.CLOCK_REALTIME, &a); err != nil {
		return time.Time{}, time.Time{}, 0, fmt.Errorf("read the wall clock: %w", err)
	}
	return time.Unix(b.Unix()), time.Unix(a.Unix()), time.Duration(s.Nano()), nil
}

func procPath(pid int, name string) string {
	return "/proc/" + strconv.Itoa(pid) + "/" + name
}

// ttyName names the pseudo-terminal dev (ptsName), checked against the
// device as on macOS, so a number with no device under /dev/pts (another
// container's terminal) is left unnamed rather than misnamed.
func ttyName(dev int) string {
	name := ptsName(dev)
	if name == "" {
		return ""
	}
	var st unix.Stat_t
	if err := unix.Stat(name, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR {
		return ""
	}
	if major, minor := devNumbers(dev); unix.Major(st.Rdev) != major || unix.Minor(st.Rdev) != minor {
		return ""
	}
	return name
}
