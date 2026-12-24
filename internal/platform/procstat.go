package platform

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Parsing of Linux's /proc (proc(5)), kept apart from reading it so every
// platform's tests cover it with captured files (testdata/proc).

// errNotProcFile means bytes aren't the /proc file they were read as.
var errNotProcFile = errors.New("not as Linux writes it")

// userHZ is the clock /proc counts process times in: USER_HZ, 100 on
// every architecture attn builds for (amd64, arm64), whatever the
// kernel's own tick.
const userHZ = 100

// procStat is what attn reads of /proc/<pid>/stat.
type procStat struct {
	PID, PPID, PGID int
	// TPGID is the foreground process group of the controlling terminal,
	// -1 without one.
	TPGID int
	// TTY is the controlling terminal's device number, 0 for none.
	TTY int
	// Comm is the executable's name, cut to 15 bytes.
	Comm string
	// CPU is user plus system time, including waited-for children, in
	// ticks (userHZ).
	CPU uint64
	// Start is in ticks after boot.
	Start uint64
	// Dead is Proc's.
	Dead bool
}

// Fields of /proc/<pid>/stat as proc(5) numbers them: pid is 1, the name 2.
const (
	fieldState   = 3
	fieldPPID    = 4
	fieldPGID    = 5
	fieldTTY     = 7
	fieldTPGID   = 8
	fieldUTime   = 14
	fieldSTime   = 15
	fieldCUTime  = 16
	fieldCSTime  = 17
	fieldThreads = 20
	fieldStart   = 22
)

// parseProcStat parses /proc/<pid>/stat: the pid, the name in
// parentheses, then space-separated fields. The name may contain spaces
// and parentheses, so the last ")" ends it.
func parseProcStat(b []byte) (procStat, error) {
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return procStat{}, fmt.Errorf("a process's stat: %w", errNotProcFile)
	}
	rest := strings.Fields(string(b[end+1:]))
	if len(rest) < fieldStart-fieldState+1 {
		return procStat{}, fmt.Errorf("a process's stat: %w", errNotProcFile)
	}
	field := func(n int) string { return rest[n-fieldState] }
	var (
		s    = procStat{Comm: string(b[open+1 : end])}
		errs []error
	)
	s.PID, errs = atoi(string(bytes.TrimSpace(b[:open])), errs)
	s.PPID, errs = atoi(field(fieldPPID), errs)
	s.PGID, errs = atoi(field(fieldPGID), errs)
	s.TTY, errs = atoi(field(fieldTTY), errs)
	s.TPGID, errs = atoi(field(fieldTPGID), errs)
	for _, n := range []int{fieldUTime, fieldSTime, fieldCUTime, fieldCSTime} {
		var ticks uint64
		ticks, errs = atou(field(n), errs)
		s.CPU += ticks
	}
	s.Start, errs = atou(field(fieldStart), errs)
	// A live process reads as a zombie too once its first thread has ended, but
	// with its other threads counted.
	threads, errs := atoi(field(fieldThreads), errs)
	s.Dead = field(fieldState) == "Z" && threads <= 1
	if err := errors.Join(errs...); err != nil {
		return procStat{}, fmt.Errorf("a process's stat: %w: %w", errNotProcFile, err)
	}
	return s, nil
}

// atoi parses s, appending any error to errs.
func atoi(s string, errs []error) (int, []error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		errs = append(errs, err)
	}
	return n, errs
}

// atou parses s as a uint64, appending any error to errs.
func atou(s string, errs []error) (uint64, []error) {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		errs = append(errs, err)
	}
	return n, errs
}

// proc converts s to a Proc for user uid and the given boot time. As on
// macOS, the foreground group is set only for a process with a terminal.
func (s procStat) proc(uid int, boot time.Time) Proc {
	p := Proc{
		PID:   s.PID,
		PPID:  s.PPID,
		UID:   uid,
		PGID:  s.PGID,
		Comm:  s.Comm,
		Start: boot.Add(ticksToDuration(s.Start, userHZ)),
		Dead:  s.Dead,
	}
	if s.TTY != 0 && s.TPGID > 0 {
		p.TPGID = s.TPGID
	}
	return p
}

