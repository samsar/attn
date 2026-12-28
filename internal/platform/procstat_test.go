package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// procFixture reads a testdata/proc file, captured from a Debian 13
// container, except kernel threads', which a container can't see, written
// by hand in the same shape.
func procFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "proc", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// stat parses names containing spaces and parentheses, and the following
// fields, for a busy process with waited-for children, a foreground group
// leader on a pseudo-terminal, a zombie, and kernel threads.
func TestParseProcStat(t *testing.T) {
	tests := []struct {
		file string
		want procStat
	}{
		{"1/stat", procStat{PID: 1, PPID: 0, PGID: 1, TPGID: -1, Comm: "bash", CPU: 40 + 19, Start: 41762206}},
		{"8/stat", procStat{PID: 8, PPID: 1, PGID: 1, TPGID: -1, Comm: "a b) (c", Start: 41760735}},
		{"11/stat", procStat{PID: 11, PPID: 9, PGID: 1, TPGID: -1, Comm: "sleep", Start: 41760735, Dead: true}},
		{"37/stat", procStat{PID: 37, PPID: 36, PGID: 36, TPGID: 36, TTY: 136 << 8, Comm: "cat", Start: 41760767}},
		{"2/stat", procStat{PID: 2, PPID: 0, PGID: 0, TPGID: -1, Comm: "kthreadd", CPU: 3, Start: 1}},
		{"47/stat", procStat{PID: 47, PPID: 2, PGID: 0, TPGID: -1, Comm: "kworker/3:1-events", CPU: 52, Start: 150}},
	}
	for _, tt := range tests {
		got, err := parseProcStat(procFixture(t, tt.file))
		if err != nil || got != tt.want {
			t.Errorf("%s: %+v, %v; want %+v", tt.file, got, err, tt.want)
		}
	}
}

// Only a process none of whose threads runs is dead: one whose first thread
// has ended reads as a zombie too.
func TestParseProcStatDead(t *testing.T) {
	for _, tt := range []struct {
		state, threads string
		want           bool
	}{{"Z", "1", true}, {"Z", "4", false}, {"S", "1", false}, {"R", "4", false}, {"T", "1", false}} {
		stat := "8 (node) " + tt.state + " 1 1 1 0 -1 4227084 123 0 0 0 7 3 0 0 20 0 " + tt.threads + " 0 41760735 0 0"
		if s, err := parseProcStat([]byte(stat)); err != nil || s.Dead != tt.want {
			t.Errorf("state %s with %s threads: dead %v, %v; want %v", tt.state, tt.threads, s.Dead, err, tt.want)
		}
	}
}

func TestParseProcStatRefuses(t *testing.T) {
	const fields = "S 1 1 1 0 -1 4194560 123 0 0 0 7 3 0 0 20 0 1 0 41760735 2367488 286"
	for name, stat := range map[string]string{
		"empty":                  "",
		"no name":                "8 " + fields,
		"no closing parenthesis": "8 (sleep " + fields,
		"cut short":              "8 (sleep) S 1 1 1 0 -1 4194560 123 0 0 0 7 3 0 0 20 0 1 0",
		"no pid":                 "(sleep) " + fields,
		"a word for a number":    "8 (sleep) S one 1 1 0 -1 4194560 123 0 0 0 7 3 0 0 20 0 1 0 41760735",
		"a negative time":        "8 (sleep) S 1 1 1 0 -1 4194560 123 0 0 0 -7 3 0 0 20 0 1 0 41760735",
	} {
		if s, err := parseProcStat([]byte(stat + "\n")); !errors.Is(err, errNotProcFile) {
			t.Errorf("%s: %+v, %v; want errNotProcFile", name, s, err)
		}
	}
}

// A start is boot plus ticks at 100 a second; the foreground group is set
// only for a process with a terminal, as on macOS.
func TestProc(t *testing.T) {
	boot := time.Unix(1792035008, 0)
	s, err := parseProcStat(procFixture(t, "37/stat"))
	if err != nil {
		t.Fatal(err)
	}
	want := Proc{PID: 37, PPID: 36, UID: 1000, PGID: 36, TPGID: 36, Comm: "cat", Start: time.Unix(1792452615, 670_000_000)}
	if got := s.proc(1000, boot); got != want {
		t.Errorf("on a terminal: %+v, want %+v", got, want)
	}
	s.TTY = 0
	if got := s.proc(1000, boot); got.TPGID != 0 {
		t.Errorf("without a terminal: foreground group %d, want none", got.TPGID)
	}
}

// Non-pid entries are skipped, and so are processes that ended during the
// read, are hidden from this user, or fail otherwise, unless every read
// failed.
func TestListed(t *testing.T) {
	boot := time.Unix(1792035008, 0)
	stat := func(pid int) procStat {
		return procStat{PID: pid, PPID: 1, PGID: pid, TPGID: -1, Comm: "sleep", Start: uint64(pid) * 100}
	}
	read := func(pid int) (procStat, int, error) {
		switch pid {
		case 20:
			return procStat{}, 0, fmt.Errorf("pid 20: %w", ErrNoProcess)
		case 30:
			return procStat{}, 0, fmt.Errorf("pid 30: %w", ErrNotPermitted)
		}
		return stat(pid), 1000, nil
	}
	got, err := listed([]string{"10", "self", "20", "30", "acpi", "40", "0", "thread-self"}, read, boot)
	if err != nil {
		t.Fatal(err)
	}
	want := []Proc{stat(10).proc(1000, boot), stat(40).proc(1000, boot)}
	if !slices.Equal(got, want) {
		t.Errorf("listed %+v, want %+v", got, want)
	}

	failed := errors.New("read process 40: an I/O error")
	read = func(pid int) (procStat, int, error) {
		if pid >= 40 {
			return procStat{}, 0, failed
		}
		return stat(pid), 1000, nil
	}
	if got, err := listed([]string{"10", "40"}, read, boot); err != nil || !slices.Equal(got, want[:1]) {
		t.Errorf("a read that failed: %+v, %v; want the others", got, err)
	}
	if got, err := listed([]string{"40", "41"}, read, boot); !errors.Is(err, failed) {
		t.Errorf("every read failed: %+v, %v; want the first one's error", got, err)
	}
}

