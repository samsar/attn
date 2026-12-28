package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// An agent's view reads transcripts as records: a page from the end or
// before a cursor, and what came after a cursor as the transcript grows. A
// transcript can be tens of megabytes with lines of several, so it is never
// read whole: a page walks back line by line from its end and decodes only
// lines that can be records, each at most decodeBytes long.
const (
	// defaultPage is a page's size unless fewer are asked for; maxPage is the
	// most one may ask for.
	defaultPage = 100
	maxPage     = 500
	// maxWait is the longest a read after a cursor waits for something new:
	// the API client gives up on an answer that takes 10 s to begin.
	maxWait = 5 * time.Second
	// pageBudget caps a page's text and result lines, well under the 4 MiB
	// the API client reads.
	pageBudget = 1 << 20
	// scanBytes caps how much of a transcript one page or follow read goes
	// through: lines that aren't records (attachments, snapshots) can be most
	// of one.
	scanBytes = 8 << 20
	// decodeBytes is the longest line decoded; of a longer one only the first
	// peekBytes are read, for a tool result's call.
	decodeBytes = 1 << 20
	peekBytes   = 4 << 10
	// prefixBytes is how much of a line is read first, enough to skip a
	// record Claude keeps for itself without reading the rest.
	prefixBytes = 512
	// callReach is how far past a window results of its tool calls, or before
	// it a result's call, are looked for: a result is written as its tool
	// ends, and little comes between.
	callReach = 1 << 20
	// blockBytes is how much a newline scan reads at once.
	blockBytes = 64 << 10
	// waitStep is how often a waiting read rechecks the transcript.
	waitStep = 250 * time.Millisecond
	// maxKnownPaths caps the cache of where transcripts were found.
	maxKnownPaths = 256
	// maxWaiting caps concurrent waiting reads. Past it, a read that would wait
	// is refused (node.ErrBusy), which clients take as a cue to retry later,
	// so clients polling in a loop can neither pile up waits nor spin.
	maxWaiting = 64
	// busyWarnEvery rate-limits the log warning that reads were refused.
	busyWarnEvery = time.Minute
)

// transcriptMiss records a failed fallback scan of projectsDir so repeated
// lookups for a missing session don't rescan every project directory.
type transcriptMiss struct {
	cwd        string
	at         time.Time
	dirModTime time.Time
}

// TranscriptReader reads the transcripts of one Claude config directory,
// and the background work each conversation started with that work's
// transcripts and output. It is safe for concurrent use.
type TranscriptReader struct {
	projectsDir string
	tasksRoot   string
	log         *slog.Logger
	work        *workLogs

	mu     sync.Mutex
	paths  map[string]string         // where each session's transcript was found
	misses map[string]transcriptMiss // recent negative fallback scans by session
	// facts caches each conversation's last facts read, by session (facts.go),
	// reused while its transcript hasn't grown.
	facts map[string]factsRead
	// parked maps job ids to the conversations of the sessions parked on
	// them, as the adapter's last poll found them.
	parked map[string]string
	// copyOf finds attn's copy of a transcript Claude deleted; nil for a
	// reader without copies.
	copyOf func(session string) (harness.TranscriptCopy, error)
	// waiting counts reads waiting for something new; warned is when the log
	// last reported a refusal, in Unix nanoseconds.
	waiting atomic.Int32
	warned  atomic.Int64
}

func NewTranscriptReader(configDir string, log *slog.Logger) *TranscriptReader {
	if log == nil {
		log = slog.Default()
	}
	return &TranscriptReader{
		projectsDir: filepath.Join(configDir, "projects"),
		tasksRoot:   tasksRoot(os.Getuid()),
		log:         log,
		work:        newWorkLogs(),
		paths:       map[string]string{},
		misses:      map[string]transcriptMiss{},
		facts:       map[string]factsRead{},
	}
}

// fileMode is how a file is read as records: a conversation's transcript;
// a subagent's, whose records are all sidechain; or a command's output,
// one record per line.
type fileMode int

const (
	modeConversation fileMode = iota
	modeSidechain
	modeOutput
)

