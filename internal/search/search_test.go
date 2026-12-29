package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
)

const chiefHome = "/home/chief"

// session returns the n-th session id.
func session(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// files is Claude's transcripts in a temporary folder, with what goes wrong
// with them and what was read.
type files struct {
	harness.Searched
	listErr error
	failing map[string]error
	reads   []string // and "removed" as the index was
	onRead  func()   // nil for none
}

func (f *files) Conversations() ([]harness.Spoken, error) {
	all, err := f.Searched.Conversations()
	return all, errors.Join(err, f.listErr)
}

func (f *files) ReadSaid(ctx context.Context, s harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	f.reads = append(f.reads, fmt.Sprintf("%s/%s@%d", s.Session[len(s.Session)-1:], s.Item, from))
	if f.onRead != nil {
		f.onRead()
	}
	if err := f.failing[s.Session+s.Item]; err != nil {
		return err
	}
	return f.Searched.ReadSaid(ctx, s, from, take)
}

// copies is what attn kept, by session.
type copies struct {
	texts map[string]string
	err   error
}

func (c *copies) Kept(context.Context) ([]store.KeptTranscript, error) {
	out := make([]store.KeptTranscript, 0, len(c.texts))
	for s, text := range c.texts {
		out = append(out, store.KeptTranscript{SessionID: s, Bytes: int64(len(text))})
	}
	return out, c.err
}

func (c *copies) Read(_ context.Context, session string, w io.Writer) error {
	_, err := io.WriteString(w, c.texts[session])
	return err
}

type fixture struct {
	t        *testing.T
	ix       *Index
	files    *files
	copies   *copies
	projects string
	path     string
	now      time.Time
	setting  model.SearchSetting
	read     bool
	log      bytes.Buffer
	openErr  error
	// hosts are those attn has, hostsUnread that config.yaml's can't be read now.
	hosts       []Host
	hostsUnread bool
	// others are indexed beside Claude's, and harnessesUnread is that config.yaml
	// didn't say which harnesses are on.
	others          []Source
	harnessesUnread bool
	// wrap, when set, goes around each index opened.
	wrap func(store.SearchIndex) store.SearchIndex
	// changes is each state the index was told to have come to.
	changes []model.SearchState
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	config := t.TempDir()
	f := &fixture{
		t: t, projects: filepath.Join(config, "projects"), path: filepath.Join(t.TempDir(), "search.db"),
		now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), setting: model.SearchOn, read: true, copies: &copies{texts: map[string]string{}},
	}
	f.files = &files{Searched: claude.New(claude.Config{ConfigDir: config, Log: slog.New(slog.DiscardHandler)}), failing: map[string]error{}}
	f.ix = f.index()
	t.Cleanup(func() {
		if err := f.ix.close(); err != nil {
			t.Error(err)
		}
	})
	return f
}

// index returns a new Index over f's files, as a daemon has as it starts.
func (f *fixture) index() *Index {
	return New(Options{
		Path: f.path,
		Open: func(ctx context.Context, path string) (store.SearchIndex, error) {
			if f.openErr != nil {
				return nil, f.openErr
			}
			db, err := sqlite.OpenSearch(ctx, path)
			if err != nil || f.wrap == nil {
				return db, err
			}
			return f.wrap(db), nil
		},
		Remove: func(path string) error {
			f.files.reads = append(f.files.reads, "removed")
			return sqlite.RemoveSearch(path)
		},
		Sources: append([]Source{{Harness: model.HarnessClaude, Files: f.files, Copies: f.copies}}, f.others...), HarnessesRead: !f.harnessesUnread,
		Hosts:    func() ([]Host, bool) { return f.hosts, !f.hostsUnread },
		LeaveOut: func(folder string) bool { return folder == chiefHome },
		Setting:  func() (model.SearchSetting, bool) { return f.setting, f.read },
		Changed:  func() { f.changes = append(f.changes, f.ix.Status().State) },
		Now:      func() time.Time { return f.now }, Rest: func(context.Context, time.Duration) {},
		Log: slog.New(slog.NewTextHandler(&f.log, nil)),
	})
}

// restart is the daemon stopping and starting again.
func (f *fixture) restart() {
	f.t.Helper()
	if err := f.ix.close(); err != nil {
		f.t.Fatal(err)
	}
	f.ix = f.index()
}

