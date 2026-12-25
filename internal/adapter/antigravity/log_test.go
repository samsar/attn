package antigravity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// grow adds text to the file at path, written at t.
func grow(t *testing.T, path, text string, at time.Time) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func showsLine(at time.Time, id string) string {
	return logLine(at, "conversation_manager.go:2297", "Streaming conversation "+id)
}

func TestReadingALog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli-20261224_1.log")
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.Local)
	add := func(text string) {
		t.Helper()
		now = now.Add(time.Second)
		grow(t, path, text, now)
	}
	shows := func(id string) string { return showsLine(now.Add(time.Second), id) }
	var r logRead
	once := func() func() bool {
		reads := 0
		return func() bool { reads++; return reads == 1 }
	}
	want := func(when, version, id string, whole bool) {
		t.Helper()
		var err error
		if r, err = r.on(path, time.Time{}, once()); err != nil {
			t.Fatal(err)
		}
		if r.version != version || r.shows != id || r.whole != whole {
			t.Errorf("%s: version %q, shows %q, whole: %v; want %q, %q, %v", when, r.version, r.shows, r.whole, version, id, whole)
		}
	}
	add("")
	want("empty", "", "", true)
	add(logText(now, "1.6.4"))
	want("begun", "1.6.4", "", true)
	add("a prompt with the words Streaming conversation " + convB + "\n] Streaming conversation " + convB + "\n")
	want("with the same words elsewhere", "1.6.4", "", true)
	add(shows(convA) + shows(convB)[:80])
	came := now
	want("with a line half written", "1.6.4", convA, true)
	add(shows(convB)[80:] + logLine(now, "x.go:1", "and more"))
	want("with the rest", "1.6.4", convB, true)
	was := r
	add(strings.Repeat(strings.Repeat("x", 1023)+"\n", maxLogRead>>10))
	want("with more than a look reads", "1.6.4", convB, false)
	add(shows(convC) + shows(convA))
	want("at the next", "1.6.4", convA, true)
	if info, err := os.Stat(path); err != nil || r.offset != info.Size() {
		t.Errorf("read up to %d, want the whole log's size, %v", r.offset, err)
	}
	if n := r.named[convA]; !n.first.Equal(now) || !n.last.Equal(now) || !n.left.IsZero() {
		t.Errorf("the one it came back to: %+v, want %v", n, now)
	}
	if n := r.named[convC]; !n.first.Equal(now) || !n.last.Equal(now) || !n.left.Equal(now) {
		t.Errorf("the one it left: %+v, want %v", n, now)
	}
	if n := was.named[convA]; !n.last.Equal(came) || len(was.named) != 2 {
		t.Errorf("a read changed what the one before it said: %+v", was.named)
	}

	add(logLine(now, "server.go:6959", "Language server shutting down"))
	want("at its end", "1.6.4", convA, true)
	if n := r.named[convA]; !r.quits || !n.left.Equal(now.Add(-time.Second)) {
		t.Errorf("ends in order: %v, having left %+v", r.quits, n)
	}
	add(shows(convB))
	want("gone on after all", "1.6.4", convB, true)
	if r.quits || !r.named[convB].left.IsZero() {
		t.Errorf("gone on after all: ended %v, %+v", r.quits, r.named)
	}
	if _, err := r.on(path+".gone", time.Time{}, once()); err == nil {
		t.Error("a log that isn't there says nothing")
	}
}

