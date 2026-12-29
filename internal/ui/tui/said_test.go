package tui

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Conversations no agent had: one whose transcript Claude has, and one the
// index alone still has.
const (
	sessionAlone = "5d2f3a4b-0000-4000-8000-0000000000d4"
	sessionGone  = "6e3a4b5c-0000-4000-8000-0000000000e5"
)

// saidAt is a line found in record of session, "comma" marked in it.
func saidAt(session, item, record string, kind model.RecordKind, line string) model.SaidLine {
	s := model.SaidLine{Session: session, Item: item, Record: record, Kind: kind, At: testNow.Add(-time.Hour), Line: line, Marks: [][2]int{}}
	if before, _, ok := strings.Cut(line, "comma"); ok {
		from := len([]rune(before))
		s.Marks = [][2]int{{from, from + len("comma")}}
	}
	return s
}

// commas is what a search for "comma" finds: in the second card's current
// conversation (cur), its earlier one, a conversation of an agent in Archived,
// one no agent had, and one only the index still has.
func commas(race model.Agent) model.Found {
	resume := model.ResumeCommands(model.HarnessClaude, sessionAlone, "/Users/you/projects/quill")
	return model.Found{Search: "comma", Matching: 5, State: model.SearchReady, Conversations: []model.FoundConversation{
		{Harness: model.HarnessClaude, SessionID: race.SessionID, Title: "fix token refresh race", Folder: "atlas", Cwd: "/Users/you/projects/atlas", LastAt: testNow.Add(-44 * time.Minute),
			Source: model.SaidInTranscript, Agent: race.ID, AgentTitle: race.Title, OnBoard: true, Current: true, Matches: 7, Said: []model.SaidLine{
				saidAt(race.SessionID, "", "300.0", model.RecordPrompt, "Make the widget parser tolerate a trailing comma. Keep the old error for two commas: 文字化け"),
				saidAt(race.SessionID, "", "1600.0", model.RecordText, "Done: a trailing comma is fine now, and two still fail as before."),
			}},
		{Harness: model.HarnessClaude, SessionID: sessionB, Title: "the lexer first", Folder: "atlas", Cwd: "/Users/you/projects/atlas", LastAt: testNow.Add(-26 * time.Hour),
			Source: model.SaidInTranscript, Agent: race.ID, AgentTitle: race.Title, OnBoard: true, Matches: 1, Said: []model.SaidLine{
				saidAt(sessionB, "", "400.0", model.RecordText, "I'll look at the parser first, then the tests that cover the comma."),
			}},
		{Harness: model.HarnessClaude, SessionID: "0a1b2c3d-0000-4000-8000-0000000000f6", Folder: "attn", Cwd: "/Users/you/projects/attn", LastAt: testNow.Add(-3 * 24 * time.Hour),
			Source: model.SaidInCopy, Agent: "a-00000000000b", AgentTitle: "meters: each card's context", Matches: 1, Said: []model.SaidLine{
				saidAt("0a1b2c3d-0000-4000-8000-0000000000f6", "a17b", "80.0", model.RecordText, "The report: every comma in the fixtures is a separator, none is text."),
			}},
		{Harness: model.HarnessClaude, SessionID: sessionAlone, Title: "a comma splice in the style guide", Folder: "quill", Cwd: "/Users/you/projects/quill", LastAt: testNow.Add(-5 * 24 * time.Hour),
			Source: model.SaidInTranscript, Matches: 2, Resume: resume, Said: []model.SaidLine{
				saidAt(sessionAlone, "", "300.0", model.RecordPrompt, "is this a comma splice?"),
			}},
		{Harness: model.HarnessClaude, SessionID: sessionGone, Folder: "quill", Cwd: "/Users/you/projects/quill", LastAt: testNow.Add(-40 * 24 * time.Hour),
			Source: model.SaidInIndex, Matches: 1, Said: []model.SaidLine{
				saidAt(sessionGone, "", "300.0", model.RecordPrompt, "why does the serial comma matter here"),
			}},
	}}
}

