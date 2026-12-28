package platform

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math"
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
	fieldRSS     = 24
)

// parseProcStat parses /proc/<pid>/stat: the pid, the name in
// parentheses, then space-separated fields. The name may contain spaces
// and parentheses, so the last ")" ends it.
func parseProcStat(b []byte) (procStat, error) {
	s, _, err := parseProcStatWithRSS(b)
	return s, err
}

// parseProcStatWithRSS parses /proc/<pid>/stat and also returns its resident
// set size in pages (field 24), scanning fields directly from b without
// allocating a []string.
func parseProcStatWithRSS(b []byte) (procStat, uint64, error) {
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return procStat{}, 0, fmt.Errorf("a process's stat: %w", errNotProcFile)
	}
	var (
		s    = procStat{Comm: string(b[open+1 : end])}
		rss  uint64
		errs []error
	)
	s.PID, errs = atoiBytes(bytes.TrimSpace(b[:open]), errs)

	// Scan space-separated fields starting at fieldState (field 3).
	rest := b[end+1:]
	fieldNum := fieldState - 1
	var stateByte byte
	var threads int
	i := 0
	for i < len(rest) && fieldNum < fieldRSS {
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t' || rest[i] == '\n' || rest[i] == '\r') {
			i++
		}
		if i >= len(rest) {
			break
		}
		start := i
		for i < len(rest) && rest[i] != ' ' && rest[i] != '\t' && rest[i] != '\n' && rest[i] != '\r' {
			i++
		}
		fieldNum++
		tok := rest[start:i]
		switch fieldNum {
		case fieldState:
			if len(tok) == 1 {
				stateByte = tok[0]
			}
		case fieldPPID:
			s.PPID, errs = atoiBytes(tok, errs)
		case fieldPGID:
			s.PGID, errs = atoiBytes(tok, errs)
		case fieldTTY:
			s.TTY, errs = atoiBytes(tok, errs)
		case fieldTPGID:
			s.TPGID, errs = atoiBytes(tok, errs)
		case fieldUTime, fieldSTime, fieldCUTime, fieldCSTime:
			var ticks uint64
			ticks, errs = atouBytes(tok, errs)
			s.CPU += ticks
		case fieldThreads:
			threads, errs = atoiBytes(tok, errs)
		case fieldStart:
			s.Start, errs = atouBytes(tok, errs)
		case fieldRSS:
			if n, err := parseIntBytes(tok); err == nil && n > 0 {
				rss = uint64(n)
			}
		}
	}
	if fieldNum < fieldStart {
		return procStat{}, 0, fmt.Errorf("a process's stat: %w", errNotProcFile)
	}
	// A live process reads as a zombie too once its first thread has ended, but
	// with its other threads counted.
	s.Dead = stateByte == 'Z' && threads <= 1
	if err := errors.Join(errs...); err != nil {
		return procStat{}, 0, fmt.Errorf("a process's stat: %w: %w", errNotProcFile, err)
	}
	return s, rss, nil
}

// atoiBytes parses an ASCII decimal int without allocating a string copy.
func atoiBytes(b []byte, errs []error) (int, []error) {
	n, err := parseIntBytes(b)
	if err != nil {
		errs = append(errs, err)
	}
	return n, errs
}

func parseIntBytes(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, strconv.ErrSyntax
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
		if i == len(b) {
			return 0, strconv.ErrSyntax
		}
	}
	var v uint64
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, strconv.ErrSyntax
		}
		v = v*10 + uint64(c-'0')
	}
	if neg {
		return -int(v), nil
	}
	return int(v), nil
}

// atouBytes parses an ASCII decimal uint64 without allocating a string copy.
func atouBytes(b []byte, errs []error) (uint64, []error) {
	if len(b) == 0 {
		return 0, append(errs, strconv.ErrSyntax)
	}
	var v uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, append(errs, strconv.ErrSyntax)
		}
		v = v*10 + uint64(c-'0')
	}
	return v, errs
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
	if dev < 0 || int64(dev) > math.MaxUint32 {
		return 0, 0
	}
	d := uint32(dev)
	return d >> 8 & 0xfff, d&0xff | d>>12&0xfff00
}

// ticksToDuration converts ticks at freq per second without overflowing
// on a process's lifetime of them.
func ticksToDuration(ticks, freq uint64) time.Duration {
	secs := ticks / freq
	frac := ticks % freq * uint64(time.Second) / freq
	return time.Duration(secs)*time.Second + time.Duration(frac) //nolint:gosec // G115: seconds of CPU a process can use fit an int64 many times over
}
