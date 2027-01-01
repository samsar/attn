package tui

import (
	"errors"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// errTest is a made-up daemon failure.
var errTest = errors.New("test failure")

// rowText is a palette row as it reads: kind, label, and the right side
// (the key that does the same, its note, or why it doesn't apply, in
// brackets).
func rowText(m Model, it paletteItem) string {
	right := m.keyHere(it.key)
	switch {
	case it.why != "":
		right = "(" + it.why + ")"
	case right == "":
		right = it.note
	}
	return strings.TrimSpace(it.kind.word() + " " + it.label + " " + right)
}

// paletteRows is the listed rows as rowText reads them, without headings
// and hints.
func paletteRows(m Model) []string {
	var out []string
	for _, l := range m.command.lines {
		if l.isRow() {
			out = append(out, rowText(m, l.item))
		}
	}
	return out
}

// paletteList is every listed line: headings as is, hints after "… ", rows
// as rowText reads them.
func paletteList(m Model) []string {
	out := make([]string, 0, len(m.command.lines))
	for _, l := range m.command.lines {
		switch {
		case l.heading != "":
			out = append(out, l.heading)
		case l.hint != "":
			out = append(out, "… "+l.hint)
		default:
			out = append(out, rowText(m, l.item))
		}
	}
	return out
}

// selectedText is the selected row as rowText reads it.
func selectedText(m Model) string {
	it, ok := m.command.selected()
	if !ok {
		return ""
	}
	return rowText(m, it)
}

// offered is every row offered, listed or not, as rowText reads them.
func offered(m Model) []string {
	out := make([]string, 0, len(m.command.items))
	for _, it := range m.command.items {
		out = append(out, rowText(m, it))
	}
	return out
}

// typePalette types text into the palette a key at a time, then fires each
// Archived search it scheduled, in order, as its timer would, answering
// every fetch.
func typePalette(t *testing.T, m Model, text string) Model {
	t.Helper()
	var dues []tea.Msg
	for _, r := range text {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, string(r))
		if cmd == nil {
			continue
		}
		if due, ok := cmd().(timedMsg); ok {
			dues = append(dues, due.msg)
		}
	}
	for _, due := range dues {
		next, cmd := m.Update(due)
		m = settle(t, next.(Model), cmd)
	}
	return m
}

// runPalette types text into a palette opened by its key and presses Enter,
// answering every command that brings.
func runPalette(t *testing.T, m Model, text string) Model {
	t.Helper()
	m = typePalette(t, press(t, m, ":"), text)
	m, cmd := pressCmd(t, m, "enter")
	return settle(t, m, cmd)
}

// On the board, the palette offers the selected agent's tab and actions,
// each with its key (an inapplicable one saying why); the reachable views
// with their keys; every board agent; and the themes, mouse and status line,
// the current ones marked. Before you type it lists them all by kind under
// headings: applicable actions first, then the inapplicable one dimmed with
// why; agents in board order, then a hint that words find Archived's. The
// first row is selected, not a heading.
func TestPaletteOffersFromTheBoard(t *testing.T) {
	m := press(t, boardModel(t, cardFixture(t), 120, 32), ":")
	if !m.command.open {
		t.Fatal(": opened nothing")
	}
	want := []string{
		"ACTIONS",
		"action Go to its iTerm2 tab ↗ ⏎", "action Shell beside the board s", "action Park p", "action Waiting on… w",
		"action Done D", "action Drop X", "action Edit card e", "action Move into attn", "action New agent N", "action Add a host", "action Chief of staff ~", "action New chief desk", "action Show less z", "action Set up attn S", "action What's new in attn", "action Star attn on GitHub ↗", "action Open it beside the board (only for agents attn started)",
		"action Resume (not while it needs you)",
		"VIEWS",
		"view Agents 2", "view Archived a", "view Hosts 3", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Overview d", "view Transcript t", "view Conversations", "view Events", "view Background", "view Keys ?",
		"AGENTS",
		"agent M5 weekly digest needs you", "agent token refresh, safely needs you", "agent nightly import needs you", "agent design attn needs you",
		"agent git-repos-q6 needs you", "agent ingest pipeline perf running", "agent bump protos in 4 repos running", "agent ~ running",
		"agent curio M5 review waiting", "agent deploy atlas waiting", "agent SRE review notes paused", "agent flaky test hunt paused",
		"… type to search Archived",
		"THEMES", "theme Auto in use", "theme Dark", "theme Light",
		"MOUSE", "setting Mouse: wheel in use", "setting Mouse: on", "setting Mouse: off",
		"STATUS LINE", "setting Status line: on in use", "setting Status line: board", "setting Status line: off",
	}
	if got := paletteList(m); !slices.Equal(got, want) {
		t.Errorf("before typing:\n %q\nwant\n %q", got, want)
	}
	if got := selectedText(m); got != "action Go to its iTerm2 tab ↗ ⏎" {
		t.Errorf("selected %q", got)
	}
	items := offered(m)
	for _, want := range []string{
		"action Resume (not while it needs you)",
		"agent token refresh, safely needs you", "agent ingest pipeline perf running", "agent flaky test hunt paused",
		"theme Auto in use", "theme Dark", "theme Light", "setting Mouse: wheel in use", "setting Mouse: on", "setting Mouse: off",
		"setting Status line: on in use", "setting Status line: board", "setting Status line: off",
	} {
		if !slices.Contains(items, want) {
			t.Errorf("no %q in %q", want, items)
		}
	}
	if slices.ContainsFunc(items, func(s string) bool { return strings.HasPrefix(s, "view Board") || strings.Contains(s, "Mark") }) {
		t.Errorf("the board, or marking read, offered: %q", items)
	}
	if s := words(m); !strings.Contains(s, " on “M5 weekly digest” ") || !strings.Contains(s, "views, actions, agents, themes, settings") {
		t.Errorf("the palette says:\n%s", s)
	}
}

// From Archived, the board, the chief's view and memory are offered with
// their keys, and Archived isn't; from an agent view, the board (with back's
// key), Archived and the agent's other tabs with their keys, and the open
// agent isn't among the agents. A key that does something else where you are
// isn't shown.
func TestPaletteOffersFromEachView(t *testing.T) {
	archived, _ := archivedModel(t, 120, 32)
	got := offered(press(t, archived, ":"))
	for _, want := range []string{"view Board 1", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Overview d", "view Transcript t", "view Keys ?", "action Go to its iTerm2 tab ↗ ⏎"} {
		if !slices.Contains(got, want) {
			t.Errorf("from Archived: no %q in %q", want, got)
		}
	}
	if slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "view Archived") }) {
		t.Errorf("Archived offered from itself: %q", got)
	}

	open, _ := openModel(t, cardFixture(t), 120, 32, 0, 1)
	m := press(t, open, "2", ":")
	got = offered(m)
	for _, want := range []string{"view Board q", "view Archived", "view Overview 1", "view Conversations 3", "view Events 4", "view Background 5",
		"action Go to its Ghostty tab ↗", "action Park p"} {
		if !slices.Contains(got, want) {
			t.Errorf("from the agent's Transcript: no %q in %q", want, got)
		}
	}
	for _, s := range got {
		if strings.HasPrefix(s, "view Transcript") || strings.Contains(s, "token refresh, safely") {
			t.Errorf("the tab shown, or the agent open, offered: %q", s)
		}
	}
}

// headings is the palette's headings in order.
func headings(m Model) []string {
	var out []string
	for _, l := range m.command.lines {
		if l.heading != "" {
			out = append(out, l.heading)
		}
	}
	return out
}

// listed is the lines under heading, up to the next, as paletteList reads
// them.
func listed(m Model, heading string) []string {
	list := paletteList(m)
	i := slices.Index(list, heading)
	if i < 0 {
		return nil
	}
	n := slices.IndexFunc(list[i+1:], func(s string) bool { return slices.Contains(headings(m), s) })
	if n < 0 {
		return list[i+1:]
	}
	return list[i+1 : i+1+n]
}

// "park until" finds Waiting on…, which brings an agent back at a time,
// and "pause" stays Park's. Words for replying find no row that types into
// an agent, even an attn-hosted one waiting at its prompt and open nowhere.
func TestPaletteWordsForWhatWent(t *testing.T) {
	m, _ := apiModel(t, atPromptFixture(t), 120, 32)
	m = press(t, m, "j")
	for word, want := range map[string]string{
		"remind": "action Waiting on… w", "snooze": "action Waiting on… w", "later": "action Waiting on… w", "time": "action Waiting on… w",
		"pause": "action Park p",
	} {
		if rows := paletteRows(typePalette(t, press(t, m, ":"), word)); !slices.Contains(rows, want) {
			t.Errorf("%q finds %q, not %q", word, rows, want)
		}
	}
	for _, word := range []string{"reply", "answer", "respond", "compose"} {
		rows := paletteRows(typePalette(t, press(t, m, ":"), word))
		if slices.ContainsFunc(rows, func(r string) bool { return strings.Contains(strings.ToLower(r), "reply") }) {
			t.Errorf("%q finds a reply: %q", word, rows)
		}
	}
}