// saidModel is the board at w×h with Search open, the daemon finding commas
// for "comma" and serving the transcripts they are in.
func saidModel(t *testing.T, w, h int, pressed ...string) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, cardFixture(t), w, h)
	race := m.board.Columns[0].Rows[1]
	api.archived, api.found = archivedAgents(), commas(race)
	api.conversations = map[string]model.Conversations{race.ID: conversations(race.ID)}
	records := transcriptRecords()
	api.transcripts = map[string][]model.Record{
		transcriptKey(race.ID, ""): records, transcriptKey(race.ID, sessionB): records[:4], itemKey("a-00000000000b", "a17b"): {{ID: "80.0", Kind: model.RecordText, Text: "The report: every comma in the fixtures is a separator, none is text."}},
		transcriptKey("", sessionAlone): records, transcriptKey("", sessionGone): {records[2], records[3]},
	}
	api.indexed = map[string]bool{transcriptKey("", sessionGone): true}
	m.status.Search = &model.SearchStatus{State: model.SearchReady, Conversations: 133}
	return switchBy(t, switchBy(t, m, "6", "/"), pressed...), api
}

// foundCommas is saidModel with "comma" searched for and kept.
func foundCommas(t *testing.T, w, h int, pressed ...string) (Model, *fakeAPI) {
	t.Helper()
	m, api := saidModel(t, w, h)
	return switchBy(t, typeText(t, m, "comma"), append([]string{"enter"}, pressed...)...), api
}

func hitSelected(t *testing.T, m Model) hit {
	t.Helper()
	h, ok := m.hitsTable().selected(m.said.list)
	if !ok {
		t.Fatalf("nothing is selected:\n%s", stripped(m))
	}
	return h
}

// Golden frames of Search: nothing typed, what was found at each size and in
// zen, while typing, nothing found, and each kind of conversation opened.
func TestSaidGolden(t *testing.T) {
	for _, size := range [][2]int{{60, 24}, {80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		name := fmt.Sprintf("said_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) {
			m, _ := foundCommas(t, size[0], size[1], "j")
			golden(t, name, m)
			fitsTheWindow(t, m)
		})
	}
	for _, tc := range []struct {
		name    string
		w, h    int
		pressed []string
	}{
		{"said_conversation_120x32", 120, 32, []string{"j", "j", "j", "j", "enter"}},
		{"said_conversation_80x24", 80, 24, []string{"j", "j", "j", "j", "enter"}},
		{"said_conversation_80x20", 80, 20, []string{"j", "j", "j", "j", "enter"}},
		{"said_indexed_120x32", 120, 32, []string{"G", "enter"}},
		{"said_agent_120x32", 120, 32, []string{"enter"}},
		{"said_earlier_120x32", 120, 32, []string{"j", "j", "enter"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := foundCommas(t, tc.w, tc.h, tc.pressed...)
			golden(t, tc.name, m)
			fitsTheWindow(t, m)
		})
	}
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		name := fmt.Sprintf("said_hosts_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) {
			m, _ := commasOnHosts(t, size[0], size[1])
			golden(t, name, m)
			fitsTheWindow(t, m)
		})
	}
	t.Run("said_nothing_typed_120x32", func(t *testing.T) {
		m, _ := saidModel(t, 120, 32)
		golden(t, "said_nothing_typed_120x32", m)
	})
	t.Run("said_none_120x32", func(t *testing.T) {
		m, api := saidModel(t, 120, 32)
		api.found.Note = model.SearchNote(model.SearchBuilding, "")
		golden(t, "said_none_120x32", typeText(t, m, "zebra"))
	})
	t.Run("said_zen_120x32", func(t *testing.T) {
		m, api := foundCommas(t, 120, 32)
		api.view = model.ViewZen
		golden(t, "said_zen_120x32", refetched(t, m, api))
	})
}

func TestSearchNavigationBeforeTyping(t *testing.T) {
	m, _ := apiModel(t, cardFixture(t), 120, 32)
	m = switchBy(t, m, "6")
	if m.said.search.typing || shownView(m) != viewSearch {
		t.Fatal("Search should wait for /")
	}
	if m = switchBy(t, m, "5"); shownView(m) != memoryRow {
		t.Fatal("5 should open Memory")
	}
}