// listed reads each /proc entry in names with read. Non-pid entries are
// skipped, and so are processes that end before being read or that the
// kernel hides from this user (hidepid), as macOS's listing omits ended
// ones. Entries are read separately, so one failing otherwise (an I/O
// error, an unparseable stat) is skipped rather than failing the list. If
// every entry fails, the first error is returned, since this process is
// always listed.
func listed(names []string, read func(pid int) (procStat, int, error), boot time.Time) ([]Proc, error) {
	out := make([]Proc, 0, len(names))
	var failed error
	for _, name := range names {
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 {
			continue
		}
		s, uid, err := read(pid)
		switch {
		case errors.Is(err, ErrNoProcess), errors.Is(err, ErrNotPermitted):
			continue
		case err != nil:
			failed = cmp.Or(failed, err)
			continue
		}
		out = append(out, s.proc(uid, boot))
	}
	if len(out) == 0 && failed != nil {
		return nil, failed
	}
	return out, nil
}

// bootFrom returns the boot time from a time-since-boot read between two
// wall clock reads: their midpoint less sinceBoot, rounded to the
// hundredth, the resolution of /proc's start times (userHZ).
func bootFrom(before, after time.Time, sinceBoot time.Duration) time.Time {
	return before.Add(after.Sub(before) / 2).Add(-sinceBoot).Round(time.Second / userHZ)
}

// parseResident returns VmRSS from /proc/<pid>/status in bytes. Processes
// with no memory of their own (zombies, kernel threads) have no such line
// and use none.
func parseResident(b []byte) (uint64, error) {
	lines := bufio.NewScanner(bytes.NewReader(b))
	for lines.Scan() {
		rest, ok := strings.CutPrefix(lines.Text(), "VmRSS:")
		if !ok {
			continue
		}
		kb, ok := strings.CutSuffix(strings.TrimSpace(rest), " kB")
		n, err := strconv.ParseUint(kb, 10, 64)
		if !ok || err != nil {
			return 0, fmt.Errorf("the resident set %q: %w", strings.TrimSpace(rest), errNotProcFile)
		}
		return n << 10, nil
	}
	if err := lines.Err(); err != nil {
		return 0, fmt.Errorf("the resident set: %w", err)
	}
	return 0, nil
}

// ptsName returns /dev/pts/N for a pseudo-terminal device number as /proc
// writes it (the kernel's new_encode_dev), as ps does: majors 136 to 143,
// 256 indexes each, from before minors grew past 255. Other devices
// (virtual consoles, serial lines) are unnamed.
func ptsName(dev int) string {
	major, minor := devNumbers(dev)
	if major < 136 || major > 143 {
		return ""
	}
	return "/dev/pts/" + strconv.FormatUint(uint64(minor+(major-136)<<8), 10)
}

// devNumbers decodes dev as the kernel encodes device numbers for /proc
// and stat(2): the minor's low byte, the major's 12 bits, then the minor's
// other 12.
func devNumbers(dev int) (major, minor uint32) {
	d := uint32(dev) //nolint:gosec // G115: the kernel writes a device's number as a 32-bit int, whose bits are the encoding
	return d >> 8 & 0xfff, d&0xff | d>>12&0xfff00
}

// ticksToDuration converts ticks at freq per second without overflowing
// on a process's lifetime of them.
func ticksToDuration(ticks, freq uint64) time.Duration {
	secs := ticks / freq
	frac := ticks % freq * uint64(time.Second) / freq
	return time.Duration(secs)*time.Second + time.Duration(frac) //nolint:gosec // G115: seconds of CPU a process can use fit an int64 many times over
}