func (f *fixture) transcript(session string) string {
	return filepath.Join(f.projects, "-w", session+".jsonl")
}

// prompt is a line of a transcript where text was typed in folder.
func prompt(folder, text string) string {
	b, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf(`{"type":"user","message":{"role":"user","content":%s},"cwd":%q,"entrypoint":"cli","timestamp":"2026-12-01T09:00:00Z"}`+"\n", b, folder)
}

// say appends lines to a file.
func (f *fixture) say(path string, lines ...string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(strings.Join(lines, "")); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) pass() {
	f.now = f.now.Add(lookEvery)
	f.files.reads = nil
	f.ix.Pass(context.Background())
}

// passHosts is a pass over each host, long after the last.
func (f *fixture) passHosts() {
	f.now = f.now.Add(hostEvery)
	f.ix.PassHosts(context.Background())
	f.ix.beside.Wait()
}

// found is the lines a search finds, each with the last digit of its session
// and its subagent.
func (f *fixture) found(query string) []string {
	f.t.Helper()
	got, err := f.ix.Find(context.Background(), query, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, c := range got.Conversations {
		for _, s := range c.Said {
			out = append(out, fmt.Sprintf("%s/%s %s", c.SessionID[len(c.SessionID)-1:], s.Item, s.Line))
		}
	}
	slices.Sort(out)
	return out
}

func (f *fixture) wantFound(when, query string, want ...string) {
	f.t.Helper()
	if got := f.found(query); !slices.Equal(got, want) {
		f.t.Errorf("%s, %q finds %q, want %q", when, query, got, want)
	}
}

func (f *fixture) wantReads(when string, want ...string) {
	f.t.Helper()
	got := slices.Clone(f.files.reads)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		f.t.Errorf("%s: read %q, want %q", when, got, want)
	}
}

// A pass reads what each transcript adds, from where it was read, whether or
// not the daemon stopped between, and nothing where nothing changed.
func TestPassReadsWhatIsNew(t *testing.T) {
	f := newFixture(t)
	one, sub := f.transcript(session(1)), filepath.Join(f.projects, "-w", session(1), "subagents", "agent-a1.jsonl")
	first := prompt("/w", "alpha one")
	f.say(one, first)
	f.say(sub, `{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"alpha draft"}]}}`+"\n")
	if st := f.ix.Status(); st.State != model.SearchBuilding {
		t.Errorf("before the first pass: %+v", st)
	}
	f.pass()
	f.wantReads("the first pass", "1/@0", "1/a1@0")
	f.wantFound("then", "alpha", "1/ alpha one", "1/a1 alpha draft")
	st := f.ix.Status()
	if st.State != model.SearchReady || st.Conversations != 1 || st.Messages != 2 || st.Bytes == 0 || !st.UpdatedAt.Equal(f.now) || st.Unread != 0 {
		t.Errorf("status %+v", st)
	}
	f.pass()
	f.wantReads("nothing new")

	f.say(one, prompt("/w", "alpha two"))
	f.say(sub, `{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"SubagentHandback","input":{"message":"alpha report"}}]}}`+"\n")
	f.pass()
	f.wantReads("both grown", fmt.Sprintf("1/@%d", len(first)), "1/a1@0")
	f.wantFound("then", "alpha", "1/ alpha one", "1/ alpha two", "1/a1 alpha report")

	f.restart()
	f.pass()
	f.wantReads("the daemon restarted")
	if st := f.ix.Status(); st.State != model.SearchReady || st.Messages != 3 {
		t.Errorf("restarted: %+v", st)
	}
}

// A subagent that goes on after its conversation is still is read within
// listEvery.
func TestPassListsSubagentsAgain(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt("/w", "alpha"))
	f.pass()
	f.say(filepath.Join(f.projects, "-w", session(1), "subagents", "agent-a1.jsonl"), prompt("/w", "beta"))
	f.pass()
	f.wantReads("its conversation still")
	f.now = f.now.Add(listEvery)
	f.pass()
	f.wantReads("later", "1/a1@0")
}