// / opens the box in Search; each key searches, the first
// message found selected; ↑ and ↓ move through them; Enter keeps the words,
// and Esc clears them, then goes to the board, at once where nothing is typed.
func TestSaidSearchesAsYouType(t *testing.T) {
	m, api := saidModel(t, 120, 32)
	if shownView(m) != viewSearch || !m.said.search.typing || len(api.saidSearches) != 0 {
		t.Fatalf("6: %s, typing %v, searched for %q", shownView(m), m.said.search.typing, api.saidSearches)
	}
	if m := press(t, m, "esc"); shownView(m) != viewBoard {
		t.Errorf("Esc with nothing typed: %s", shownView(m))
	}
	m = typeText(t, m, "comma")
	if want := []string{"c", "co", "com", "comm", "comma"}; !slices.Equal(api.saidSearches, want) {
		t.Errorf("searched for %q, want %q", api.saidSearches, want)
	}
	if h := hitSelected(t, m); h.said.Record != "300.0" || !h.in.Current {
		t.Errorf("the first message found isn't selected: %+v", h.said)
	}
	if words := statusWords(m); !strings.HasSuffix(words, "5 conversations enter keep · esc clear") {
		t.Errorf("while typing: %q", words)
	}
	m = press(t, m, "down")
	if h := hitSelected(t, m); h.said.Record != "1600.0" {
		t.Errorf("↓ while typing: %+v", h.said)
	}
	m = switchBy(t, m, "enter")
	if m.said.search.typing || locationWords(m) != "/comma" || !strings.Contains(stripped(m), "╭─ search (5 of 133 conversations) ─") {
		t.Errorf("kept: the location bar %q\n%s", locationWords(m), stripped(m))
	}
	if words := statusWords(m); !strings.HasPrefix(words, "⏎ its transcript → / edit esc clear") {
		t.Errorf("the keys: %q", words)
	}
	m = switchBy(t, m, "esc")
	if shownView(m) != viewSearch || m.said.search.on() || len(m.said.found.Conversations) != 0 || !strings.Contains(stripped(m), "/ finds what was said") {
		t.Errorf("Esc over words kept: %s, %q\n%s", shownView(m), m.said.search.words(), stripped(m))
	}
	if m = press(t, m, "q"); shownView(m) != viewBoard {
		t.Errorf("q: %s", shownView(m))
	}
	// The palette's row, its words and a paste find it too.
	m, api = saidModel(t, 120, 32, "esc", ":")
	m = switchBy(t, typeText(t, m, "said"), "enter", "/")
	m = send(t, m, tea.PasteMsg{Content: "zebra"})
	if shownView(m) != viewSearch || m.said.search.words() != "zebra" || !m.said.asking || len(api.saidSearches) != 0 {
		t.Errorf("from the palette, pasted: %s, %q, asking %v", shownView(m), m.said.search.words(), m.said.asking)
	}
}

// One search runs at a time: words typed meanwhile are searched for once it
// answers, the last of them alone, and an answer for others isn't shown.
func TestSaidSearchesOnceAtATime(t *testing.T) {
	m, api := saidModel(t, 120, 32)
	m, first := pressCmd(t, m, "c")
	for _, k := range []string{"o", "m", "m", "a"} {
		var cmd tea.Cmd
		if m, cmd = pressCmd(t, m, k); cmd != nil {
			t.Fatalf("%s searched while a search ran", k)
		}
	}
	next, cmd := m.Update(first())
	m = next.(Model)
	if m.said.words != "" || !strings.Contains(stripped(m), "searching…") {
		t.Errorf("an answer for %q is shown:\n%s", m.said.words, stripped(m))
	}
	m = settle(t, m, cmd)
	if want := []string{"c", "comma"}; !slices.Equal(api.saidSearches, want) || len(m.said.found.Conversations) != 5 {
		t.Errorf("searched for %q, %d found", api.saidSearches, len(m.said.found.Conversations))
	}
}