// Before you type, the palette lists every kind of row from wherever it
// opens: in Archived, the actions on the selected archived agent (Done, not
// applicable, last) and the board with back's key; on an agent's tab, its
// other tabs with their keys, the agent left out of the agents; over the
// keys (?), what the board beneath offers; on an empty board, only new agent
// among the actions, the views, and the agents heading with its hint.
func TestPaletteListsEveryKindFromEachView(t *testing.T) {
	board := boardModel(t, cardFixture(t), 120, 32)
	archived, _ := archivedModel(t, 120, 32)
	open, _ := openModel(t, cardFixture(t), 120, 32, 0, 1)
	all := []string{"ACTIONS", "VIEWS", "AGENTS", "THEMES", "MOUSE", "STATUS LINE"}
	themes := []string{"theme Auto in use", "theme Dark", "theme Light"}
	for _, c := range []struct {
		name     string
		m        Model
		headings []string
		sections map[string][]string
	}{
		{"Archived", archived, all, map[string][]string{
			"ACTIONS": {"action Go to its iTerm2 tab ↗ ⏎", "action Shell beside the board s", "action Park p", "action Waiting on… w",
				"action Resume u", "action Drop X", "action Edit card e", "action New agent", "action Add a host", "action Chief of staff", "action New chief desk", "action Show less z", "action Set up attn", "action What's new in attn", "action Star attn on GitHub ↗", "action Open it beside the board (only for agents attn started)",
				"action Done (not while it is done)", "action Move into attn (you archived it: u brings it back first)"},
			"VIEWS":  {"view Board 1", "view Agents 2", "view Hosts 3", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Overview d", "view Transcript t", "view Conversations", "view Events", "view Background", "view Keys ?"},
			"THEMES": themes,
		}},
		{"the agent's Transcript", press(t, open, "2"), all, map[string][]string{
			"VIEWS": {"view Board q", "view Agents", "view Archived", "view Hosts", "view Chief", "view Memory", "view Search conversations…", "view Library", "view Overview 1", "view Conversations 3", "view Events 4", "view Background 5", "view Keys ?"},
		}},
		{"the keys", press(t, board, "?"), all, map[string][]string{
			"VIEWS": {"view Agents 2", "view Archived a", "view Hosts 3", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Overview d", "view Transcript t", "view Conversations", "view Events", "view Background", "view Keys ?"},
		}},
		{"an empty board", boardModel(t, empty(t), 120, 32), all, map[string][]string{
			"ACTIONS":     {"action New agent N", "action Add a host", "action Chief of staff ~", "action New chief desk", "action Show less z", "action Set up attn S", "action What's new in attn", "action Star attn on GitHub ↗"},
			"VIEWS":       {"view Agents 2", "view Archived a", "view Hosts 3", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Keys ?"},
			"AGENTS":      {"… type to search Archived"},
			"MOUSE":       {"setting Mouse: wheel in use", "setting Mouse: on", "setting Mouse: off"},
			"STATUS LINE": {"setting Status line: on in use", "setting Status line: board", "setting Status line: off"},
		}},
	} {
		m := press(t, c.m, ":")
		if got := headings(m); !slices.Equal(got, c.headings) {
			t.Errorf("%s: headings %q, want %q", c.name, got, c.headings)
		}
		for heading, want := range c.sections {
			if got := listed(m, heading); !slices.Equal(got, want) {
				t.Errorf("%s, %s:\n %q\nwant\n %q", c.name, heading, got, want)
			}
		}
		if _, ok := m.command.selected(); !ok {
			t.Errorf("%s: no row selected", c.name)
		}
	}
	if got := listed(press(t, open, ":"), "AGENTS"); slices.Contains(got, "agent token refresh, safely needs you") || len(got) != 11+1 { // the others, and the hint
		t.Errorf("from the agent's view, the agents %q", got)
	}
}

// Recently run rows that still apply are listed first before you type,
// under RECENT, newest first, and also in their own section; the selection
// stays on its line in either as the board changes. Ones that no longer
// apply aren't listed there.
func TestPaletteListsWhatYouRanFirst(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, runPalette(t, m, "keys"), "esc")
	m = runPalette(t, m, "dark")
	m = press(t, m, ":")
	if got, want := listed(m, "RECENT"), []string{"theme Dark in use", "view Keys ?"}; !slices.Equal(got, want) || headings(m)[0] != "RECENT" {
		t.Fatalf("recent %q, want %q, under %q", got, want, headings(m))
	}
	if got := listed(m, "THEMES"); !slices.Equal(got, []string{"theme Auto", "theme Dark in use", "theme Light"}) {
		t.Errorf("themes %q", got)
	}
	for range len(listed(m, "RECENT")) + len(listed(m, "ACTIONS")) + len(listed(m, "VIEWS")) - 1 {
		m = press(t, m, "down")
	}
	at := m.command.row
	if l := m.command.lines[at]; l.section != "VIEWS" || l.item.label != "Keys" {
		t.Fatalf("on %q in %q", l.item.label, l.section)
	}
	m = run(t, m, m.fetchCmd())
	if m.command.row != at {
		t.Errorf("a refetch moved the selection from line %d to %d", at, m.command.row)
	}

	api.keys, api.noSettings = nil, true
	m = run(t, press(t, m, "esc"), m.fetchCmd())
	if got := listed(press(t, m, ":"), "RECENT"); !slices.Equal(got, []string{"view Keys ?"}) {
		t.Errorf("recent, the themes not applying: %q", got)
	}
}

// Before you type, board agents are capped at maxListedAgents with a hint
// counting the rest, so the list stays bounded with hundreds; with words,
// at most maxPaletteResults rows, with a line saying how many match.
func TestPaletteListIsBounded(t *testing.T) {
	m := manyAgents(t, 500, 0)
	agents := listed(m, "AGENTS")
	if len(agents) != maxListedAgents+1 || agents[maxListedAgents] != "… +480 more, type to search them and Archived" {
		t.Errorf("%d agents' lines, the last %q", len(agents), agents[len(agents)-1])
	}
	if n := len(m.command.lines); n > 67 {
		t.Errorf("%d lines before typing", n)
	}
	m = typePalette(t, m, "take")
	if n := len(m.command.lines); n != maxPaletteResults || m.paletteNote() != "500 match; the first 50 are shown, and more words narrow them" {
		t.Errorf("%d rows, note %q", n, m.paletteNote())
	}
}

// For an agent whose process ended, the resume row offers how to pick it
// up, as its key does.
func TestPaletteOffersPickingUp(t *testing.T) {
	m, _ := archivedModel(t, 120, 32)
	m = press(t, m, "j", ":")
	if got := offered(m); !slices.Contains(got, "action How to pick it up u") {
		t.Fatalf("no pick-up in %q", got)
	}
	m = runPalette(t, m, "pick up")
	if m.pickUp == nil || m.pickUp.Title != "meters: each card's context" {
		t.Errorf("the pick-up panel: %+v", m.pickUp)
	}
}

// An action runs through its key's own path: at once with its toast,
// through its form (confirming a drop), or through the card editor.
func TestPaletteRunsAnAction(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	digest := m.board.Columns[0].Rows[0]
	api.result = model.ActionResult{Agent: paused(digest), Change: 41}
	m = runPalette(t, m, "park")
	if len(api.acts) != 1 || api.acts[0].action != model.ActionPark || api.acts[0].id != digest.ID || !keyShape.MatchString(api.acts[0].key) {
		t.Fatalf("acts %+v", api.acts)
	}
	if m.command.open || len(m.toasts) != 1 || m.toasts[0].text != "“M5 weekly digest” → paused" {
		t.Errorf("open %v, toasts %+v", m.command.open, m.toasts)
	}
	m = runPalette(t, m, "drop")
	if m.form == nil || m.form.action.Name != model.ActionDrop || len(api.acts) != 1 {
		t.Fatalf("drop: form %+v, acts %d", m.form, len(api.acts))
	}
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if len(api.acts) != 2 || api.acts[1].action != model.ActionDrop {
		t.Errorf("drop confirmed: %+v", api.acts)
	}
	m = runPalette(t, m, "edit card")
	if m.editor == nil {
		t.Error("edit card opened no editor")
	}
}

// A row that doesn't apply does nothing, and the palette stays.
func TestPaletteDoesNothingThatDoesntApply(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = typePalette(t, press(t, m, ":"), "resume")
	if got := paletteRows(m); len(got) == 0 || got[0] != "action Resume (not while it needs you)" {
		t.Fatalf("rows %q", got)
	}
	m = press(t, m, "enter")
	if !m.command.open || len(api.acts) != 0 || m.pickUp != nil {
		t.Errorf("open %v, acts %+v", m.command.open, api.acts)
	}
}

// Actions act on the agent selected when the palette opened. Once it leaves
// the board and the selection moves, its rows and tabs say so, dimmed, and
// Enter on one does nothing, though the newly selected agent has the action.
// Rows not yet rebuilt are rechecked when Enter runs one.
func TestPaletteActionsStayOnTheirAgent(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = typePalette(t, press(t, m, ":"), "done")
	api.f.Board.Columns = slices.Clone(api.f.Board.Columns)
	api.f.Board.Columns[0].Rows = slices.Clone(api.f.Board.Columns[0].Rows[1:])
	m = run(t, m, m.fetchCmd())
	if now, _ := m.current(); now.Title != "token refresh, safely" || !slices.Contains(now.Actions, model.ActionDone) {
		t.Fatalf("selected %q, with %q", now.Title, now.Actions)
	}
	if got := paletteRows(m); len(got) == 0 || got[0] != "action Done (it left the board)" {
		t.Fatalf("rows %q", got)
	}
	if got := offered(m); !slices.Contains(got, "view Transcript (it left the board)") || !slices.Contains(got, "action Go to its iTerm2 tab ↗ (it left the board)") {
		t.Errorf("offered %q", got)
	}
	if note := m.paletteNote(); note != "“M5 weekly digest” left the board" {
		t.Errorf("note %q", note)
	}
	m, cmd := pressCmd(t, m, "enter")
	if m = settle(t, m, cmd); len(api.acts) != 0 || !m.command.open {
		t.Errorf("enter on Done: acts %+v, open %v", api.acts, m.command.open)
	}

	moved, api := apiModel(t, cardFixture(t), 120, 32)
	moved = typePalette(t, press(t, moved, ":"), "done")
	moved.moveRow(1)
	moved, cmd = pressCmd(t, moved, "enter")
	if moved = settle(t, moved, cmd); len(api.acts) != 0 || !moved.command.open {
		t.Errorf("enter on Done not yet rebuilt: acts %+v, open %v", api.acts, moved.command.open)
	}
	if got := paletteRows(moved); len(got) == 0 || got[0] != "action Done (it is no longer selected)" {
		t.Errorf("rows rebuilt %q", got)
	}
}

// As the board changes under the list, the selection keeps its place: a
// selected agent that leaves yields to the next (the last to its section's
// new last); with no agents left, the row above. It never jumps to the top,
// where a recently run theme would preview unasked.
func TestPaletteKeepsItsPlaceAsRowsGo(t *testing.T) {
	for _, c := range []struct {
		name, on string
		leave    func(a model.Agent) bool
		want     string
	}{
		{"the agent selected leaves", "agent nightly import needs you",
			func(a model.Agent) bool { return a.Title == "nightly import" }, "agent design attn needs you"},
		{"the last agent leaves", "agent flaky test hunt paused",
			func(a model.Agent) bool { return a.Title == "flaky test hunt" }, "agent SRE review notes paused"},
		{"every agent but the palette's leaves", "agent nightly import needs you",
			func(a model.Agent) bool { return a.Title != "M5 weekly digest" }, "agent M5 weekly digest needs you"},
		{"every agent leaves", "agent design attn needs you",
			func(model.Agent) bool { return true }, "view Background (it left the board)"},
	} {
		m, api := apiModel(t, cardFixture(t), 120, 32)
		m.recent = []string{"theme:light"}
		m = press(t, m, ":")
		for n := 0; selectedText(m) != c.on; n++ {
			if n == len(m.command.lines) {
				t.Fatalf("%s: %q never selected", c.name, c.on)
			}
			m = press(t, m, "down")
		}
		api.f.Board.Columns = slices.Clone(api.f.Board.Columns)
		for i := range api.f.Board.Columns {
			api.f.Board.Columns[i].Rows = slices.DeleteFunc(slices.Clone(api.f.Board.Columns[i].Rows), c.leave)
		}
		m = run(t, m, m.fetchCmd())
		if _, previewing := m.previewTheme(); selectedText(m) != c.want || previewing {
			t.Errorf("%s: on %q, previewing %v; want %q", c.name, selectedText(m), previewing, c.want)
		}
	}
}

// Before you type, once the palette's agent has left the board, its actions
// and tabs are still listed, dimmed with why, in keys order, after the rows
// that still apply (new agent, which acts on none).
func TestPaletteListsWhatLeftDimmed(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, m, ":")
	api.f.Board.Columns = slices.Clone(api.f.Board.Columns)
	api.f.Board.Columns[0].Rows = slices.Clone(api.f.Board.Columns[0].Rows[1:])
	m = run(t, m, m.fetchCmd())
	left := "(it left the board)"
	want := []string{
		"action New agent N", "action Add a host", "action Chief of staff ~", "action New chief desk", "action Show less z", "action Set up attn S", "action What's new in attn", "action Star attn on GitHub ↗", "action Go to its iTerm2 tab ↗ " + left, "action Open it beside the board " + left, "action Shell beside the board " + left,
		"action Park " + left, "action Waiting on… " + left,
		"action Resume " + left, "action Done " + left, "action Drop " + left, "action Edit card " + left, "action Move into attn " + left,
	}
	if got := listed(m, "ACTIONS"); !slices.Equal(got, want) {
		t.Errorf("actions:\n %q\nwant\n %q", got, want)
	}
	want = []string{
		"view Agents 2", "view Archived a", "view Hosts 3", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Keys ?", "view Overview " + left, "view Transcript " + left, "view Conversations " + left, "view Events " + left,
		"view Background " + left,
	}
	if got := listed(m, "VIEWS"); !slices.Equal(got, want) {
		t.Errorf("views:\n %q\nwant\n %q", got, want)
	}
}

// In Archived too: an Archived fetch without the palette's agent dims its
// rows.
func TestPaletteActionsStayOnTheirArchivedAgent(t *testing.T) {
	m, api := archivedModel(t, 120, 32)
	first, _ := m.current()
	m = press(t, m, ":")
	api.archived = slices.DeleteFunc(slices.Clone(api.archived), func(a model.Agent) bool { return a.ID == first.ID })
	m = run(t, m, m.fetchArchived())
	if now, _ := m.current(); now.ID == first.ID {
		t.Fatal("the agent is still selected")
	}
	if got := offered(m); !slices.Contains(got, "action Go to its iTerm2 tab ↗ (it left Archived)") {
		t.Errorf("offered %q", got)
	}
}

// A view row goes there: Archived, the keys, an agent's tab (from the board,
// opening its view on it; in it, showing the tab), and back to the board.
func TestPaletteGoesToAView(t *testing.T) {
	m := boardModel(t, cardFixture(t), 120, 32)
	m = runPalette(t, m, "archived")
	if !m.archived.open || m.command.open {
		t.Fatalf("archived %v, palette %v", m.archived.open, m.command.open)
	}
	m = runPalette(t, m, "board")
	if m.archived.open {
		t.Fatal("the board didn't close Archived")
	}
	m = runPalette(t, m, "keys")
	if !m.help.open {
		t.Fatal("keys showed nothing")
	}
	m = press(t, m, "esc")
	m = runPalette(t, m, "transcript")
	if m.open.id != m.board.Columns[0].Rows[0].ID || m.open.tab != tabTranscript {
		t.Fatalf("transcript: open %q on %d", m.open.id, m.open.tab)
	}
	m = runPalette(t, m, "events")
	if m.open.tab != tabEvents {
		t.Errorf("events: tab %d", m.open.tab)
	}
	m = runPalette(t, m, "archived")
	if !m.archived.open || m.open.id != "" {
		t.Errorf("archived from the agent's view: archived %v, open %q", m.archived.open, m.open.id)
	}
}

// A board agent is selected there with Archived closed; from an agent
// view, it opens in its view on the same tab.
func TestPaletteGoesToAnAgent(t *testing.T) {
	m, _ := archivedModel(t, 120, 32)
	m = runPalette(t, m, "ingest")
	if m.archived.open || selectedTitle(m) != "ingest pipeline perf" || m.col != 1 {
		t.Fatalf("archived %v, selected %q in column %d", m.archived.open, selectedTitle(m), m.col)
	}
	open, _ := openModel(t, cardFixture(t), 120, 32, 0, 0)
	open = press(t, open, "4")
	open = runPalette(t, open, "deploy atlas")
	if a, _ := open.openAgentNow(); a.Title != "deploy atlas" || open.open.tab != tabEvents {
		t.Errorf("open %q on %d", a.Title, open.open.tab)
	}
}

// Archived agents come from the daemon's search once the words hold still,
// skipping every key's search but the last; they're marked archived, ranked
// like board agents, and open in their view.
func TestPaletteFindsArchivedAgents(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.archived = archivedAgents()
	m = press(t, m, ":")
	if len(api.searches) != 0 {
		t.Fatalf("opening searched Archived: %q", api.searches)
	}
	m = typePalette(t, m, "bump p")
	if !slices.Equal(api.searches, []string{"bump p"}) {
		t.Errorf("searches %q, want one for the words as they held still", api.searches)
	}
	got := paletteRows(m)
	if want := []string{"agent bump protos in 4 repos running", "archived bump protos in every downstream repo dropped"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	m, cmd := pressCmd(t, press(t, m, "down"), "enter")
	m = settle(t, m, cmd)
	if a, ok := m.openAgentNow(); !ok || a.ID != "a-00000000000c" || m.open.tab != tabOverview || m.archived.open {
		t.Errorf("opened %q on %d", a.ID, m.open.tab)
	}
}

// An Archived agent the daemon finds by more than the palette shows of it, what
// was said (its line shown) or its goal, is a row for those words, after the
// rows that hold them, and for no others.
func TestPaletteFindsWhatWasSaid(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.archived = archivedAgents()
	api.archived[1].Goal = "count the protos"
	api.saidFor, api.said = "protos", map[string]model.SaidLine{"a-00000000000d": saidAt("s", "", "1.0", model.RecordText, "the protos have no field for it")}
	m = typePalette(t, press(t, m, ":"), "protos")
	want := []string{"agent bump protos in 4 repos running", "archived bump protos in every downstream repo dropped",
		"archived meters: each card's context done", "archived nightly import of the bookmark archive ended"}
	if got := paletteRows(m); !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	if at := press(t, m, "down", "down", "down"); !strings.Contains(wordsIn(at.paletteBox()), " curio · … archived · ended said: the protos have no field for it ") {
		t.Errorf("the line said isn't shown:\n%s", ansi.Strip(at.paletteBox()))
	}
	at := switchBy(t, m, "down", "down", "down", "enter")
	if a, _ := at.openAgentNow(); a.ID != "a-00000000000d" || at.open.tab != tabOverview {
		t.Errorf("Enter opened %q on %d", a.ID, at.open.tab)
	}
	if got := paletteRows(press(t, m, "x")); len(got) != 0 {
		t.Errorf("for other words: %q", got)
	}
}

// One Archived search is in flight at a time: words changed meanwhile are
// searched once it lands and its own results are dropped; with no words
// left, Archived agents go.
func TestPaletteSearchesArchivedOneAtATime(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.archived = archivedAgents()
	m, cmd := pressCmd(t, press(t, m, ":"), "m")
	next, first := m.Update(cmd().(timedMsg).msg)
	m = next.(Model)
	if first == nil || !m.command.searching {
		t.Fatal("a due search searched nothing")
	}
	m, cmd = pressCmd(t, m, "e")
	if next, again := m.Update(cmd().(timedMsg).msg); again != nil || !next.(Model).command.again {
		t.Fatal("a second search went out with one in flight")
	} else {
		m = next.(Model)
	}
	m = settle(t, m, first)
	if !slices.Equal(api.searches, []string{"m", "me"}) || m.command.searching {
		t.Errorf("searches %q, searching %v", api.searches, m.command.searching)
	}
	if got := paletteRows(m); !slices.Contains(got, "archived meters: each card's context done") {
		t.Errorf("rows %q", got)
	}
	m = press(t, m, "backspace", "backspace")
	if slices.ContainsFunc(m.command.items, func(it paletteItem) bool { return it.kind == kindArchived }) {
		t.Error("no words left Archived's agents in the palette")
	}
}

// The palette never reads Archived whole: no words start no search, and a
// search due for words typed before closing is dropped on an empty reopen.
func TestPaletteNeverReadsArchivedWhole(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m, cmd := pressCmd(t, press(t, m, ":"), "x")
	due := cmd().(timedMsg).msg
	if _, cmd := pressCmd(t, m, "backspace"); cmd != nil {
		t.Error("no words set a search going")
	}
	m = press(t, m, "esc", ":")
	if next, search := m.Update(due); search != nil || len(api.searches) != 0 || !next.(Model).command.open {
		t.Errorf("searches %q", api.searches)
	}
}

// A failed Archived search says so under the rows.
func TestPaletteSaysASearchFailed(t *testing.T) {
	m := typePalette(t, press(t, boardModel(t, cardFixture(t), 120, 32), ":"), "x")
	m = send(t, m, paletteArchivedMsg{words: "x", err: errTest})
	if s := words(m); !strings.Contains(s, "can't search Archived: test failure") {
		t.Errorf("the palette says:\n%s", s)
	}
}

// A theme row previews its theme while selected, undimmed, with its own
// dark or light background; Esc ends it. Enter saves it to config.yaml and
// the board draws in it from then on, even with the daemon's answer in
// flight; auto leaves the terminal's background alone.
func TestPaletteSetsTheTheme(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = typePalette(t, press(t, m, ":"), "light")
	if v := m.View(); !sameColor(v.BackgroundColor, lightCanvas) || !sameColor(v.ForegroundColor, lightPalette().text) {
		t.Errorf("light previewed: background %v, text %v", v.BackgroundColor, v.ForegroundColor)
	}
	if s := styleOf(t, emulate(m.View().Content, m.w, m.h), 0, "┌"); !sameColor(s.Fg, lightPalette().logoStop(0, 6, m.zen())) {
		t.Errorf("the screen behind the preview isn't in its colors: the logo in %v", s.Fg)
	}
	m = press(t, m, "esc")
	if v := m.View(); v.BackgroundColor != nil || len(api.changes) != 0 {
		t.Errorf("after esc: background %v, changes %+v", v.BackgroundColor, api.changes)
	}

	m = typePalette(t, press(t, m, ":"), "dark")
	m, cmd := pressCmd(t, m, "enter")
	if v := m.View(); m.command.open || !sameColor(v.BackgroundColor, darkCanvas) {
		t.Errorf("the save in flight: palette %v, background %v", m.command.open, v.BackgroundColor)
	}
	m = settle(t, m, cmd)
	if len(api.changes) != 1 || api.changes[0].Theme != model.ThemeDark || m.theme != model.ThemeDark || m.savingTheme != "" {
		t.Fatalf("changes %+v, theme %q, saving %q", api.changes, m.theme, m.savingTheme)
	}
	if v := m.View(); !sameColor(v.BackgroundColor, darkCanvas) {
		t.Errorf("dark: background %v", v.BackgroundColor)
	}
	if len(m.toasts) != 1 || m.toasts[0].text != "The theme is dark now, saved in config.yaml" {
		t.Errorf("toasts %+v", m.toasts)
	}
	if got := offered(press(t, m, ":")); !slices.Contains(got, "theme Dark in use") {
		t.Errorf("dark not in use: %q", got)
	}
	m = runPalette(t, m, "dark")
	if len(api.changes) != 1 || m.toasts[len(m.toasts)-1].text != "The theme is dark already" {
		t.Errorf("dark again: changes %+v, toasts %+v", api.changes, m.toasts)
	}
	m = runPalette(t, m, "theme auto")
	if v := m.View(); v.BackgroundColor != nil || v.ForegroundColor != nil || m.theme != model.ThemeAuto {
		t.Errorf("auto: background %v, theme %q", v.BackgroundColor, m.theme)
	}
}

// The preview follows the selection: the board draws in the selected row's
// theme, and in its own again (dimmed behind the palette) once the
// selection leaves the themes.
func TestPaletteThemePreviewFollowsTheSelection(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = typePalette(t, press(t, m, ":"), "th")
	for i, step := range []struct {
		key  string
		row  string
		want color.Color
	}{
		{"down", "theme Auto in use", nil},
		{"down", "theme Dark", darkCanvas},
		{"down", "theme Light", lightCanvas},
		{"down", "action Open it beside the board (only for agents attn started)", nil},
		{"up", "theme Light", lightCanvas},
		{"up", "theme Dark", darkCanvas},
		{"up", "theme Auto in use", nil},
	} {
		m = press(t, m, step.key)
		if got := paletteRows(m)[m.command.row]; got != step.row {
			t.Fatalf("%d: %s selected %q, not %q", i, step.key, got, step.row)
		}
		if v := m.View(); !sameColor(v.BackgroundColor, step.want) {
			t.Errorf("%d: on %q, background %v, not %v", i, step.row, v.BackgroundColor, step.want)
		}
	}
	m = press(t, m, "down", "down", "down")
	if _, previewing := m.previewTheme(); previewing || m.View().BackgroundColor != nil || len(api.changes) != 0 {
		t.Errorf("off the themes: previewing %v, changes %+v", previewing, api.changes)
	}
}

// The board draws in the theme the daemon serves at each refetch, as when
// config.yaml is edited by hand or another board: dark and light on their
// own background, auto on the terminal's; an unknown one (from a newer
// attn) as auto.
func TestBoardTakesTheThemeServed(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	for _, c := range []struct {
		served, want model.Theme
		canvas       color.Color
	}{
		{model.ThemeDark, model.ThemeDark, darkCanvas},
		{model.ThemeLight, model.ThemeLight, lightCanvas},
		{model.ThemeAuto, model.ThemeAuto, nil},
		{model.ThemeDark, model.ThemeDark, darkCanvas},
		{"black", model.ThemeAuto, nil},
	} {
		api.theme = c.served
		m = run(t, m, m.fetchCmd())
		if v := m.View(); m.theme != c.want || !sameColor(v.BackgroundColor, c.canvas) {
			t.Errorf("%q served: theme %q, background %v", c.served, m.theme, v.BackgroundColor)
		}
	}
}

// A mouse row saves the setting to config.yaml and the board applies it at
// once; the current one is marked and writes nothing.
func TestPaletteSetsTheMouse(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = runPalette(t, m, "mouse wheel")
	if len(api.changes) != 0 || m.toasts[len(m.toasts)-1].text != "The mouse is wheel already" {
		t.Fatalf("the wheel again: changes %+v, toasts %+v", api.changes, m.toasts)
	}
	m = runPalette(t, m, "mouse on")
	if len(api.changes) != 1 || api.changes[0].Mouse != model.MouseOn || m.mouse != model.MouseOn || m.View().MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("changes %+v, mouse %q", api.changes, m.mouse)
	}
	if m.toasts[len(m.toasts)-1].text != "The mouse is on now, saved in config.yaml" {
		t.Errorf("toasts %+v", m.toasts)
	}
}

// A status line row saves the setting to config.yaml, worded by where the
// line shows; the current one is marked and writes nothing. A daemon that
// predates the setting can't save it: its rows say so, Enter sends nothing,
// and the line under the rows says how to fix it, while theme and mouse
// still save.
func TestPaletteSetsTheStatusLine(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = runPalette(t, m, "status line: on")
	if len(api.changes) != 0 || m.toasts[len(m.toasts)-1].text != "The status line is on everywhere already" {
		t.Fatalf("on again: changes %+v, toasts %+v", api.changes, m.toasts)
	}
	for _, tt := range []struct {
		words string
		want  model.StatusLine
		toast string
	}{
		{"status line: board", model.StatusLineBoard, "The status line is on in the board's tab alone now, saved in config.yaml"},
		{"status line: off", model.StatusLineOff, "The status line is off now, saved in config.yaml"},
		{"status line: on", model.StatusLineOn, "The status line is on everywhere now, saved in config.yaml"},
	} {
		n := len(api.changes)
		m = runPalette(t, m, tt.words)
		if len(api.changes) != n+1 || api.changes[n].StatusLine != tt.want || m.statusLine != tt.want {
			t.Fatalf("%s: changes %+v, status line %q", tt.words, api.changes, m.statusLine)
		}
		if got := m.toasts[len(m.toasts)-1].text; got != tt.toast {
			t.Errorf("%s: toast %q, want %q", tt.words, got, tt.toast)
		}
	}

	m, api = apiModel(t, cardFixture(t), 120, 32)
	api.noStatusLine = true
	m = run(t, m, m.fetchCmd())
	m = typePalette(t, press(t, m, ":"), "status line: board")
	if got := paletteRows(m); len(got) == 0 || got[0] != "setting Status line: board ("+cantSaveSettings+")" {
		t.Fatalf("an older daemon: rows %q", got)
	}
	if m = press(t, m, "enter"); len(api.changes) != 0 || !m.command.open || m.paletteNote() != olderForStatusLine {
		t.Errorf("an older daemon: changes %+v, note %q", api.changes, m.paletteNote())
	}
	if m = runPalette(t, press(t, m, "esc"), "mouse on"); len(api.changes) != 1 || m.mouse != model.MouseOn {
		t.Errorf("an older daemon, the mouse: changes %+v", api.changes)
	}
}

// A setting the daemon refuses is toasted in its words, and the board
// returns to its own theme.
func TestPaletteSettingRefused(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.keysErr = errTest
	m = runPalette(t, m, "light")
	if m.theme != model.ThemeAuto || len(m.toasts) != 1 || m.toasts[0].text != "theme light: test failure" {
		t.Errorf("theme %q, toasts %+v", m.theme, m.toasts)
	}
	if v := m.View(); m.savingTheme != "" || v.BackgroundColor != nil {
		t.Errorf("after the refusal: saving %q, background %v", m.savingTheme, v.BackgroundColor)
	}
}

// A daemon that predates settings takes none from the palette: the rows say
// so and Enter sends nothing; the line under the rows says how to fix it
// while one is selected, else names the agent the actions act on.
func TestPaletteOnADaemonWithoutSettings(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.noSettings = true
	m = run(t, m, m.fetchCmd())
	m = typePalette(t, press(t, m, ":"), "dark")
	if got := paletteRows(m); len(got) == 0 || got[0] != "theme Dark ("+cantSaveSettings+")" {
		t.Fatalf("rows %q", got)
	}
	if v := m.View(); v.BackgroundColor != nil {
		t.Error("a theme that can't be saved previewed")
	}
	m = press(t, m, "enter")
	if len(api.changes) != 0 || !m.command.open {
		t.Errorf("changes %+v", api.changes)
	}
	if note := m.paletteNote(); note != olderDaemon {
		t.Errorf("on a theme, the note %q", note)
	}
	m = press(t, m, "esc", ":")
	if note := m.paletteNote(); note != "" {
		t.Errorf("before typing, on an action, the note %q", note)
	}
	if note := press(t, m, "up").paletteNote(); note != olderDaemon {
		t.Errorf("on the status line, the note %q", note)
	}
}

// Before the first fetch the board can't know whether the daemon saves
// settings: their rows say not connected yet, not that the daemon is old;
// the fetch enables them.
func TestPaletteBeforeTheFirstFetch(t *testing.T) {
	api := &fakeAPI{f: cardFixture(t)}
	m := newModel(t.Context(), api, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	m.after = func(d time.Duration, msg tea.Msg) tea.Cmd { return func() tea.Msg { return timedMsg{d, msg} } }
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
	m = typePalette(t, press(t, m, ":"), "dark")
	if got := paletteRows(m); len(got) == 0 || got[0] != "theme Dark ("+notConnected+")" || m.paletteNote() != "" {
		t.Fatalf("rows %q, note %q", got, m.paletteNote())
	}
	m = run(t, m, m.fetchCmd())
	if got := paletteRows(m); len(got) == 0 || got[0] != "theme Dark" {
		t.Errorf("fetched: rows %q", got)
	}
}

// Recently run rows are listed first before you type, and rank first among
// equally good matches.
func TestPaletteRemembersWhatYouRan(t *testing.T) {
	m := boardModel(t, cardFixture(t), 120, 32)
	m = press(t, runPalette(t, m, "keys"), "esc")
	m = press(t, m, ":")
	if got := paletteRows(m); len(got) == 0 || got[0] != "view Keys ?" {
		t.Errorf("rows %q", got)
	}
}

// ↑ and ↓ (and ctrl+p, ctrl+n) move through the rows, wrapping, with or
// without words; the rows scroll to keep the selection in view, counting
// those above and below; with the mouse on, the wheel moves too, stopping at
// either end. A board change keeps the selection on its row.
func TestPaletteMoves(t *testing.T) {
	m := boardModel(t, cardFixture(t), 80, 24)
	m = typePalette(t, press(t, m, ":"), "a")
	n := len(m.command.lines)
	if n <= m.paletteRoom() {
		t.Fatalf("%d rows fit", n)
	}
	m = press(t, m, "up")
	if box := ansi.Strip(m.paletteBox()); m.command.row != n-1 || !strings.Contains(box, "▲") || strings.Contains(box, "▼") {
		t.Errorf("up from the first: row %d of %d:\n%s", m.command.row, n, box)
	}
	m = press(t, m, "ctrl+n")
	if box := ansi.Strip(m.paletteBox()); m.command.row != 0 || strings.Contains(box, "▲") || !strings.Contains(box, "▼") {
		t.Errorf("down from the last: row %d:\n%s", m.command.row, box)
	}
	m = press(t, m, "down", "ctrl+p", "ctrl+p")
	if m.command.row != n-1 {
		t.Errorf("row %d", m.command.row)
	}
	m = press(t, m, "ctrl+p")
	was, _ := m.command.selected()
	m = run(t, m, m.fetchCmd())
	if now, _ := m.command.selected(); now.id != was.id {
		t.Errorf("a refetch moved the selection from %q to %q", was.id, now.id)
	}
	m.mouse = model.MouseOn
	m = send(t, m, tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 40, Y: 10})
	if m.command.row != n-3 {
		t.Errorf("the wheel up: row %d", m.command.row)
	}
	for range 3 {
		m = send(t, m, tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 40, Y: 10})
	}
	if m.command.row != n-1 {
		t.Errorf("the wheel down past the last: row %d of %d", m.command.row, n)
	}
}

