package transcripts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

const day = 24 * time.Hour

var t0 = time.Date(2026, 11, 29, 15, 0, 0, 0, time.Local)

// fixture is a keeper over a made-up Claude home, its own folder and a fresh
// attn.db, with the clock, the setting, the disk's free space and the
// conversations the test's to set.
type fixture struct {
	t       *testing.T
	k       *Keeper
	db      *sqlite.DB
	config  string // Claude's home
	dir     string // the copies'
	now     time.Time
	set     model.TranscriptsSetting
	unread  bool // the setting isn't read yet
	free    int64
	convs   []state.LocalConversation
	convErr error
	notes   map[string]state.TranscriptNote
	log     bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, db: sqlitetest.Open(t), config: t.TempDir(), dir: filepath.Join(t.TempDir(), "transcripts"), now: t0, free: 1 << 40}
	f.start()
	return f
}

// start makes a new keeper over the same folders and records, tidied as a
// starting daemon does.
func (f *fixture) start() {
	f.t.Helper()
	f.k = New(Options{
		Store: f.db, Harness: "claude",
		Files: claude.New(claude.Config{ConfigDir: f.config, ManagedDir: filepath.Join(f.config, "managed"), Log: slog.New(slog.DiscardHandler)}),
		Dir:   f.dir, OpenDir: filepath.Join(f.dir, "open"),
		Conversations: func() ([]state.LocalConversation, error) { return f.convs, f.convErr },
		Note:          func(n map[string]state.TranscriptNote) { f.notes = n },
		Setting:       func() (model.TranscriptsSetting, bool) { return f.set, !f.unread },
		Free:          func(string) (int64, error) { return f.free, nil },
		Now:           func() time.Time { return f.now },
		Log:           slog.New(slog.NewTextHandler(&f.log, nil)),
	})
	if err := f.k.Tidy(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

// session is the n-th conversation's id, and agentOf its agent's.
func session(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
func agentOf(n int) string { return fmt.Sprintf("a-%012d", n) }

// conv adds the n-th conversation, its agent's current one, begun, on the
// board, as change has it.
func (f *fixture) conv(n int, change func(*state.LocalConversation)) state.LocalConversation {
	f.t.Helper()
	c := state.LocalConversation{SessionID: session(n), AgentID: agentOf(n), Harness: "claude", Cwd: "/w/app", Current: true, Begun: true, OnBoard: true}
	if change != nil {
		change(&c)
	}
	f.convs = append(f.convs, c)
	a := store.Agent{ID: c.AgentID, Harness: "claude", Host: "local", Cwd: c.Cwd, Intent: store.Intent{Kind: model.IntentActive, At: t0}, CreatedAt: t0}
	if err := f.db.Write(f.t.Context(), func(tx store.Tx) error { return tx.PutAgent(a) }); err != nil {
		f.t.Fatal(err)
	}
	return c
}

func archived(c *state.LocalConversation) { c.OnBoard = false }
func earlier(c *state.LocalConversation)  { c.Current, c.Begun = false, false }

// source is where Claude has the n-th conversation's transcript.
func (f *fixture) source(n int) string {
	return filepath.Join(f.config, "projects", "-w-app", session(n)+".jsonl")
}

// write has Claude's transcript of the n-th conversation hold text, last
// written age ago.
func (f *fixture) write(n int, text string, age time.Duration) {
	f.t.Helper()
	path := f.source(n)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
	at := f.now.Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		f.t.Fatal(err)
	}
}

// sweep deletes Claude's transcript of the n-th conversation, and its folder
// once empty, as Claude's cleanup does.
func (f *fixture) sweep(n int) {
	f.t.Helper()
	if err := os.Remove(f.source(n)); err != nil {
		f.t.Fatal(err)
	}
	if left, err := os.ReadDir(filepath.Dir(f.source(n))); err == nil && len(left) == 0 {
		if err := os.Remove(filepath.Dir(f.source(n))); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fixture) settings(text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.config, "settings.json"), []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) pass() { f.k.Pass(f.t.Context()) }

// kept returns which conversations have a copy, checking that the records
// and the files agree and that every file is private.
func (f *fixture) kept() []int {
	f.t.Helper()
	rows, err := f.db.Kept(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	out := make([]int, 0, len(rows))
	files := map[string]bool{}
	for _, row := range rows {
		n := 0
		if _, err := fmt.Sscanf(row.SessionID[len(row.SessionID)-12:], "%d", &n); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, n)
		files[row.SessionID+suffix] = true
		info, err := os.Stat(f.k.path(row.SessionID))
		if err != nil || info.Mode().Perm() != 0o600 || info.Size() != row.StoredBytes {
			f.t.Errorf("the copy of %d: %v, %v; want %d bytes, private", n, info, err, row.StoredBytes)
		}
	}
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "open" && !files[e.Name()] {
			f.t.Errorf("a file no copy is recorded for: %s", e.Name())
		}
	}
	return out
}

func (f *fixture) wantKept(when string, want ...int) {
	f.t.Helper()
	if got := f.kept(); !slices.Equal(got, want) {
		f.t.Errorf("%s: kept %v, want %v", when, got, want)
	}
}

func (f *fixture) row(n int) store.KeptTranscript {
	f.t.Helper()
	row, err := f.db.KeptOf(f.t.Context(), session(n))
	if err != nil {
		f.t.Fatalf("the copy of %d: %v", n, err)
	}
	return row
}

// noise is n bytes that don't compress.
func noise(seed uint64, n int) string {
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return string(b)
}

// A transcript is copied three days before Claude may delete it and no
// sooner, half the period before when that is shorter, and the copy holds
// what the transcript did.
func TestCopiesAtTheLead(t *testing.T) {
	for _, tt := range []struct {
		name, settings string
		age            time.Duration
		copied         bool
	}{
		{"27 days of 30", ``, 27 * day, true},
		{"not yet", ``, 27*day - time.Minute, false},
		{"past the cutoff", ``, 31 * day, true},
		{"half of a short period", `{"cleanupPeriodDays":2}`, day, true},
		{"not yet half of a short one", `{"cleanupPeriodDays":2}`, day - time.Minute, false},
		{"a long period", `{"cleanupPeriodDays":365}`, 300 * day, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			if tt.settings != "" {
				f.settings(tt.settings)
			}
			f.conv(1, nil)
			text := strings.Repeat("a line of a transcript\n", 1000)
			f.write(1, text, tt.age)
			f.pass()
			if !tt.copied {
				f.wantKept("before the lead")
				return
			}
			f.wantKept("at the lead", 1)
			row := f.row(1)
			if row.AgentID != agentOf(1) || row.Dir != "-w-app" || row.Bytes != int64(len(text)) || row.StoredBytes >= row.Bytes || !row.KeptAt.Equal(f.now) {
				t.Errorf("the record: %+v", row)
			}
			var out strings.Builder
			if err := f.k.Read(t.Context(), session(1), &out); err != nil || out.String() != text {
				t.Errorf("reading it: %d bytes, %v", out.Len(), err)
			}
			if info, err := os.Stat(f.dir); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("the folder: %v, %v", info.Mode(), err)
			}
			if len(f.notes) > 0 {
				t.Errorf("a card says %+v of a transcript attn keeps", f.notes)
			}
			// Nothing to do again.
			f.log.Reset()
			f.now = f.now.Add(time.Hour)
			f.pass()
			if f.row(1).KeptAt != row.KeptAt || f.log.Len() > 0 {
				t.Errorf("the next pass copied it again: %s", &f.log)
			}
		})
	}
}