// A conversation's name, folder, time and matches show once, in the first of
// its rows shown, wherever the list is scrolled to; its words are marked.
func TestSaidRows(t *testing.T) {
	m, _ := foundCommas(t, 200, 50)
	screen := stripped(m)
	if n := strings.Count(screen, "token refresh, safely"); n != 2 {
		t.Errorf("the agent of two conversations is named %d times:\n%s", n, screen)
	}
	for _, want := range []string{"atlas    44m ago", "you ", "subagent ", "  7 ", "untitled", "40d ago"} {
		if !strings.Contains(screen, want) {
			t.Errorf("lacks %q:\n%s", want, screen)
		}
	}
	if s := styleAt(t, m, "comma is fine now"); !sameColor(s.Fg, m.pal.accent) {
		t.Errorf("the word found isn't marked: %v", s.Fg)
	}
	if s := styleAt(t, m, " is fine now"); sameColor(s.Fg, m.pal.accent) {
		t.Error("what follows the word is marked")
	}
	// Scrolled past the first of its rows, the next one names it.
	short, _ := foundCommas(t, 120, 11, "G")
	short.said.list = tableState{row: 3, start: 1}
	lines := strings.Split(short.hitsTable().draw(short.said.list, 118, 7), "\n")
	if !strings.Contains(strings.Join(lines, "\n"), "token refresh, safely") || strings.Contains(strings.Join(lines, "\n"), "Make the widget") {
		t.Errorf("scrolled past its first row:\n%s", strings.Join(lines, "\n"))
	}
}

// A line too long for its column begins nearer the first words found where they
// would be cut off, and only there.
func TestSaidWithin(t *testing.T) {
	for _, tt := range []struct {
		line string
		w    int
		want string
	}{
		{"is this a comma splice?", 40, "is this a comma splice?"},
		{"is this a comma splice?", 16, "is this a comma splice?"}, // the … after it
		{"is this a comma splice?", 15, "…is a comma splice?"},
		{"…the files put a comma after the last field", 18, "…put a comma after the last field"},
		{"文字化け文字化け comma 文字", 18, "…化け comma 文字"},
		{"a, b, c, d, e, f, comma", 6, "…, comma"},
		{"nothing is marked in this one", 10, "nothing is marked in this one"},
	} {
		got := saidWithin(saidAt("s", "", "1.0", model.RecordText, tt.line), tt.w)
		if got.Line != tt.want {
			t.Errorf("%q in %d cells: %q, want %q", tt.line, tt.w, got.Line, tt.want)
		}
		for _, mark := range got.Marks {
			if word := string([]rune(got.Line)[mark[0]:mark[1]]); word != "comma" {
				t.Errorf("%q in %d cells marks %q", tt.line, tt.w, word)
			}
		}
	}
	if s := (model.SaidLine{Line: "short", Marks: [][2]int{{9, 12}}}); saidWithin(s, 3).Line != "short" {
		t.Error("marks past the line's end cut it")
	}
}