// A transcript replaced, or cut short, is read again from its start in place of
// what was read of it.
func TestPassRereadsAReplacedTranscript(t *testing.T) {
	f := newFixture(t)
	path := f.transcript(session(1))
	f.say(path, prompt("/w", "alpha one"), prompt("/w", "alpha two"))
	f.pass()
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	f.say(path, prompt("/w", "alpha anew"))
	f.pass()
	f.wantReads("cut short", "1/@0")
	f.wantFound("then", "alpha", "1/ alpha anew")

	f.say(path+".new", prompt("/w", "alpha other"), prompt("/w", "and more of it, longer than before"))
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	f.pass()
	f.wantReads("replaced", "1/@0")
	f.wantFound("then", "alpha", "1/ alpha other")
}

// The chief's conversations and claude -p's are left out, and not read again as
// they grow.
func TestPassLeavesOut(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt(chiefHome, "alpha desk"))
	f.say(filepath.Join(f.projects, "-w", session(1), "subagents", "agent-a1.jsonl"), prompt("/w", "alpha"))
	f.say(f.transcript(session(2)), strings.Replace(prompt("/w", "alpha script"), `"cli"`, `"sdk-cli"`, 1))
	f.pass()
	f.wantReads("the first pass", "1/@0", "2/@0")
	f.wantFound("then", "alpha")
	f.say(f.transcript(session(1)), prompt(chiefHome, "alpha more"))
	f.say(f.transcript(session(2)), prompt("/w", "alpha more"))
	f.pass()
	f.wantReads("both grown")
	if st := f.ix.Status(); st.State != model.SearchReady || st.Conversations != 0 {
		t.Errorf("status %+v", st)
	}
}

// A conversation looked at before the line that says where and how it began is
// read from its start until that line is there, by the daemon that looked or
// the next one, from Claude's transcript or attn's copy.
func TestPassBeforeTheFirstFolder(t *testing.T) {
	const opening = `{"type":"mode","mode":"normal"}` + "\n"
	script := strings.Replace(prompt("/w", "alpha script"), `"cli"`, `"sdk-cli"`, 1)
	for _, tt := range []struct {
		name string
		then func(f *fixture)
	}{
		{"by the next pass", func(*fixture) {}},
		{"after a restart", func(f *fixture) { f.restart() }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			for n := range 5 {
				f.say(f.transcript(session(n)), opening)
			}
			f.pass()
			tt.then(f)
			f.say(f.transcript(session(0)), script)
			f.say(f.transcript(session(1)), prompt(chiefHome, "alpha desk"))
			f.say(f.transcript(session(2)), prompt("/w", "alpha mine"))
			for n, line := range map[int]string{3: script, 4: prompt("/w", "alpha kept")} {
				f.copies.texts[session(n)] = opening + line
				if err := os.Remove(f.transcript(session(n))); err != nil {
					t.Fatal(err)
				}
			}
			f.pass()
			f.wantFound("then", "alpha", "2/ alpha mine", "4/ alpha kept")
			got, err := f.ix.Find(context.Background(), "alpha", 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range got.Conversations {
				if c.Cwd != "/w" {
					t.Errorf("%s is in %q, want /w", c.SessionID, c.Cwd)
				}
			}
			f.say(f.transcript(session(2)), prompt("/w", "alpha more"))
			f.pass()
			f.wantReads("once it is known", fmt.Sprintf("2/@%d", len(opening+prompt("/w", "alpha mine"))))
		})
	}
}