// A project's longer period doesn't hide Claude's 30 days, which every other
// Claude's cleanup goes by.
func TestLongerPeriodOfAProject(t *testing.T) {
	f := newFixture(t)
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".claude", "settings.json"), []byte(`{"cleanupPeriodDays":365}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.conv(1, nil)
	f.write(1, "x\n", 29*day)
	f.conv(2, func(c *state.LocalConversation) { c.Cwd = project })
	f.pass()
	f.wantKept("a day before the 30", 1)
	if st := f.k.Status(); st.PeriodDays != 30 || st.PeriodSet {
		t.Errorf("status: %+v", st)
	}
}

// Until config.yaml's transcripts: is read, a pass copies nothing and drops
// nothing by it, though a copy of a transcript in use again still goes, and
// cards say what goes with no copy; once it is read, it applies.
func TestSettingUnread(t *testing.T) {
	f := newFixture(t)
	f.set.Max = 5 << 30
	for n := 1; n <= 4; n++ {
		f.conv(n, nil)
	}
	for n := 1; n <= 3; n++ {
		f.write(n, noise(uint64(n), 1000), 28*day)
	}
	f.pass()
	f.wantKept("read", 1, 2, 3)
	f.sweep(1)
	f.write(3, "again\n", time.Hour)
	f.write(4, noise(4, 1000), 28*day)

	f.start()
	f.unread, f.set = true, model.TranscriptsSetting{Keep: model.KeepOff, Max: 10}
	f.pass()
	f.wantKept("unread", 1, 2)
	if st := f.k.Status(); !st.SettingUnread || st.Keep != "" || st.MaxBytes != 0 || st.Copies != 2 || st.Dropped != 0 {
		t.Errorf("status: %+v", st)
	}
	if want := map[string]state.TranscriptNote{session(4): {Days: 2}}; !maps.Equal(f.notes, want) {
		t.Errorf("cards say %+v, want %+v", f.notes, want)
	}

	f.unread, f.set = false, model.TranscriptsSetting{Max: f.row(1).StoredBytes}
	f.pass()
	f.wantKept("once it is read", 1)
	if st := f.k.Status(); st.SettingUnread || st.Keep != model.KeepAll {
		t.Errorf("then: %+v", st)
	}
}

// Passes go by the wall clock: the first look after the Mac slept, its timers
// stopped, runs one, and until an hour has passed none does.
func TestPassAfterSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.conv(1, nil)
		f.write(1, "x\n", 20*day)
		var slept atomic.Int64 // what the wall clock moved by, no timer noticing
		f.k.o.Now = func() time.Time { return t0.Add(time.Duration(slept.Load())) }
		after := func(d time.Duration) time.Time {
			slept.Store(int64(d))
			time.Sleep(lookEvery)
			synctest.Wait()
			return f.k.Status().LastPassAt
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); f.k.Run(ctx) }()
		synctest.Wait()
		if at := after(passEvery - time.Second); !at.Equal(t0) {
			t.Errorf("a pass at %s, within the hour of %s", at, t0)
		}
		after(8 * day)
		f.wantKept("a minute after waking", 1)
		if at := after(-day); !at.Equal(t0.Add(-day)) {
			t.Errorf("with the clock set back a day, the last pass was at %s", at)
		}
		cancel()
		<-done
	})
}

// A project's own shorter period counts while an agent there is on the board.
func TestPeriodOfAProject(t *testing.T) {
	f := newFixture(t)
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".claude", "settings.json"), []byte(`{"cleanupPeriodDays":10}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.conv(1, nil)
	f.write(1, "x\n", 8*day)
	f.conv(2, func(c *state.LocalConversation) { c.Cwd, c.OnBoard = project, false })
	f.pass()
	f.wantKept("with an archived agent there")
	f.convs[1].OnBoard = true
	f.pass()
	f.wantKept("with one on the board", 1)
	if st := f.k.Status(); st.PeriodDays != 10 || !st.PeriodSet {
		t.Errorf("status: %+v", st)
	}
}

