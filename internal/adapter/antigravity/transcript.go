package antigravity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

const (
	// defaultPage is a page's size unless fewer are asked for; maxPage is the
	// most one may ask for.
	defaultPage = 100
	maxPage     = 500
	// pageBudget caps a page's text, well under the 4 MiB the API client reads.
	pageBudget = 1 << 20
	// maxWait is the longest a read after a cursor waits for something new:
	// the API client gives up on an answer that takes 10 s to begin.
	maxWait = 5 * time.Second
	// waitStep is how often a waiting read looks whether the file changed.
	waitStep = 250 * time.Millisecond
	// maxWaiting caps the reads waiting at once; past it one is refused
	// (node.ErrBusy) rather than answered early, so that clients polling in a
	// loop neither pile up nor spin.
	maxWaiting = 64
	// busyWarnEvery limits how often the log says that reads were refused.
	busyWarnEvery = time.Minute
	// readLimit is how long one read may take, and maxReads how many may be
	// out at once.
	readLimit = 3 * time.Second
	maxReads  = 16
	// maxLate is how many reads of one conversation may be out past readLimit
	// before no more is asked of it: where it hangs, the others keep their places.
	maxLate = 2
	// indexLimit is how long the index's read of one may take, which nobody waits
	// for, and maxIndexReads how many of those may be out.
	indexLimit    = 30 * time.Second
	maxIndexReads = 2
)

// busy is a node.ErrBusy, after which a retry may work, in words of its own.
type busy string

func (b busy) Error() string      { return string(b) }
func (busy) Is(target error) bool { return target == node.ErrBusy }

// errNoAnswer means agy's files are on a volume that doesn't answer.
const errNoAnswer = busy("agy's files don't answer in time")

// transcripts reads the transcripts agy keeps, for attn's own screens, the
// chief and the token counts.
type transcripts struct {
	brain string
	log   *slog.Logger
	// openFile opens a file, and is where the tests make one hang.
	openFile func(path string) (*os.File, error)
	stat     func(path string) (fs.FileInfo, error)
	// readAt reads one, and is where they make one slow.
	readAt func(f *os.File, b []byte, at int64) (int, error)
	reads  *looks.Looks
	// indexing makes the index's reads.
	indexing *looks.Looks
	asked    atomic.Uint64
	// opens counts the reads of tallies, to tell which began later.
	opens atomic.Uint64
	// lookLimit is how long a read may take that a look at the agents waits for,
	// and unread tells of the looks that couldn't read one.
	lookLimit time.Duration
	unread    trouble

	waiting atomic.Int32
	warned  atomic.Int64 // unix nanoseconds

	mu      sync.Mutex     // guards what follows
	late    map[string]int // the reads out past readLimit, by conversation
	tallies map[string]tally
	uses    uint64    // of tallies, to tell the one longest unused
	began   [2]uint64 // uses as each of the last two looks began
	looked  int       // the looks so far
	heads   map[string]head
	// earlier are the looks back from where token counts go on, odd the lines there
	// that attn can't make out, and copies what the transcripts say that another
	// begins as (tokens.go).
	earlier map[string]earlier
	odd     map[string]oddRun
	copies  map[string]copied
	// listed is every transcript's head, as of listedAt.
	listed   map[string]head
	listedAt time.Time
	spoken   spoken // as last listed for the index
}

func newTranscripts(cfg Config) *transcripts {
	return &transcripts{
		brain: filepath.Join(cfg.Home, stateDir, brainDir), log: cfg.Log, openFile: openRegular, stat: cfg.Stat, readAt: (*os.File).ReadAt,
		reads: looks.New(cfg.Log, readLimit, maxReads), indexing: looks.New(cfg.Log, indexLimit, maxIndexReads), lookLimit: cfg.lookLimit, late: map[string]int{},
		tallies: map[string]tally{}, heads: map[string]head{}, earlier: map[string]earlier{}, odd: map[string]oddRun{}, copies: map[string]copied{},
	}
}