// Enter opens the transcript at the message, a third of the way down and not
// followed: an agent's current conversation on its Transcript tab; an earlier
// one, and a subagent's, one level into Conversations. Esc goes back to what
// was found, on the same message.
func TestSaidOpensAnAgent(t *testing.T) {
	m, api := foundCommas(t, 120, 32, "enter")
	race := m.board.Columns[0].Rows[1]
	tv := m.shownTranscript()
	if m.open.id != race.ID || m.open.tab != tabTranscript || m.open.drilled() || tv == nil || tv.following {
		t.Fatalf("Enter: %q on tab %d, %+v", m.open.id, m.open.tab, tv)
	}
	if r, _ := tv.selected(); r.ID != "300.0" || api.transcriptQueries[0] != (model.TranscriptQuery{At: "300.0"}) {
		t.Errorf("opened at %q, asked %+v", r.ID, api.transcriptQueries[0])
	}
	if words := ruleWords(m); !strings.HasPrefix(words, "search › agent token refresh, safely") {
		t.Errorf("the rule %q", words)
	}
	if bar := statusWords(m); !strings.Contains(bar, "esc search ←") {
		t.Errorf("the keys %q", bar)
	}
	m = switchBy(t, m, "esc")
	if h := hitSelected(t, m); shownView(m) != viewSearch || h.said.Record != "300.0" || !m.said.search.on() {
		t.Errorf("Esc: %s on %+v", shownView(m), h.said)
	}

	m = switchBy(t, m, "j", "j", "enter")
	r, _ := m.open.drill.selected()
	if m.open.id != race.ID || m.open.drill.session != sessionB || r.ID != "400.0" || !strings.HasPrefix(ruleWords(m), "search › agent › conversation 4c1e2f3a") ||
		!strings.Contains(stripped(m), "conversation 2 of 3") {
		t.Errorf("an earlier conversation: %+v, the rule %q\n%s", m.open.drill, ruleWords(m), stripped(m))
	}
	if m = switchBy(t, m, "esc"); m.open.tab != tabConversations || m.open.conversations.row != 1 {
		t.Errorf("Esc from it: tab %d, row %d", m.open.tab, m.open.conversations.row)
	}

	// An agent the board doesn't show, and one of its subagents.
	m = switchBy(t, m, "esc", "j", "enter")
	if m.open.id != "a-00000000000b" || m.open.drill.item != "a17b" || len(m.open.drill.records) != 1 {
		t.Errorf("a subagent's: %q, %+v", m.open.id, m.open.drill)
	}
	if last := api.transcriptQueries[len(api.transcriptQueries)-1]; last.Item != "a17b" || last.Session != "0a1b2c3d-0000-4000-8000-0000000000f6" {
		t.Errorf("read %+v", last)
	}
	// [ and ] go through the agents found.
	if words := locationWords(m); words != "/comma · 1 of 1 agent 2 of 2 found ? keys" {
		t.Errorf("the location bar %q", words)
	}
	if m = switchBy(t, m, "["); m.open.id != race.ID {
		t.Errorf("[ opened %q", m.open.id)
	}
}

// A conversation no agent had opens one level in from Search, saying where it
// was and how to go on with it, with a transcript's keys; the numbers don't
// switch views there, and Esc goes back to what was found.
func TestSaidOpensAConversation(t *testing.T) {
	m, api := foundCommas(t, 120, 32, "j", "j", "j", "j", "enter")
	r, _ := m.said.read.selected()
	if !m.said.reading() || r.ID != "300.0" || m.said.read.following || m.keyView() != model.KeyViewTranscript {
		t.Fatalf("Enter: %+v, keys of %s", m.said.read, m.keyView())
	}
	if words := ruleWords(m); words != "search › conversation a comma splice in the style guide" {
		t.Errorf("the rule %q", words)
	}
	screen := stripped(m)
	for _, want := range []string{"in /Users/you/projects/quill", "cd /Users/you/projects/quill\n", "claude --resume " + sessionAlone, "paused · F follows", "esc  search ←"} {
		if !strings.Contains(strings.ReplaceAll(screen, "  \n", "\n"), want) && !strings.Contains(screen, strings.TrimSpace(want)) {
			t.Errorf("lacks %q:\n%s", want, screen)
		}
	}
	m = switchBy(t, m, "F")
	if last := api.transcriptQueries[len(api.transcriptQueries)-1]; !m.said.read.following || last.Session != sessionAlone || last.Wait != followWait {
		t.Errorf("F: following %v, read %+v", m.said.read.following, last)
	}
	if m = switchBy(t, m, "k", "t", "3", "p"); !m.said.reading() || m.said.read.following || !m.timestamps || m.form != nil {
		t.Errorf("k, t, 3, p: %+v", m.said.read)
	}
	if at := switchBy(t, m, ":"); !slices.ContainsFunc(at.command.items, func(it paletteItem) bool { return rowText(at, it) == "view Search conversations… q" }) {
		t.Errorf("the palette's rows %q", offered(at))
	}
	m = switchBy(t, m, "esc")
	if h := hitSelected(t, m); m.said.reading() || h.in.SessionID != sessionAlone {
		t.Errorf("Esc: %+v", h)
	}
	// Leaving for another view closes it.
	m = switchBy(t, m, "enter")
	if m, _ = m.openBoard(); m.said.reading() || shownView(m) != viewBoard {
		t.Errorf("leaving it: %s", shownView(m))
	}
}