// Before you type, ↑ and ↓ skip headings and the hint and wrap: ↑ from the
// first row selects the last (the status line's), ↓ from it the first. A
// section's first row shows with its heading, and the above/below counts
// count rows only.
func TestPaletteMovesOverHeadings(t *testing.T) {
	m := press(t, boardModel(t, cardFixture(t), 80, 24), ":")
	for i, step := range []struct {
		key, want string
	}{
		{"up", "setting Status line: off"},
		{"down", "action Go to its iTerm2 tab ↗ ⏎"},
		{"up", "setting Status line: off"},
		{"up", "setting Status line: board"},
		{"up", "setting Status line: on in use"},
		{"up", "setting Mouse: off"},
		{"up", "setting Mouse: on"},
		{"up", "setting Mouse: wheel in use"},
		{"up", "theme Light"},
		{"up", "theme Dark"},
		{"up", "theme Auto in use"},
		{"up", "agent flaky test hunt paused"},
		{"down", "theme Auto in use"},
	} {
		if m = press(t, m, step.key); selectedText(m) != step.want {
			t.Fatalf("%d: %s selected %q, not %q", i, step.key, selectedText(m), step.want)
		}
	}
	box := ansi.Strip(m.paletteBox())
	if !strings.Contains(box, " THEMES ") || !strings.Contains(box, "▲ 42 more") || !strings.Contains(box, "▼ 5 more") {
		t.Errorf("on the first theme:\n%s", box)
	}

	m = press(t, m, "esc", ":")
	for range len(listed(m, "ACTIONS")) - 1 {
		m = press(t, m, "down")
	}
	if selectedText(m) != "action Resume (not while it needs you)" {
		t.Fatalf("the last action: %q", selectedText(m))
	}
	m = press(t, m, "down")
	if box := ansi.Strip(m.paletteBox()); selectedText(m) != "view Agents 2" || !strings.Contains(box, " VIEWS ") {
		t.Errorf("down from the last action: %q\n%s", selectedText(m), box)
	}
	if m = press(t, m, "up"); selectedText(m) != "action Resume (not while it needs you)" {
		t.Errorf("up from the first view: %q", selectedText(m))
	}
}

