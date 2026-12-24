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
	want := func(when, version, id string, whole bool) {
		t.Helper()
		var err error
		if r, err = r.on(path); err != nil {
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

	// Another log is another agy's.
	other := filepath.Join(filepath.Dir(path), "cli-20261224_2.log")
	grow(t, other, logText(now, "1.6.3"), now)
	if got, err := r.on(other); err != nil || got.version != "1.6.3" || got.shows != "" || len(got.named) != 0 || !got.whole {
		t.Errorf("another log: %+v, %v", got, err)
	}
	if _, err := r.on(other + ".gone"); err == nil {
		t.Error("a log that isn't there says nothing")
	}
}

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
		r, err := logRead{}.on(path)
		time.Local = was
		if err != nil || r.shows != convA {
			t.Errorf("%s: shows %q, %v", tt.name, r.shows, err)
		}
		if n := r.named[convA]; tt.unknown && !n.first.IsZero() || !tt.unknown && !n.first.Equal(tt.opened) {
			t.Errorf("%s: opened at %v, want %v (not known: %v)", tt.name, n.first, tt.opened, tt.unknown)
		}
	}
}

// Each line is looked at once, however often it has the words looked for.
func TestALogThatRepeatsTheWords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli-20261224_1.log")
	now := time.Now()
	grow(t, path, strings.Repeat("] Language server shutting down", endWithin/32)+"\n", now)
	began := time.Now()
	ended, err := endedInOrder(path)
	if err != nil || ended {
		t.Errorf("ended in order: %v, %v", ended, err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("it took %v", took)
	}
}
