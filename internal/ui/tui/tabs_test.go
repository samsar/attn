package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// sessionB is the made-up session of the conversation before the agent's
// current one.
const sessionB = "4c1e2f3a-0000-4000-8000-0000000000b2"

// transcriptRecords is a made-up conversation with every kind of record: a
// slash command and its output, a two-line prompt with wide runes and an
// emoji, Claude's words, tool calls (short, long, one-line, error,
// too-long-to-read, still running), and Claude Code's notes.
func transcriptRecords() []model.Record {
	at := func(m int) time.Time { return testNow.Add(time.Duration(m-60) * time.Minute) }
	lines := make([]string, 40)
	for i := range lines {
		lines[i] = fmt.Sprintf("%6d→line %d of the parser", i+1, i+1)
	}
	return []model.Record{
		{ID: "100.0", At: at(1), Kind: model.RecordPrompt, Text: "/model opus"},
		{ID: "200.0", At: at(1), Kind: model.RecordNotice, Notice: model.NoticeOutput, Text: "Set model to opus (claude-opus-5-5)"},
		{ID: "300.0", At: at(2), Kind: model.RecordPrompt, Text: "Make the widget parser tolerate a trailing comma.\nKeep the old error for two commas: 文字化け 🎉"},
		{ID: "400.0", At: at(3), Kind: model.RecordText, Text: "I'll look at the parser first, then the tests that cover the error for two commas in a row."},
		{ID: "500.0", At: at(4), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "git status --short", Result: &model.ToolResult{Lines: 3, Head: []string{" M parser.go", " M parser_test.go", "?? notes.md"}}}},
		{ID: "600.0", At: at(5), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Read", Input: "internal/widget/parser.go", Result: &model.ToolResult{Lines: 60, Head: lines}}},
		{ID: "700.0", At: at(6), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Grep", Input: "trailing", Result: &model.ToolResult{Lines: 1, Head: []string{"No matches found"}}}},
		{ID: "800.0", At: at(7), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Edit", Input: "internal/widget/parser.go", Result: &model.ToolResult{Error: true, Lines: 1, Head: []string{"File has not been read yet. Read it first before writing to it."}}}},
		{ID: "900.0", At: at(8), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "notes-server - search_notes (MCP)", Input: "comma rules", Result: &model.ToolResult{TooLong: true, Bytes: 3_200_000}}},
		{ID: "1000.0", At: at(9), Kind: model.RecordNotice, Notice: model.NoticeInterrupted, Text: "interrupted by you"},
		{ID: "1100.0", At: at(10), Kind: model.RecordPrompt, Text: "also run the tests when you're done"},
		{ID: "1200.0", At: at(11), Kind: model.RecordNotice, Notice: model.NoticeTask, Text: "a background task completed: Background build finished"},
		{ID: "1300.0", At: at(12), Kind: model.RecordNotice, Notice: model.NoticeError, Text: "API Error: 529 the service is overloaded"},
		{ID: "1400.0", At: at(13), Kind: model.RecordNotice, Notice: model.NoticeCompacted, Text: "Conversation compacted"},
		{ID: "1500.0", At: at(14), Kind: model.RecordNotice, Notice: model.NoticeInfo, Text: "Context low · run /compact"},
		{ID: "1600.0", At: at(15), Kind: model.RecordText, Text: "Done: a trailing comma is fine now, and two still fail as before."},
		{ID: "1700.0", At: at(16), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "go test ./internal/widget/..."}},
	}
}

// agentEvents is an agent's events, newest first, one from each source.
func agentEvents() []model.AgentEvent {
	events := []model.AgentEvent{
		{Source: "you", Type: "intent", Summary: "active → waiting on ci"},
		{Source: "hook", Type: "activity", Summary: "needs you · approval"},
		{Source: "poll", Type: "activity", Summary: "running"},
		{Source: "you", Type: "card", Summary: "you edited its card: goal"},
		{Source: "timer", Type: "intent", Summary: "paused → active · its time came"},
		{Source: "poll", Type: "conversation.started", Summary: "a new conversation in its process: /clear or /resume"},
		{Source: "poll", Type: "agent.adopted", Summary: "attn found it: needs you · turn done"},
	}
	for i := range events {
		events[i].Seq = int64(len(events) - i)
		events[i].At = testNow.Add(-time.Duration(i*7) * time.Minute)
		events[i].SessionID = sessionB
		events[i].Payload = []byte(`{}`)
	}
	return events
}

