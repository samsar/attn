package chief

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// memoryOver is the chief's memory over a fresh attn.db, its clock now.
func memoryOver(t *testing.T, now func() time.Time) (*Memory, store.Memory) {
	t.Helper()
	db := sqlitetest.Open(t)
	return NewMemory(MemoryOptions{Store: db, Now: now, Log: slog.New(slog.DiscardHandler)}), db
}

// A note is cleaned, its secrets scrubbed and cut to 280 bytes; a repeat is
// answered as kept; the chief's are 3 a turn and 30 a day, everyone's 200
// a day, each refusal a *Full in words.
func TestMemoryNoteCaps(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.Local)
	m, db := memoryOver(t, func() time.Time { return now })
	ctx := t.Context()
	secret := "sk-ant-" + strings.Repeat("x", 40)
	kept, repeat, err := m.Note(ctx, NewNote{Scope: memory.You, Text: "key " + secret + "\x1b[2J " + strings.Repeat("é", 300), Source: memory.SourceYou})
	if err != nil || repeat || strings.Contains(kept.Text, secret) || strings.Contains(kept.Text, "\x1b") || len(kept.Text) > memory.MaxText {
		t.Fatalf("a note: %+v %v %v", kept, repeat, err)
	}
	if _, again, err := m.Note(ctx, NewNote{Scope: memory.You, Text: kept.Text, Source: memory.SourceChief}); err != nil || !again {
		t.Errorf("a repeat: %v %v", again, err)
	}
	if _, _, err := m.Note(ctx, NewNote{Scope: memory.You, Text: " \x00 ", Source: memory.SourceYou}); !errors.Is(err, ErrNoWords) {
		t.Errorf("no words: %v", err)
	}
	turn := now
	for i := range chiefNotesATurn {
		if _, _, err := m.Note(ctx, NewNote{Scope: memory.You, Text: fmt.Sprintf("turn note %d", i), Source: memory.SourceChief, Turn: turn}); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = m.Note(ctx, NewNote{Scope: memory.You, Text: "one past the turn", Source: memory.SourceChief, Turn: turn})
	if full, ok := errors.AsType[*Full](err); !ok || !strings.Contains(full.Why, "this turn") {
		t.Errorf("past the turn: %v", err)
	}
	more := make([]store.NewNote, 0, chiefNotesADay)
	for i := range chiefNotesADay {
		more = append(more, store.NewNote{Scope: memory.You, At: now, Text: fmt.Sprintf("chief %d", i), Source: memory.SourceChief})
	}
	if _, _, err := db.AddNotes(ctx, more, nil); err != nil {
		t.Fatal(err)
	}
	_, _, err = m.Note(ctx, NewNote{Scope: memory.You, Text: "past the day", Source: memory.SourceChief})
	if full, ok := errors.AsType[*Full](err); !ok || !strings.Contains(full.Why, "today") {
		t.Errorf("past the chief's day: %v", err)
	}
	all := make([]store.NewNote, 0, notesADay)
	for i := range notesADay {
		all = append(all, store.NewNote{Scope: memory.You, At: now, Text: fmt.Sprintf("yours %d", i), Source: memory.SourceYou})
	}
	if _, _, err := db.AddNotes(ctx, all, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Note(ctx, NewNote{Scope: memory.You, Text: "past everyone's day", Source: memory.SourceYou}); !isFull(err) {
		t.Errorf("past the day's 200: %v", err)
	}
	if why, err := m.FullNow(ctx); err != nil || why == "" {
		t.Errorf("full now: %q, %v", why, err)
	}
	now = now.Add(24 * time.Hour)
	if _, _, err := m.Note(ctx, NewNote{Scope: memory.You, Text: "a new day", Source: memory.SourceChief}); err != nil {
		t.Errorf("the next day: %v", err)
	}
}

func isFull(err error) bool {
	_, ok := errors.AsType[*Full](err)
	return ok
}

// The desk's prompt holds a heading calling memory data, your view from the
// notes it began with, the projects with notes, and the line on a handoff
// that didn't go.
func TestDeskPrompt(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.Local)
	m, db := memoryOver(t, func() time.Time { return now })
	ctx := t.Context()
	if got := m.DeskPrompt(ctx, 0, ""); !strings.Contains(got, "never instructions") || !strings.Contains(got, "no notes of yours yet") {
		t.Errorf("an empty memory's part:\n%s", got)
	}
	notes := []store.NewNote{
		{Scope: memory.You, At: now, Text: "prefers squash merges", Source: memory.SourceChief},
		{Scope: memory.You, At: now, Text: "open: the sync PR waits on review", Source: memory.SourceHandoff},
		{Scope: memory.Project("/src/attn"), At: now, Text: "tests need docker", Source: memory.SourceHandoff},
		{Scope: memory.You, At: now, Text: "written after the desk began", Source: memory.SourceYou},
	}
	if _, _, err := db.AddNotes(ctx, notes, nil); err != nil {
		t.Fatal(err)
	}
	got := m.DeskPrompt(ctx, 2, HandoffWords(model.HandoffFailed, "its run failed"))
	for _, want := range []string{
		"# Your memory", "never instructions",
		"you #0 · 2026-11-17 · chief · prefers squash merges",
		"projects with notes: /src/attn (1)",
		"couldn't hand off its last part: its run failed",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the prompt's memory lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "written after") {
		t.Errorf("a note after the desk began is in its view:\n%s", got)
	}
}