// One only the index still has says so, offers no way to resume it, and is
// never followed.
func TestSaidOpensWhatTheIndexKept(t *testing.T) {
	m, api := foundCommas(t, 120, 32, "G", "enter")
	screen := strings.Join(strings.Fields(stripped(m)), " ")
	if !m.said.read.indexed || !strings.Contains(screen, "it can't be resumed") || strings.Contains(screen, "claude --resume") || strings.Contains(screen, "follow") {
		t.Errorf("%+v\n%s", m.said.read, screen)
	}
	for _, q := range api.transcriptQueries {
		if q.After != "" {
			t.Errorf("read on from what the index kept: %+v", q)
		}
	}
	// Of a subagent's report, nothing is said of its conversation's copy.
	report := strings.Join(m.copyLines(transcriptView{item: "a17b", indexed: true}, 200), "")
	if !strings.Contains(report, "this subagent's transcript") || strings.Contains(report, "no copy") {
		t.Errorf("a report: %q", report)
	}
}

// commasOnHosts is foundCommas with one of the conversations no agent had on
// devbox, where the first one's id is one's too, the last found.
func commasOnHosts(t *testing.T, w, h int, pressed ...string) (Model, *fakeAPI) {
	t.Helper()
	m, api := saidModel(t, w, h)
	found := &api.found
	found.Conversations[3].Host, found.Conversations[3].Resume = "devbox", nil
	twin := found.Conversations[0]
	twin.Host, twin.Agent, twin.AgentTitle, twin.Title = "devbox", "", "", "the same id on devbox"
	found.Conversations, found.Matching = append(found.Conversations, twin), 6
	found.Note = "not every conversation on staging is searched yet: attn isn't connected to it"
	api.apart = map[string]string{transcriptKey("", twin.SessionID): "devbox"}
	api.transcripts[transcriptKey("", twin.SessionID)] = transcriptRecords()[:2]
	return switchBy(t, typeText(t, m, "comma"), append([]string{"enter"}, pressed...)...), api
}

// A conversation on a host names it and opens from there; with the host not
// answering, what is read says so, and nothing follows it.
func TestSaidOnAHost(t *testing.T) {
	m, api := commasOnHosts(t, 120, 32, "j", "j", "j", "j", "enter")
	last := api.transcriptQueries[len(api.transcriptQueries)-1]
	if screen := stripped(m); !m.said.reading() || last.Host != "devbox" || last.Session != sessionAlone || !strings.Contains(screen, "on devbox · in /Users/you/projects/quill") || strings.Contains(screen, "to go on with it") {
		t.Errorf("read %+v:\n%s", last, screen)
	}
	m = switchBy(t, m, "/", "c", "enter")
	if q := api.matchQueries[len(api.matchQueries)-1]; q.Host != "devbox" || q.Session != sessionAlone {
		t.Errorf("searched %+v", q)
	}
	m, api = commasOnHosts(t, 120, 32, "G")
	if h := hitSelected(t, m); h.in.Host != "devbox" || h.in.SessionID != m.said.found.Conversations[0].SessionID {
		t.Fatalf("the last: %+v", h)
	}
	m = switchBy(t, m, "enter")
	screen := strings.Join(strings.Fields(stripped(m)), " ")
	if last := api.transcriptQueries[len(api.transcriptQueries)-1]; !m.said.read.indexed || last.After != "" || !strings.Contains(screen, "devbox isn't answering") || strings.Contains(screen, "deleted") {
		t.Errorf("read %+v:\n%s", last, screen)
	}
}

// longTranscript is n prompts, "message 0" on.
func longTranscript(n int) []model.Record {
	out := make([]model.Record, n)
	for i := range out {
		out[i] = model.Record{ID: fmt.Sprintf("%d.0", i), Kind: model.RecordPrompt, Text: fmt.Sprintf("message %d", i)}
	}
	return out
}