// A conversation Claude deleted stays: read on from attn's copy where there is
// one, else as the index has it, and Claude's again once it is back.
func TestPassOfDeletedTranscripts(t *testing.T) {
	f := newFixture(t)
	one, two, three := f.transcript(session(1)), f.transcript(session(2)), prompt("/w", "alpha three")
	f.say(one, prompt("/w", "alpha one"))
	f.say(two, prompt("/w", "alpha two"))
	f.copies.texts[session(3)] = three
	f.pass()
	f.wantFound("all there", "alpha", "1/ alpha one", "2/ alpha two", "3/ alpha three")
	sources := func(when string, want map[string]model.SaidSource) {
		t.Helper()
		got, err := f.ix.Find(context.Background(), "alpha", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range got.Conversations {
			if c.Source != want[c.SessionID] {
				t.Errorf("%s: %s is in %s, want %s", when, c.SessionID, c.Source, want[c.SessionID])
			}
		}
	}
	sources("all there", map[string]model.SaidSource{session(1): model.SaidInTranscript, session(2): model.SaidInTranscript, session(3): model.SaidInCopy})

	// One was deleted with more in it than was read, and copied; two wasn't.
	f.copies.texts[session(1)] = prompt("/w", "alpha one") + prompt("/w", "alpha last")
	for _, path := range []string{one, two} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	f.files.listErr = errors.New("permission denied")
	f.pass()
	f.wantFound("while they can't be listed", "last", "1/ alpha last")
	sources("while they can't be listed", map[string]model.SaidSource{session(1): model.SaidInCopy, session(2): model.SaidInTranscript, session(3): model.SaidInCopy})
	if st := f.ix.Status(); st.State != model.SearchBuilding || !strings.Contains(st.Why, "permission denied") {
		t.Errorf("while they can't be listed: %+v", st)
	}
	f.files.listErr = nil
	f.pass()
	f.wantFound("deleted", "alpha", "1/ alpha last", "1/ alpha one", "2/ alpha two", "3/ alpha three")
	sources("deleted", map[string]model.SaidSource{session(1): model.SaidInCopy, session(2): model.SaidInIndex, session(3): model.SaidInCopy})
	if st := f.ix.Status(); st.State != model.SearchReady || st.Alone != 1 {
		t.Errorf("deleted: %+v", st)
	}
	f.say(one, f.copies.texts[session(1)])
	f.pass()
	f.wantFound("put back", "alpha", "1/ alpha last", "1/ alpha one", "2/ alpha two", "3/ alpha three")
	sources("put back", map[string]model.SaidSource{session(1): model.SaidInTranscript, session(2): model.SaidInIndex, session(3): model.SaidInCopy})
}

// A transcript that can't be read stops no pass: it is counted, tried again
// after a wait that doubles, or, once it changed, soon, and logged once with no text.
func TestPassOverAnUnreadableTranscript(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
	f.say(f.transcript(session(2)), prompt("/w", "alpha two"))
	f.files.failing[session(1)] = errors.New("input/output error")
	f.pass()
	f.wantFound("one unreadable", "alpha", "2/ alpha two")
	if st := f.ix.Status(); st.State != model.SearchReady || st.Unread != 1 {
		t.Errorf("status %+v", st)
	}
	f.pass()
	f.wantReads("at once")
	if st := f.ix.Status(); st.Unread != 1 {
		t.Errorf("while it waits: %+v", st)
	}
	f.now = f.now.Add(tryAgain)
	f.pass()
	f.wantReads("after a wait", "1/@0")
	f.now = f.now.Add(tryAgain)
	f.pass()
	f.wantReads("after as long again")
	delete(f.files.failing, session(1))
	f.say(f.transcript(session(1)), prompt("/w", "alpha more"))
	f.pass()
	f.wantReads("changed, but still waiting")
	f.now = f.now.Add(tryAgain)
	f.pass()
	f.wantFound("changed, and readable", "alpha", "1/ alpha more", "1/ alpha one", "2/ alpha two")
	if st := f.ix.Status(); st.Unread != 0 {
		t.Errorf("once read: %+v", st)
	}
	if n := strings.Count(f.log.String(), "input/output error"); n != 1 || strings.Contains(f.log.String(), "alpha") {
		t.Errorf("logged %d times:\n%s", n, f.log.String())
	}
}

// search: off deletes the index and says so, on builds it again, and a setting
// that can't be read does neither.
func TestSetting(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
	exists := func() bool {
		_, err := os.Stat(f.path)
		return err == nil
	}
	f.read = false
	f.pass()
	if st := f.ix.Status(); exists() || st.State != model.SearchFailed || st.Why == "" {
		t.Errorf("unread from the start: %+v, index %v", st, exists())
	}
	f.read = true
	f.pass()
	f.wantFound("on", "alpha", "1/ alpha one")

	f.restart()
	f.read, f.setting = false, model.SearchOff
	f.say(f.transcript(session(1)), prompt("/w", "alpha two"))
	f.pass()
	f.wantReads("unread")
	f.wantFound("unread, over an index", "alpha", "1/ alpha one")
	if st := f.ix.Status(); st.State != model.SearchBuilding || st.Why == "" {
		t.Errorf("unread, over an index: %+v", st)
	}

	f.read = true
	f.pass()
	if st := f.ix.Status(); exists() || st.State != model.SearchTurnedOff || st.Conversations+st.Messages != 0 {
		t.Errorf("off: %+v, index %v", st, exists())
	}
	var off *UnavailableError
	if _, err := f.ix.Find(context.Background(), "alpha", 0); !errors.As(err, &off) || off.State != model.SearchTurnedOff {
		t.Errorf("a search while off: %v", err)
	}
	if err := f.ix.Rebuild(); !errors.As(err, &off) || off.State != model.SearchTurnedOff {
		t.Errorf("a rebuild while off: %v", err)
	}
	f.setting = model.SearchOn
	f.pass()
	f.wantFound("on again", "alpha", "1/ alpha one", "1/ alpha two")
}

// search: off ends a pass under way.
func TestTurnedOffDuringAPass(t *testing.T) {
	f := newFixture(t)
	for n := range 3 {
		f.say(f.transcript(session(n)), prompt("/w", "alpha"))
	}
	f.files.onRead = func() { f.setting = model.SearchOff }
	f.pass()
	if st := f.ix.Status(); st.State != model.SearchTurnedOff {
		t.Errorf("status %+v", st)
	}
	if n := len(f.files.reads); n != 2 || f.files.reads[1] != "removed" {
		t.Errorf("%q, want one transcript read, then the index removed", f.files.reads)
	}
}

// Those who show what a search missed are told once the index comes to stand
// otherwise, not of every pass.
func TestChanged(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
	f.pass()
	f.say(f.transcript(session(1)), prompt("/w", "alpha two"))
	f.pass()
	f.files.listErr = errors.New("permission denied")
	for i := range 3 {
		f.say(f.transcript(session(1)), prompt("/w", fmt.Sprintf("alpha while not all are listed %d", i)))
		f.pass()
	}
	f.files.listErr = nil
	f.pass()
	f.setting = model.SearchOff
	f.pass()
	f.pass()
	f.setting = model.SearchOn
	f.pass()
	if want := []model.SearchState{model.SearchReady, model.SearchBuilding, model.SearchReady, model.SearchTurnedOff, model.SearchBuilding, model.SearchReady}; !slices.Equal(f.changes, want) {
		t.Errorf("told of %q, want %q", f.changes, want)
	}
}

// A damaged index is deleted and built again, logged, and what only it had is
// lost; one that can't be opened is tried again later.
func TestDamagedIndex(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
	f.pass()
	f.restart()
	if err := os.WriteFile(f.path, []byte(strings.Repeat("not a database ", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.pass()
	if _, err := f.ix.Find(context.Background(), "alpha", 0); err == nil {
		t.Error("a damaged index answers")
	}
	f.pass()
	f.wantFound("built again", "alpha", "1/ alpha one")
	if !strings.Contains(f.log.String(), "building it again") {
		t.Errorf("not logged:\n%s", f.log.String())
	}

	f.restart()
	f.openErr = errors.New("disk I/O error")
	f.pass()
	if st := f.ix.Status(); st.State != model.SearchFailed || !strings.Contains(st.Why, "disk I/O error") {
		t.Errorf("can't open: %+v", st)
	}
	f.openErr = nil
	f.pass()
	if st := f.ix.Status(); st.State != model.SearchFailed {
		t.Errorf("tried again at once: %+v", st)
	}
	f.now = f.now.Add(openAgain)
	f.pass()
	f.wantFound("opened later", "alpha", "1/ alpha one")
}

// An index damaged while it is open is built again though no transcript changes,
// whichever read finds it; meanwhile a search says so.
// An index damaged again as soon as it is built waits to be built once more,
// and says so, rather than that transcripts are being read.
func TestDamagedAgain(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
	f.openErr = store.ErrSearchDamaged
	f.pass()
	f.pass()
	f.openErr = nil
	f.pass()
	if st := f.ix.Status(); st.State != model.SearchBuilding || st.Why != whyDamagedAgain {
		t.Errorf("while it waits: %+v", st)
	}
	f.now = f.now.Add(openAgain)
	f.pass()
	f.wantFound("built again", "alpha", "1/ alpha one")
	if st := f.ix.Status(); st.State != model.SearchReady || st.Why != "" {
		t.Errorf("built again: %+v", st)
	}
}

func TestDamagedWhileOpen(t *testing.T) {
	for name, read := range map[string]func(*Index) error{
		"a search":   func(ix *Index) error { _, err := ix.Find(context.Background(), "alpha", 0); return err },
		"Archived's": func(ix *Index) error { _, err := ix.Best(context.Background(), "alpha"); return err },
		"a page": func(ix *Index) error {
			_, err := ix.Said(context.Background(), store.ConversationKey{Session: session(1)}, "", store.SaidQuery{Limit: 9})
			return err
		},
		"a conversation's": func(ix *Index) error {
			_, err := ix.In(context.Background(), store.ConversationKey{Session: session(1)})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
			f.pass()
			f.restart() // which leaves all of it in the file, none in its log
			f.pass()
			info, err := os.Stat(f.path)
			if err != nil {
				t.Fatal(err)
			}
			const page = 4096
			file, err := os.OpenFile(f.path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteAt(bytes.Repeat([]byte("garbage "), int(info.Size()-page)/8), page); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			var none *UnavailableError
			for range 2 {
				if err := read(f.ix); !errors.As(err, &none) || none.State != model.SearchBuilding || !strings.Contains(none.Error(), "damaged") {
					t.Fatalf("damaged: %v", err)
				}
			}
			if st := f.ix.Status(); st.State != model.SearchBuilding || st.Why == "" {
				t.Errorf("damaged: %+v", st)
			}
			select {
			case <-f.ix.wake:
			default:
				t.Error("its repair waits for the next look")
			}
			f.pass()
			f.pass()
			f.wantFound("built again", "alpha", "1/ alpha one")
			if st := f.ix.Status(); st.State != model.SearchReady || st.Why != "" {
				t.Errorf("built again: %+v", st)
			}
			if n := strings.Count(f.log.String(), "building it again"); n != 1 {
				t.Errorf("logged %d times:\n%s", n, f.log.String())
			}
		})
	}
}

// An index whose places can't be read as it opens isn't used, so nothing is
// read again beside what it has.
func TestUnreadPlaces(t *testing.T) {
	f := newFixture(t)
	f.copies.texts[session(1)] = prompt("/w", "alpha one")
	f.pass()
	f.restart()
	f.wrap = func(db store.SearchIndex) store.SearchIndex { return unreadPlaces{db} }
	f.pass()
	if st := f.ix.Status(); st.State != model.SearchFailed || !strings.Contains(st.Why, "input/output error") {
		t.Errorf("status %+v", st)
	}
	f.wrap = nil
	f.now = f.now.Add(openAgain)
	f.pass()
	f.wantFound("opened later", "alpha", "1/ alpha one")
}

// unreadPlaces is an index that can't say how far each transcript was read.
type unreadPlaces struct{ store.SearchIndex }

func (unreadPlaces) SearchFiles(context.Context) ([]store.SearchFile, error) {
	return nil, errors.New("input/output error")
}

// A rebuild during a pass longer than a look's wait comes before the next pass,
// which would read what is about to be deleted.
func TestRebuildComesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		for n := range 5 {
			f.say(f.transcript(session(n)), prompt("/w", "alpha"))
		}
		slow := &slowReads{files: f.files}
		f.ix.o.Sources[0].Files = slow
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f.ix.Run(ctx) }()
		time.Sleep(2*slowRead + slowRead/2) // two read, a look due
		if err := f.ix.Rebuild(); err != nil {
			t.Error(err)
		}
		time.Sleep(6 * slowRead)
		synctest.Wait()
		cancel()
		<-done
		if n := slices.Index(f.files.reads, "removed"); n != 3 {
			t.Errorf("%q: removed after %d were begun, want 3", f.files.reads, n)
		}
		if n := len(f.files.reads); n != 3+1+5 {
			t.Errorf("%d reads: %q", n, f.files.reads)
		}
	})
}