// conversations is an agent's three conversations, most recent first: the
// current one, one ended by /clear, and one whose terminal closed.
func conversations(id string) model.Conversations {
	return model.Conversations{Agent: id, Conversations: []model.Conversation{
		{SessionID: "9b07d3f1-0000-4000-8000-0000000000c3", Number: 3, StartedAt: testNow.Add(-2 * time.Hour), End: model.EndCurrent},
		{SessionID: sessionB, Number: 2, StartedAt: testNow.Add(-26 * time.Hour), EndedAt: testNow.Add(-2 * time.Hour), End: model.EndNext},
		{SessionID: "0a1b2c3d-0000-4000-8000-0000000000a1", Number: 1, StartedAt: testNow.Add(-50 * time.Hour), EndedAt: testNow.Add(-27 * time.Hour), End: model.EndClosed},
	}}
}

// tabsModel is the board at w×h with the second card's agent selected and its
// transcripts, conversations and events served; then keys pressed, every read
// they start answered.
func tabsModel(t *testing.T, w, h int, pressed ...string) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, cardFixture(t), w, h)
	a := m.board.Columns[0].Rows[1]
	api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): transcriptRecords(), transcriptKey(a.ID, sessionB): transcriptRecords()[:4]}
	api.conversations = map[string]model.Conversations{a.ID: conversations(a.ID)}
	api.events = map[string][]model.AgentEvent{a.ID: agentEvents()}
	return pressAll(t, press(t, m, "j"), pressed...), api
}

// pressAll presses keys, answering every read each starts.
func pressAll(t *testing.T, m Model, pressed ...string) Model {
	t.Helper()
	for _, k := range pressed {
		next, cmd := m.Update(key(k))
		m = settle(t, next.(Model), cmd)
	}
	return m
}

func stripped(m Model) string { return ansi.Strip(m.View().Content) }

// fitsTheWindow fails the test if a line of m's frame is wider than the
// window, or the frame isn't as tall.
func fitsTheWindow(t *testing.T, m Model) {
	t.Helper()
	lines := strings.Split(stripped(m), "\n")
	if len(lines) != m.h {
		t.Errorf("%d×%d: %d lines", m.w, m.h, len(lines))
	}
	for i, l := range lines {
		if n := ansi.StringWidth(l); n > m.w {
			t.Errorf("%d×%d: line %d is %d cells: %q", m.w, m.h, i+1, n, l)
		}
	}
}

// Golden agent view tabs: the Transcript following its end at each size;
// paused and timestamped; a tool's whole output; Conversations and Events;
// and a conversation opened from Conversations.
func TestTabsGolden(t *testing.T) {
	cases := []struct {
		name    string
		w, h    int
		pressed []string
	}{
		{"transcript_80x24", 80, 24, []string{"t"}},
		{"transcript_120x32", 120, 32, []string{"t"}},
		{"transcript_200x50", 200, 50, []string{"t"}},
		{"transcript_60x24", 60, 24, []string{"t"}},
		{"transcript_40x20", 40, 20, []string{"t"}},
		{"transcript_paused_120x32", 120, 32, []string{"t", "k", "k", "k", "t"}},
		{"transcript_expanded_120x32", 120, 32, []string{"t", "g", "j", "j", "j", "j", "j", "enter"}},
		{"conversations_80x24", 80, 24, []string{"d", "3"}},
		{"conversations_120x32", 120, 32, []string{"d", "3"}},
		{"conversations_200x50", 200, 50, []string{"d", "3"}},
		{"events_80x24", 80, 24, []string{"d", "4"}},
		{"events_120x32", 120, 32, []string{"d", "4"}},
		{"events_200x50", 200, 50, []string{"d", "4"}},
		{"conversation_120x32", 120, 32, []string{"d", "3", "j", "enter"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := tabsModel(t, tc.w, tc.h, tc.pressed...)
			golden(t, tc.name, m)
			fitsTheWindow(t, m)
		})
	}
}