// ask makes call, which reads a file of conversation id, or for "" the folder that
// all are in, and hands over all it has in its answer. Several can be about one file
// at once, as when two screens show one agent, so each is a thing of its own to
// reads. Once maxLate about id are late it makes none, until one of those is back.
func ask[T any](ctx context.Context, t *transcripts, id string, call func(context.Context) (T, error)) (T, error) {
	if late, _ := t.lateReads(id); late >= maxLate {
		var none T
		return none, errNoAnswer
	}
	return askOnce(ctx, t, id, strconv.FormatUint(t.asked.Add(1), 10), call)
}

// askOnce is ask, but makes no call while another about what is out: a look
// that comes every few seconds leaves one behind where files hang, not all.
func askOnce[T any](ctx context.Context, t *transcripts, id, what string, call func(context.Context) (T, error)) (T, error) {
	return askWithin(ctx, t, t.reads, readLimit, id, what, call)
}

// askWithin is askOnce through reads, whose calls may each take limit.
func askWithin[T any](ctx context.Context, t *transcripts, reads *looks.Looks, limit time.Duration, id, what string, call func(context.Context) (T, error)) (T, error) {
	within, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	got, err := looks.Do(within, reads, what, func() (T, error) {
		late := time.AfterFunc(limit, func() { t.addLate(id, 1) })
		defer func() {
			if !late.Stop() {
				t.addLate(id, -1)
			}
		}()
		return call(within)
	})
	switch _, late := t.lateReads(id); {
	case err == nil:
		return got, nil
	case ctx.Err() != nil:
		return got, ctx.Err()
	case errors.Is(err, looks.ErrTooMany) && late < maxReads/2:
		return got, node.ErrBusy // the rest answer
	case looks.Unanswered(err), errors.Is(err, context.DeadlineExceeded):
		return got, errNoAnswer
	case errors.Is(err, node.ErrBusy), errors.Is(err, node.ErrTooLong):
		return got, err // of one it made itself, in its words
	case errors.Is(err, fs.ErrNotExist):
		return got, fs.ErrNotExist
	}
	return got, fmt.Errorf("read agy's files: %w", cause(err))
}

// lateReads is how many reads of conversation id are late, and how many of all.
func (t *transcripts) lateReads(id string) (its, all int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, n := range t.late {
		all += n
	}
	return t.late[id], all
}

func (t *transcripts) addLate(id string, n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.late[id] += n; t.late[id] == 0 {
		delete(t.late, id)
	}
}

// cursor is a place between two lines of a file: its inode, and an offset.
type cursor struct {
	file   uint64
	offset int64
	// floor is the lowest step after it, for a page's start: what comes before
	// it with that number or a higher one was taken back.
	floor int64
}

// noFloor is a cursor's floor where nothing comes after it.
const noFloor = math.MaxInt64

const cursorBase = 36

func (c cursor) String() string {
	if c == (cursor{}) {
		return ""
	}
	s := strconv.FormatUint(c.file, cursorBase) + "." + strconv.FormatInt(c.offset, cursorBase)
	if c.floor != noFloor {
		s += "." + strconv.FormatInt(c.floor, cursorBase)
	}
	return s
}

func parseCursor(s string) (cursor, error) {
	parts := strings.Split(s, ".")
	if len(parts) != 2 && len(parts) != 3 {
		return cursor{}, node.ErrBadCursor
	}
	c := cursor{floor: noFloor}
	var errs [3]error
	c.file, errs[0] = strconv.ParseUint(parts[0], cursorBase, 64)
	c.offset, errs[1] = strconv.ParseInt(parts[1], cursorBase, 64)
	if len(parts) == 3 {
		c.floor, errs[2] = strconv.ParseInt(parts[2], cursorBase, 64)
	}
	if errors.Join(errs[:]...) != nil || c.offset < 0 || c.floor < 0 {
		return cursor{}, node.ErrBadCursor
	}
	return c, nil
}