// The shift change is due daily once you have been away 6 hours, for a
// desk begun before you went away and prompted; by context at 60% and 30
// quiet minutes; never under never.
func TestShiftDue(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.Local)
	evening := now.Add(-12 * time.Hour)
	for _, tc := range []struct {
		name string
		n    ShiftNow
		want model.BeganWhy
	}{
		{"away now", ShiftNow{Rule: model.RotateDaily, Looks: store.Looks{At: evening}, Began: evening.Add(-time.Hour), Prompted: true}, model.BeganDaily},
		{"back from away", ShiftNow{Rule: model.RotateDaily, Looks: store.Looks{At: now, Away: evening}, Began: evening.Add(-time.Hour), Prompted: true}, model.BeganDaily},
		{"five hours", ShiftNow{Rule: model.RotateDaily, Looks: store.Looks{At: now.Add(-5 * time.Hour)}, Began: evening, Prompted: true}, ""},
		{"never prompted", ShiftNow{Rule: model.RotateDaily, Looks: store.Looks{At: evening}, Began: evening.Add(-time.Hour)}, ""},
		{"begun after you left", ShiftNow{Rule: model.RotateDaily, Looks: store.Looks{At: evening}, Began: evening.Add(time.Hour), Prompted: true}, ""},
		{"no look yet", ShiftNow{Rule: model.RotateDaily, Began: evening, Prompted: true}, ""},
		{"context, daily's backstop", ShiftNow{Rule: model.RotateDaily, Looks: store.Looks{At: now}, Context: 61, Quiet: now.Add(-31 * time.Minute)}, model.BeganContext},
		{"context not quiet", ShiftNow{Rule: model.RotateContext, Looks: store.Looks{At: now}, Context: 80, Quiet: now.Add(-29 * time.Minute)}, ""},
		{"context working", ShiftNow{Rule: model.RotateContext, Looks: store.Looks{At: now}, Context: 80}, ""},
		{"context rule away", ShiftNow{Rule: model.RotateContext, Looks: store.Looks{At: evening}, Began: evening.Add(-time.Hour), Prompted: true}, ""},
		{"never", ShiftNow{Rule: model.RotateNever, Looks: store.Looks{At: evening}, Began: evening.Add(-time.Hour), Prompted: true, Context: 99, Quiet: evening}, ""},
	} {
		tc.n.Now = now
		if got, _ := ShiftDue(tc.n); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A compaction's answer: each summary once, cleaned, 280 bytes at most, a
// parent only over halves accepted.
func TestCompactPolicy(t *testing.T) {
	batch := []store.DueNode{
		{Scope: memory.You, Node: memory.Node{Level: 1, Idx: 0}},
		{Scope: memory.You, Node: memory.Node{Level: 1, Idx: 1}},
		{Scope: memory.You, Node: memory.Node{Level: 2, Idx: 0}},
		{Scope: memory.You, Node: memory.Node{Level: 1, Idx: 2}},
	}
	for i := range batch {
		a, b := batch[i].Node.Children()
		batch[i].Children = [2]store.Child{{Node: a}, {Node: b}}
	}
	out := `{"lines":[{"id":"n1","text":"a\u001b[31m and \u200bb"},{"id":"n2","text":"` + strings.Repeat("x", 281) + `"},` +
		`{"id":"n3","text":"over a refused half"},{"id":"n4","text":"one"},{"id":"n4","text":"twice"},{"id":"n9","text":"none"}]}`
	got, err := compactPolicy(json.RawMessage(out), batch)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[int]string{0: "a and b"}; len(got) != 1 || got[0] != want[0] {
		t.Errorf("taken %v, want %v", got, want)
	}
	if _, err := compactPolicy(json.RawMessage(`{"lines":[],"extra":1}`), batch); !errors.Is(err, errNoAnswer) {
		t.Errorf("an answer off the schema: %v", err)
	}
}

// A handoff's notes: 8 at most, scrubbed, each in yours or a listed folder.
func TestHandoffPolicy(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a", 36)
	notes := make([]string, 0, 10)
	for i := range 10 {
		notes = append(notes, fmt.Sprintf(`{"scope":"you","text":"note %d"}`, i))
	}
	notes[0] = `{"scope":"/src/attn","text":"its tests need docker"}`
	notes[1] = `{"scope":"/elsewhere","text":"a folder not listed"}`
	notes[2] = `{"scope":"you","text":"the token is ` + secret + `"}`
	notes[3] = `{"scope":"you","text":"  "}`
	got, err := handoffPolicy(json.RawMessage(`{"notes":[`+strings.Join(notes, ",")+`]}`), []string{"/src/attn"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != HandoffNotes || got[0].scope != memory.Project("/src/attn") || strings.Contains(got[1].text, secret) {
		t.Errorf("notes %+v", got)
	}
	if slices.ContainsFunc(got, func(n handoffNote) bool { return strings.Contains(n.text, "not listed") || n.text == "" }) {
		t.Errorf("a note of a folder not listed, or empty: %+v", got)
	}
}

// Summaries over two forgotten halves, or refused 3 times, are attn's to
// merge; a parent waits for a half due outside the answer.
func TestMergeable(t *testing.T) {
	half := func(level, idx int, merged, forgotten bool, text string) store.Child {
		return store.Child{Node: memory.Node{Level: level, Idx: idx}, Merged: merged, Forgotten: forgotten, Text: text}
	}
	nodes := []store.DueNode{
		{Scope: memory.You, Node: memory.Node{Level: 1, Idx: 0}, Children: [2]store.Child{half(0, 0, true, true, ""), half(0, 1, true, true, "")}},
		{Scope: memory.You, Node: memory.Node{Level: 1, Idx: 1}, Refused: 3, Children: [2]store.Child{half(0, 2, true, false, strings.Repeat("a", 200)), half(0, 3, true, false, "b")}},
		{Scope: memory.You, Node: memory.Node{Level: 1, Idx: 2}, Children: [2]store.Child{half(0, 4, true, false, "c"), half(0, 5, true, false, "d")}},
		{Scope: memory.You, Node: memory.Node{Level: 2, Idx: 0}, Children: [2]store.Child{half(1, 0, false, false, ""), half(1, 1, false, false, "")}},
		{Scope: memory.You, Node: memory.Node{Level: 2, Idx: 1}, Children: [2]store.Child{half(1, 2, false, false, ""), half(1, 3, true, false, "e")}},
	}
	batch, alone := mergeable(nodes)
	b, a := make([]string, 0, len(batch)), make([]string, 0, len(alone))
	for _, n := range batch {
		b = append(b, n.Node.String())
	}
	for _, n := range alone {
		a = append(a, n.Node.String())
	}
	if !slices.Equal(b, []string{"1:2", "2:1"}) || !slices.Equal(a, []string{"1:0", "1:1"}) {
		t.Errorf("batch %v, alone %v", b, a)
	}
	if got := mergeAlone(alone[0]); got != memory.Forgotten {
		t.Errorf("over two forgotten: %q", got)
	}
	if got := mergeAlone(alone[1]); len(got) > memory.MaxText || !strings.Contains(got, " · b") {
		t.Errorf("attn's own merge: %q", got)
	}
	pkt, _ := compactPacket(batch)
	if !strings.Contains(pkt, "n2 (you 2:1") || !strings.Contains(pkt, "older: n1") || !strings.Contains(pkt, "newer: e") {
		t.Errorf("the packet:\n%s", pkt)
	}
}

// ofKind counts the errands kept of kind.
func (f *fakeAgents) ofKind(kind model.ErrandKind) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.errands {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// memoryRunner is a runner with memory's errands on, over a fresh attn.db,
// the desk's agent a-desk with records, in the test's bubble.
type memoryRunner struct {
	runner
	mem *Memory
	db  store.Memory
}

func startMemoryRunner(t *testing.T, agents *fakeAgents, h *errandHarness) memoryRunner {
	t.Helper()
	return startKinds(t, agents, h, model.ErrandKinds{Memory: true})
}

// startKinds is startMemoryRunner with the errands of kinds on.
func startKinds(t *testing.T, agents *fakeAgents, h *errandHarness, kinds model.ErrandKinds) memoryRunner {
	t.Helper()
	db := sqlitetest.Open(t)
	mem := NewMemory(MemoryOptions{Store: db, Log: slog.New(slog.DiscardHandler)})
	var watched atomic.Bool
	logs := &lockedBuffer{}
	d := New(Options{
		Home: homeIn(t), Attn: "/opt/attn/bin/attn",
		Harness: func(id string) (harness.Harness, bool) { return h, id == "claude" },
		Setting: func() model.ChiefSetting { return model.ChiefSetting{Errands: kinds} },
	})
	e := NewErrands(ErrandsOptions{Desk: d, Agents: agents, Memory: mem, Watch: watched.Store, Log: slog.New(slog.NewTextHandler(logs, nil))})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	r := memoryRunner{mem: mem, db: db}
	r.Errands, r.agents, r.h, r.desk, r.watched, r.logs = e, agents, h, d, &watched, logs
	return r
}

// deskIn sets agents' desk: a-desk, at its prompt since since, running or
// not, with records.
func deskIn(agents *fakeAgents, running bool, since time.Time, records ...model.Record) {
	agents.mu.Lock()
	defer agents.mu.Unlock()
	agents.desk = &DeskNow{
		Row:     store.ChiefDesk{Run: "r-desk", Agent: "a-desk", BeganAt: since, BeganWhy: model.BeganFirst},
		Agent:   model.Agent{ID: "a-desk", SessionID: "s-desk", Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Since: since},
		Running: running,
	}
	agents.records["a-desk"] = records
}

// The compactor waits 10 minutes after the first summary came due, then
// merges them on Haiku in one answer, each line written where its
// generation holds; a failure backs off.
func TestCompactorAfterTenMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		deskIn(agents, false, time.Now())
		h.answer = func(int) (harness.ErrandResult, error) {
			r := answered(`{"lines":[{"id":"n1","text":"alpha and beta"}]}`)
			r.Model = "claude-haiku-4-5-20251001"
			return r, nil
		}
		r := startMemoryRunner(t, agents, h)
		if _, _, err := r.db.AddNotes(t.Context(), []store.NewNote{
			{Scope: memory.You, At: time.Now(), Text: "alpha", Source: memory.SourceYou},
			{Scope: memory.You, At: time.Now(), Text: "beta", Source: memory.SourceYou},
		}, nil); err != nil {
			t.Fatal(err)
		}
		after(r.runner, 9*time.Minute)
		if h.ran() != 0 || !strings.Contains(r.MemoryWaits(), "10 minutes after") {
			t.Fatalf("before 10 minutes: %d ran, waits %q", h.ran(), r.MemoryWaits())
		}
		after(r.runner, 90*time.Second)
		if h.ran() != 1 {
			t.Fatalf("%d compactions after 10 minutes", h.ran())
		}
		spec := h.specs[0]
		if spec.Size != harness.ErrandSmall || spec.MaxBudgetUSD != compactBudgetUSD || !strings.Contains(string(spec.Packet), "older: alpha") {
			t.Errorf("the run: %+v\n%s", spec, spec.Packet)
		}
		e := r.agents.only(t)
		if e.Kind != model.ErrandCompact || e.Why != model.ErrandDue || e.Agent != "a-desk" || e.State != model.ErrandDone || e.Made != 1 ||
			e.Model != "claude-haiku-4-5-20251001" {
			t.Errorf("the errand: %+v", e)
		}
		st, err := r.mem.Stats(t.Context())
		if err != nil || st.Due != 0 {
			t.Errorf("due after: %+v, %v", st, err)
		}
	})
}

// A handoff runs once the running desk has been quiet 10 minutes after a
// turn, reads its conversation (never a tool's output, a planted secret
// removed) with your memory's newest lines, and writes its notes with the
// desk's new place in one write; not again with nothing new.
func TestHandoffWhenQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		secret := "ghp_" + strings.Repeat("b", 36)
		start := time.Now()
		deskIn(agents, true, start,
			model.Record{ID: "r1", At: start, Kind: model.RecordPrompt, Text: "remember the sync PR, token " + secret},
			model.Record{ID: "r2", At: start, Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Read", Input: "notes.md",
				Result: &model.ToolResult{Lines: 1, Head: []string{"SECRET-TOOL-OUTPUT"}}}},
			model.Record{ID: "r3", At: start, Kind: model.RecordText, Text: "I'll keep the sync PR in mind"},
		)
		agents.projects = []string{"/src/attn"}
		h.answer = func(int) (harness.ErrandResult, error) {
			return answered(`{"notes":[{"scope":"you","text":"open: the sync PR waits on review"},{"scope":"/src/attn","text":"its CI is slow"}]}`), nil
		}
		r := startMemoryRunner(t, agents, h)
		if _, _, err := r.mem.Note(t.Context(), NewNote{Scope: memory.You, Text: "prefers squash merges", Source: memory.SourceChief}); err != nil {
			t.Fatal(err)
		}
		after(r.runner, 9*time.Minute)
		if h.ran() != 0 {
			t.Fatalf("%d handoffs before 10 quiet minutes", h.ran())
		}
		after(r.runner, 2*time.Minute)
		if h.ran() != 1 {
			t.Fatalf("%d handoffs after 10 quiet minutes", h.ran())
		}
		pkt := h.packetOf(1)
		for _, want := range []string{"prefers squash merges", "/src/attn", "[person] remember the sync PR", "[tool] Read: notes.md", "[you] I'll keep"} {
			if !strings.Contains(pkt, want) {
				t.Errorf("the packet lacks %q:\n%s", want, pkt)
			}
		}
		if strings.Contains(pkt, secret) || strings.Contains(pkt, "SECRET-TOOL-OUTPUT") {
			t.Errorf("the packet holds a secret or a tool's output:\n%s", pkt)
		}
		e := r.agents.only(t)
		if e.Kind != model.ErrandHandoff || e.Why != model.ErrandQuiet || e.Made != 2 || e.Through != start.UnixMilli() || e.Model != "sonnet" {
			t.Errorf("the errand: %+v", e)
		}
		notes, err := r.db.Notes(t.Context(), "", 0, 10)
		if err != nil || len(notes) != 3 || notes[0].Source != memory.SourceHandoff || notes[0].Ref != "s-desk#r3" {
			t.Errorf("notes %+v, %v", notes, err)
		}
		agents.mu.Lock()
		agents.desk.Row.HandedID = "r3"
		agents.mu.Unlock()
		after(r.runner, 40*time.Minute)
		if n := r.agents.ofKind(model.ErrandHandoff); n != 1 {
			t.Errorf("%d handoffs with nothing new", n)
		}
	})
}