// t on the board opens the selected agent on its Transcript tab, as k9s opens
// a pod's logs; its end is read, then followed in a daemon-held loop. In the
// agent view, l and the number keys show tabs, tab and shift+tab cycle them,
// ] and [ keep the tab for the next agent, and Esc returns to the board.
func TestTabsKeys(t *testing.T) {
	m, api := tabsModel(t, 120, 32, "t")
	race := m.board.Columns[0].Rows[1]
	if m.open.id != race.ID || m.open.tab != tabTranscript || len(m.open.transcript.records) != len(transcriptRecords()) {
		t.Fatalf("t opened %q on tab %d with %d records", m.open.id, m.open.tab, len(m.open.transcript.records))
	}
	q := api.transcriptQueries
	if len(q) < 2 || q[0] != (model.TranscriptQuery{}) || q[1].After != "17" || q[1].Wait != followWait || q[1].Session != "" {
		t.Errorf("reads %+v, want the end, then after it, waiting", q[:min(len(q), 2)])
	}
	steps := []struct {
		key string
		tab agentTab
	}{
		{"1", tabOverview}, {"l", tabTranscript}, {"3", tabConversations}, {"4", tabEvents}, {"5", tabBackground}, {"2", tabTranscript},
		{"tab", tabConversations}, {"tab", tabEvents}, {"tab", tabBackground}, {"tab", tabOverview}, {"shift+tab", tabBackground},
		{"shift+tab", tabEvents}, {"shift+tab", tabConversations},
	}
	for _, s := range steps {
		if m = pressAll(t, m, s.key); m.open.tab != s.tab || m.open.id != race.ID {
			t.Errorf("%s: tab %d of %q, want %d", s.key, m.open.tab, m.open.id, s.tab)
		}
	}
	if m = pressAll(t, m, "]"); m.open.tab != tabConversations || m.open.id == race.ID {
		t.Errorf("] opened %q on tab %d", m.open.id, m.open.tab)
	}
	if m = pressAll(t, m, "[", "esc"); m.open.id != "" || selectedTitle(m) != race.Title {
		t.Errorf("[ then esc: open %q, %q selected", m.open.id, selectedTitle(m))
	}
	// h and l move between columns on the board.
	if m = pressAll(t, m, "l"); m.open.id != "" || m.col != 1 {
		t.Errorf("l on the board: open %q, column %d", m.open.id, m.col)
	}
	// d opens on the Overview; a custom Transcript tab key works, and the tabs'
	// line names it.
	m = withKeys(t, pressAll(t, m, "h"), yourKeys(map[string][]string{keys.TranscriptTab: {"T"}}))
	if m = pressAll(t, m, "d"); m.open.tab != tabOverview || !strings.Contains(stripped(m), "T Transcript") {
		t.Errorf("d: tab %d\n%s", m.open.tab, stripped(m))
	}
	if m = pressAll(t, m, "T"); m.open.tab != tabTranscript {
		t.Errorf("T: tab %d", m.open.tab)
	}
	if m = pressAll(t, m, "1", "2"); m.open.tab != tabOverview {
		t.Errorf("2, no longer its key: tab %d", m.open.tab)
	}
}