const slowRead = lookEvery

// slowReads is files each of which takes slowRead to read, until one is
// stopped: a rebuild then waits on a lock, which holds up the test's clock.
type slowReads struct {
	*files
	stopped bool
}

func (s *slowReads) ReadSaid(ctx context.Context, sp harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	return s.files.ReadSaid(ctx, sp, from, func(p harness.SaidPart) error {
		if s.stopped {
			return take(p)
		}
		select {
		case <-ctx.Done():
			s.stopped = true
			return ctx.Err()
		case <-time.After(slowRead):
			return take(p)
		}
	})
}

// A rebuild ends the pass under way, and the next one builds the index anew
// from what there is, in place of the text it alone had.
func TestRebuild(t *testing.T) {
	f := newFixture(t)
	f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
	f.say(f.transcript(session(2)), prompt("/w", "alpha two"))
	f.pass()
	if err := os.Remove(f.transcript(session(2))); err != nil {
		t.Fatal(err)
	}
	f.pass()
	f.wantFound("one deleted", "alpha", "1/ alpha one", "2/ alpha two")
	if err := f.ix.Rebuild(); err != nil {
		t.Fatal(err)
	}
	if st := f.ix.Status(); st.State != model.SearchBuilding {
		t.Errorf("rebuilding: %+v", st)
	}
	select {
	case <-f.ix.wake:
	default:
		t.Error("a rebuild waits for the next look")
	}
	f.pass()
	f.wantFound("rebuilt", "alpha", "1/ alpha one")

	f.say(f.transcript(session(3)), prompt("/w", "alpha three"))
	reading, read := make(chan struct{}), make(chan struct{})
	f.ix.o.Sources[0].Files = &blocking{files: f.files, reading: reading}
	go func() { defer close(read); f.ix.Pass(context.Background()) }()
	<-reading
	if err := f.ix.Rebuild(); err != nil {
		t.Fatal(err)
	}
	<-read
	f.ix.o.Sources[0].Files = f.files
	f.pass()
	f.wantFound("rebuilt during a pass", "alpha", "1/ alpha one", "3/ alpha three")
}

