package antigravity

import (
	"bytes"
	"errors"
	"io"
	"iter"
	"maps"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
)

// Each agy writes a log of its own, which it holds open for as long as it
// runs, and leaves in its folder. attn reads three things of it: its version,
// near the start, the conversations it opened and when, each named as it is
// opened, and that it ended in order. Nothing else of it is kept or repeated: a
// log can hold anything.

// logFile matches the name of an agy's log.
var logFile = regexp.MustCompile(`^cli-[0-9_]+\.log$`)

const (
	// versionWithin is how far into a log its version is looked for.
	versionWithin = 64 << 10
	// maxLogRead is how much of a log one read brings, and searchLimit how long one
	// look may go on reading: the next reads on.
	maxLogRead  = 8 << 20
	searchLimit = lookLimit / 2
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
	// lateSlack is how long after an agy has ended its log may still be written to,
	// and lastSteps how long after its last line one that was killed may have written
	// a step: 28 s was the most between a step and the line before it, of 40.
	lateSlack = 5 * time.Second
	lastSteps = time.Minute
)

var (
	logVersion = []byte("Language server version: ")
	logShows   = []byte("] Streaming conversation ")
	logRedraws = []byte("] Full redraw completed (RerenderAll) for conversation ")
	logEnds    = []byte("] Language server shutting down")
	// redrawn is the rest of a line of logRedraws, with nothing for no conversation.
	redrawn = regexp.MustCompile(`^(|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}) \(epoch [0-9]+, items [0-9]+\) in [0-9][0-9a-zµ.]*$`)
	// logPrefix is what begins each line agy itself writes, as against text
	// within one. It holds the line's time, by agy's own clock.
	logPrefix = regexp.MustCompile(`^[IWEF]([0-9]{4} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]+) +[0-9]+ [\w./-]+:[0-9]+$`)
)

// logTime is the time in logPrefix, which names no year and no time zone.
const logTime = "0102 15:04:05.999999999"

// logRead is what has been read of the log called name, up to offset, whole saying
// that this was its end, and lost that attn can't read it. It was written when it had
// size, and look is the last look that knew all of it, 0 for none; the last of it was
// written after the look called after.
type logRead struct {
	name         string
	offset, size int64
	// skipped is how much it held when attn last left it unread for an old one.
	skipped int64
	written time.Time
	// back is the earliest time it was written at after a later one, as the clock was set
	// back since its agy came to the conversation it shows: zero for none.
	back        time.Time
	whole, lost bool
	look, after int
	// ended is when attn first found it so with no agy that had it open, zero while
	// one has.
	ended   time.Time
	version string
	// zone is that of its times, nil where it can't be told, by the start of its agy at
	// began among other things.
	zone  *time.Location
	began time.Time
	// shows is the conversation it last said it shows, and named when it said so of
	// each. quits says that it said since that its agy ends in order.
	shows string
	named map[string]naming
	quits bool
	// streams says that it has a line of logShows, which alone count then. Until then
	// those of logRedraws do, and none says that the last named no conversation.
	streams, none bool
}

// naming is when a log said that its agy shows a conversation, which it does each
// time it opens one: first and last since it came there from another, and when it left
// for the next or ended. Zero is a time that can't be told, or that hasn't come; where
// it is known only that it had left by then, left is rough. The last of it was written
// after the look called after, 0 for none known.
type naming struct {
	first, last, left time.Time
	rough             bool
	after             int
}

// stayed is when the agy of r was last on conversation id, for certain, and by when
// it had done its last there, for one that isn't there any more.
func (r logRead) stayed(id string) (until, by time.Time) {
	switch n := r.named[id]; {
	case n.left.IsZero(): // killed there
		// Its end can seem to be before that, once the clock is set back.
		if by = r.written.Add(lastSteps); r.ended.Before(by) && r.ended.After(r.written) {
			by = r.ended
		}
		return r.written.Add(-lateSlack), by
	case n.rough:
		return n.left.Add(-lateSlack), n.left
	default:
		return n.left, n.left
	}
}