// pgdown and pgup move a page (palettePage: the lines between the counts,
// less one), to the furthest row within it, stopping at either end. While
// browsing (spaces and punctuation aren't words), end and home go to the
// last and first row; with words they move the cursor, as in every field.
func TestPalettePages(t *testing.T) {
	m := press(t, boardModel(t, cardFixture(t), 80, 24), ":")
	if page := m.palettePage(); page != 7 {
		t.Fatalf("a page of %d", page)
	}
	for i, step := range []struct {
		key, want string
	}{
		{"pgdown", "action Move into attn"},
		{"pgdown", "action What's new in attn"},
		{"pgdown", "view Hosts 3"},
		{"pgdown", "view Conversations"},
		{"pgdown", "agent nightly import needs you"},
		{"pgdown", "agent deploy atlas waiting"},
		{"pgdown", "theme Light"},
		{"pgdown", "setting Status line: board"},
		{"pgup", "theme Light"},
		{"pgup", "agent deploy atlas waiting"},
		{"home", "action Go to its iTerm2 tab ↗ ⏎"},
		{"pgup", "action Go to its iTerm2 tab ↗ ⏎"},
		{"end", "setting Status line: off"},
	} {
		if m = press(t, m, step.key); selectedText(m) != step.want {
			t.Fatalf("%d: %s selected %q, not %q", i, step.key, selectedText(m), step.want)
		}
	}

	m = typePalette(t, press(t, m, "esc", ":"), " :")
	if m = press(t, m, "end"); m.command.query.value() != " :" || selectedText(m) != "setting Status line: off" {
		t.Errorf("end with no words: %q, on %q", m.command.query.value(), selectedText(m))
	}

	m = typePalette(t, press(t, m, "esc", ":"), "park")
	was := selectedText(m)
	if m = press(t, m, "home", "x"); m.command.query.value() != "xpark" {
		t.Errorf("home with words: %q", m.command.query.value())
	}
	if m = press(t, m, "end", "backspace"); m.command.query.value() != "xpar" {
		t.Errorf("end with words: %q", m.command.query.value())
	}
	if m = press(t, m, "ctrl+u"); selectedText(m) == was {
		t.Errorf("the words cleared kept %q selected", was)
	}
}