// The boot time is the wall clock halfway between its two reads, less the
// time since boot, to the hundredth of a second.
func TestBootFrom(t *testing.T) {
	at := time.Unix
	tests := []struct {
		name          string
		before, after time.Time
		since         time.Duration
		want          time.Time
	}{
		{"on a hundredth", at(1792451330, 250_000_000), at(1792451330, 250_000_000), 416321*time.Second + 410*time.Millisecond, at(1792035008, 840_000_000)},
		{"the reads apart", at(1792451330, 250_000_000), at(1792451330, 250_002_000), 416321*time.Second + 410*time.Millisecond, at(1792035008, 840_000_000)},
		{"rounded down", at(1792451330, 254_999_000), at(1792451330, 254_999_000), 416321*time.Second + 410*time.Millisecond, at(1792035008, 840_000_000)},
		{"rounded up", at(1792451330, 255_001_000), at(1792451330, 255_001_000), 416321*time.Second + 410*time.Millisecond, at(1792035008, 850_000_000)},
		{"across a second", at(1792451331, 1_000_000), at(1792451331, 1_000_000), 416321*time.Second + 410*time.Millisecond, at(1792035009, 590_000_000)},
	}
	for _, tt := range tests {
		if got := bootFrom(tt.before, tt.after, tt.since); !got.Equal(tt.want) {
			t.Errorf("%s: %s, want %s", tt.name, got.Format(time.RFC3339Nano), tt.want.Format(time.RFC3339Nano))
		}
	}
}

// The resident set in bytes; none for a zombie or kernel thread, which
// have no memory of their own.
func TestParseResident(t *testing.T) {
	for file, want := range map[string]uint64{"8/status": 1296 << 10, "11/status": 0, "2/status": 0} {
		if got, err := parseResident(procFixture(t, file)); err != nil || got != want {
			t.Errorf("%s: %d, %v; want %d", file, got, err, want)
		}
	}
	for name, status := range map[string]string{
		"in pages":   "VmRSS:\t    1296 pages\n",
		"no number":  "VmRSS:\t    kB\n",
		"a negative": "VmRSS:\t   -1296 kB\n",
		"run on":     "VmRSS:\t1296kB\n",
		"a fraction": "VmRSS:\t1296.5 kB\n",
	} {
		if got, err := parseResident([]byte("Name:\tsleep\n" + status)); !errors.Is(err, errNotProcFile) {
			t.Errorf("%s: %d, %v; want errNotProcFile", name, got, err)
		}
	}
}

// A pseudo-terminal is named /dev/pts/N as ps does; other terminals are
// unnamed.
func TestPtsName(t *testing.T) {
	// dev encodes major and minor as the kernel does.
	dev := func(major, minor int) int { return minor&0xff | major<<8 | minor&^0xff<<12 }
	tests := []struct {
		name string
		dev  int
		want string
	}{
		{"the first", dev(136, 0), "/dev/pts/0"},
		{"one more", dev(136, 5), "/dev/pts/5"},
		{"past a byte's minors", dev(136, 300), "/dev/pts/300"},
		{"an old second major", dev(137, 2), "/dev/pts/258"},
		{"the last old major", dev(143, 255), "/dev/pts/2047"},
		{"none", 0, ""},
		{"a virtual console", dev(4, 1), ""},
		{"a serial line", dev(4, 64), ""},
		{"the console", dev(5, 1), ""},
		{"past the pseudo-terminals", dev(144, 0), ""},
	}
	for _, tt := range tests {
		if got := ptsName(tt.dev); got != tt.want {
			t.Errorf("%s (%d): %q, want %q", tt.name, tt.dev, got, tt.want)
		}
	}
}

func TestTicksToDuration(t *testing.T) {
	const appleSilicon, intel = 24_000_000, 1_000_000_000
	tests := []struct {
		ticks, freq uint64
		want        time.Duration
	}{
		{appleSilicon, appleSilicon, time.Second},
		{3, appleSilicon, 125 * time.Nanosecond},
		{59_954_032, appleSilicon, 2_498_084_666 * time.Nanosecond},
		{2_500_000_000_000, appleSilicon, 104_166_666_666_666 * time.Nanosecond}, // days of a busy session's children
		{1_500, intel, 1_500 * time.Nanosecond},
		{41_762_206, userHZ, 417_622_060 * time.Millisecond}, // a start, nearly five days after boot
		{59, userHZ, 590 * time.Millisecond},
	}
	for _, tt := range tests {
		if got := ticksToDuration(tt.ticks, tt.freq); got != tt.want {
			t.Errorf("ticksToDuration(%d, %d) = %s, want %s", tt.ticks, tt.freq, got, tt.want)
		}
	}
}

func BenchmarkParseProcStat(b *testing.B) {
	data, err := os.ReadFile(filepath.Join("testdata", "proc", "1", "stat"))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, _, err := parseProcStatWithRSS(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProcUsageSelf(b *testing.B) {
	pid := os.Getpid()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := ProcUsage(pid); err != nil {
			b.Fatal(err)
		}
	}
}