// Where a log has no line attn knows that names a conversation, one of a redraw names it, or
// says that there is none: only the whole line, as agy writes it, and only for that moment.
func TestWhatARedrawSays(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.Local)
	line := func(text string) string { return logLine(now, "manager.go:1634", text) }
	of := func(id string) string {
		return line("Full redraw completed (RerenderAll) for conversation " + id + " (epoch 0, items 1) in 0s")
	}
	idle := of("")
	for _, tt := range []struct {
		name, log string
		none      bool
		shows     string
		named     int
	}{
		{"none is open", idle, true, "", 0},
		{"none is open, drawn in some time", line("Full redraw completed (RerenderAll) for conversation  (epoch 12, items 340) in 1.5ms"), true, "", 0},
		{"no redraw", "", false, "", 0},
		{"cut before the conversation", line("Full redraw completed (RerenderAll) for conversation "), false, "", 0},
		{"cut after it", line("Full redraw completed (RerenderAll) for conversation  (epoch 0, ite"), false, "", 0},
		{"with no line's end yet", strings.TrimSuffix(idle, "\n"), false, "", 0},
		{"something else where the conversation would be", of("none"), false, "", 0},
		{"part of one", of(convA[:20]), false, "", 0},
		{"more after it", line("Full redraw completed (RerenderAll) for conversation  (epoch 0, items 1) in 0s, of 2"), false, "", 0},
		{"the words within a line of another's", "a prompt: " + idle, false, "", 0},
		{"one that can't be read after it", idle + of("?"), false, "", 0},
		{"a cut one after it", idle + line("Full redraw completed (RerenderAll) for conversation "), false, "", 0},
		{"one opened after it", idle + of(convA), false, convA, 1},
		{"one opened, and then none", idle + of(convA) + idle, true, convA, 1},
		{"one opened after another", of(convA) + of(convB), false, convB, 2},
		{"the line that names one, after it", idle + showsLine(now, convA), true, convA, 1},
		{"the line that names one, and then none", showsLine(now, convA) + idle, false, convA, 1},
		{"the line that names one counts alone", showsLine(now, convA) + of(convB), false, convA, 1},
		{"the line that names one, in a way attn can't read", idle + showsLine(now, "?") + idle, false, "", 0},
	} {
		// At once, and line by line.
		for _, parts := range [][]string{{tt.log}, strings.SplitAfter(tt.log, "\n")} {
			path := filepath.Join(t.TempDir(), "cli-20261224_1.log")
			grow(t, path, logText(now, "1.7.0"), now)
			var r logRead
			for _, part := range parts {
				grow(t, path, part, now)
				var err error
				if r, err = r.on(path, time.Time{}, always); err != nil {
					t.Fatal(err)
				}
			}
			if none := r.none && !r.streams; r.shows != tt.shows || len(r.named) != tt.named || tt.shows == "" && none != tt.none {
				t.Errorf("%s, in %d reads: none open: %v, shows %q of %d; want %v, %q of %d", tt.name, len(parts), none, r.shows, len(r.named), tt.none, tt.shows, tt.named)
			}
			if n := r.named[tt.shows]; tt.shows != "" && !n.left.IsZero() {
				t.Errorf("%s, in %d reads: it has left the one it shows: %+v", tt.name, len(parts), n)
			}
		}
	}
}

func always() bool { return true }

