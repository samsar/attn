package antigravity

import (
	"bytes"
	"errors"
	"io"
	"iter"
	"maps"
	"os"
	"regexp"
	"time"

	"github.com/samsar/attn/internal/model"
)

// Each agy writes a log of its own, which it holds open for as long as it
// runs. attn reads three things of it: its version, near the start, the
// conversations it opened and when, each named as it is opened, and whether it
// ended in order. Nothing else of it is kept or repeated: a log can hold
// anything.

// logFile matches the name of an agy's log.
var logFile = regexp.MustCompile(`^cli-[0-9_]+\.log$`)

const (
	// versionWithin is how far into a log its version is looked for.
	versionWithin = 64 << 10
	// maxLogRead is how much of a log one look reads. The next reads on.
	maxLogRead = 8 << 20
	// endWithin is how far from its end a log says that its agy ended in
	// order. The most seen after that was 43 KB (1.6.3, 1.6.4).
	endWithin = 1 << 20
	// clockWithin is how far from its end a log's last time is looked for, and
	// zoneSlack how far that may be from when the file was written: they were
	// the same to the millisecond in each of 11 logs. Words with no time of
	// their own, written later than that, hide the zone; more slack would find a
	// wrong one.
	clockWithin = 64 << 10
	zoneSlack   = 5 * time.Second
	// clockSlack is how far past when its log was written a time may be before
	// it is taken for last year's.
	clockSlack = 5 * time.Minute
)

var (
	logVersion = []byte("Language server version: ")
	logShows   = []byte("] Streaming conversation ")
	logEnds    = []byte("] Language server shutting down")
	// logPrefix is what begins each line agy itself writes, as against text
	// within one. It holds the line's time, by agy's own clock.
	logPrefix = regexp.MustCompile(`^[IWEF]([0-9]{4} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]+) +[0-9]+ [\w./-]+:[0-9]+$`)
)

// logTime is the time in logPrefix, which names no year and no time zone.
const logTime = "0102 15:04:05.999999999"

// logRead is what has been read of an agy's log, the one at path, up to offset.
type logRead struct {
	path    string
	offset  int64
	version string
	// shows is the conversation it last said it shows, and named when it said
	// so of each. whole says that it was read to its end.
	shows string
	named map[string]naming
	whole bool
	// quits says it said that its agy ends in order.
	quits bool
}

// naming is when a log said that its agy shows a conversation, which it does each
// time it opens one: first and last since it came there from another, and when it left
// for the next or ended. Zero is a time that can't be told, or that hasn't come.
type naming struct{ first, last, left time.Time }