// Read returns the window q asks for of q.SessionID's transcript, or of
// the transcript or output of q.Item, a piece of the conversation's
// background work.
func (t *TranscriptReader) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	out := model.Transcript{SessionID: q.SessionID, Item: q.Item}
	var from cursor
	var err error
	switch given := []string{q.Before, q.After, q.At}; {
	case len(slices.DeleteFunc(given, func(s string) bool { return s == "" })) > 1:
		return out, fmt.Errorf("%w: only one of before, after and at may be given", node.ErrBadCursor)
	case q.Before != "":
		from, err = parseCursor(q.Before)
	case q.After != "":
		from, err = parseCursor(q.After)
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
	var r reading
	kept, found, err := t.readFile(q, func(path string, mode fileMode) (err error) {
		r, err = t.window(ctx, q, path, mode, from, limit)
		return err
	})
	out.KeptAt, out.DeletedAt, out.Missing = kept.KeptAt, kept.DeletedAt, !found
	if err != nil || !found {
		return out, err
	}
	out.Records, out.Updates, out.Start, out.End, out.More, out.Reset = r.records, r.updates, r.start, r.end, r.more, r.reset
	return out, nil
}

// readFile has read read the file q asks for, or attn's copy of a transcript
// Claude deleted, whose times it returns. found is false when there is neither.
func (t *TranscriptReader) readFile(q node.TranscriptQuery, read func(path string, mode fileMode) error) (kept harness.TranscriptCopy, found bool, err error) {
	if !sessionIDShape.MatchString(q.SessionID) {
		return kept, false, nil
	}
	path, mode, err := t.fileOf(q)
	switch {
	case err != nil:
		return kept, false, pathless(err)
	case path != "":
		err = read(path, mode)
	case q.Item == "":
		kept, err = t.readCopy(q.SessionID, func(path string) error { return read(path, mode) })
	default:
		return kept, false, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		if q.Item == "" {
			t.forget(q.SessionID)
		}
		return harness.TranscriptCopy{}, false, nil
	}
	return kept, true, pathless(err)
}

// window reads what q asks of the transcript at path: what came after from,
// waiting for it as q says, the page before from or at the end, or that around
// the record at from's offset.
func (t *TranscriptReader) window(ctx context.Context, q node.TranscriptQuery, path string, mode fileMode, from cursor, limit int) (reading, error) {
	switch {
	case q.At != "":
		return around(path, mode, from.offset, limit)
	case q.After == "":
		return page(path, mode, from, q.Before != "", limit)
	}
	wait := min(max(q.Wait, 0), maxWait)
	if wait > 0 {
		if t.waiting.Add(1) > maxWaiting {
			t.waiting.Add(-1)
			t.warnBusy()
			return reading{}, node.ErrBusy
		}
		defer t.waiting.Add(-1)
	}
	return follow(ctx, path, mode, from, limit, wait)
}

// readCopy reads attn's copy of session's transcript, or fails with
// fs.ErrNotExist when there is none. A copy removed as it is read, for others
// read since, is looked up once more.
func (t *TranscriptReader) readCopy(session string, read func(path string) error) (harness.TranscriptCopy, error) {
	t.mu.Lock()
	copyOf := t.copyOf
	t.mu.Unlock()
	if copyOf == nil {
		return harness.TranscriptCopy{}, fs.ErrNotExist
	}
	for range 2 {
		kept, err := copyOf(session)
		if err != nil {
			return harness.TranscriptCopy{}, err
		}
		if kept.Path == "" {
			break
		}
		if err := read(kept.Path); !errors.Is(err, fs.ErrNotExist) {
			return kept, err
		}
	}
	return harness.TranscriptCopy{}, fs.ErrNotExist
}

// fileOf returns the file q asks to read, and how: the conversation's
// transcript, or its work item's transcript or output; "" when attn can't
// find it.
func (t *TranscriptReader) fileOf(q node.TranscriptQuery) (string, fileMode, error) {
	if q.Item == "" {
		path, err := t.conversation(q.Cwd, q.SessionID)
		return path, modeConversation, err
	}
	if !workID.MatchString(q.Item) {
		return "", modeConversation, nil
	}
	path, mode, err := t.itemFile(q)
	if err != nil || path != "" {
		return path, mode, err
	}
	path, err = t.earlierSubagent(q)
	return path, modeSidechain, err
}