// Paging from first row to last and back shows every row on the way, at
// every size and wherever a page falls among headings: with and without
// recent rows, and with agents capped.
func TestPalettePagesShowEveryRow(t *testing.T) {
	sizes := [][2]int{{80, 24}, {120, 32}, {200, 50}}
	for h := 6; h <= 60; h++ {
		sizes = append(sizes, [2]int{80, h})
	}
	boards := map[string]func(t *testing.T, w, h int) Model{
		"the board": func(t *testing.T, w, h int) Model {
			return press(t, boardModel(t, cardFixture(t), w, h), ":")
		},
		"run lately": func(t *testing.T, w, h int) Model {
			m := boardModel(t, cardFixture(t), w, h)
			m.recent = []string{"view:keys", "action:" + model.ActionPark}
			return press(t, m, ":")
		},
		"hundreds of agents": func(t *testing.T, w, h int) Model {
			return send(t, manyAgents(t, 300, 0), tea.WindowSizeMsg{Width: w, Height: h})
		},
	}
	for name, open := range boards {
		for _, size := range sizes {
			m := open(t, size[0], size[1])
			rows := rowLines(m.command.lines)
			for _, way := range []struct{ from, key string }{{"home", "pgdown"}, {"end", "pgup"}} {
				m = press(t, m, way.from)
				seen := map[int]bool{}
				for range rows { // more pages than needed
					start, end := m.paletteWindow()
					for i := start; i < end; i++ {
						seen[i] = true
					}
					m = press(t, m, way.key)
				}
				missed := slices.DeleteFunc(slices.Clone(rows), func(r int) bool { return seen[r] })
				if len(missed) > 0 {
					t.Errorf("%s at %dx%d, %s from %s: %d of %d rows never shown", name, size[0], size[1], way.key, way.from, len(missed), len(rows))
				}
			}
		}
	}
}