// Following: new records are added below, with the last selected at the
// bottom; a tool call that got its result shows it. Scrolling up stops
// following: new records are counted on the tabs' line and the selection
// stays; F follows again.
func TestTranscriptFollowing(t *testing.T) {
	m, api := tabsModel(t, 120, 32, "t")
	key := transcriptKey(m.open.id, "")
	add := func(rs ...model.Record) {
		api.mu.Lock()
		api.transcripts[key] = append(api.transcripts[key], rs...)
		api.mu.Unlock()
	}
	follow := func(m Model) Model {
		return settle(t, m, m.readTranscript(m.open.transcript, false, true))
	}
	running := transcriptRecords()[16]
	done := running
	done.Tool = &model.ToolCall{Name: "Bash", Input: running.Tool.Input, Result: &model.ToolResult{Lines: 1, Head: []string{"ok example/widget 0.01s"}}}
	api.mu.Lock()
	api.updates = map[string][]model.Record{key: {done}}
	api.mu.Unlock()
	add(model.Record{ID: "1800.0", At: testNow, Kind: model.RecordText, Text: "The tests pass."})
	m = follow(m)
	tv := m.open.transcript
	if len(tv.records) != 18 || tv.sel != 17 || !tv.following || tv.records[16].Tool.Result == nil {
		t.Fatalf("after a follow: %d records, %d selected, following %v, the call answered %v", len(tv.records), tv.sel, tv.following, tv.records[16].Tool.Result != nil)
	}
	if s := stripped(m); !strings.Contains(s, "The tests pass.") || !strings.Contains(s, "ok example/widget") || strings.Contains(s, "running…") {
		t.Errorf("the frame:\n%s", s)
	}

	m = pressAll(t, m, "k")
	add(model.Record{ID: "1900.0", At: testNow, Kind: model.RecordText, Text: "One more thing."}, model.Record{ID: "2000.0", At: testNow, Kind: model.RecordText, Text: "And another."})
	m = follow(m)
	if tv := m.open.transcript; tv.following || tv.sel != 16 || tv.unseen != 2 || !strings.Contains(stripped(m), "paused · 2 new · F follows") {
		t.Errorf("paused: following %v, %d selected, %d unseen\n%s", tv.following, tv.sel, tv.unseen, stripped(m))
	}
	if m = pressAll(t, m, "F"); !m.open.transcript.following || m.open.transcript.sel != 19 || !strings.Contains(stripped(m), "● following") {
		t.Errorf("F: following %v, %d selected", m.open.transcript.following, m.open.transcript.sel)
	}
	// G (go to last) follows again too.
	if m = pressAll(t, m, "g", "G"); !m.open.transcript.following {
		t.Error("G doesn't follow")
	}
}

// A conversation is read a page at a time: scrolling up near the first
// record loads the page before, keeping the selected record in place; at the
// beginning nothing more is asked.
func TestTranscriptPagesBack(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	a := m.board.Columns[0].Rows[1]
	records := make([]model.Record, 0, 250)
	for i := range 250 {
		records = append(records, model.Record{ID: fmt.Sprintf("%d.0", i), Kind: model.RecordText, Text: fmt.Sprintf("words %d", i)})
	}
	api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): records}
	m = pressAll(t, m, "j", "t")
	if tv := m.open.transcript; len(tv.records) != 100 || tv.start != "150" {
		t.Fatalf("the end: %d records, start %q", len(tv.records), tv.start)
	}
	m = pressAll(t, m, "g")
	tv := m.open.transcript
	if len(tv.records) != 200 || tv.start != "50" || tv.records[tv.sel].ID != "150.0" {
		t.Fatalf("after g: %d records, start %q, %s selected", len(tv.records), tv.start, tv.records[tv.sel].ID)
	}
	m = pressAll(t, m, "g", "g")
	if tv := m.open.transcript; len(tv.records) != 250 || tv.start != "" || tv.records[0].ID != "0.0" {
		t.Errorf("at the beginning: %d records, start %q", len(tv.records), tv.start)
	}
	reads := len(api.transcriptQueries)
	if m = pressAll(t, m, "g", "k"); len(api.transcriptQueries) != reads {
		t.Errorf("at the beginning, %d more reads", len(api.transcriptQueries)-reads)
	}
}