// earlierSubagent returns the transcript of q.Item, a subagent its
// conversation ran before the work attn lists of it; "" for none.
func (t *TranscriptReader) earlierSubagent(q node.TranscriptQuery) (string, error) {
	path, err := t.find(q.Cwd, q.SessionID)
	if err != nil || path == "" {
		return "", err
	}
	dirs, err := subagentDirs(path)
	if err != nil {
		return "", err
	}
	for _, dir := range dirs {
		if file := filepath.Join(dir, subagentPrefix+q.Item+transcriptSuffix); isRegular(file) {
			return file, nil
		}
	}
	return "", nil
}

// warnBusy logs a refused read at most once per busyWarnEvery, so a client
// stuck retrying shows in the log without filling it.
func (t *TranscriptReader) warnBusy() {
	now, last := time.Now().UnixNano(), t.warned.Load()
	if now-last < int64(busyWarnEvery) || !t.warned.CompareAndSwap(last, now) {
		return
	}
	t.log.Warn("transcript reads refused: too many waiting", "max", maxWaiting)
}

// pathless strips the path the os package puts in err: a path under the
// Claude config directory names the user, their project and the session,
// which no log or response may hold.
func pathless(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return fmt.Errorf("%s a transcript: %w", pe.Op, pe.Err)
	}
	if le, ok := errors.AsType[*os.LinkError](err); ok {
		return fmt.Errorf("%s a transcript: %w", le.Op, le.Err)
	}
	return err
}

// find returns where sessionID's transcript is: where it was last found,
// or once that is gone, Claude's directory for cwd, or any project
// directory; "" for nowhere. Negative fallback scans are cached briefly
// (invalidated if projectsDir's mtime changes) so missing sessions don't
// trigger repeated os.ReadDir storms.
func (t *TranscriptReader) find(cwd, sessionID string) (string, error) {
	t.mu.Lock()
	known := t.paths[sessionID]
	t.mu.Unlock()
	if known != "" && isRegular(known) {
		return known, nil
	}
	if p := directTranscriptPath(t.projectsDir, cwd, sessionID); p != "" && isRegular(p) {
		t.remember(sessionID, p)
		return p, nil
	}
	now := time.Now()
	dirMT := dirModTime(t.projectsDir)
	t.mu.Lock()
	miss, hadMiss := t.misses[sessionID]
	t.mu.Unlock()
	if hadMiss && miss.cwd == cwd && now.Sub(miss.at) < locateRetry && miss.dirModTime.Equal(dirMT) {
		return "", nil
	}
	path, err := scanTranscript(t.projectsDir, cwd, sessionID)
	if err != nil {
		return "", err
	}
	if path == "" {
		t.mu.Lock()
		if len(t.misses) >= maxKnownPaths {
			clear(t.misses)
		}
		t.misses[sessionID] = transcriptMiss{cwd: cwd, at: now, dirModTime: dirMT}
		t.mu.Unlock()
		return "", nil
	}
	t.remember(sessionID, path)
	return path, nil
}

func (t *TranscriptReader) remember(sessionID, path string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.paths) >= maxKnownPaths {
		clear(t.paths)
	}
	t.paths[sessionID] = path
	delete(t.misses, sessionID)
}

func (t *TranscriptReader) forgetMiss(sessionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.misses, sessionID)
}

func dirModTime(dir string) time.Time {
	info, err := os.Stat(dir)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// conversation returns sessionID's transcript (find), or, while it has
// none, that of the session that handed it to Claude's background host: a
// job gets no transcript until its first turn copies the conversation into
// one. That path is never cached as sessionID's, so the job's own is read
// as soon as it exists.
func (t *TranscriptReader) conversation(cwd, sessionID string) (string, error) {
	path, err := t.find(cwd, sessionID)
	if err != nil || path != "" {
		return path, err
	}
	from := t.handedFrom(sessionID)
	if from == "" {
		return "", nil
	}
	return t.find(cwd, from)
}

// handedOver records parked, the conversations of sessions parked on
// background jobs by job id, for jobs that have no transcript yet.
func (t *TranscriptReader) handedOver(parked map[string]string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parked = parked
}

// handedFrom returns the conversation of the session parked on the job
// whose conversation is sessionID, or "".
func (t *TranscriptReader) handedFrom(sessionID string) string {
	if !sessionIDShape.MatchString(sessionID) {
		return ""
	}
	t.mu.Lock()
	from := t.parked[sessionID[:8]]
	t.mu.Unlock()
	if from == sessionID || !sessionIDShape.MatchString(from) {
		return ""
	}
	return from
}

func (t *TranscriptReader) forget(sessionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.paths, sessionID)
	delete(t.misses, sessionID)
}