// At every height, however short, the above/below counts never say none:
// when only the first heading is above, it shows in the count's place. The
// selected row always shows. (Width changes nothing in the list.)
func TestPaletteNeverCountsNone(t *testing.T) {
	for h := 6; h <= 60; h++ {
		m := press(t, boardModel(t, cardFixture(t), 80, h), ":")
		for range rowLines(m.command.lines) {
			box := ansi.Strip(strings.Join(m.paletteRows(m.kit(popMid, 0)), "\n"))
			if strings.Contains(box, " 0 more") || !strings.Contains(box, "›") {
				t.Fatalf("80x%d, on line %d: a count of none, or no row selected, in %d lines", h, m.command.row, strings.Count(box, "\n")+1)
			}
			if first := rowLines(m.command.lines)[0]; m.command.row == first && !strings.Contains(box, "ACTIONS") {
				t.Errorf("80x%d: the first row without its heading", h)
			}
			m = press(t, m, "down")
		}
	}
}

// paletteOnScreen finds the palette box on m's screen: the row of its words
// and its first and last rows, the run of its bar in the words' bar column;
// ok is false without one.
func paletteOnScreen(m Model) (words, top, bottom int, ok bool) {
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	for y, l := range lines {
		switch {
		case strings.Contains(l, "╭─ Commands "):
			top, ok = y, true
		case ok && words == 0 && strings.Contains(l, "│   : "):
			words = y
		case ok && words > 0 && strings.Contains(l, "╰"+strings.Repeat("─", m.popWidth(popMid)-2)+"╯"):
			return words, top, y, true
		}
	}
	return 0, 0, 0, false
}