// A copy is made again when the transcript changed and is due again, and goes
// once the transcript is in use; one being written as it is copied is left
// for later; and a link isn't followed.
func TestCopiesFollowTheTranscript(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, "one\n", 28*day)
	f.pass()
	first := f.row(1)
	f.write(1, "one\ntwo\n", 27*day)
	f.pass()
	if again := f.row(1); again.SHA256 == first.SHA256 || again.Bytes != 8 {
		t.Errorf("after a change: %+v", again)
	}
	f.write(1, "one\ntwo\nthree\n", time.Hour)
	f.pass()
	f.wantKept("once it is in use")
	if log := f.log.String(); !strings.Contains(log, "stale=1") {
		t.Errorf("the log:\n%s", log)
	}

	f.write(1, noise(1, 4096), 28*day)
	file, err := f.k.o.Files.TranscriptFile("/w/app", session(1))
	if err != nil {
		t.Fatal(err)
	}
	f.write(1, noise(1, 5000), time.Minute)
	if _, err := f.k.copy(t.Context(), session(1), agentOf(1), file, 1<<20); !errors.Is(err, errChanged) {
		t.Errorf("a transcript written to since it was looked at: %v", err)
	}
	file.Size, file.ModTime = 5000, f.now.Add(-time.Minute)
	changing := &writing{onWrite: func() { f.write(1, noise(1, 6000), 0) }}
	if _, err := compress(t.Context(), changing, file, 1<<20); !errors.Is(err, errChanged) {
		t.Errorf("one written to as it is read: %v", err)
	}
	f.wantKept("after both")

	if err := os.Rename(f.source(1), f.source(1)+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.source(1)+".away", f.source(1)); err != nil {
		t.Fatal(err)
	}
	f.pass()
	f.wantKept("of a link")
	if st := f.k.Status(); st.LastError == "" || st.ErrorAgent != agentOf(1) {
		t.Errorf("status after a link: %+v", st)
	}
}

// writing calls onWrite once, at the first write.
type writing struct{ onWrite func() }

func (w *writing) Write(b []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
		w.onWrite = nil
	}
	return len(b), nil
}