// blocking is files whose reads last until they are stopped.
type blocking struct {
	*files
	reading chan struct{}
}

func (b *blocking) ReadSaid(ctx context.Context, _ harness.Spoken, _ int64, _ func(harness.SaidPart) error) error {
	close(b.reading)
	<-ctx.Done()
	return ctx.Err()
}

// A pass stopped inside a long transcript goes on from there.
func TestPassGoesOnFromAStop(t *testing.T) {
	f := newFixture(t)
	lines := make([]string, 500)
	for i := range lines {
		lines[i] = prompt("/w", fmt.Sprintf("alpha%d", i))
	}
	f.say(f.transcript(session(1)), lines...)
	ctx, cancel := context.WithCancel(context.Background())
	f.ix.o.Sources[0].Files = &stopping{files: f.files, stop: cancel}
	f.ix.Pass(ctx)
	f.ix.o.Sources[0].Files = f.files
	f.restart()
	f.pass()
	if len(f.files.reads) != 1 || f.files.reads[0] == "1/@0" {
		t.Errorf("read %q, want it gone on with", f.files.reads)
	}
	if st := f.ix.Status(); st.Messages != len(lines) || st.State != model.SearchReady {
		t.Errorf("%+v, want %d messages", st, len(lines))
	}
}

// stopping is files whose reads are stopped after a part.
type stopping struct {
	*files
	stop func()
}