// The palette box keeps its size and place whatever it lists, so its words
// don't move as you type: before a word, typing key by key, many rows, one,
// none, a page down, a short list (empty board), over the keys, in Archived
// and on an agent's tab. Its list is padded to its room, `nothing matches`
// on its first line, and the line under it stays even when empty; only the
// screen size moves it. At every height it is as tall as its room plus its
// other lines.
func TestPaletteKeepsItsSize(t *testing.T) {
	board := func(t *testing.T, w, h int) Model { return press(t, boardModel(t, cardFixture(t), w, h), ":") }
	states := []struct {
		name  string
		open  func(t *testing.T, w, h int) Model
		typed string // a key at a time, each checked
		rows  int    // rows listed once typed; -1: any
	}{
		{"a word on the board", board, "theme", -1},
		{"many rows", board, "a", -1},
		{"one row", board, "ingest", 1},
		{"no row", board, "zzz", 0},
		{"a page down", func(t *testing.T, w, h int) Model { return press(t, board(t, w, h), "pgdown") }, "", -1},
		{"an empty board", func(t *testing.T, w, h int) Model { return press(t, boardModel(t, empty(t), w, h), ":") }, "zz", 0},
		{"over the keys", func(t *testing.T, w, h int) Model {
			return press(t, boardModel(t, cardFixture(t), w, h), "?", ":")
		}, "zz", 0},
		{"Archived", func(t *testing.T, w, h int) Model {
			m, _ := archivedModel(t, w, h)
			return press(t, m, ":")
		}, "zz", 0},
		{"an agent's Transcript", func(t *testing.T, w, h int) Model {
			m, _ := openModel(t, cardFixture(t), w, h, 0, 1)
			return press(t, m, "2", ":")
		}, "zz", 0},
	}
	for _, size := range [][2]int{{80, 24}, {120, 32}, {200, 50}, {60, 16}} {
		w, h := size[0], size[1]
		first := board(t, w, h)
		wantWords, wantTop, wantBottom, _ := paletteOnScreen(first)
		if height := wantBottom - wantTop + 1; height != lipgloss.Height(first.paletteBox()) {
			t.Fatalf("%dx%d: the box %d rows tall, its room %d", w, h, height, first.paletteRoom())
		}
		for _, s := range states {
			m := s.open(t, w, h)
			check := func(typed string) {
				t.Helper()
				words, top, bottom, ok := paletteOnScreen(m)
				if !ok || words != wantWords || top != wantTop || bottom != wantBottom {
					t.Errorf("%dx%d, %s, %q typed: the words on row %d, the box rows %d-%d (%v); want %d, %d-%d",
						w, h, s.name, typed, words, top, bottom, ok, wantWords, wantTop, wantBottom)
				}
			}
			check("")
			for i := range s.typed {
				m = typePalette(t, m, s.typed[i:i+1])
				check(s.typed[:i+1])
			}
			if n := len(rowLines(m.command.lines)); s.rows >= 0 && n != s.rows {
				t.Errorf("%dx%d, %s: %d rows listed, want %d", w, h, s.name, n, s.rows)
			}
		}
	}

	for h := minHeight; h <= 60; h++ {
		m := board(t, 80, h)
		want, _, _, _ := paletteOnScreen(m)
		for _, typed := range []string{"", "a", "ingest", "zzz"} {
			m := typePalette(t, m, typed)
			if words, _, _, _ := paletteOnScreen(m); words != want || lipgloss.Height(m.paletteBox()) != lipgloss.Height(board(t, 80, h).paletteBox()) {
				t.Errorf("80x%d, %q typed: the words on row %d, not %d, the box %d rows tall, its room %d", h, typed, words, want, lipgloss.Height(m.paletteBox()), m.paletteRoom())
			}
		}
	}
}

// Terminal sequences for pgup, pgdown, home and end reach the palette as
// those keys: CSI 5 ~ and CSI 6 ~, and home and end in either alternate
// screen form.
func TestPalettePagingKeysAsTerminalsSendThem(t *testing.T) {
	for sent, want := range map[string]string{"\x1b[5~": "pgup", "\x1b[6~": "pgdown", "\x1b[H": "home", "\x1b[F": "end", "\x1bOH": "home", "\x1bOF": "end"} {
		if msgs := decode(t, sent); len(msgs) != 1 || msgs[0].(tea.KeyPressMsg).String() != want {
			t.Errorf("%q: %v, want %s", sent, msgs, want)
		}
	}
}

// Scrolling through the themes before you type previews each while
// selected, undimmed; the preview ends when the selection leaves them, and
// with Esc.
func TestPalettePreviewsThemesAsYouScroll(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, m, ":")
	for i, step := range []struct {
		row        string
		previewing bool
		want       color.Color
	}{
		{"setting Status line: off", false, nil},
		{"setting Status line: board", false, nil},
		{"setting Status line: on in use", false, nil},
		{"setting Mouse: off", false, nil},
		{"setting Mouse: on", false, nil},
		{"setting Mouse: wheel in use", false, nil},
		{"theme Light", true, lightCanvas},
		{"theme Dark", true, darkCanvas},
		{"theme Auto in use", true, nil},
		{"agent flaky test hunt paused", false, nil},
	} {
		m = press(t, m, "up")
		_, previewing := m.previewTheme()
		if v := m.View(); selectedText(m) != step.row || previewing != step.previewing || !sameColor(v.BackgroundColor, step.want) {
			t.Errorf("%d: on %q, previewing %v, background %v; want %q, %v, %v", i, selectedText(m), previewing, v.BackgroundColor, step.row, step.previewing, step.want)
		}
	}
	m = press(t, m, "down", "down", "down")
	if v := m.View(); !sameColor(v.BackgroundColor, lightCanvas) {
		t.Errorf("back on Light: background %v", v.BackgroundColor)
	}
	if v := press(t, m, "esc").View(); v.BackgroundColor != nil || len(api.changes) != 0 {
		t.Errorf("after esc: background %v, changes %+v", v.BackgroundColor, api.changes)
	}
}

// : and ctrl+k open the palette on the board, in Archived, on each agent
// tab and over the keys (?), which close; Esc closes it where you were.
// Either is an ordinary binding: rebound, the new key opens it and the old
// doesn't; rebound from the keys, it is saved.
func TestPaletteKeys(t *testing.T) {
	board := boardModel(t, cardFixture(t), 120, 32)
	archived, _ := archivedModel(t, 120, 32)
	open, _ := openModel(t, cardFixture(t), 120, 32, 0, 1)
	for name, m := range map[string]Model{
		"the board": board, "Archived": archived, "the Overview": open, "the Transcript": press(t, open, "2"),
		"the Background": press(t, open, "5"), "the keys": press(t, board, "?"),
	} {
		for _, k := range []string{":", "ctrl+k"} {
			got := press(t, m, k)
			if !got.command.open || got.help.open {
				t.Errorf("%s, %s: open %v, keys %v", name, k, got.command.open, got.help.open)
			}
			if back := press(t, got, "esc"); back.command.open || back.archived.open != m.archived.open || back.open.id != m.open.id || back.open.tab != m.open.tab {
				t.Errorf("%s, %s then esc: not where it was", name, k)
			}
		}
	}

	m := withKeys(t, board, yourKeys(map[string][]string{keys.Palette: {";"}}))
	if press(t, m, ":").command.open || press(t, m, "ctrl+k").command.open || !press(t, m, ";").command.open {
		t.Error("the palette rebound to ; alone")
	}

	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = selectRow(t, press(t, m, "?"), keys.Palette)
	m, cmd := pressCmd(t, press(t, m, "r"), "ctrl+p")
	m = run(t, m, cmd)
	if len(api.changes) != 1 || !slices.Equal(api.changes[0].Set[keys.Palette], []string{"ctrl+p", "ctrl+k"}) {
		t.Fatalf("changes %+v", api.changes)
	}
	m = press(t, m, "esc")
	if press(t, m, ":").command.open || !press(t, m, "ctrl+p").command.open || !press(t, m, "ctrl+k").command.open {
		t.Error("the palette rebound to ctrl+p, keeping ctrl+k")
	}
}