// keep: says whose transcripts are kept: everyone's, the board's, or none,
// and what falls outside it is deleted at the next pass. Another harness's
// conversations are never looked for.
func TestKeepSetting(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.conv(2, earlier)
	f.conv(3, archived)
	f.conv(4, func(c *state.LocalConversation) { archived(c); earlier(c) })
	f.conv(5, func(c *state.LocalConversation) { c.Harness = "opencode" })
	for n := 1; n <= 5; n++ {
		f.write(n, noise(uint64(n), 100), 28*day)
	}
	f.pass()
	f.wantKept("by default", 1, 2, 3, 4)
	if st := f.k.Status(); st.Copies != 4 || st.Agents != 4 || st.Keep != model.KeepAll || st.MaxBytes != model.DefaultKeptMax || st.Bytes == 0 {
		t.Errorf("status: %+v", st)
	}
	f.set.Keep = model.KeepBoard
	f.pass()
	f.wantKept("board", 1, 2)
	f.set.Keep = model.KeepOff
	f.pass()
	f.wantKept("off")
	want := map[string]state.TranscriptNote{session(1): {Days: 2}}
	if !maps.Equal(f.notes, want) {
		t.Errorf("cards say %+v, want %+v", f.notes, want)
	}
	if !strings.Contains(f.log.String(), "dropped=2") {
		t.Errorf("the log:\n%s", &f.log)
	}
}

// Past the cap, archived agents' earlier conversations go first, then their
// current ones, then those of agents on the board, earlier ones first; within
// each, the longest unused.
func TestCapOrder(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.conv(2, earlier)
	f.conv(3, archived)
	f.conv(4, archived)
	f.conv(5, func(c *state.LocalConversation) { archived(c); earlier(c) })
	for n, age := range map[int]time.Duration{1: 29 * day, 2: 27 * day, 3: 29 * day, 4: 28 * day, 5: 27 * day} {
		f.write(n, noise(uint64(n), 1000), age)
	}
	f.pass()
	f.wantKept("under the cap", 1, 2, 3, 4, 5)
	one := f.row(1).StoredBytes
	for _, tt := range []struct {
		copies int64
		want   []int
	}{{4, []int{1, 2, 3, 4}}, {3, []int{1, 2, 4}}, {2, []int{1, 2}}, {1, []int{1}}} {
		f.set.Max = tt.copies * one
		f.pass()
		f.wantKept(fmt.Sprintf("room for %d", tt.copies), tt.want...)
	}
	st := f.k.Status()
	if st.Dropped != 4 || !st.DroppedSince.Equal(f.now) || st.NoRoom != 4 {
		t.Errorf("status: %+v", st)
	}
	// The card of the one on the board says so once even its copy has to go.
	if len(f.notes) > 0 {
		t.Errorf("cards say %+v", f.notes)
	}
	f.set.Max = 10
	f.pass()
	f.wantKept("room for none")
	if want := map[string]state.TranscriptNote{session(1): {Days: 1}}; !maps.Equal(f.notes, want) {
		t.Errorf("cards say %+v, want %+v", f.notes, want)
	}
	// A more valuable transcript takes a less valuable copy's place, and not
	// the other way round.
	f.set.Max = 2 * one
	f.pass()
	f.wantKept("room again", 1, 2)
	f.conv(6, nil)
	f.write(6, noise(6, 1000), 28*day)
	f.pass()
	f.wantKept("one on the board comes due", 1, 6)
}

// A transcript whose copy alone is over the cap isn't kept, its card says it
// goes, and it isn't compressed again until there is more room for it.
func TestOverTheCap(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, noise(1, 10_000), 27*day)
	f.set.Max = 5000
	f.pass()
	f.wantKept("over the cap")
	if want := map[string]state.TranscriptNote{session(1): {Days: 3}}; !maps.Equal(f.notes, want) {
		t.Errorf("cards say %+v, want %+v", f.notes, want)
	}
	if st := f.k.Status(); st.NoRoom != 1 || st.LastError != "" {
		t.Errorf("status: %+v", st)
	}
	// Made unreadable, it would fail if it were read again.
	if err := os.Chmod(f.source(1), 0); err != nil {
		t.Fatal(err)
	}
	f.pass()
	if st := f.k.Status(); st.NoRoom != 1 || st.LastError != "" {
		t.Errorf("status after the next pass: %+v", st)
	}
	if err := os.Chmod(f.source(1), 0o600); err != nil {
		t.Fatal(err)
	}
	f.set.Max = 20_000
	f.pass()
	f.wantKept("with room", 1)
	if len(f.notes) > 0 {
		t.Errorf("cards still say %+v", f.notes)
	}
}