// window is what a read found: records, oldest first, those before them that
// have changed, and the cursors around them.
type window struct {
	records, updates []model.Record
	start, end       cursor
	reset, more      bool  // more says that others follow end already
	size             int64 // of its file
}

// taskName is what agy calls a background command, its conversation's id and then
// its own, and taskID is attn's id for it: a piece of work's has no slash.
var (
	taskName = regexp.MustCompile(`^([0-9A-Za-z][0-9A-Za-z-]{0,127})/(task-\d{1,18})$`)
	taskID   = regexp.MustCompile(`^([0-9A-Za-z][0-9A-Za-z-]{0,127})_(task-\d{1,18})$`)
)

// idOf is attn's id for what agy calls name: a background command, or an agent,
// whose id is the same.
func idOf(name string) string { return taskName.ReplaceAllString(name, "${1}_${2}") }

// Read returns the window q asks for of conversation q.SessionID's transcript,
// or of that of q.Item, one of its subagents, or of the output of q.Item, a
// command that went on behind a turn of theirs.
func (t *transcripts) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	out := model.Transcript{SessionID: q.SessionID, Item: q.Item, Records: []model.Record{}}
	var from cursor
	var err error
	switch given := q.Before + q.After; {
	case given != "" && (q.At != "" || q.Before != "" && q.After != ""):
		err = fmt.Errorf("%w: more than one of before, after and at", node.ErrBadCursor)
	case given != "":
		from, err = parseCursor(given)
	case q.At != "":
		from.offset, err = recordOffset(q.At)
	}
	if err != nil {
		return out, err
	}
	limit := q.Limit
	if limit <= 0 || limit > maxPage {
		limit = defaultPage
	}
	got, err := t.await(ctx, q, from, func(ctx context.Context) (window, error) {
		if taskID.MatchString(q.Item) {
			return t.output(ctx, q, from, limit)
		}
		return t.window(ctx, q, from, limit)
	})
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.Missing = true
		return out, nil
	case err != nil:
		return out, err
	}
	out.Records, out.Updates, out.Reset, out.More = append(out.Records, got.records...), got.updates, got.reset, got.more
	out.Start, out.End = got.start.String(), got.end.String()
	return out, nil
}

// recordOffset is where the line starts that the record with this id is of.
func recordOffset(id string) (int64, error) {
	line, nth, ok := strings.Cut(id, ".")
	offset, oerr := strconv.ParseInt(line, 10, 64)
	_, nerr := strconv.ParseUint(nth, 10, 32)
	if !ok || oerr != nil || nerr != nil || offset < 0 {
		return 0, fmt.Errorf("%w: %q is no record's id", node.ErrBadCursor, id)
	}
	return offset, nil
}

// await makes read, and while it finds nothing after from, makes it again as
// the file changes, for up to q.Wait.
func (t *transcripts) await(ctx context.Context, q node.TranscriptQuery, from cursor, read func(context.Context) (window, error)) (window, error) {
	wait := min(max(q.Wait, 0), maxWait)
	if q.After == "" {
		wait = 0
	}
	if wait > 0 {
		if t.waiting.Add(1) > maxWaiting {
			t.waiting.Add(-1)
			t.warnBusy()
			return window{}, node.ErrBusy
		}
		defer t.waiting.Add(-1)
	}
	id := cmp.Or(q.Item, q.SessionID)
	path := t.transcriptPath(id)
	if m := taskID.FindStringSubmatch(q.Item); m != nil {
		id, path = m[1], t.outputPath(m[1], m[2])
	}
	deadline := time.Now().Add(wait)
	for {
		got, err := ask(ctx, t, id, read)
		if err != nil || q.After == "" || got.reset || got.end.offset != from.offset {
			return got, err
		}
		if changed, err := t.changes(ctx, id, path, got.size, deadline); err != nil || !changed {
			return got, err
		}
	}
}