// A log's lines name neither a year nor a time zone. When it was written says
// both, as its last line is from that very moment.
func TestTheTimesInALog(t *testing.T) {
	kathmandu := time.FixedZone("", 5*3600+45*60)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no time zones here:", err)
	}
	day := func(year int, month time.Month, day, hour, minute int, zone *time.Location) time.Time {
		return time.Date(year, month, day, hour, minute, 0, 123456000, zone)
	}
	for _, tt := range []struct {
		name            string
		opened, written time.Time // in agy's zone
		local           *time.Location
		more            string // after the last line
		// lag is how long before it was written the last line is from.
		lag     time.Duration
		unknown bool
	}{
		{"in attn's own zone", day(2026, 12, 24, 9, 0, berlin), day(2026, 12, 24, 17, 0, berlin), berlin, "", 0, false},
		{"in another", day(2026, 12, 24, 9, 0, kathmandu), day(2026, 12, 24, 17, 0, kathmandu), berlin, "", 0, false},
		{"over the new year", day(2026, 12, 31, 23, 0, berlin), day(2027, 1, 1, 0, 30, berlin), berlin, "", 0, false},
		{"over the new year here, not yet there", day(2026, 12, 31, 19, 0, time.UTC), day(2026, 12, 31, 23, 30, time.UTC), kathmandu, "", 0, false},
		{"over the new year there, not yet here", day(2027, 1, 1, 1, 0, kathmandu), day(2027, 1, 1, 2, 0, kathmandu), time.UTC, "", 0, false},
		{"since before the clocks changed", day(2026, 10, 24, 20, 0, berlin), day(2026, 10, 25, 9, 0, berlin), berlin, "", 0, false},
		{"on a leap day", day(2028, 2, 29, 9, 0, berlin), day(2028, 2, 29, 9, 30, berlin), berlin, "", 0, false},
		{"with lines of no time after", day(2026, 12, 24, 9, 0, berlin), day(2026, 12, 24, 17, 0, berlin), berlin, "a trace\n\tof a crash\n", 0, false},
		{"written a moment after", day(2026, 12, 24, 9, 0, berlin), day(2026, 12, 24, 17, 0, berlin), berlin, "", time.Second, false},
		{"written since by another", day(2026, 12, 24, 9, 0, berlin), day(2026, 12, 24, 17, 0, berlin), berlin, "", 7 * time.Minute, true},
		{"the same, soon after", day(2026, 12, 24, 9, 0, berlin), day(2026, 12, 24, 17, 0, berlin), berlin, "", 10 * time.Second, true},
		{"the same, almost as far as two zones are apart", day(2026, 12, 24, 9, 0, berlin), day(2026, 12, 24, 17, 0, berlin), berlin, "", 58 * time.Minute, true},
		{"with no time near its end", day(2026, 12, 24, 9, 0, berlin), day(2026, 12, 24, 17, 0, berlin), berlin, strings.Repeat("words\n", clockWithin), 0, true},
	} {
		path := filepath.Join(t.TempDir(), "cli-20261224_1.log")
		grow(t, path, logText(tt.opened, "1.6.4")+showsLine(tt.opened, convA)+logLine(tt.written.Add(-tt.lag), "x.go:1", "the last")+tt.more, tt.written)
		was := time.Local
		time.Local = tt.local
		r, err := logRead{}.on(path, time.Time{}, always)
		time.Local = was
		if err != nil || r.shows != convA {
			t.Errorf("%s: shows %q, %v", tt.name, r.shows, err)
		}
		if n := r.named[convA]; tt.unknown && !n.first.IsZero() || !tt.unknown && !n.first.Equal(tt.opened) {
			t.Errorf("%s: opened at %v, want %v (not known: %v)", tt.name, n.first, tt.opened, tt.unknown)
		}
	}
}

// Where a log's last line has no time, and that before it is too old to say the zone,
// it is the one the log had, or that of its first line, from when its agy began.
func TestTheZoneOfALogThatEndsInOtherWords(t *testing.T) {
	kathmandu := time.FixedZone("", 5*3600+45*60)
	began := time.Date(2026, 12, 24, 9, 0, 0, 0, kathmandu)
	for _, tt := range []struct {
		name          string
		began         time.Time
		before, known bool // it was read before that line too
	}{
		{"read before", time.Time{}, true, true},
		{"its agy's start known", began, false, true},
		{"neither", time.Time{}, false, false},
	} {
		path := filepath.Join(t.TempDir(), "cli-20261224_1.log")
		grow(t, path, logText(began.Add(time.Second), "1.6.4")+showsLine(began.Add(time.Minute), convA), began.Add(time.Minute))
		var r logRead
		var err error
		if tt.before {
			if r, err = r.on(path, tt.began, always); err != nil {
				t.Fatal(err)
			}
		}
		came := began.Add(time.Hour)
		grow(t, path, showsLine(came, convB)+"words with no time\n", came.Add(time.Minute))
		if r, err = r.on(path, tt.began, always); err != nil {
			t.Fatal(err)
		}
		was, is := r.named[convA], r.named[convB]
		if tt.known && (!is.first.Equal(came) || !was.left.Equal(came) || was.rough) ||
			!tt.known && (!is.first.IsZero() || !was.left.Equal(came.Add(time.Minute)) || !was.rough) {
			t.Errorf("%s: %+v, then %+v", tt.name, was, is)
		}
	}
}

// Each line is looked at once, however often it has the words looked for.
func TestALogThatRepeatsTheWords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli-20261224_1.log")
	const line = "] Language server shutting down"
	grow(t, path, strings.Repeat(line, maxLogRead/2/len(line))+"\n", time.Now())
	began := time.Now()
	r, err := logRead{}.on(path, time.Time{}, always)
	if err != nil || r.quits || !r.whole {
		t.Errorf("ended in order: %v, read whole: %v, %v", r.quits, r.whole, err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("it took %v", took)
	}
}