func (s *stopping) ReadSaid(ctx context.Context, sp harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	return s.files.ReadSaid(ctx, sp, from, func(p harness.SaidPart) error {
		defer s.stop()
		return take(p)
	})
}

// Best is each conversation's best message, all of them, however many.
func TestBest(t *testing.T) {
	f := newFixture(t)
	for i := range MaxFound + 5 {
		f.say(f.transcript(session(i)), prompt("/w", "a long message that names alpha among many other words"), prompt("/w", "alpha"))
	}
	f.pass()
	best, err := f.ix.Best(context.Background(), "alpha")
	if err != nil || len(best) != MaxFound+5 {
		t.Fatalf("%d, %v", len(best), err)
	}
	h := best[store.ConversationKey{Session: session(1)}]
	if l := h.Line(); l.Line != "alpha" || l.Session != session(1) || !slices.Equal(l.Marks, [][2]int{{0, 5}}) || l.Record == "" || h.Score >= 0 {
		t.Errorf("%+v, score %f", l, h.Score)
	}
	found, err := f.ix.Find(context.Background(), "alpha", 0)
	if err != nil || found.Matching != MaxFound+5 || len(found.Conversations) != MaxFound || found.Conversations[0].Matches != 2 {
		t.Errorf("%d of %d, %v", len(found.Conversations), found.Matching, err)
	}
	if found, err := f.ix.Find(context.Background(), " ", 0); err != nil || found.Matching != 0 || found.Conversations == nil {
		t.Errorf("no words: %+v, %v", found, err)
	}
}