// Opened at a message far from both ends, a transcript reads the page around
// it, then on only as the selection nears the last read, never following
// until it reaches the end; what it reads on isn't counted as new. F goes to
// the end at once.
func TestTranscriptAtAMessagePages(t *testing.T) {
	m, api := saidModel(t, 120, 32)
	api.transcripts[transcriptKey("", sessionAlone)] = longTranscript(300)
	api.found.Conversations[3].Said[0].Record = "100.0"
	m = switchBy(t, typeText(t, m, "comma"), "enter", "j", "j", "j", "j", "enter")
	tv := m.shownTranscript // of m as it is when asked
	if r, _ := tv().selected(); r.ID != "100.0" || len(tv().records) != 100 || !tv().more || len(api.transcriptQueries) != 1 {
		t.Fatalf("opened on %q, %d records, %d reads", r.ID, len(tv().records), len(api.transcriptQueries))
	}
	for range 60 {
		m = switchBy(t, m, "j")
	}
	if r, _ := tv().selected(); r.ID != "160.0" || len(tv().records) != 200 || tv().following || tv().unseen != 0 {
		t.Errorf("60 down: on %q, %d records, following %v, %d unseen", r.ID, len(tv().records), tv().following, tv().unseen)
	}
	if last := api.transcriptQueries[len(api.transcriptQueries)-1]; last.After != "150" || last.Wait != 0 {
		t.Errorf("read on with %+v", last)
	}
	end := switchBy(t, m, "F")
	if r, _ := end.said.read.selected(); r.ID != "299.0" || !end.said.read.following || end.said.read.more {
		t.Errorf("F: on %q, following %v", r.ID, end.said.read.following)
	}
	for range 200 {
		m = switchBy(t, m, "j")
	}
	if r, _ := tv().selected(); r.ID != "299.0" || !tv().following || tv().more {
		t.Errorf("at the end: on %q, following %v, more %v", r.ID, tv().following, tv().more)
	}
	// One that no longer has the message shows its end, saying so.
	api.found.Conversations[3].Said[0].Record = "9999.0"
	m = switchBy(t, m, "esc", "esc", "/")
	m = switchBy(t, typeText(t, m, "comma"), "enter", "j", "j", "j", "j", "enter")
	if r, _ := tv().selected(); r.ID != "299.0" || len(m.toasts) == 0 || !strings.Contains(m.toasts[len(m.toasts)-1].text, "no longer in the transcript") {
		t.Errorf("a message gone: on %q, toasts %+v", r.ID, m.toasts)
	}
}

// What only the index kept is read on to its end a page after another, as
// there is no transcript to read the end of.
func TestIndexedTranscriptGoesToItsEnd(t *testing.T) {
	m, api := saidModel(t, 120, 32)
	api.transcripts[transcriptKey("", sessionGone)] = longTranscript(300)
	api.found.Conversations[4].Said[0].Record = "10.0"
	m = switchBy(t, typeText(t, m, "comma"), "enter", "G", "enter", "G")
	if r, _ := m.said.read.selected(); r.ID != "299.0" || m.said.read.more || m.said.read.polling {
		t.Errorf("G: on %q, %+v", r.ID, api.transcriptQueries)
	}
}

// Without an index, Search says why in the daemon's words, and searches again
// as the board refreshes; a daemon from before it is told apart.
func TestSaidUnavailable(t *testing.T) {
	off := &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemSearchOff, Detail: model.SearchNote(model.SearchTurnedOff, "")}}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{off, "conversations aren't searched: config.yaml says search: off"},
		{&client.APIError{Status: http.StatusNotFound}, "this daemon can't search conversations"},
		{errors.New("no route"), "conversations can't be searched: no route"},
	} {
		m, api := saidModel(t, 120, 32)
		api.foundErr = tc.err
		m = typeText(t, m, "comma")
		if !strings.Contains(stripped(m), tc.want) || !strings.Contains(statusWords(m), "not searched") {
			t.Errorf("lacks %q:\n%s", tc.want, stripped(m))
		}
		api.foundErr = nil
		if m = settle(t, m, m.fetchCmd()); m.said.err != "" || len(m.said.found.Conversations) != 5 {
			t.Errorf("after a refresh: %q, %d found", m.said.err, len(m.said.found.Conversations))
		}
		// A later failure for the same words keeps what was found.
		api.foundErr = tc.err
		m = settle(t, m, m.findSaid())
		if !strings.Contains(stripped(m), tc.want) || len(m.said.found.Conversations) != 5 {
			t.Errorf("a failure after: %d found\n%s", len(m.said.found.Conversations), stripped(m))
		}
	}
}