// on reads on in the log at path while more says so. began is when its agy did, zero
// where that isn't known.
func (r logRead) on(path string, began time.Time, more func() bool) (_ logRead, err error) {
	f, err := os.Open(path)
	if err != nil {
		return logRead{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	for r.whole, r.began = false, began; !r.whole && more(); {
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
		if r.version == "" && r.offset < versionWithin {
			r.version = versionIn(b[:min(end, versionWithin)])
		}
		if err := r.take(f, b[:end], began); err != nil {
			return logRead{}, err
		}
		r.offset += int64(end)
	}
	return r, nil
}

// take takes in the conversations named in b, the next lines of the log f, and
// whether its agy ends.
func (r *logRead) take(f *os.File, b []byte, began time.Time) error {
	var c *clock
	// after is the last look by which l, a line of b, wasn't there.
	after := func(l mention) int {
		if r.offset+int64(l.from) < r.skipped {
			return 0
		}
		return r.look
	}
	// leaves notes that the agy left the one it showed, by l.
	leaves := func(l mention) (time.Time, error) {
		if c == nil {
			now, err := clockOf(f, r.zone, began)
			if err != nil {
				return time.Time{}, err
			}
			c, r.zone = &now, now.zone
			// A copy: the last read's can be in use while this one is made.
			if r.named = maps.Clone(r.named); r.named == nil {
				r.named = map[string]naming{}
			}
		}
		t := c.read(l.at)
		if n, ok := r.named[r.shows]; ok && !r.quits {
			if n.left, n.after = t, after(l); t.IsZero() {
				n.left, n.rough = c.written, true
			}
			r.named[r.shows] = n
		}
		return t, nil
	}
	named := -1 // where the last was
	lines := slices.Collect(linesSaying(b, logShows))
	if r.streams = r.streams || len(lines) > 0; !r.streams {
		for l := range linesSaying(b, logRedraws) {
			m := redrawn.FindSubmatch(l.more)
			if r.none = m != nil && len(m[1]) == 0; m != nil {
				l.more = m[1]
				lines = append(lines, l)
			}
		}
	}
	for _, l := range lines {
		id := string(l.more)
		if !conversationID.MatchString(id) {
			continue
		}
		t, err := leaves(l)
		if err != nil {
			return err
		}
		n := r.named[id]
		if r.shows != id {
			n.first, r.back = t, time.Time{}
		}
		n.last, n.left, n.rough, n.after = t, time.Time{}, false, after(l)
		named, r.shows, r.named[id], r.quits = l.from, id, n, false
	}
	for l := range linesSaying(b, logEnds) {
		if len(l.more) > 0 || l.from < named || r.quits {
			continue
		}
		if _, err := leaves(l); err != nil {
			return err
		}
		r.quits = true
	}
	return nil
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

// mention is a line of a log: its time, what comes after the words looked for, and where
// those are.
type mention struct {
	at   string
	more []byte
	from int
}

// linesSaying yields each line of b that agy itself wrote with what in it. It looks at
// each line once, however often that holds what.
func linesSaying(b, what []byte) iter.Seq[mention] {
	return func(yield func(mention) bool) {
		for from := 0; ; {
			at := bytes.Index(b[from:], what)
			if at < 0 {
				return
			}
			at += from
			prefix := b[from+bytes.LastIndexByte(b[from:at], '\n')+1 : at]
			line, _, _ := bytes.Cut(b[at+len(what):], []byte("\n"))
			if m := logPrefix.FindSubmatch(prefix); m != nil && !yield(mention{string(m[1]), line, at}) {
				return
			}
			from = min(at+len(what)+len(line)+1, len(b))
		}
	}
}

// timeOf is the time of line, "" for one that agy didn't write.
func timeOf(line []byte) string {
	prefix, _, _ := bytes.Cut(line, []byte("] "))
	if m := logPrefix.FindSubmatch(prefix); m != nil {
		return string(m[1])
	}
	return ""
}

// clock reads the times in a log: they are zone's, and none is after written,
// when the log was.
type clock struct {
	zone    *time.Location
	written time.Time
}

// clockOf is the clock of the log f, told by its last line, which is written just as
// the file is. Where that one has no time, the one before can be from any time before,
// so it only confirms attn's own zone. Else it is zone, the one it had, or told by the
// log's first line, from when its agy began.
func clockOf(f *os.File, zone *time.Location, began time.Time) (clock, error) {
	info, err := f.Stat()
	if err != nil {
		return clock{}, err
	}
	written := info.ModTime()
	b, err := readAt(f, max(0, info.Size()-clockWithin), clockWithin)
	if err != nil {
		return clock{}, err
	}
	for last := true; len(b) > 0; last = false {
		b = bytes.TrimSuffix(b, []byte("\n"))
		begin := bytes.LastIndexByte(b, '\n') + 1
		if at := timeOf(b[begin:]); at != "" {
			if told := zoneOf(at, written, time.Local); told != nil && (last || told == time.Local) {
				return clock{told, written}, nil
			}
			break
		}
		b = b[:begin]
	}
	if zone != nil || began.IsZero() {
		return clock{zone, written}, nil
	}
	head, err := readAt(f, 0, clockWithin)
	if err != nil {
		return clock{}, err
	}
	for line := range bytes.Lines(head) {
		if at := timeOf(line); at != "" {
			return clock{zoneOf(at, began, time.Local), written}, nil
		}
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
	year, late := c.written.In(c.zone).Year(), c.written.Add(clockSlack)
	t := inYear(at, year, c.zone)
	if !t.After(late) {
		return t
	}
	// In the hour that comes twice as the clocks go back, this is the second.
	if first := t.Add(-time.Hour); first.Hour() == t.Hour() && !first.After(late) {
		return first
	}
	return inYear(at, year-1, c.zone)
}

// inYear is a log's time at in year and zone, or zero for one that is none.
func inYear(at string, year int, zone *time.Location) time.Time {
	t, err := time.Parse(logTime, at)
	if err != nil {
		return time.Time{}
	}
	return time.Date(year, t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), zone)
}