// Run looks again every lookEvery, and closes the index as the daemon stops.
func TestRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f.ix.Run(ctx) }()
		synctest.Wait()
		f.wantFound("running", "alpha", "1/ alpha one")
		f.say(f.transcript(session(1)), prompt("/w", "alpha two"))
		time.Sleep(lookEvery)
		synctest.Wait()
		f.wantFound("a look later", "alpha", "1/ alpha one", "1/ alpha two")
		cancel()
		<-done
		var none *UnavailableError
		if _, err := f.ix.Find(context.Background(), "alpha", 0); !errors.As(err, &none) {
			t.Errorf("once stopped: %v", err)
		}
	})
}

// hung is files on a volume that doesn't answer until it is back.
type hung struct {
	*files
	back chan struct{}
}

func (h *hung) Conversations() ([]harness.Spoken, error) {
	<-h.back
	return nil, errors.New("back too late")
}

// A pass that waits on a stalled volume doesn't keep the daemon from ending.
func TestStopWhileFilesDoNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		stalled := &hung{files: f.files, back: make(chan struct{})}
		f.ix.o.Sources[0].Files = stalled
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); f.ix.Run(ctx) }()
		synctest.Wait()
		cancel()
		time.Sleep(stopWait)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("it waits on, however long that takes")
		}
		if !strings.Contains(f.log.String(), "don't answer") {
			t.Errorf("logged %q", f.log.String())
		}
		close(stalled.back)
		<-done
	})
}

// Conversations of a second harness are indexed beside Claude's, less what a rewind
// took back. Once it is off nothing of it is read, and what the index had is gone.
func TestASecondHarness(t *testing.T) {
	home := t.TempDir()
	agy := &files{Searched: antigravity.New(antigravity.Config{Bin: "/nowhere/agy", Home: home, OnHost: true}), failing: map[string]error{}}
	path := filepath.Join(home, "antigravity-cli", "brain", session(2), ".system_generated", "logs", "transcript_full.jsonl")
	step := func(index int, kind, text string) string {
		return fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":%q,"status":"DONE","created_at":"2026-12-01T09:00:00Z","content":%q}`+"\n", index, kind, text)
	}
	f := newFixture(t)
	f.others = []Source{{Harness: model.HarnessAntigravity, Files: agy}}
	f.restart()
	f.say(f.transcript(session(1)), prompt("/w", "alpha one"))
	f.say(path, step(0, "USER_INPUT", "alpha two"), step(1, "PLANNER_RESPONSE", "beta two"))
	f.pass()
	f.wantFound("both", "alpha", "1/ alpha one", "2/ alpha two")
	f.wantFound("agy's words", "beta", "2/ beta two")
	got, err := f.ix.Find(context.Background(), "beta", 0)
	if err != nil || got.Conversations[0].Harness != model.HarnessAntigravity || !slices.Equal(f.ix.Status().Harnesses, []string{model.HarnessClaude, model.HarnessAntigravity}) {
		t.Errorf("%+v, %v; the index has %q", got, err, f.ix.Status().Harnesses)
	}

	was, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f.say(path, step(2, "PLANNER_RESPONSE", "gamma two"))
	agy.reads = nil
	f.pass()
	f.wantFound("agy's words since", "gamma", "2/ gamma two")
	if want := []string{fmt.Sprintf("2/@%d", was.Size())}; !slices.Equal(agy.reads, want) {
		t.Errorf("with no folder known, read %q, want %q", agy.reads, want)
	}

	f.say(path, step(0, "USER_INPUT", "alpha three"))
	f.pass()
	f.wantFound("after a rewind", "alpha", "1/ alpha one", "2/ alpha three")
	f.wantFound("after a rewind", "beta")

	f.others, agy.reads, f.harnessesUnread = nil, nil, true
	f.restart()
	f.pass()
	f.wantFound("with which are on unread", "alpha", "1/ alpha one", "2/ alpha three")
	if got, err := f.ix.Find(context.Background(), "three", 0); err != nil || got.Conversations[0].Source != model.SaidInTranscript {
		t.Errorf("with which are on unread: %+v, %v", got, err)
	}
	f.harnessesUnread = false
	f.restart()
	f.say(path, step(1, "PLANNER_RESPONSE", "alpha four"))
	f.pass()
	f.wantFound("with it off", "alpha", "1/ alpha one")
	if len(agy.reads) > 0 || f.ix.Status().Conversations != 1 {
		t.Errorf("off: read %q, %d conversations", agy.reads, f.ix.Status().Conversations)
	}
}
