package tokens

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// unit is the size of one response in a fake file; a read takes whole ones.
const unit = 100

// fakeFile is a fake harness's file: its conversation, whether it is a
// subagent's, its inode, its response count, and the bytes of an unfinished
// last line (tail).
type fakeFile struct {
	session   string
	subagents bool
	inode     uint64
	responses int64
	tail      int64
}

// fakeTokens is a harness whose files a test sets, all responses on one
// day. It notes each conversation's listings and each path's reads; err,
// when set, fails every listing, and readErr every read of a file.
type fakeTokens struct {
	mu    sync.Mutex
	files map[string]fakeFile
	lists map[string]int
	reads map[string]int
	err   map[string]error
	// readErr is by path. errSlow stands for a read that took too long to come
	// further, and is no failure.
	readErr map[string]error
}

var errSlow = errors.New("too slow")

func (f *fakeTokens) TokenFiles(sessionID, _ string) ([]harness.TokenFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists[sessionID]++
	if err := f.err[sessionID]; err != nil {
		return nil, err
	}
	var out []harness.TokenFile
	for path, file := range f.files {
		if file.session == sessionID {
			out = append(out, harness.TokenFile{Path: path, Subagents: file.subagents, Device: 1, Inode: file.inode, Size: file.responses*unit + file.tail})
		}
	}
	slices.SortFunc(out, func(a, b harness.TokenFile) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

func (f *fakeTokens) ReadTokens(_ string, tf harness.TokenFile, from harness.TokenPlace, _ *time.Location, maxBytes int64) (harness.TokenRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[tf.Path]++
	file := f.files[tf.Path]
	switch err := f.readErr[tf.Path]; {
	case errors.Is(err, errSlow):
		from.Device, from.Inode = tf.Device, tf.Inode
		return harness.TokenRead{Place: from}, nil
	case err != nil:
		return harness.TokenRead{}, err
	}
	if from != (harness.TokenPlace{}) && (from.Inode != file.inode || from.Offset > file.responses*unit) {
		return harness.TokenRead{}, harness.ErrPlaceNotOfFile
	}
	n := min(file.responses-from.Offset/unit, max(1, maxBytes/unit))
	place := harness.TokenPlace{Device: 1, Inode: file.inode, Offset: from.Offset + n*unit, LastResponse: "msg", LastOutput: 1, Skipped: from.Skipped}
	read := harness.TokenRead{Place: place, Unfinished: file.tail > 0 && place.Offset == file.responses*unit}
	if n > 0 {
		read.Days = []harness.TokenDay{{Day: "2026-10-05", Model: "claude-opus-5-5", Responses: n, Output: 10 * n}}
	}
	if !file.subagents {
		read.Totals = []harness.TokenTotal{{Process: 1, CostUSD: float64(from.Offset/unit + n), Output: from.Offset/unit + n}}
	}
	return read, nil
}

func (f *fakeTokens) set(path string, file fakeFile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = file
}

func (f *fakeTokens) remove(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, path)
}

func (f *fakeTokens) readsOf(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[path]
}

func (f *fakeTokens) listsOf(session string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists[session]
}

func (f *fakeTokens) fail(session string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err[session] = err
}

// fixture is a store with agents on this host (one of a harness that
// doesn't record tokens) and on another host, and a reader through a fake
// harness.
type fixture struct {
	db     *sqlite.DB
	h      *fakeTokens
	reader *Reader
	now    time.Time
	log    *bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := sqlitetest.Open(t)
	agents := []store.Agent{
		{ID: "a-1", Host: model.HostLocal, Harness: "claude", Cwd: "/p/one", Kind: model.KindInteractive, TitleSource: model.TitleFromAITitle},
		{ID: "a-2", Host: model.HostLocal, Harness: "other", Cwd: "/p/two", Kind: model.KindInteractive, TitleSource: model.TitleFromAITitle},
		{ID: "a-3", Host: "box", Harness: "claude", Cwd: "/p/three", Kind: model.KindInteractive, TitleSource: model.TitleFromAITitle},
	}
	err := db.Write(t.Context(), func(tx store.Tx) error {
		for i, a := range agents {
			a.Intent = store.Intent{Kind: model.IntentActive}
			if err := tx.PutAgent(a); err != nil {
				return err
			}
			if err := tx.PutConversation("s-"+a.ID[2:], a.ID, time.UnixMilli(int64(i))); err != nil {
				return err
			}
		}
		return tx.PutConversation("s-1b", "a-1", time.UnixMilli(10))
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeTokens{files: map[string]fakeFile{
		"/t/s-1.jsonl":                   {session: "s-1", inode: 11, responses: 3},
		"/t/s-1/subagents/agent-x.jsonl": {session: "s-1", subagents: true, inode: 12, responses: 2},
		"/t/s-2.jsonl":                   {session: "s-2", inode: 21, responses: 5},
		"/t/s-3.jsonl":                   {session: "s-3", inode: 31, responses: 5},
	}, lists: map[string]int{}, reads: map[string]int{}, err: map[string]error{}, readErr: map[string]error{}}
	f := &fixture{db: db, h: h, now: time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC), log: &bytes.Buffer{}}
	f.reader = f.newReader(0)
	return f
}

// newReader returns a fresh reader of f's store, as at daemon start.
func (f *fixture) newReader(passBytes int64) *Reader {
	return New(Options{
		Store: f.db, Harnesses: map[string]harness.Tokens{"claude": f.h}, Host: model.HostLocal, Loc: time.UTC,
		Now: func() time.Time { return f.now }, Log: slog.New(slog.NewTextHandler(f.log, nil)), PassBytes: passBytes,
	})
}

func (f *fixture) tokens(t *testing.T) []store.Tokens {
	t.Helper()
	got, err := f.db.Tokens(t.Context(), "2026-10-01", "2026-10-31")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A pass reads every file of this host's token-recording conversations and
// keeps their tokens, Claude's totals and its position; the next reads only
// what grew; a fresh reader resumes from the kept positions, counting
// nothing twice.
func TestPass(t *testing.T) {
	f := newFixture(t)
	if behind := f.reader.Pass(t.Context()); behind {
		t.Error("a pass with room for everything left files behind")
	}
	want := []store.Tokens{
		{SessionID: "s-1", Day: "2026-10-05", Model: "claude-opus-5-5", Responses: 3, Output: 30},
		{SessionID: "s-1", Day: "2026-10-05", Model: "claude-opus-5-5", Subagents: true, Responses: 2, Output: 20},
	}
	if got := f.tokens(t); !slices.Equal(got, want) {
		t.Errorf("tokens %+v, want %+v", got, want)
	}
	if f.h.readsOf("/t/s-2.jsonl") != 0 || f.h.readsOf("/t/s-3.jsonl") != 0 {
		t.Error("read a conversation of another harness, or another host")
	}
	st := f.reader.Status()
	if st.Files != 2 || st.FilesBehind != 0 || st.LastPassAt != f.now || st.LastError != "" {
		t.Errorf("status %+v", st)
	}
	f.reader.Pass(t.Context())
	if n := f.h.readsOf("/t/s-1.jsonl"); n != 1 {
		t.Errorf("a file that didn't grow was read %d times", n)
	}
	f.h.set("/t/s-1.jsonl", fakeFile{session: "s-1", inode: 11, responses: 5})
	f.newReader(0).Pass(t.Context())
	want[0].Responses, want[0].Output = 5, 50
	if got := f.tokens(t); !slices.Equal(got, want) {
		t.Errorf("after it grew, read afresh: %+v, want %+v", got, want)
	}
	totals, err := f.db.ClaudeTotals(t.Context(), []string{"s-1"})
	if err != nil || len(totals) != 1 || totals[0].CostUSD != 5 || !totals[0].ReadAt.Equal(f.now) {
		t.Errorf("totals %+v, %v; want the newest", totals, err)
	}
}

// A pass reads its budget's worth and reports files left behind; the next
// reads on.
func TestPassBudget(t *testing.T) {
	f := newFixture(t)
	r := f.newReader(2 * unit)
	if behind := r.Pass(t.Context()); !behind {
		t.Error("a pass past its budget left nothing behind")
	}
	st := r.Status()
	if st.FilesBehind != 2 || st.BytesBehind != unit+2*unit {
		t.Errorf("status after the first pass %+v; want both files behind, 3 responses' bytes", st)
	}
	for range 3 {
		r.Pass(t.Context())
	}
	if st := r.Status(); st.FilesBehind != 0 || st.BytesBehind != 0 {
		t.Errorf("status after reading on %+v", st)
	}
	var responses int64
	for _, tk := range f.tokens(t) {
		responses += tk.Responses
	}
	if responses != 5 {
		t.Errorf("%d responses counted, want each of the 5 once", responses)
	}
}

// A file replaced (another inode, or shorter than the reader's place)
// has its conversation's tokens and places dropped and read again from
// the start; a file gone has its place dropped.
func TestPassReplacedAndGone(t *testing.T) {
	f := newFixture(t)
	f.reader.Pass(t.Context())
	f.h.set("/t/s-1.jsonl", fakeFile{session: "s-1", inode: 99, responses: 1})
	f.h.remove("/t/s-1/subagents/agent-x.jsonl")
	f.reader.Pass(t.Context())
	want := []store.Tokens{{SessionID: "s-1", Day: "2026-10-05", Model: "claude-opus-5-5", Responses: 1, Output: 10}}
	if got := f.tokens(t); !slices.Equal(got, want) {
		t.Errorf("after the transcript was replaced and the subagent's file went: %+v, want %+v", got, want)
	}
	reads, err := f.db.TranscriptReads(t.Context())
	if err != nil || len(reads) != 1 || reads[0].Inode != 99 || reads[0].Offset != unit {
		t.Errorf("places %+v, %v; want the new transcript's alone", reads, err)
	}
	totals, _ := f.db.ClaudeTotals(t.Context(), []string{"s-1"})
	if len(totals) != 1 || totals[0].CostUSD != 1 {
		t.Errorf("totals %+v; want the new file's", totals)
	}
}

// A conversation with no transcript is looked for again only after a while.
// A read error shows in the status with its conversation and is logged
// once: a clean pass clears it, and its return is logged again.
func TestPassMissingAndFailing(t *testing.T) {
	f := newFixture(t)
	denied := errors.New("read a transcript: permission denied")
	f.h.fail("s-1b", denied)
	f.h.remove("/t/s-1.jsonl")
	f.h.remove("/t/s-1/subagents/agent-x.jsonl")
	f.reader.Pass(t.Context())
	f.h.set("/t/s-1.jsonl", fakeFile{session: "s-1", inode: 11, responses: 1})
	f.reader.Pass(t.Context())
	if n := f.h.readsOf("/t/s-1.jsonl"); n != 0 {
		t.Errorf("a conversation with no transcript was looked for again at once: %d reads", n)
	}
	f.now = f.now.Add(lookAgain + time.Second)
	f.reader.Pass(t.Context())
	if n := f.h.readsOf("/t/s-1.jsonl"); n != 1 {
		t.Errorf("after a while, %d reads; want it found", n)
	}
	st := f.reader.Status()
	if st.LastError != "read a transcript: permission denied" || st.ErrorSession != "s-1b" {
		t.Errorf("status %+v", st)
	}
	if n := strings.Count(f.log.String(), "level=WARN"); n != 1 {
		t.Errorf("%d warnings logged, want one:\n%s", n, f.log.String())
	}
	f.h.fail("s-1b", nil)
	f.reader.Pass(t.Context())
	if st := f.reader.Status(); st.LastError != "" || st.ErrorSession != "" {
		t.Errorf("status after a pass without the error %+v; want it cleared", st)
	}
	f.h.fail("s-1b", denied)
	f.now = f.now.Add(lookAgain + time.Second)
	f.reader.Pass(t.Context())
	if n := strings.Count(f.log.String(), "level=WARN"); n != 2 {
		t.Errorf("%d warnings logged, want the error's return logged again:\n%s", n, f.log.String())
	}
}

// A failure names the conversation it is of. One that says it is another's, or none's,
// names that one and is logged once, however many conversations meet it, and again
// when it is back after a pass without it. Any other is of the conversation that was
// read.
func TestPassNamesWhatFailed(t *testing.T) {
	denied := errors.New("read a transcript: permission denied")
	for _, tt := range []struct {
		name    string
		err     error
		session string
		logged  []string
	}{
		{"its own", denied, "s-1b", []string{"s-1", "s-1b"}},
		{"another's", &harness.TokensError{SessionID: "s-9", Err: denied}, "s-9", []string{"s-9"}},
		{"none's", fmt.Errorf("wrapped: %w", &harness.TokensError{Err: denied}), "", []string{`""`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			pass := func(err error) {
				f.h.fail("s-1", err)
				f.h.fail("s-1b", err)
				f.now = f.now.Add(lookAgain + time.Second)
				f.reader.Pass(t.Context())
			}
			logged := func(times int) {
				t.Helper()
				var want strings.Builder
				for range times {
					for _, s := range tt.logged {
						fmt.Fprintf(&want, "level=WARN msg=\"the token reader couldn't read a conversation's files\" session=%s err=%q\n", s, tt.err)
					}
				}
				if got := regexp.MustCompile(`(?m)^time=\S+ `).ReplaceAllString(f.log.String(), ""); got != want.String() {
					t.Errorf("logged\n%swant\n%s", got, want.String())
				}
			}
			pass(tt.err)
			pass(tt.err)
			if st := f.reader.Status(); st.LastError != tt.err.Error() || st.ErrorSession != tt.session {
				t.Errorf("status %+v", st)
			}
			logged(1)
			pass(nil)
			if st := f.reader.Status(); st.LastError != "" || st.ErrorSession != "" {
				t.Errorf("after a pass without it, status %+v", st)
			}
			pass(tt.err)
			logged(2)
		})
	}
}

// A failure is logged once however often a pass doesn't get to it, for lack of budget
// or of time, and again when it is back after a pass that got to everything.
func TestPassRemembersWhatItLeftOut(t *testing.T) {
	denied := errors.New("read a transcript: permission denied")
	const failing, large = "/t/s-1b.jsonl", "/t/s-1.jsonl"
	for name, err := range map[string]error{
		"its own":   denied,
		"another's": &harness.TokensError{SessionID: "s-9", Err: denied},
		"none's":    &harness.TokensError{Err: denied},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.reader = f.newReader(unit)
			f.h.set(failing, fakeFile{session: "s-1b", inode: 13, responses: 1})
			size := int64(3)
			round := func(err error) {
				t.Helper()
				size += 3
				f.h.set(large, fakeFile{session: "s-1", inode: 11, responses: size})
				before := f.h.readsOf(failing)
				f.h.readErr[failing] = err
				f.reader.Pass(t.Context())
				if f.h.readsOf(failing) != before {
					t.Fatal("the budget was enough for both")
				}
				for range 10 {
					f.reader.Pass(t.Context())
				}
				if f.h.readsOf(failing) == before {
					t.Fatal("no pass got to it")
				}
			}
			logged := func(want int) {
				t.Helper()
				if n := strings.Count(f.log.String(), "level=WARN"); n != want {
					t.Errorf("%d warnings logged, want %d:\n%s", n, want, f.log.String())
				}
			}
			round(err)
			round(err)
			round(errSlow)
			round(err)
			logged(1)
			round(nil)
			f.h.set(failing, fakeFile{session: "s-1b", inode: 13, responses: 2})
			round(err)
			logged(2)
		})
	}
}

// A missing conversation waits lookAgain, doubling up to a day; one attn
// read before, whose files Claude deleted, waits a day at once.
func TestNextLook(t *testing.T) {
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	p := pass{kept: map[string]bool{"s-read": true}}
	for _, tt := range []struct {
		name    string
		session string
		last    look
		looked  bool
		want    time.Duration
	}{
		{"the first time", "s-new", look{}, false, lookAgain},
		{"again", "s-new", look{wait: lookAgain}, true, 2 * lookAgain},
		{"at most a day", "s-new", look{wait: 16 * time.Hour}, true, lookAtMost},
		{"read, its files gone", "s-read", look{}, false, lookAtMost},
	} {
		if got := p.nextLook(tt.session, tt.last, tt.looked, now); got.wait != tt.want || !got.at.Equal(now.Add(tt.want)) {
			t.Errorf("%s: %+v; want %v on", tt.name, got, tt.want)
		}
	}
}

// A conversation attn read whose files are gone is looked for again a day
// later, never at daemon start, and its tokens stay.
func TestPassGoneConversation(t *testing.T) {
	f := newFixture(t)
	f.reader.Pass(t.Context())
	f.h.remove("/t/s-1.jsonl")
	f.h.remove("/t/s-1/subagents/agent-x.jsonl")
	f.reader.Pass(t.Context())
	lists := f.h.listsOf("s-1")
	f.now = f.now.Add(lookAgain + time.Second)
	f.reader.Pass(t.Context())
	afresh := f.newReader(0)
	afresh.Pass(t.Context())
	if n := f.h.listsOf("s-1"); n != lists {
		t.Errorf("looked for %d more times within the day, a daemon's start among them; want none", n-lists)
	}
	f.now = f.now.Add(lookAtMost)
	afresh.Pass(t.Context())
	if n := f.h.listsOf("s-1"); n != lists+1 {
		t.Errorf("looked for %d more times a day on; want once", n-lists)
	}
	if len(f.tokens(t)) != 2 {
		t.Errorf("tokens %+v; want them kept", f.tokens(t))
	}
}

// A file whose last line has no newline yet isn't behind, and isn't reread
// until it changes; once the line ends, it is read.
func TestPassUnfinishedLine(t *testing.T) {
	f := newFixture(t)
	f.h.set("/t/s-1.jsonl", fakeFile{session: "s-1", inode: 11, responses: 3, tail: 10})
	for range 3 {
		if behind := f.reader.Pass(t.Context()); behind {
			t.Error("a file whose last line is unfinished left behind")
		}
	}
	if st := f.reader.Status(); st.FilesBehind != 0 || st.BytesBehind != 0 {
		t.Errorf("status %+v; want nothing behind", st)
	}
	if n := f.h.readsOf("/t/s-1.jsonl"); n != 1 {
		t.Errorf("an unfinished line unchanged read %d times; want once", n)
	}
	f.h.set("/t/s-1.jsonl", fakeFile{session: "s-1", inode: 11, responses: 4})
	f.reader.Pass(t.Context())
	if got := f.tokens(t); len(got) == 0 || got[0].Responses != 4 {
		t.Errorf("tokens %+v; want the line, ended, read", got)
	}
}

func TestRun(t *testing.T) {
	f := newFixture(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			f.reader.Run(ctx)
			close(done)
		}()
		synctest.Wait()
		if f.h.readsOf("/t/s-1.jsonl") != 1 {
			t.Fatal("no pass at once")
		}
		f.h.set("/t/s-1.jsonl", fakeFile{session: "s-1", inode: 11, responses: 4})
		time.Sleep(passEvery - time.Second)
		synctest.Wait()
		if n := f.h.readsOf("/t/s-1.jsonl"); n != 1 {
			t.Fatalf("%d reads before passEvery", n)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if n := f.h.readsOf("/t/s-1.jsonl"); n != 2 {
			t.Fatalf("%d reads at passEvery, want 2", n)
		}
		cancel()
		<-done
	})
}