// In text fields, including the palette's own, : and ctrl+k belong to the
// field: : types, ctrl+k cuts to the end; neither opens the palette.
func TestPaletteKeysAreTextInFields(t *testing.T) {
	type field struct {
		name  string
		start func(t *testing.T) Model
		text  func(Model) string
	}
	board := func(t *testing.T) Model { return boardModel(t, cardFixture(t), 120, 32) }
	fields := []field{
		{"the board's search", func(t *testing.T) Model { return press(t, board(t), "/") }, func(m Model) string { return m.search.words() }},
		{"Archived's search", func(t *testing.T) Model {
			m, _ := archivedModel(t, 120, 32)
			return press(t, m, "/")
		}, func(m Model) string { return m.archived.search.words() }},
		{"waiting on something else", func(t *testing.T) Model { return press(t, board(t), "w", "6") }, func(m Model) string { return m.form.text.value() }},
		{"the card's title", func(t *testing.T) Model {
			m, cmd := pressCmd(t, board(t), "e")
			return press(t, settle(t, m, cmd), "ctrl+u")
		}, func(m Model) string { return m.editor.slots[0].field.value() }},
		{"the palette", func(t *testing.T) Model { return press(t, board(t), ":") }, func(m Model) string { return m.command.query.value() }},
	}
	for _, f := range fields {
		m := press(t, f.start(t), "a", ":", "b", "left", "left", "ctrl+k")
		if got := f.text(m); got != "a" {
			t.Errorf("%s: %q, want a", f.name, got)
		}
		if f.name != "the palette" && m.command.open {
			t.Errorf("%s: the palette opened", f.name)
		}
	}
}

// What a terminal sends for : and ctrl+k reaches the board as the palette's
// keys: ctrl+k is the control byte 0x0b, as iTerm2 and Ghostty send it, and
// neither terminal binds it.
func TestPaletteKeysAsTerminalsSendThem(t *testing.T) {
	for sent, want := range map[string]string{":": ":", "\x0b": "ctrl+k"} {
		msgs := decode(t, sent)
		if len(msgs) != 1 || msgs[0].(tea.KeyPressMsg).String() != want {
			t.Errorf("%q: %v, want %s", sent, msgs, want)
			continue
		}
		if m := send(t, boardModel(t, cardFixture(t), 120, 32), msgs[0]); !m.command.open {
			t.Errorf("%q opened no palette", sent)
		}
	}
}

// A paste goes into the palette's words on one line.
func TestPalettePaste(t *testing.T) {
	m := send(t, press(t, boardModel(t, cardFixture(t), 120, 32), ":"), tea.PasteMsg{Content: "ingest\npipe"})
	if got := m.command.query.value(); got != "ingest pipe" {
		t.Errorf("words %q", got)
	}
	if got := paletteRows(m); len(got) == 0 || got[0] != "agent ingest pipeline perf running" {
		t.Errorf("rows %q", got)
	}
}

// The palette's frames: browsing at the top and wrapped to the bottom; words
// ranking several kinds, one row, and none (the box as tall as for many);
// from an agent view; a daemon that can't save settings; a theme previewed
// while typing and while scrolling.
func TestPaletteGolden(t *testing.T) {
	frames := []struct {
		name string
		make func(t *testing.T, w, h int) Model
	}{
		{"palette", func(t *testing.T, w, h int) Model {
			return press(t, boardModel(t, cardFixture(t), w, h), ":")
		}},
		{"palette_end", func(t *testing.T, w, h int) Model {
			return press(t, boardModel(t, cardFixture(t), w, h), ":", "up")
		}},
		{"palette_words", func(t *testing.T, w, h int) Model {
			m, api := apiModel(t, cardFixture(t), w, h)
			api.archived = archivedAgents()
			return press(t, typePalette(t, press(t, m, ":"), "re"), "down")
		}},
		{"palette_one", func(t *testing.T, w, h int) Model {
			return typePalette(t, press(t, boardModel(t, cardFixture(t), w, h), ":"), "ingest")
		}},
		{"palette_nothing", func(t *testing.T, w, h int) Model {
			return typePalette(t, press(t, boardModel(t, cardFixture(t), w, h), ":"), "zzz")
		}},
		{"palette_agent", func(t *testing.T, w, h int) Model {
			m, _ := openModel(t, cardFixture(t), w, h, 0, 1)
			return press(t, m, "ctrl+k")
		}},
	}
	for _, f := range frames {
		for _, size := range [][2]int{{80, 24}, {120, 32}, {200, 50}} {
			name := fmt.Sprintf("%s_%dx%d", f.name, size[0], size[1])
			t.Run(name, func(t *testing.T) { golden(t, name, f.make(t, size[0], size[1])) })
		}
	}
	for name, m := range map[string]func(t *testing.T) Model{
		"palette_no_settings_80x24": func(t *testing.T) Model {
			m, api := apiModel(t, cardFixture(t), 80, 24)
			api.noSettings = true
			return typePalette(t, press(t, run(t, m, m.fetchCmd()), ":"), "theme")
		},
		"palette_dark_120x32": func(t *testing.T) Model {
			return typePalette(t, press(t, boardModel(t, cardFixture(t), 120, 32), ":"), "dark")
		},
		"palette_light_scrolled_120x32": func(t *testing.T) Model {
			return press(t, boardModel(t, cardFixture(t), 120, 32), ":", "up", "up", "up", "up")
		},
	} {
		t.Run(name, func(t *testing.T) { golden(t, name, m(t)) })
	}
}

// manyAgents is a board of n agents in four columns plus archived agents
// matching the palette's words, with realistic title and folder lengths
// (made up).
func manyAgents(t testing.TB, n, archived int) Model {
	t.Helper()
	f := loadFixture(t, "mixed")
	words := []string{"fix", "token", "refresh", "race", "review", "parser", "bump", "protos", "nightly", "import", "deploy", "meters", "context"}
	for i := range f.Board.Columns {
		f.Board.Columns[i].Rows = nil
	}
	for i := range n {
		a := f.Board.Columns[i%4].Rows
		title := fmt.Sprintf("%s %s %s the %s, take %d", words[i%13], words[(i/13)%13], words[(i/7)%13], words[(i/3)%13], i)
		a = append(a, model.Agent{ID: fmt.Sprintf("a-%012x", i), Title: title, Folder: words[(i/5)%13] + "-repo", Display: model.DisplayFor(model.StateRunning, "")})
		f.Board.Columns[i%4].Rows = a
	}
	m := press(t, boardModel(t, f, 200, 50), ":")
	for i := range archived {
		m.command.archived.Agents = append(m.command.archived.Agents, model.Agent{
			ID: fmt.Sprintf("a-%012x", n+i), Title: fmt.Sprintf("archived %s %s, take %d", words[i%13], words[(i/13)%13], i), Folder: "old-repo",
			Display: model.DisplayFor(model.StateDone, ""),
		})
	}
	m.refreshPalette()
	return m
}

// What a typed key, browsing and a board change do with hundreds of agents:
// fractions of a millisecond for the first two, a few for the last.
func BenchmarkPaletteWithHundredsOfAgents(b *testing.B) {
	m := manyAgents(b, 500, 200)
	if n := len(m.command.items); n < 700 {
		b.Fatalf("%d rows offered", n)
	}
	for _, bb := range []struct {
		name string
		run  func()
	}{
		{"ranking", func() { rankItems(m.command.items, "tok ref", m.recent) }},
		{"ranking letters in order", func() { rankItems(m.command.items, "tkrf", m.recent) }},
		{"listing before you type", func() { paletteLines(m.command.items, "", m.recent) }},
		{"offering", func() { m.paletteItems() }},
	} {
		b.Run(bb.name, func(b *testing.B) {
			for b.Loop() {
				bb.run()
			}
		})
	}
}

// Offering many agents does as much for each as offering a few: twice the agents,
// about twice the allocations, which no machine's speed changes.
func TestPaletteGrowsWithItsAgents(t *testing.T) {
	few, many := manyAgents(t, 250, 100), manyAgents(t, 500, 200)
	if n := len(many.command.items); n < 700 {
		t.Fatalf("%d rows offered", n)
	}
	for _, tt := range []struct {
		name string
		run  func(Model)
	}{
		{"ranking", func(m Model) { rankItems(m.command.items, "tok ref", m.recent) }},
		{"listing before you type", func(m Model) { paletteLines(m.command.items, "", m.recent) }},
		{"offering", func(m Model) { m.paletteItems() }},
	} {
		a, b := testing.AllocsPerRun(5, func() { tt.run(few) }), testing.AllocsPerRun(5, func() { tt.run(many) })
		t.Logf("%s: %v, then %v", tt.name, a, b)
		if b > 3*a+100 {
			t.Errorf("%s: %v allocations with twice the agents, %v before", tt.name, b, a)
		}
	}
}