// changes waits until the file at path, conversation id's, isn't size long, or is
// gone, or until deadline (false).
func (t *transcripts) changes(ctx context.Context, id, path string, size int64, deadline time.Time) (bool, error) {
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return false, nil
		}
		step := time.NewTimer(min(waitStep, left))
		select {
		case <-ctx.Done():
			step.Stop()
			return false, ctx.Err()
		case <-step.C:
		}
		now, err := ask(ctx, t, id, func(context.Context) (int64, error) {
			info, err := t.stat(path)
			if err != nil {
				return 0, err
			}
			return info.Size(), nil
		})
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return true, nil
		case err != nil:
			return false, err
		case now != size:
			return true, nil
		}
	}
}

// warnBusy logs a refused read, at most once every busyWarnEvery.
func (t *transcripts) warnBusy() {
	now, last := time.Now().UnixNano(), t.warned.Load()
	if now-last >= int64(busyWarnEvery) && t.warned.CompareAndSwap(last, now) {
		t.log.Warn("Antigravity transcript reads refused: too many waiting", "max", maxWaiting)
	}
}

// window reads the window q asks for: the records before from, those after it,
// those around the line there, or without one the last. A cursor the file no longer
// has is answered with its end, reset, and so is one that a rewind has gone back past.
func (t *transcripts) window(ctx context.Context, q node.TranscriptQuery, from cursor, limit int) (_ window, err error) {
	p, err := t.pages(ctx, q.SessionID, q.Item, q.Cwd)
	if err != nil {
		return window{}, err
	}
	defer func() { err = errors.Join(err, p.Close()) }()
	p.limit = limit
	if q.At != "" {
		return p.around(ctx, from.offset)
	}
	if from == (cursor{}) {
		return p.last(ctx)
	}
	at, err := p.startsLine(from.offset)
	if err != nil {
		return window{}, err
	}
	if from.file != p.inode || !at {
		return p.again(ctx)
	}
	if q.Before != "" {
		return p.before(ctx, from)
	}
	return p.after(ctx, from)
}

// pages opens the transcript of conversation session, or of item, one of its
// subagents, to make pages of it.
func (t *transcripts) pages(ctx context.Context, session, item, cwd string) (_ pager, err error) {
	id := session
	if item != "" {
		if err := t.descends(ctx, item, session); err != nil {
			return pager{}, err
		}
		id = item
	}
	s, err := t.transcript(id)
	if err != nil {
		return pager{}, err
	}
	h, err := s.head()
	if err != nil {
		return pager{}, errors.Join(err, s.Close())
	}
	return pager{source: s, conversation: id, parent: h.parent, cwd: cwd}, nil
}

// pager makes pages of an open transcript: that of conversation, whose parent
// is the one that began it, "" for you.
type pager struct {
	*source
	conversation, parent, cwd string
	limit                     int
}

func (p pager) recorder() *recorder {
	return &recorder{conversation: p.conversation, parent: p.parent, cwd: p.cwd}
}

func (p pager) cursor(offset, floor int64) cursor {
	return cursor{file: p.inode, offset: offset, floor: floor}
}

// last is the last page.
func (p pager) last(ctx context.Context) (window, error) {
	w, err := p.before(ctx, p.cursor(p.end, noFloor))
	if err != nil {
		return window{}, err
	}
	w.end = p.cursor(p.end, noFloor)
	strange, err := p.strange(ctx, p.end)
	if strange {
		w.records = append(w.records, unreadable(p.end))
	}
	return w, err
}

// unreadable says that attn can't make out the lines before at.
func unreadable(at int64) model.Record {
	return model.Record{
		ID: recordID(at, 0), Kind: model.RecordNotice, Notice: model.NoticeError,
		Text: "agy writes its transcripts in a way this attn doesn't know, so what came last isn't shown",
	}
}