// Nothing is copied while the disk is short of space, and the card says so of
// the transcript; the next pass with space copies it.
func TestLowSpace(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, "x\n", 28*day)
	f.free = usual.spare
	f.pass()
	f.wantKept("short of space")
	if st := f.k.Status(); !st.LowSpace || len(f.notes) != 1 {
		t.Errorf("status %+v, notes %+v", st, f.notes)
	}
	f.free++
	f.free++
	f.pass()
	f.wantKept("with space", 1)
	if st := f.k.Status(); st.LowSpace || len(f.notes) != 0 {
		t.Errorf("then status %+v, notes %+v", st, f.notes)
	}
}

// A pass reads only so much; the next goes on, and no card warns of a
// transcript that only waits.
func TestPassIsBounded(t *testing.T) {
	f := newFixture(t)
	f.k.limits.pass = 2500
	for n := 1; n <= 3; n++ {
		f.conv(n, nil)
		f.write(n, noise(uint64(n), 1000), 28*day+time.Duration(n)*time.Hour)
	}
	f.pass()
	f.wantKept("after one pass", 1, 2)
	if len(f.notes) > 0 {
		t.Errorf("cards say %+v", f.notes)
	}
	f.pass()
	f.wantKept("after two", 1, 2, 3)
}

// Cards say what no copy covers: how long until Claude's cutoff, and that a
// transcript is gone; only of an agent's current conversation that began, on
// the board.
func TestNotes(t *testing.T) {
	f := newFixture(t)
	f.set.Keep = model.KeepOff
	for n, age := range map[int]time.Duration{1: 27 * day, 2: 28 * day, 3: 29 * day, 4: 30 * day, 5: 40 * day, 6: 20 * day} {
		f.conv(n, nil)
		f.write(n, "x\n", age)
	}
	f.conv(7, nil) // gone
	f.conv(8, func(c *state.LocalConversation) { c.Begun = false })
	f.conv(9, archived)
	f.conv(10, earlier)
	f.pass()
	want := map[string]state.TranscriptNote{
		session(1): {Days: 3}, session(2): {Days: 2}, session(3): {Days: 1}, session(4): {}, session(5): {}, session(7): {Gone: true},
	}
	if !maps.Equal(f.notes, want) {
		t.Errorf("cards say\n %+v\nwant\n %+v", f.notes, want)
	}
}

// A copy that fails is said, once in the log, with the agent and no path, and
// on the card; it is forgotten once a pass copies it.
func TestCopyFails(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, "x\n", 28*day)
	if err := os.Chmod(f.source(1), 0); err != nil {
		t.Fatal(err)
	}
	f.pass()
	f.pass()
	st := f.k.Status()
	if st.LastError != "couldn't copy a transcript: open: permission denied" || st.ErrorAgent != agentOf(1) || !st.ErrorAt.Equal(f.now) || len(f.notes) != 1 {
		t.Errorf("status %+v, notes %+v", st, f.notes)
	}
	if log := f.log.String(); strings.Count(log, "couldn't copy") != 1 || !strings.Contains(log, agentOf(1)) {
		t.Errorf("the log:\n%s", log)
	}
	if err := os.Chmod(f.source(1), 0o600); err != nil {
		t.Fatal(err)
	}
	f.pass()
	f.wantKept("once it can be read", 1)
	if st := f.k.Status(); st.LastError != "" || len(f.notes) != 0 {
		t.Errorf("then status %+v, notes %+v", st, f.notes)
	}
	for _, secret := range []string{session(1), f.config, "app"} {
		if strings.Contains(f.log.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, &f.log)
		}
	}
}

// A pass that can't read the conversations changes nothing: neither copies
// nor cards.
func TestPassWithoutConversations(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, "x\n", 28*day)
	f.pass()
	f.notes = map[string]state.TranscriptNote{"left": {}}
	f.convErr = errors.New("database is locked")
	f.pass()
	f.wantKept("after it", 1)
	if st := f.k.Status(); !strings.Contains(st.LastError, "database is locked") || len(f.notes) != 1 || st.Copies != 1 {
		t.Errorf("status %+v, notes %+v", st, f.notes)
	}
	f.convErr = nil
	f.pass()
	if st := f.k.Status(); st.LastError != "" {
		t.Errorf("then: %+v", st)
	}
}