// cursor is a place in a transcript: the start of a line, in the file it
// was made from.
type cursor struct {
	file   uint64
	offset int64
}

func (c cursor) String() string {
	return strconv.FormatUint(c.file, 36) + "." + strconv.FormatInt(c.offset, 10)
}

func parseCursor(s string) (cursor, error) {
	file, offset, ok := strings.Cut(s, ".")
	f, ferr := strconv.ParseUint(file, 36, 64)
	o, oerr := strconv.ParseInt(offset, 10, 64)
	if !ok || ferr != nil || oerr != nil || o < 0 {
		return cursor{}, fmt.Errorf("%w: %q", node.ErrBadCursor, s)
	}
	return cursor{file: f, offset: o}, nil
}

// recordOffset is where the line of the record with this id starts (parser.id).
func recordOffset(id string) (int64, error) {
	line, place, ok := strings.Cut(id, ".")
	offset, oerr := strconv.ParseInt(line, 10, 64)
	_, perr := strconv.ParseUint(place, 10, 32)
	if !ok || oerr != nil || perr != nil || offset < 0 {
		return 0, fmt.Errorf("%w: %q is no record's id", node.ErrBadCursor, id)
	}
	return offset, nil
}

// fileID tells a file from another that took its name: its inode.
func fileID(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

// reading is the result of a transcript read: records oldest first,
// earlier records that changed, the cursors around it, and whether more
// follows already.
type reading struct {
	records, updates []model.Record
	start, end       string
	more, reset      bool
}

// transcriptFile is an open transcript as one read sees it, read as mode
// says.
type transcriptFile struct {
	f    *os.File
	mode fileMode
	id   uint64
	size int64
	buf  []byte
	// gone, if set, is asked before each block that lines reads on, and its
	// error ends it: a line can go on for gigabytes.
	gone func() error
}

func openTranscript(path string, mode fileMode) (*transcriptFile, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &transcriptFile{f: f, mode: mode, id: fileID(info), size: info.Size()}, nil
}

func (tf *transcriptFile) close() { tf.f.Close() }

func (tf *transcriptFile) at(offset int64) string {
	return cursor{file: tf.id, offset: offset}.String()
}

// page returns the records before c, or the end's without one (!before):
// up to limit, or as many as pageBudget and scanBytes allow. A cursor of a
// replaced file, or past its end, is answered with the end, reset.
func page(path string, mode fileMode, c cursor, before bool, limit int) (reading, error) {
	tf, err := openTranscript(path, mode)
	if err != nil {
		return reading{}, err
	}
	defer tf.close()
	end, err := tf.complete(0)
	if err != nil {
		return reading{}, err
	}
	var r reading
	if before {
		ok, err := tf.valid(c, end)
		if err != nil {
			return reading{}, err
		}
		if ok {
			end = c.offset
		} else {
			r.reset = true
		}
	}
	w, err := tf.back(end, limit)
	if err != nil {
		return reading{}, err
	}
	if err := tf.resolve(w, end); err != nil {
		return reading{}, err
	}
	r.records = w.records
	if w.start > 0 {
		r.start = tf.at(w.start)
	}
	if !before || r.reset {
		r.end = tf.at(end)
	}
	return r, nil
}

// around returns up to limit records on both sides of offset, where a record's
// line starts, or the end's, reset, when the file has no line there.
func around(path string, mode fileMode, offset int64, limit int) (reading, error) {
	tf, err := openTranscript(path, mode)
	if err != nil {
		return reading{}, err
	}
	defer tf.close()
	end, err := tf.complete(0)
	if err != nil {
		return reading{}, err
	}
	switch ok, err := tf.valid(cursor{file: tf.id, offset: offset}, end-1); {
	case err != nil:
		return reading{}, err
	case !ok:
		r, err := page(path, mode, cursor{}, false, limit)
		r.reset = true
		return r, err
	}
	before, err := tf.back(offset, max(limit/2, 1))
	if err != nil {
		return reading{}, err
	}
	if err := tf.resolve(before, offset); err != nil {
		return reading{}, err
	}
	after, stopped, err := tf.forward(offset, max(limit-len(before.records), 1))
	if err != nil {
		return reading{}, err
	}
	if err := tf.resolve(after, stopped); err != nil {
		return reading{}, err
	}
	r := reading{records: slices.Concat(before.records, after.records), end: tf.at(stopped), more: stopped < end}
	if before.start > 0 {
		r.start = tf.at(before.start)
	}
	return r, nil
}

// follow returns what came after c: the records of lines written since,
// and records before c whose tool calls got results, waiting up to wait
// for any. A cursor of a replaced or truncated file is answered with its
// end, reset.
func follow(ctx context.Context, path string, mode fileMode, c cursor, limit int, wait time.Duration) (reading, error) {
	deadline := time.Now().Add(wait)
	for {
		r, grew, err := followOnce(path, mode, c, limit)
		if err != nil || grew || !time.Now().Before(deadline) {
			return r, err
		}
		if err := sleep(ctx, min(waitStep, time.Until(deadline))); err != nil {
			return reading{}, err
		}
	}
}

// followOnce reads what came after c once; grew says there was something
// to read, or the cursor no longer fits the file.
func followOnce(path string, mode fileMode, c cursor, limit int) (reading, bool, error) {
	tf, err := openTranscript(path, mode)
	if err != nil {
		return reading{}, false, err
	}
	defer tf.close()
	if tf.id != c.file || tf.size < c.offset {
		r, err := page(path, mode, cursor{}, false, limit)
		r.reset = true
		return r, true, err
	}
	end, err := tf.complete(c.offset)
	if err != nil {
		return reading{}, false, err
	}
	switch ok, err := tf.valid(c, end); {
	case err != nil:
		return reading{}, false, err
	case !ok:
		r, err := page(path, mode, cursor{}, false, limit)
		r.reset = true
		return r, true, err
	}
	if end == c.offset {
		return reading{end: c.String()}, false, nil
	}
	w, stopped, err := tf.forward(c.offset, limit)
	if err != nil {
		return reading{}, false, err
	}
	updates, err := tf.earlier(w.orphans, c.offset)
	if err != nil {
		return reading{}, false, err
	}
	return reading{records: w.records, updates: updates, end: tf.at(stopped), more: stopped < end}, true, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// complete returns where the transcript's last complete line ends, at or
// after from: a line still being written isn't read until its newline is.
func (tf *transcriptFile) complete(from int64) (int64, error) {
	buf := make([]byte, blockBytes)
	for end := tf.size; end > from; {
		start := max(from, end-blockBytes)
		n, err := tf.f.ReadAt(buf[:end-start], start)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return from, nil
}

// valid reports whether c is a place in this file: its file, at a line's
// start, no further than end.
func (tf *transcriptFile) valid(c cursor, end int64) (bool, error) {
	if c.file != tf.id || c.offset > end {
		return false, nil
	}
	if c.offset == 0 {
		return true, nil
	}
	var b [1]byte
	if _, err := tf.f.ReadAt(b[:], c.offset-1); err != nil {
		return false, err
	}
	return b[0] == '\n', nil
}

// window gathers records, oldest first, each with its tool call's id ("" if
// not a call), and the results read whose calls aren't among them.
type window struct {
	records []model.Record
	ids     []string
	orphans map[string]model.ToolResult
	start   int64 // where the earliest line read begins
	budget  int
}

func newWindow(start int64) *window {
	return &window{orphans: map[string]model.ToolResult{}, start: start, budget: pageBudget}
}

// spend charges r to the window's budget, reporting whether any is left.
func (w *window) spend(r model.Record) bool {
	w.budget -= len(r.Text)
	if r.Tool != nil {
		w.budget -= len(r.Tool.Input)
		if r.Tool.Result != nil {
			for _, l := range r.Tool.Result.Head {
				w.budget -= len(l)
			}
		}
	}
	return w.budget > 0
}

// unanswered returns the window's tool calls without a result yet, by id,
// with their positions.
func (w *window) unanswered() map[string]int {
	open := map[string]int{}
	for i, id := range w.ids {
		if id != "" && w.records[i].Tool.Result == nil {
			open[id] = i
		}
	}
	return open
}

func (w *window) answer(i int, r model.ToolResult) { w.records[i].Tool.Result = &r }

// back gathers records before end, walking back a line at a time, up to
// limit, within the budget and scanBytes. A result whose call lies before
// where it stops is left out: the call's own page shows it.
func (tf *transcriptFile) back(end int64, limit int) (*window, error) {
	w := newWindow(end)
	var lines []entries // newest line first
	pending := map[string]model.ToolResult{}
	count := 0
	err := tf.lines(end, true, func(start, stop int64) (bool, error) {
		e, err := tf.entries(start, stop)
		if err != nil {
			return false, err
		}
		w.start = start
		maps.Copy(pending, e.results)
		spent := false
		for i, r := range e.records {
			if res, ok := pending[e.callIDs[i]]; ok && e.callIDs[i] != "" {
				r.Tool.Result = &res // the record's call, shared with e's
				delete(pending, e.callIDs[i])
			}
			spent = !w.spend(r) || spent
		}
		lines = append(lines, e)
		count += len(e.records)
		return count < limit && !spent && end-start < scanBytes, nil
	})
	for _, l := range slices.Backward(lines) {
		w.records = append(w.records, l.records...)
		w.ids = append(w.ids, l.callIDs...)
	}
	return w, err
}

// forward gathers the records of the complete lines from from, up to limit,
// within the budget and scanBytes, returning where it stopped. A result
// whose call is before from is an orphan, for earlier to match.
func (tf *transcriptFile) forward(from int64, limit int) (*window, int64, error) {
	w := newWindow(from)
	calls := map[string]int{}
	stopped := from
	err := tf.lines(from, false, func(start, stop int64) (bool, error) {
		e, err := tf.entries(start, stop)
		if err != nil {
			return false, err
		}
		stopped = stop
		for id, r := range e.results {
			if i, ok := calls[id]; ok {
				w.answer(i, r)
				delete(calls, id)
				continue
			}
			w.orphans[id] = r
		}
		spent := false
		for i, r := range e.records {
			if id := e.callIDs[i]; id != "" {
				calls[id] = len(w.records)
			}
			w.records = append(w.records, r)
			w.ids = append(w.ids, e.callIDs[i])
			spent = !w.spend(r) || spent
		}
		return len(w.records) < limit && !spent && stop-from < scanBytes, nil
	})
	return w, stopped, err
}

// resolve fills w's unanswered calls with results written after end,
// within callReach of it.
func (tf *transcriptFile) resolve(w *window, end int64) error {
	open := w.unanswered()
	if len(open) == 0 {
		return nil
	}
	return tf.lines(end, false, func(start, stop int64) (bool, error) {
		e, err := tf.entries(start, stop)
		if err != nil {
			return false, err
		}
		for id, r := range e.results {
			if i, ok := open[id]; ok {
				w.answer(i, r)
				delete(open, id)
			}
		}
		return len(open) > 0 && stop-end < callReach, nil
	})
}

// earlier returns the tool calls before from that orphans (results read
// after it) answer, each with its result: within callReach of from, oldest
// first.
func (tf *transcriptFile) earlier(orphans map[string]model.ToolResult, from int64) ([]model.Record, error) {
	if len(orphans) == 0 {
		return nil, nil
	}
	var out []model.Record
	err := tf.lines(from, true, func(start, stop int64) (bool, error) {
		e, err := tf.entries(start, stop)
		if err != nil {
			return false, err
		}
		for i, r := range slices.Backward(e.records) {
			if res, ok := orphans[e.callIDs[i]]; ok && e.callIDs[i] != "" {
				r.Tool.Result = &res
				out = append(out, r)
				delete(orphans, e.callIDs[i])
			}
		}
		return len(orphans) > 0 && from-start < callReach, nil
	})
	slices.Reverse(out)
	return out, err
}

// lines visits the complete lines from at, back to the file's start (back)
// or on to its end, each as [start, stop) with stop just past its newline,
// until visit says to stop.
func (tf *transcriptFile) lines(at int64, back bool, visit func(start, stop int64) (bool, error)) error {
	buf := make([]byte, blockBytes)
	if back {
		lineEnd := at
		for search := at - 1; search > 0; {
			from := max(0, search-blockBytes)
			n, err := tf.f.ReadAt(buf[:search-from], from)
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			for i := n - 1; i >= 0; i-- {
				if buf[i] != '\n' {
					continue
				}
				start := from + int64(i) + 1
				if ok, err := visit(start, lineEnd); err != nil || !ok {
					return err
				}
				lineEnd = start
			}
			search = from
		}
		if lineEnd > 0 {
			_, err := visit(0, lineEnd)
			return err
		}
		return nil
	}
	start := at
	for pos := at; pos < tf.size; {
		if tf.gone != nil {
			if err := tf.gone(); err != nil {
				return err
			}
		}
		n, err := tf.f.ReadAt(buf[:min(blockBytes, tf.size-pos)], pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for i := range n {
			if buf[i] != '\n' {
				continue
			}
			stop := pos + int64(i) + 1
			if ok, err := visit(start, stop); err != nil || !ok {
				return err
			}
			start = stop
		}
		pos += int64(n)
		if n == 0 {
			break
		}
	}
	return nil
}

// entries returns what the line [start, stop) holds, reading no more than
// needed: first its prefix, which skips most of Claude's bookkeeping
// records; then the whole line, or past decodeBytes, enough for a tool
// result's call.
func (tf *transcriptFile) entries(start, stop int64) (entries, error) {
	size := stop - start
	if tf.mode == modeOutput {
		return tf.output(start, size)
	}
	n := min(size, prefixBytes)
	prefix, err := tf.read(start, n)
	if err != nil || skipped(prefix) {
		return entries{}, err
	}
	switch {
	case size > decodeBytes:
		line, err := tf.read(start, peekBytes)
		if err != nil {
			return entries{}, err
		}
		return parseLine(line, start, size-1, tf.mode == modeSidechain), nil
	case size > n:
		if prefix, err = tf.read(start, size); err != nil {
			return entries{}, err
		}
	}
	return parseLine(bytes.TrimSuffix(prefix, []byte("\n")), start, size-1, tf.mode == modeSidechain), nil
}

// output returns the command output line [start, start+size) as a record,
// as far as a record holds; of a line longer than decodeBytes, its first
// peekBytes, cut short.
func (tf *transcriptFile) output(start, size int64) (entries, error) {
	n := size
	if size > decodeBytes {
		n = peekBytes
	}
	b, err := tf.read(start, n)
	if err != nil {
		return entries{}, err
	}
	return outputOf(b, start, n < size), nil
}

// outputOf is the line of output that starts at start and whose first bytes b
// are, which cut says it goes on past, as a record.
func outputOf(b []byte, start int64, cut bool) entries {
	text, over := textutil.Text(string(bytes.TrimSuffix(b, []byte("\n"))), recordRunes)
	var out entries
	out.add(model.Record{ID: fmt.Sprintf("%d.0", start), Kind: model.RecordOutput, Text: text, Cut: cut || over}, "")
	return out
}

// read returns n bytes from start, in a buffer the next read reuses.
func (tf *transcriptFile) read(start, n int64) ([]byte, error) {
	if int64(cap(tf.buf)) < n {
		tf.buf = make([]byte, n)
	}
	b := tf.buf[:n]
	m, err := tf.f.ReadAt(b, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return b[:m], nil
}

// skipped reports whether a line's prefix shows a record Claude keeps for
// itself: one whose type comes first (ai-title, mode, last-prompt,
// snapshots…), or an attachment other than a prompt typed while Claude
// worked.
func skipped(prefix []byte) bool {
	if rest, ok := bytes.CutPrefix(prefix, []byte(`{"type":"`)); ok {
		for _, t := range []string{"user", "assistant", "system", "attachment"} {
			if bytes.HasPrefix(rest, []byte(t+`"`)) {
				return false
			}
		}
		return len(rest) > 0 && bytes.IndexByte(rest, '"') >= 0
	}
	if _, rest, ok := bytes.Cut(prefix, []byte(`"attachment":{"type":"`)); ok {
		return !bytes.HasPrefix(rest, []byte(`queued_command"`)) && bytes.IndexByte(rest, '"') >= 0
	}
	return false
}