// A long-followed transcript keeps at most maxRecords: the oldest pages go as
// more arrive and are re-read when you page back; while the selection is among
// the oldest, none go.
func TestTranscriptKeepsTheNewest(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	a := m.board.Columns[0].Rows[1]
	key := transcriptKey(a.ID, "")
	words := func(from, to int) []model.Record {
		out := make([]model.Record, 0, to-from)
		for i := from; i < to; i++ {
			out = append(out, model.Record{ID: fmt.Sprintf("%d.0", i), Kind: model.RecordText, Text: fmt.Sprintf("words %d", i)})
		}
		return out
	}
	api.transcripts = map[string][]model.Record{key: words(0, 300)}
	m = pressAll(t, m, "j", "t")
	// follow writes records up to to, and follows until it has them.
	follow := func(m Model, to int) Model {
		api.mu.Lock()
		have := len(api.transcripts[key])
		api.transcripts[key] = append(api.transcripts[key], words(have, to)...)
		api.mu.Unlock()
		return settle(t, m, m.readTranscript(m.open.transcript, false, true))
	}

	// 2,000 more, 100 per answer: the first page goes.
	m = follow(m, 2300)
	tv := m.open.transcript
	if len(tv.records) != maxRecords || tv.records[0].ID != "300.0" || tv.start != "300" || tv.records[tv.sel].ID != "2299.0" || !tv.following {
		t.Fatalf("after 2,000 more: %d records from %s, start %q, %s selected, following %v", len(tv.records), tv.records[0].ID, tv.start, tv.records[tv.sel].ID, tv.following)
	}
	m = pressAll(t, m, "g")
	if tv := m.open.transcript; tv.records[0].ID != "200.0" || tv.records[tv.sel].ID != "300.0" || tv.start != "200" {
		t.Fatalf("paging back: from %s, %s selected, start %q", tv.records[0].ID, tv.records[tv.sel].ID, tv.start)
	}
	m = follow(m, 2400)
	if tv := m.open.transcript; len(tv.records) != maxRecords+200 || tv.records[0].ID != "200.0" || tv.records[tv.sel].ID != "300.0" {
		t.Errorf("more while among the oldest: %d records from %s, %s selected", len(tv.records), tv.records[0].ID, tv.records[tv.sel].ID)
	}
	// Following again drops the pages needed to get back under the cap.
	m = follow(pressAll(t, m, "F"), 2450)
	if tv := m.open.transcript; len(tv.records) != maxRecords-50 || tv.records[0].ID != "500.0" || tv.start != "500" || tv.records[tv.sel].ID != "2449.0" {
		t.Errorf("following again: %d records from %s, start %q, %s selected", len(tv.records), tv.records[0].ID, tv.start, tv.records[tv.sel].ID)
	}
}

// A record taller than the screen scrolls a line at a time: k up onto it
// shows its end first, then goes up through it; j goes through it before the
// next.
func TestTranscriptTallRecord(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 80, 24)
	a := m.board.Columns[0].Rows[1]
	long := strings.Repeat("a line of a long plan\n", 40)
	api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): {
		{ID: "1.0", Kind: model.RecordPrompt, Text: "plan it"},
		{ID: "2.0", Kind: model.RecordText, Text: long},
		{ID: "3.0", Kind: model.RecordText, Text: "and that's the plan"},
	}}
	m = pressAll(t, m, "j", "t", "k")
	w, h := m.transcriptArea(&m.open.transcript)
	if tv := m.open.transcript; tv.sel != 1 || tv.off+m.height(&tv, 1, w) != h {
		t.Fatalf("k onto the plan: %d selected at row %d, its end not at the bottom", tv.sel, tv.off)
	}
	m = pressAll(t, m, "k", "k")
	if tv := m.open.transcript; tv.sel != 1 || !strings.Contains(stripped(m), "a line of a long plan") {
		t.Errorf("k within the plan: %d selected", tv.sel)
	}
	for range 60 {
		m = pressAll(t, m, "k")
	}
	if tv := m.open.transcript; tv.sel != 0 || !strings.Contains(stripped(m), "plan it") {
		t.Errorf("k past the plan's start: %d selected\n%s", tv.sel, stripped(m))
	}
	m = pressAll(t, m, "j")
	if tv := m.open.transcript; tv.sel != 1 || tv.off != 0 {
		t.Errorf("j onto the plan: %d selected at row %d, want its start at the top", tv.sel, tv.off)
	}
	for range 60 {
		m = pressAll(t, m, "j")
	}
	if tv := m.open.transcript; tv.sel != 2 || !tv.following {
		t.Errorf("j to the end: %d selected, following %v", tv.sel, tv.following)
	}
}