// As the daemon starts, a copy whose file is gone is forgotten and counted,
// a file no copy is recorded for and unfinished ones are removed, and what
// was expanded goes; anything else in the folder stays.
func TestTidy(t *testing.T) {
	f := newFixture(t)
	for n := 1; n <= 2; n++ {
		f.conv(n, nil)
		f.write(n, "x\n", 28*day)
	}
	f.pass()
	if err := os.Remove(f.k.path(session(1))); err != nil {
		t.Fatal(err)
	}
	left := f.source(1) + ".attn-restore"
	if err := os.WriteFile(left, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{session(3) + suffix, tempName + "abc", "notes.txt", "open/" + session(2) + ".jsonl"} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.start()
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{session(2) + suffix, "notes.txt", "open"}; !slices.Equal(names, want) {
		t.Errorf("the folder holds %q, want %q", names, want)
	}
	if left, err := os.ReadDir(filepath.Join(f.dir, "open")); err != nil || len(left) > 0 {
		t.Errorf("open holds %d files, %v", len(left), err)
	}
	if st := f.k.Status(); st.Lost != 1 || st.Unrecorded != 1 {
		t.Errorf("status: %+v", st)
	}
	if log := f.log.String(); !strings.Contains(log, "no record of\" copies=1 bytes=1") {
		t.Errorf("the log:\n%s", log)
	}
	if _, err := os.Stat(left); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("what a restore of the lost copy left: %v", err)
	}
	if err := os.Remove(filepath.Join(f.dir, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	f.wantKept("after it", 2)
}

// A copy the daemon can't look at as it starts isn't one that is gone.
func TestTidyKeepsWhatItCantLookAt(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, "x\n", 28*day)
	f.pass()
	if err := os.Chmod(f.dir, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.k.path(session(1))); !errors.Is(err, fs.ErrPermission) {
		t.Skipf("looking in a folder without search permission: %v", err)
	}
	// Tidy itself mends the folder's mode, so its copies are looked at by hand.
	recorded, err := f.k.recorded(t.Context())
	if err := errors.Join(err, os.Chmod(f.dir, 0o700)); err != nil {
		t.Fatal(err)
	}
	if !recorded[session(1)+suffix] || f.k.Status().Lost != 0 || !strings.Contains(f.log.String(), "can't look at attn's copy") {
		t.Errorf("recorded %v, status %+v; the log:\n%s", recorded, f.k.Status(), &f.log)
	}
	f.wantKept("after it", 1)
}

// Claude's deletion, then a resume: the transcript is put back whole, private
// and fresh, its folder made again; the copy stays until a pass finds the
// transcript in use, then goes.
func TestRestore(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	text := noise(1, 3000)
	f.write(1, text, 28*day)
	f.pass()
	f.now = f.now.Add(3 * day)
	f.sweep(1)
	f.pass()
	if row := f.row(1); !row.GoneAt.Equal(f.now) {
		t.Errorf("found gone at %s, want %s", row.GoneAt, f.now)
	}
	if put, err := f.k.Restore(t.Context(), "/w/app", session(1)); err != nil || !put {
		t.Fatalf("put back %v, %v", put, err)
	}
	b, err := os.ReadFile(f.source(1))
	if err != nil || string(b) != text {
		t.Fatalf("put back %d bytes, %v", len(b), err)
	}
	info, err := os.Stat(f.source(1))
	if err != nil || info.Mode().Perm() != 0o600 || time.Since(info.ModTime()) > time.Minute {
		t.Errorf("put back as %v, %v", info, err)
	}
	if f.row(1).RestoredAt.IsZero() {
		t.Error("the record doesn't say it was put back")
	}
	if put, err := f.k.Restore(t.Context(), "/w/app", session(1)); err != nil || put {
		t.Errorf("again: %v, %v", put, err)
	}
	f.now = time.Now()
	f.pass()
	f.wantKept("once it is in use")
	if !strings.Contains(f.log.String(), "restored=1") {
		t.Errorf("the log:\n%s", &f.log)
	}
	if put, err := f.k.Restore(t.Context(), "/w/app", session(1)); err != nil || put {
		t.Errorf("with no copy: %v, %v", put, err)
	}
}

// A damaged copy is refused, whole or not at all, and kept for the doctor to
// name; the copies in order still open.
func TestDamagedCopy(t *testing.T) {
	for name, spoil := range map[string]func(path string) error{
		"cut short": func(path string) error { return os.Truncate(path, 500) },
		"not a copy": func(path string) error {
			return os.WriteFile(path, []byte("not gzip"), 0o600)
		},
		"another's": func(path string) error {
			other, err := os.ReadFile(strings.Replace(path, session(1), session(2), 1))
			return errors.Join(err, os.WriteFile(path, other, 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			for n := 1; n <= 2; n++ {
				f.conv(n, nil)
				f.write(n, noise(uint64(n), 3000), 28*day)
			}
			f.pass()
			f.sweep(1)
			if err := spoil(f.k.path(session(1))); err != nil {
				t.Fatal(err)
			}
			put, err := f.k.Restore(t.Context(), "/w/app", session(1))
			if put || !errors.Is(err, ErrDamaged) {
				t.Errorf("put back %v, %v", put, err)
			}
			if left, _ := os.ReadDir(filepath.Dir(f.source(1))); slices.ContainsFunc(left, func(e fs.DirEntry) bool { return strings.Contains(e.Name(), session(1)) }) {
				t.Errorf("Claude's folder holds %v", left)
			}
			if _, err := f.k.Open(session(1)); !errors.Is(err, ErrDamaged) {
				t.Errorf("opened: %v", err)
			}
			f.pass()
			if st := f.k.Status(); !strings.Contains(st.LastError, ErrDamaged.Error()) || st.ErrorAgent != agentOf(1) || st.Copies != 2 {
				t.Errorf("status after a pass: %+v", st)
			}
		})
	}
}

// What a restore cut short left beside a transcript is removed by a pass,
// though the pass drops the copy too.
func TestLeftoverRestore(t *testing.T) {
	for _, keep := range []model.Keep{model.KeepAll, model.KeepOff} {
		t.Run(string(keep), func(t *testing.T) {
			f := newFixture(t)
			f.conv(1, nil)
			f.write(1, "x\n", 28*day)
			f.pass()
			left := f.source(1) + ".attn-restore"
			if err := os.WriteFile(left, []byte("half"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.set.Keep = keep
			f.pass()
			if _, err := os.Stat(left); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the leftover: %v", err)
			}
		})
	}
}

// A failed read of a copy is forgotten once one goes well, and a failed
// restore isn't by a read.
func TestReadsAgain(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, "x\n", 28*day)
	f.pass()
	f.sweep(1)
	f.free = 0
	if _, err := f.k.Open(session(1)); !errors.Is(err, errLowSpace) {
		t.Fatalf("short of space: %v", err)
	}
	if st := f.k.Status(); st.LastError != cantRead+": "+errLowSpace.Error() {
		t.Errorf("status: %+v", st)
	}
	f.free = 1 << 40
	if _, err := f.k.Open(session(1)); err != nil {
		t.Fatal(err)
	}
	if st := f.k.Status(); st.LastError != "" {
		t.Errorf("once read: %+v", st)
	}
	f.k.closeUnread(0)
	f.k.failed(session(1), agentOf(1), "couldn't put a transcript back", errors.New("read-only"), false)
	if _, err := f.k.Open(session(1)); err != nil {
		t.Fatal(err)
	}
	if st := f.k.Status(); st.LastError != "couldn't put a transcript back: read-only" {
		t.Errorf("a read after a failed restore: %+v", st)
	}
}

// Asking for a copy there isn't waits for no other's expansion.
func TestOpenOfNoneDoesntWait(t *testing.T) {
	f := newFixture(t)
	f.k.expandMu.Lock()
	defer f.k.expandMu.Unlock()
	if c, err := f.k.Open(session(1)); err != nil || c.Path != "" {
		t.Errorf("%+v, %v", c, err)
	}
}

// A copy being put back outlives a pass that would drop it.
func TestRestoreHoldsItsCopy(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, "x\n", 28*day)
	f.pass()
	f.k.setRestoring(session(1), true)
	f.set.Keep = model.KeepOff
	f.pass()
	f.wantKept("while it is put back", 1)
	f.k.setRestoring(session(1), false)
	f.pass()
	f.wantKept("after")
}

// A copy is expanded once and read there, privately, until nobody has read it
// for a while; one more than the limits hold closes the least lately read.
func TestOpen(t *testing.T) {
	f := newFixture(t)
	for n := 1; n <= 6; n++ {
		f.conv(n, nil)
		f.write(n, noise(uint64(n), 1000), 28*day)
	}
	f.pass()
	kept := f.now
	open := func(n int) harness.TranscriptCopy {
		t.Helper()
		c, err := f.k.Open(session(n))
		if err != nil || c.Path == "" {
			t.Fatalf("open %d: %+v, %v", n, c, err)
		}
		return c
	}
	opened := func() []string {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(f.dir, "open"))
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			out = append(out, strings.TrimLeft(strings.TrimSuffix(e.Name(), ".jsonl")[24:], "0"))
		}
		return out
	}
	f.now = f.now.Add(time.Hour)
	c := open(1)
	if b, err := os.ReadFile(c.Path); err != nil || string(b) != noise(1, 1000) || !c.KeptAt.Equal(kept) || !c.DeletedAt.Equal(f.now) {
		t.Errorf("opened %+v: %d bytes, %v", c, len(b), err)
	}
	if info, err := os.Stat(c.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("its mode: %v, %v", info.Mode(), err)
	}
	for n := 2; n <= 4; n++ {
		f.now = f.now.Add(time.Minute)
		open(n)
	}
	f.now = f.now.Add(time.Minute)
	if again := open(1); again != c {
		t.Errorf("read again: %+v, want %+v", again, c)
	}
	f.now = f.now.Add(time.Minute)
	open(5)
	if got := opened(); !slices.Equal(got, []string{"1", "3", "4", "5"}) {
		t.Errorf("four at once: %q", got)
	}
	f.k.limits.openBytes = 2500
	open(6)
	if got := opened(); !slices.Equal(got, []string{"5", "6"}) {
		t.Errorf("within the bytes: %q", got)
	}

	f.now = f.now.Add(openFor - time.Second)
	f.k.closeUnread(openFor)
	if got := opened(); !slices.Contains(got, "6") {
		t.Errorf("before its time: %q", got)
	}
	f.now = f.now.Add(time.Second)
	f.k.closeUnread(openFor)
	if got := opened(); len(got) > 0 {
		t.Errorf("unread: %q", got)
	}

	if c, err := f.k.Open(session(9)); err != nil || c.Path != "" {
		t.Errorf("no copy: %+v, %v", c, err)
	}
	if c, err := f.k.Open("../../etc/passwd"); err != nil || c.Path != "" {
		t.Errorf("not a session: %+v, %v", c, err)
	}
	f.free = 1000
	if _, err := f.k.Open(session(2)); !errors.Is(err, errLowSpace) {
		t.Errorf("short of space: %v", err)
	}
}