// around is a page with the line at on it, and what is before and after that.
func (p pager) around(ctx context.Context, at int64) (window, error) {
	var lines []span // the last first
	found, before := false, 0
	start, err := p.walk(ctx, p.cursor(p.end, noFloor), func(l entry) bool {
		lines = append(lines, l.span)
		if found {
			before += l.records()
		}
		found = found || l.start == at
		return !found || !l.goesOn() || before < p.limit/2
	})
	if err != nil {
		return window{}, err
	}
	if !found {
		return p.again(ctx)
	}
	o, budget := p.recorder(), pageBudget
	w := window{end: p.cursor(p.end, noFloor), size: p.size}
	for i, sp := range slices.Backward(lines) {
		l, _, err := p.line(sp)
		if err != nil {
			return window{}, err
		}
		if i == len(lines)-1 && start.offset == 0 && l.Step > 0 {
			o.forked(l)
		}
		if l.goesOn() && l.start > at && (len(o.records) >= p.limit || budget <= 0) {
			o.settle()
			w.end.offset, w.more = lines[i+1].stop, true // before any a rewind took back
			break
		}
		o.take(l)
		budget -= l.weight()
	}
	if w.records = o.records; start.offset > 0 {
		w.start = start
	}
	return w, nil
}

// again is the last page for a client whose cursor is of no more use.
func (p pager) again(ctx context.Context) (window, error) {
	w, err := p.last(ctx)
	w.reset = true
	return w, err
}

// before is the page that ends at from.
func (p pager) before(ctx context.Context, from cursor) (window, error) {
	var lines []entry // the last first
	count, budget := 0, pageBudget
	reached, err := p.live(ctx, from, func(l entry) bool {
		lines = append(lines, l)
		count += l.records()
		budget -= l.weight()
		return !l.goesOn() || count < p.limit && budget > 0
	})
	if err != nil {
		return window{}, err
	}
	o := p.recorder()
	if first := len(lines) - 1; reached.offset == 0 && first >= 0 && lines[first].Step > 0 {
		o.forked(lines[first])
	}
	for _, l := range slices.Backward(lines) {
		o.take(l)
	}
	if from.floor != noFloor {
		o.settle() // the next page begins where agy went on
	}
	w := window{records: o.records, size: p.size}
	if reached.offset > 0 {
		w.start = reached
	}
	return w, nil
}

// walk visits every line before from that no rewind has taken back, the last first,
// until visit says to stop. It returns how far it came.
func (s *source) walk(ctx context.Context, from cursor, visit func(entry) bool) (cursor, error) {
	at, more := from, true
	at.file = s.inode
	for more && at.offset > 0 {
		var err error
		at, err = s.live(ctx, at, func(l entry) bool {
			more = visit(l)
			return more
		})
		if err != nil {
			return at, err
		}
	}
	return at, nil
}

// since is the lines from offset at on that no rewind has taken back, in their
// order. rewound says that one took back some of what stood before there.
func (s *source) since(ctx context.Context, at int64) (lines []span, rewound bool, err error) {
	// A rewind goes back from the end. So it took back the last line that stood there
	// or, where that is a reply, maybe only what arrived while agy wrote it, which
	// stands before it with a higher number: then nothing before the reply before that.
	before := func(starts *[]int64) func(entry) bool {
		replies := 0
		return func(l entry) bool {
			if *starts = append(*starts, l.start); l.goesOn() {
				replies++
			}
			return replies < 2
		}
	}
	var stood, stand []int64
	if _, err := s.walk(ctx, cursor{offset: at, floor: noFloor}, before(&stood)); err != nil {
		return nil, false, err
	}
	still := before(&stand)
	_, err = s.walk(ctx, cursor{offset: s.end, floor: noFloor}, func(l entry) bool {
		if l.start < at {
			return still(l)
		}
		lines = append(lines, l.span)
		return true
	})
	slices.Reverse(lines)
	return lines, !slices.Equal(stood, stand), err
}