// on reads on in the log at path.
func (r logRead) on(path string) (_ logRead, err error) {
	if r.path != path {
		r = logRead{path: path}
	}
	f, err := os.Open(path)
	if err != nil {
		return logRead{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if r.version == "" {
		head, err := readAt(f, 0, versionWithin)
		if err != nil {
			return logRead{}, err
		}
		r.version = versionIn(head)
	}
	b, err := readAt(f, r.offset, maxLogRead)
	if err != nil {
		return logRead{}, err
	}
	r.whole = len(b) < maxLogRead
	// The last line may be half written.
	end := bytes.LastIndexByte(b, '\n') + 1
	if end == 0 && !r.whole {
		end = len(b) // no line of agy's is so long
	}
	if err := r.take(f, b[:end]); err != nil {
		return logRead{}, err
	}
	r.offset += int64(end)
	return r, nil
}

// take takes in the conversations named in b, the next lines of the log f, and
// whether its agy ends.
func (r *logRead) take(f *os.File, b []byte) error {
	var c *clock
	// leaves notes that the agy left the one it showed, by a line from at.
	leaves := func(at string) (time.Time, error) {
		if c == nil {
			now, err := clockOf(f)
			if err != nil {
				return time.Time{}, err
			}
			c = &now
			// A copy: the last read's can be in use while this one is made.
			if r.named = maps.Clone(r.named); r.named == nil {
				r.named = map[string]naming{}
			}
		}
		t := c.read(at)
		if n, ok := r.named[r.shows]; ok {
			n.left = t
			r.named[r.shows] = n
		}
		return t, nil
	}
	for at, id := range linesSaying(b, logShows) {
		if !conversationID.Match(id) {
			continue
		}
		t, err := leaves(at)
		if err != nil {
			return err
		}
		n := r.named[string(id)]
		if r.shows != string(id) {
			n.first = t
		}
		n.last, n.left = t, time.Time{}
		r.shows, r.named[string(id)] = string(id), n
	}
	at, ends := saysEnd(b)
	if !ends {
		return nil
	}
	r.quits = true
	_, err := leaves(at)
	return err
}

func readAt(f *os.File, offset, limit int64) ([]byte, error) {
	return io.ReadAll(io.NewSectionReader(f, offset, limit))
}

func versionIn(b []byte) string {
	_, rest, ok := bytes.Cut(b, logVersion)
	if !ok {
		return ""
	}
	line, _, _ := bytes.Cut(rest, []byte("\n"))
	if v := string(bytes.TrimSpace(line)); model.IsVersion(v) {
		return v
	}
	return ""
}

// endedInOrder reports whether the log at path says that its agy ended itself,
// as it does for a quit and a closed terminal, and not when it is killed.
func endedInOrder(path string) (ended bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	b, _, err := tail(f, endWithin)
	if err != nil {
		return false, err
	}
	_, ended = saysEnd(b)
	return ended, nil
}

// saysEnd reports whether a line of b says that its agy ends in order, and that
// line's time.
func saysEnd(b []byte) (at string, ends bool) {
	for at, more := range linesSaying(b, logEnds) {
		if len(more) == 0 {
			return at, true
		}
	}
	return "", false
}

// tail is the end of f, limit bytes at most, and when f was written.
func tail(f *os.File, limit int64) ([]byte, time.Time, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	b, err := readAt(f, max(0, info.Size()-limit), limit)
	return b, info.ModTime(), err
}

// linesSaying yields each line of b that agy itself wrote with what in it: its
// time, and what comes after what. It looks at each line once, however often
// that holds what.
func linesSaying(b, what []byte) iter.Seq2[string, []byte] {
	return func(yield func(string, []byte) bool) {
		for {
			at := bytes.Index(b, what)
			if at < 0 {
				return
			}
			prefix := b[bytes.LastIndexByte(b[:at], '\n')+1 : at]
			line, more, _ := bytes.Cut(b[at+len(what):], []byte("\n"))
			if m := logPrefix.FindSubmatch(prefix); m != nil && !yield(string(m[1]), line) {
				return
			}
			b = more
		}
	}
}

// clock reads the times in a log: they are zone's, and none is after written,
// when the log was.
type clock struct {
	zone    *time.Location
	written time.Time
}

// clockOf is the clock of the log f, told by its last line, which is written
// just as the file is. It has no zone where that line's time fits none.
func clockOf(f *os.File) (clock, error) {
	b, written, err := tail(f, clockWithin)
	if err != nil {
		return clock{}, err
	}
	for len(b) > 0 {
		b = bytes.TrimSuffix(b, []byte("\n"))
		begin := bytes.LastIndexByte(b, '\n') + 1
		prefix, _, _ := bytes.Cut(b[begin:], []byte("] "))
		if m := logPrefix.FindSubmatch(prefix); m != nil {
			return clock{zoneOf(string(m[1]), written, time.Local), written}, nil
		}
		b = b[:begin]
	}
	return clock{written: written}, nil
}

// zoneOf is the time zone in which a log's time at was the moment written. That
// is local where it fits, as local knows when its clocks change; nil for none.
func zoneOf(at string, written time.Time, local *time.Location) *time.Location {
	// Zones are quarters of an hour apart, and 14 hours from UTC at most.
	const step, most = 15 * time.Minute, 14 * time.Hour
	for _, year := range []int{-1, 0, 1} {
		ahead := inYear(at, written.UTC().Year()+year, time.UTC).Sub(written)
		offset := ahead.Round(step)
		if offset.Abs() > most || (ahead-offset).Abs() > zoneSlack {
			continue
		}
		if _, seconds := written.In(local).Zone(); time.Duration(seconds)*time.Second == offset {
			return local
		}
		return time.FixedZone("", int(offset.Seconds()))
	}
	return nil
}

// read is the time that at, one of the log's, stands for; zero where that can't
// be told.
func (c clock) read(at string) time.Time {
	if c.zone == nil {
		return time.Time{}
	}
	year := c.written.In(c.zone).Year()
	t := inYear(at, year, c.zone)
	if t.After(c.written.Add(clockSlack)) {
		t = inYear(at, year-1, c.zone)
	}
	return t
}

// inYear is a log's time at in year and zone, or zero for one that is none.
func inYear(at string, year int, zone *time.Location) time.Time {
	t, err := time.Parse(logTime, at)
	if err != nil {
		return time.Time{}
	}
	return time.Date(year, t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), zone)
}