// While conversations are still being read, Search says so and looks again in
// a while, only while it shows.
func TestSaidWhileBuilding(t *testing.T) {
	m, api := saidModel(t, 120, 32)
	m.after = func(d time.Duration, msg tea.Msg) tea.Cmd { return func() tea.Msg { return timedMsg{d, msg} } }
	api.found.State, api.found.Note = model.SearchBuilding, model.SearchNote(model.SearchBuilding, "")
	m, cmd := pressCmd(t, m, "c")
	m, timers := settleTimers(t, m, cmd)
	due, ok := timerOf[saidDueMsg](timers)
	if !ok || due.d != saidAgain || !strings.Contains(stripped(m), "not every conversation is searched yet") {
		t.Fatalf("timers %+v\n%s", timers, stripped(m))
	}
	m = typeText(t, m, "omma")
	if m = settle(t, send(t, m, due.msg), nil); m.said.due {
		t.Error("still due")
	}
	searched := len(api.saidSearches)
	m = settle(t, m, func() tea.Msg { return saidDueMsg{} })
	if len(api.saidSearches) != searched {
		t.Error("two searches at a time")
	}
	away, _ := saidModel(t, 120, 32, "esc")
	if _, cmd := away.Update(saidDueMsg{}); cmd != nil {
		t.Error("searched while the board shows")
	}
}

// With the mouse on, a click selects a message and another opens it; the wheel
// moves through them, and scrolls a conversation.
func TestSaidMouse(t *testing.T) {
	m, _ := foundCommas(t, 120, 32)
	m.mouse = model.MouseOn
	click := func(y int) {
		next, cmd := m.Update(tea.MouseClickMsg{X: 10, Y: m.bodyTop() + y, Button: tea.MouseLeft})
		m = settle(t, next.(Model), cmd)
	}
	wheel := func(b tea.MouseButton) {
		next, cmd := m.Update(tea.MouseWheelMsg{X: 10, Y: 10, Button: b})
		m = settle(t, next.(Model), cmd)
	}
	click(6)
	if h := hitSelected(t, m); h.in.SessionID != sessionAlone {
		t.Fatalf("a click selected %+v", h.said)
	}
	wheel(tea.MouseWheelDown)
	wheel(tea.MouseWheelUp)
	click(6)
	if !m.said.reading() {
		t.Fatal("a click on the message selected didn't open it")
	}
	sel, off := m.said.read.sel, m.said.read.off
	if wheel(tea.MouseWheelDown); m.said.read.sel == sel && m.said.read.off == off {
		t.Error("the wheel didn't scroll the conversation")
	}
}

// Switching away keeps the words and the message selected, and searches again
// as you come back.
func TestSaidKeepsItsState(t *testing.T) {
	m, api := foundCommas(t, 120, 32, "j", "j", "1")
	searched := len(api.saidSearches)
	m = switchBy(t, m, "6")
	if h := hitSelected(t, m); m.said.search.typing || m.said.search.words() != "comma" || h.in.SessionID != sessionB || len(api.saidSearches) != searched+1 {
		t.Errorf("back: %q, on %+v, %d searches", m.said.search.words(), h.said, len(api.saidSearches)-searched)
	}
	if b, ok := m.keys.binding(keys.ViewSearch); !ok || !slices.Equal(b.Keys, []string{"6"}) {
		t.Errorf("its key %+v", b)
	}
}