// live visits the lines before from that no rewind has taken back, the last
// first, until visit says to stop or there has been enough to read. It returns
// how far it came.
func (s *source) live(ctx context.Context, from cursor, visit func(entry) bool) (cursor, error) {
	at := from
	at.file = s.inode
	// began is the line visited last, if it lowered the floor, from above.
	var began *entry
	above := at.floor
	settle := func() error {
		if began == nil {
			return nil
		}
		floor, err := s.floorOf(ctx, *began)
		at.floor, began = min(above, floor), nil
		return err
	}
	err := s.back(ctx, from.offset, func(sp span) (bool, error) {
		l, ok, err := s.line(sp)
		if err != nil {
			return false, err
		}
		if ok && began != nil && l.arrives() && l.Step > began.Step {
			if err := settle(); err != nil {
				return false, err
			}
		}
		at.offset = sp.start
		more := true
		if ok {
			began = nil
		}
		if ok && l.Step < at.floor {
			more = visit(l)
			if l.begins() {
				above, began, at.floor = at.floor, &l, l.Step
			}
		}
		scanned := from.offset - sp.start
		return more && scanned < mostScanned && (scanned < scanBytes || !ok || !l.goesOn()), nil
	})
	if err != nil {
		return at, err
	}
	err = settle() // for the page that ends here
	return at, err
}

// floorOf is the lowest number that l, which begins, takes back of what came
// before it: its own. A reply or a compaction can have a lower one than the
// lines right before it only because they arrived while it was being written,
// and leaves those. Of a rewind that can't be: it goes back to a prompt, whose
// number, or a higher one, the line before what arrived since then has.
func (s *source) floorOf(ctx context.Context, l entry) (int64, error) {
	if !l.goesOn() {
		return l.Step, nil
	}
	floor, newest := l.Step, int64(-1)
	err := s.back(ctx, l.start, func(sp span) (bool, error) {
		p, ok, err := s.line(sp)
		if err != nil || !ok {
			return true, err
		}
		if p.arrives() && p.Step > l.Step {
			newest = max(newest, p.Step)
			return true, nil
		}
		if newest >= 0 && p.Step < l.Step {
			floor = newest + 1
		}
		return false, nil
	})
	return floor, err
}

// after is what has come after from, or the last page where a rewind took back
// what stood before there.
func (p pager) after(ctx context.Context, from cursor) (window, error) {
	since, rewound, err := p.since(ctx, from.offset)
	switch {
	case err != nil:
		return window{}, err
	case rewound:
		return p.again(ctx)
	}
	// What agy went on with last can hold calls whose results come only now.
	var lines []entry
	if _, err := p.live(ctx, p.cursor(from.offset, noFloor), func(l entry) bool {
		lines = append(lines, l)
		return !l.goesOn()
	}); err != nil {
		return window{}, err
	}
	o := p.recorder()
	for _, l := range slices.Backward(lines) {
		o.take(l)
	}
	known := o.results()
	w := window{end: p.cursor(p.end, noFloor), size: p.size}
	budget := pageBudget
	for i, sp := range since {
		if i > 0 && (len(o.records)-len(known) >= p.limit || budget <= 0) {
			w.end.offset, w.more = since[i-1].stop, true // before any a rewind took back
			break
		}
		l, _, err := p.line(sp)
		if err != nil {
			return window{}, err
		}
		o.take(l)
		budget -= l.weight()
	}
	w.records = o.records[len(known):]
	for i, result := range known {
		if r := o.records[i]; r.Tool != nil && r.Tool.Result != result {
			w.updates = append(w.updates, r)
		}
	}
	strange, err := p.strange(ctx, w.end.offset)
	if err != nil || !strange {
		return w, err
	}
	if told, err := p.strange(ctx, from.offset); err != nil || told {
		return w, err
	}
	w.records = append(w.records, unreadable(w.end.offset))
	return w, nil
}