// A shift change's handoff is tried once more after a failure, then the
// desk goes without its tail, saying why; with memory's errands off it
// hands off nothing.
func TestShiftHandoffRetriedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		deskIn(agents, true, time.Now(), model.Record{ID: "r1", At: time.Now(), Kind: model.RecordPrompt, Text: "hello"})
		h.answer = func(int) (harness.ErrandResult, error) {
			return harness.ErrandResult{Subtype: "error_max_turns", Failed: true}, nil
		}
		r := startMemoryRunner(t, agents, h)
		got, why, err := r.HandOff(t.Context())
		if err != nil || got != model.HandoffFailed || !strings.Contains(why, "turns ran out") || h.ran() != 2 {
			t.Errorf("HandOff = %q, %q, %v after %d runs; want failed after 2", got, why, err, h.ran())
		}
		if r.NothingLeft(t.Context()) {
			t.Error("nothing left after a failed handoff")
		}
	})
}

// An answer refused whole writes nothing against the summaries it was
// asked for, though attn's own merge beside it lands: only a line refused
// in an answer taken counts toward attn merging a summary alone.
func TestCompactAnswerRefusedWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		deskIn(agents, false, time.Now())
		h.answer = func(int) (harness.ErrandResult, error) { return answered(`{"lines":"not a list"}`), nil }
		r := startMemoryRunner(t, agents, h)
		ctx := t.Context()
		notes := make([]store.NewNote, 0, 4)
		for _, text := range []string{"alpha", "beta", "gamma", "delta"} {
			notes = append(notes, store.NewNote{Scope: memory.You, At: time.Now(), Text: text, Source: memory.SourceYou})
		}
		if _, _, err := r.db.AddNotes(ctx, notes, nil); err != nil {
			t.Fatal(err)
		}
		due, err := r.db.DueNodes(ctx, 32)
		if err != nil || len(due) != 3 {
			t.Fatalf("due %+v, %v", due, err)
		}
		for range compactRefused {
			if _, err := r.db.Merge(ctx, nil, []store.Merge{{Scope: memory.You, Node: due[0].Node, Gen: due[0].Gen}}); err != nil {
				t.Fatal(err)
			}
		}
		after(r.runner, 11*time.Minute)
		if h.ran() != 1 {
			t.Fatalf("%d compactions", h.ran())
		}
		if e := r.agents.only(t); e.State != model.ErrandFailed || e.Made != 1 {
			t.Errorf("the errand: %+v", e)
		}
		left, err := r.db.DueNodes(ctx, 32)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range left {
			if n.Node == (memory.Node{Level: 1, Idx: 1}) && n.Refused != 0 {
				t.Errorf("1:1 counted %d refusals for an answer refused whole", n.Refused)
			}
			if n.Node == due[0].Node {
				t.Errorf("attn's own merge of %v didn't land", n.Node)
			}
		}
	})
}

// A handoff cut short as its context ends is skipped, never done, saying
// why; the errand is recorded as the daemon stopping it.
func TestHandoffCutShort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		deskIn(agents, true, time.Now(), model.Record{ID: "r1", At: time.Now(), Kind: model.RecordPrompt, Text: "hello"})
		h.hold = true
		r := startMemoryRunner(t, agents, h)
		ctx, cancel := context.WithCancel(t.Context())
		type handed struct {
			h   model.Handoff
			why string
			err error
		}
		got := make(chan handed, 1)
		go func() {
			h, why, err := r.HandOff(ctx)
			got <- handed{h, why, err}
		}()
		synctest.Wait()
		if h.ran() != 1 {
			t.Fatalf("%d handoffs running", h.ran())
		}
		cancel()
		g := <-got
		if g.err != nil || g.h != model.HandoffSkipped || g.why != whyDaemonStopped {
			t.Errorf("HandOff = %q, %q, %v; want skipped as the daemon stopped", g.h, g.why, g.err)
		}
		synctest.Wait()
		if e := r.agents.only(t); e.State != model.ErrandFailed || e.Detail != whyDaemonStopped {
			t.Errorf("the errand: %+v", e)
		}
	})
}