// An expanded copy goes with the copy, and once Claude has the transcript
// again.
func TestOpenCloses(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, "x\n", 28*day)
	f.pass()
	f.sweep(1)
	c, err := f.k.Open(session(1))
	if err != nil {
		t.Fatal(err)
	}
	if put, err := f.k.Restore(t.Context(), "/w/app", session(1)); err != nil || !put {
		t.Fatalf("restore: %v, %v", put, err)
	}
	if _, err := os.Stat(c.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after the restore: %v", err)
	}
}

// How an agent's transcript stands: Claude's with the day it goes, kept too,
// Claude's gone and attn's copy there, or gone for good; nothing for a
// conversation with nothing said in it.
func TestTranscript(t *testing.T) {
	f := newFixture(t)
	c := f.conv(1, nil)
	is := func(when string, want model.AgentTranscript) {
		t.Helper()
		got := f.k.Transcript(t.Context(), c)
		if got == nil {
			t.Fatalf("%s: none", when)
		}
		same := got.DeletesAt.Equal(want.DeletesAt) && got.UnusedSince.Equal(want.UnusedSince) && got.KeptAt.Equal(want.KeptAt) && got.DeletedAt.Equal(want.DeletedAt)
		if !same || got.PeriodDays != want.PeriodDays || got.KeptBytes != want.KeptBytes || got.Gone != want.Gone {
			t.Errorf("%s:\n %+v\nwant\n %+v", when, *got, want)
		}
	}
	is("nothing found of what was begun", model.AgentTranscript{PeriodDays: 30, Gone: true})
	c.Begun = false
	if got := f.k.Transcript(t.Context(), c); got != nil {
		t.Errorf("before anything is said: %+v", got)
	}
	c.Begun = true
	f.write(1, "x\n", 5*day)
	f.pass()
	is("in use", model.AgentTranscript{PeriodDays: 30, UnusedSince: f.now.Add(-5 * day), DeletesAt: f.now.Add(25 * day)})
	f.now = f.now.Add(22 * day)
	f.pass()
	kept := f.now
	stored := f.row(1).StoredBytes
	is("kept", model.AgentTranscript{PeriodDays: 30, UnusedSince: f.now.Add(-27 * day), DeletesAt: f.now.Add(3 * day), KeptAt: kept, KeptBytes: stored})
	f.sweep(1)
	f.now = f.now.Add(3 * day)
	is("deleted", model.AgentTranscript{PeriodDays: 30, KeptAt: kept, KeptBytes: stored, DeletedAt: f.now})
	other := c
	other.Harness = "opencode"
	if got := f.k.Transcript(t.Context(), other); got != nil {
		t.Errorf("another harness's: %+v", got)
	}
}

// A copy or a read ends with its context.
func TestCutShort(t *testing.T) {
	f := newFixture(t)
	f.conv(1, nil)
	f.write(1, noise(1, 1000), 28*day)
	f.pass()
	f.sweep(1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.k.Read(ctx, session(1), io.Discard); err == nil {
		t.Error("a read went on")
	}
	if put, err := f.k.Restore(ctx, "/w/app", session(1)); put || err == nil {
		t.Errorf("a restore went on: %v, %v", put, err)
	}
	if st := f.k.Status(); st.LastError != "" {
		t.Errorf("status: %+v", st)
	}
	f.wantKept("after it", 1)
}