// Enter expands the selected tool call's output as far as the daemon sent
// it, saying how much more there was; Enter again folds it. On a record
// without more, it does nothing.
func TestTranscriptExpand(t *testing.T) {
	m, _ := tabsModel(t, 120, 60, "t", "g", "j", "j", "j", "j", "j")
	if r, _ := m.open.transcript.selected(); r.ID != "600.0" {
		t.Fatalf("%s selected", r.ID)
	}
	if s := stripped(m); !strings.Contains(s, "… +59 lines · ⏎ shows them") || strings.Contains(s, "line 2 of the parser") || !strings.Contains(s, "⏎  whole output") {
		t.Fatalf("folded:\n%s", s)
	}
	m = pressAll(t, m, "enter")
	if s := stripped(m); !strings.Contains(s, "line 40 of the parser") || !strings.Contains(s, "… 20 more lines, not shown here") || !strings.Contains(s, "⏎  fold it") {
		t.Errorf("expanded:\n%s", s)
	}
	if m = pressAll(t, m, "enter"); strings.Contains(stripped(m), "line 2 of the parser") {
		t.Error("enter again didn't fold it")
	}
	if m = pressAll(t, m, "j", "enter"); len(m.open.transcript.expanded) != 0 {
		t.Errorf("enter on Grep's one line: %v", m.open.transcript.expanded)
	}
}

// A conversation with no transcript yet says so and is re-read shortly; a
// failed read says why and is retried; a /clear (the daemon resets the
// follow) shows the new conversation's end; a read for a since-closed
// transcript is dropped.
func TestTranscriptMissingFailingReset(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	a := m.board.Columns[0].Rows[1]
	m, cmd := pressCmd(t, press(t, m, "j"), "t")
	m = settle(t, m, cmd)
	if s := stripped(m); !strings.Contains(s, "no transcript yet") {
		t.Fatalf("missing:\n%s", s)
	}
	gen := m.open.transcript.gen
	api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): transcriptRecords()[:3]}
	m = settle(t, m, func() tea.Msg { return transcriptDueMsg{agent: a.ID, gen: gen} })
	if len(m.open.transcript.records) != 3 {
		t.Fatalf("after the retry: %d records", len(m.open.transcript.records))
	}
	api.transcriptErr = errors.New("the daemon is busy")
	next, cmd := m.Update(m.readTranscript(m.open.transcript, false, true)())
	m = next.(Model)
	if due, ok := cmd().(timedMsg); len(m.open.transcript.records) != 3 || m.open.transcript.err != "the daemon is busy" || !ok || due.d != retryAfter {
		t.Errorf("a failed read: %d records, err %q, then %T", len(m.open.transcript.records), m.open.transcript.err, cmd())
	}
	if s := stripped(m); !strings.Contains(s, "⚠ can't follow: the daemon is busy") {
		t.Errorf("a failed follow isn't said:\n%s", s)
	}
	// A page back from a since-replaced transcript is its new end.
	back, _ := m.Update(transcriptMsg{agent: a.ID, gen: gen, back: true, t: model.Transcript{
		Reset: true, End: "1", Records: []model.Record{{ID: "1.0", Kind: model.RecordText, Text: "another file"}},
	}})
	if tv := back.(Model).open.transcript; len(tv.records) != 1 || tv.records[0].Text != "another file" {
		t.Errorf("a reset page back: %d records", len(tv.records))
	}
	api.transcriptErr = nil
	next, _ = m.Update(transcriptMsg{agent: a.ID, gen: gen, follow: true, t: model.Transcript{
		Reset: true, SessionID: "new", End: "1", Records: []model.Record{{ID: "1.0", Kind: model.RecordPrompt, Text: "a fresh start"}},
	}})
	if tv := next.(Model).open.transcript; len(tv.records) != 1 || tv.records[0].Text != "a fresh start" || !tv.following {
		t.Errorf("reset: %+v", tv)
	}
	// Reads from cursors of the pre-reset transcript, answered after the reset,
	// are dropped: they would mix two files.
	for _, late := range []transcriptMsg{
		{agent: a.ID, gen: gen, back: true, from: "2", t: model.Transcript{Records: transcriptRecords()[:2]}},
		{agent: a.ID, gen: gen, follow: true, from: "3", t: model.Transcript{End: "9", Records: transcriptRecords()[5:7]}},
	} {
		after, _ := next.Update(late)
		if tv := after.(Model).open.transcript; len(tv.records) != 1 || tv.end != "1" {
			t.Errorf("a late read (back %v) was taken: %d records, end %q", late.back, len(tv.records), tv.end)
		}
	}
	stale, _ := m.Update(transcriptMsg{agent: a.ID, gen: gen - 1, t: model.Transcript{Records: transcriptRecords()}})
	if len(stale.(Model).open.transcript.records) != 3 {
		t.Error("a stale read was taken")
	}
}

// Every transcript frame fits the window, with wide runes and emoji measured
// in cells, at every width from the narrowest up.
func TestTranscriptFits(t *testing.T) {
	for w := 40; w <= 130; w += 9 {
		m, _ := tabsModel(t, w, 30, "t", "t")
		fitsTheWindow(t, m)
		m = pressAll(t, m, "g", "j", "j")
		fitsTheWindow(t, m)
	}
}

// Enter on a conversation opens its transcript one level further in: its
// crumb in the location bar, its line over it, and that session read and
// followed. Esc returns to Conversations; a tab key goes to that tab; Esc
// again returns to the board.
func TestOpenAConversation(t *testing.T) {
	m, api := tabsModel(t, 120, 32, "d", "3")
	if s := stripped(m); !strings.Contains(s, "current · its process runs") || !strings.Contains(s, "/clear or /resume began the next") {
		t.Fatalf("the conversations:\n%s", s)
	}
	m = pressAll(t, m, "j", "enter")
	if !m.open.drilled() || m.open.drill.session != sessionB || len(m.open.drill.records) != 4 {
		t.Fatalf("enter: drilled %v into %q, %d records", m.open.drilled(), m.open.drill.session, len(m.open.drill.records))
	}
	s := stripped(m)
	for _, want := range []string{" ── board › agent › conversation 4c1e2f3a  token refresh, safely ─", "conversation 2 of 3 · began yesterday 10:00 · ended today 10:00 · /clear or /resume began the next", "esc  agent ←"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if q := api.transcriptQueries[len(api.transcriptQueries)-1]; q.Session != sessionB {
		t.Errorf("the conversation was read as %+v", q)
	}
	if m = pressAll(t, m, "esc"); m.open.drilled() || m.open.tab != tabConversations {
		t.Errorf("esc: drilled %v, tab %d", m.open.drilled(), m.open.tab)
	}
	if m = pressAll(t, m, "enter", "1"); m.open.drilled() || m.open.tab != tabOverview {
		t.Errorf("a tab's key from the conversation: drilled %v, tab %d", m.open.drilled(), m.open.tab)
	}
	if m = pressAll(t, m, "esc"); m.open.id != "" {
		t.Error("esc from the Overview stayed in the agent")
	}
}

// The Events tab: newest first, each source a tag chip. A board change
// re-reads the newest page, keeping the selection and merging with what was
// read; scrolling near the end loads the page before.
func TestEventsTab(t *testing.T) {
	m, api := tabsModel(t, 120, 32, "d", "4", "j", "j")
	race := m.open.id
	if s := stripped(m); !strings.Contains(s, "attn found it: needs you · turn done") || !strings.Contains(s, "7 events · the most recent first") {
		t.Fatalf("the events:\n%s", s)
	}
	refetch := func(m Model) Model {
		return settle(t, m, func() tea.Msg { return dataMsg{board: api.f.Board, status: api.f.Status, at: testNow} })
	}
	newer := func(n int) {
		api.mu.Lock()
		defer api.mu.Unlock()
		events := api.events[race]
		for i := range n {
			e := model.AgentEvent{Seq: events[0].Seq + 1, Source: "hook", Type: "activity", Summary: fmt.Sprintf("newer %d", i), At: testNow}
			events = append([]model.AgentEvent{e}, events...)
		}
		api.events[race] = events
	}
	newer(1)
	if e := refetch(m).open.events; len(e.list) != 8 || e.list[e.row].Summary != "running" {
		t.Errorf("one newer: %d events, %q selected", len(e.list), e.list[e.row].Summary)
	}
	newer(300)
	m = refetch(m)
	if e := m.open.events; len(e.list) != eventsPage || !e.more || e.list[0].Summary != "newer 299" {
		t.Fatalf("300 newer: %d events, more %v, the first %q", len(e.list), e.more, e.list[0].Summary)
	}
	m = pressAll(t, m, "G")
	if e := m.open.events; len(e.list) != 308 || e.more || api.eventReads[len(api.eventReads)-1] != e.list[eventsPage-1].Seq {
		t.Errorf("G: %d events, more %v, last read before %d", len(e.list), e.more, api.eventReads[len(api.eventReads)-1])
	}
	// A page before the end of a since-replaced list would leave a gap, so it is
	// dropped.
	stale, _ := m.Update(eventsMsg{agent: race, older: true, before: 3, page: model.AgentEvents{Agent: race, Events: agentEvents()[5:]}})
	if e := stale.(Model).open.events; len(e.list) != 308 || e.older {
		t.Errorf("a page before an old list: %d events, older in flight %v", len(e.list), e.older)
	}
}

// The tabs' chips: the shown one set apart, each after its key; when they
// don't fit, the others by key alone.
func TestTabChips(t *testing.T) {
	m, _ := tabsModel(t, 120, 32, "t")
	if got := ansi.Strip(strings.Join(m.tabChips(118), " ")); got != " 1 Overview   2 Transcript   3 Conversations   4 Events   5 Background " {
		t.Errorf("wide: %q", got)
	}
	if got := ansi.Strip(strings.Join(m.tabChips(40), " ")); got != " 1   2 Transcript   3   4   5 " {
		t.Errorf("narrow: %q", got)
	}
	// The accent, #b48cff, behind only the shown tab.
	for i, chip := range m.tabChips(118) {
		if accent := strings.Contains(chip, "48;2;180;140;255"); accent != (i == 1) {
			t.Errorf("chip %d on the accent: %v", i, accent)
		}
	}
}

// A record the daemon truncated says so on its own line; a tool call, whose
// result states its own size, never does.
func TestTranscriptCutShort(t *testing.T) {
	m := boardModel(t, cardFixture(t), 120, 32)
	const marker = "cut short here; the rest is in the session"
	cut := ansi.Strip(strings.Join(m.recordLines(model.Record{Kind: model.RecordText, Text: "the first part", Cut: true}, 80, false, false), "\n"))
	if !strings.Contains(cut, "the first part") || !strings.Contains(cut, marker) {
		t.Errorf("a cut record:\n%s", cut)
	}
	whole := ansi.Strip(strings.Join(m.recordLines(model.Record{Kind: model.RecordText, Text: "all of it"}, 80, false, false), "\n"))
	if strings.Contains(whole, marker) {
		t.Errorf("a whole record:\n%s", whole)
	}
	for _, w := range []int{20, 40} {
		for _, l := range m.recordLines(model.Record{Kind: model.RecordPrompt, Text: "asked", Cut: true}, w, false, false) {
			if ansi.StringWidth(l) > w {
				t.Errorf("at %d cells, %q is wider", w, ansi.Strip(l))
			}
		}
	}
}
