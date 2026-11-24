package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// headers is each column's count, as its header shows it.
func headers(m Model) []string {
	plain := ansi.Strip(m.View().Content)
	var out []string
	for line := range strings.SplitSeq(plain, "\n") {
		if !strings.Contains(line, "NEEDS YOU") {
			continue
		}
		for _, label := range []string{"NEEDS YOU", "RUNNING", "WAITING", "PARKED"} {
			_, rest, _ := strings.Cut(line, label)
			count, _, _ := strings.Cut(strings.TrimSpace(rest), "  ")
			out = append(out, count)
		}
	}
	return out
}

// shownTitles is the titles of the agents on the shown board.
func shownTitles(m Model) []string {
	order := m.boardOrder()
	out := make([]string, 0, len(order))
	for _, a := range order {
		out = append(out, a.Title)
	}
	return out
}

// / on the board searches as you type, as Archived does: each key refetches
// the board for the words, narrowing every column, each header showing
// matches of total and an empty column saying so; the first match is
// selected. The arrows move among matches across columns while ← and → edit,
// and no binding acts; the box is the status bar, the rule says board, the
// location bar is empty. Enter keeps the search at the location bar's left
// and the keys act on the matches; / edits it again with the cursor where it
// was. Esc clears it, keeping the selection; a second Esc does nothing, as on
// the board.
func TestBoardSearch(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, m, "l", "/")
	if !m.search.typing {
		t.Fatal("/ didn't start a search")
	}
	if got := statusWords(m); got != "/ enter keep · esc clear" || ruleWords(m) != boardRule || locationWords(m) != "" {
		t.Errorf("the box: %q, the rule %q, the location bar %q", got, ruleWords(m), locationWords(m))
	}
	m = typeText(t, m, "review")
	if got := api.boardSearches[len(api.boardSearches)-1]; got != "review" {
		t.Errorf("searched %q", api.boardSearches)
	}
	if !slices.Equal(shownTitles(m), []string{"curio M5 review", "SRE review notes"}) || selectedTitle(m) != "curio M5 review" || m.col != 2 {
		t.Errorf("found %q, on %q in column %d", shownTitles(m), selectedTitle(m), m.col)
	}
	if got := headers(m); !slices.Equal(got, []string{"0 of 5", "0 of 3", "1 of 2", "1 of 2"}) {
		t.Errorf("headers %q", got)
	}
	if got := words(m); strings.Count(got, noMatch) != 2 || statusWords(m) != "/review 2 of 12 match enter keep · esc clear" || locationWords(m) != "" {
		t.Errorf("searched:\n%s", got)
	}

	// The arrows move among matches, column to column; ← and → edit the words,
	// and every other key types.
	if m = press(t, m, "down"); selectedTitle(m) != "SRE review notes" {
		t.Errorf("down went to %q", selectedTitle(m))
	}
	if m = press(t, m, "down", "up"); selectedTitle(m) != "curio M5 review" {
		t.Errorf("down, up went to %q", selectedTitle(m))
	}
	if m = press(t, m, "left", "left"); m.col != 2 || m.search.box.pos != 4 {
		t.Errorf("left moved to column %d, the cursor to %d", m.col, m.search.box.pos)
	}
	m = typeText(t, m, "q")
	if m.search.words() != "reviqew" || !m.search.typing || len(api.acts) != 0 {
		t.Errorf("typing q: %q, typing %v, acts %+v", m.search.words(), m.search.typing, api.acts)
	}
	m, cmd := pressCmd(t, m, "backspace")
	m = settle(t, m, cmd)

	// Enter keeps it under board, and the keys act on the matches again.
	m = press(t, m, "enter")
	if got := statusWords(m); m.search.typing || ruleWords(m) != boardRule || !strings.HasPrefix(locationWords(m), "/review · 2 of 12 match ~ chief") || !strings.Contains(got, "d details →") || !strings.Contains(got, "esc clear") {
		t.Errorf("kept: %q, the location bar %q", got, locationWords(m))
	}
	if m = press(t, m, "l"); selectedTitle(m) != "SRE review notes" {
		t.Errorf("l went to %q", selectedTitle(m))
	}
	if m = press(t, m, "/"); !m.search.typing || m.search.box.pos != 4 {
		t.Errorf("/ again: typing %v, the cursor at %d", m.search.typing, m.search.box.pos)
	}
	m = press(t, m, "enter")

	// Esc clears it, keeping the selection; then does nothing.
	m, cmd = pressCmd(t, m, "esc")
	if m = settle(t, m, cmd); m.search.on() || len(m.boardOrder()) != 12 || selectedTitle(m) != "SRE review notes" || api.boardSearches[len(api.boardSearches)-1] != "" {
		t.Errorf("esc: search %q, %d agents, on %q", m.search.words(), len(m.boardOrder()), selectedTitle(m))
	}
	if got := headers(m); !slices.Equal(got, []string{"5", "3", "2", "2"}) {
		t.Errorf("headers %q", got)
	}
	if next, cmd := m.Update(key("esc")); cmd != nil || next.(Model).selID != m.selID {
		t.Error("a second esc did something")
	}
}

// Esc while typing clears the search too, as ctrl+u does, and the agent moved
// to stays selected on the whole board.
func TestBoardSearchClearedWhileTyping(t *testing.T) {
	for _, clear := range [][]string{{"esc"}, {"ctrl+u"}} {
		m, _ := apiModel(t, cardFixture(t), 120, 32)
		m = press(t, typeText(t, press(t, m, "/"), "review"), "down")
		for _, k := range clear {
			var cmd tea.Cmd
			m, cmd = pressCmd(t, m, k)
			m = settle(t, m, cmd)
		}
		if m.search.on() || len(m.boardOrder()) != 12 || selectedTitle(m) != "SRE review notes" {
			t.Errorf("%v: search %q, %d agents, on %q", clear, m.search.words(), len(m.boardOrder()), selectedTitle(m))
		}
	}
}

// A search matching nothing leaves nothing selected, and every column says
// so.
func TestBoardSearchFindsNothing(t *testing.T) {
	m, _ := apiModel(t, cardFixture(t), 120, 32)
	m = typeText(t, press(t, m, "/"), "zzz")
	if _, ok := m.selected(); ok || strings.Count(words(m), noMatch) != 4 {
		t.Errorf("nothing found:\n%s", words(m))
	}
	if next, _ := m.Update(key("d")); next.(Model).open.id != "" {
		t.Error("d opened an agent")
	}
	m, cmd := pressCmd(t, m, "esc")
	if m = settle(t, m, cmd); m.search.typing || m.search.on() || len(m.boardOrder()) != 12 || selectedTitle(m) != "M5 weekly digest" {
		t.Errorf("esc while typing: typing %v, %q, on %q", m.search.typing, m.search.words(), selectedTitle(m))
	}
}

// The search persists as the board changes: a card that comes to match
// appears, one that stops matching goes, and the selection stays on its
// agent.
func TestBoardSearchFollowsChanges(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, typeText(t, press(t, m, "/"), "review"), "enter", "l")
	api.mu.Lock()
	needs := &api.f.Board.Columns[0]
	needs.Rows[0].Title = "review the M5 digest"
	waiting := &api.f.Board.Columns[2]
	waiting.Rows[0].Title = "curio M5 notes"
	api.mu.Unlock()
	next, cmd := m.Update(noticeMsg{event: client.Event{Type: client.EventChange}})
	m = settle(t, next.(Model), cmd)
	if !slices.Equal(shownTitles(m), []string{"review the M5 digest", "SRE review notes"}) || selectedTitle(m) != "SRE review notes" || !m.search.on() {
		t.Errorf("after a change: %q, on %q", shownTitles(m), selectedTitle(m))
	}
	if got := api.boardSearches[len(api.boardSearches)-1]; got != "review" {
		t.Errorf("refetched for %q", got)
	}
}

// A board fetched for words since replaced is ignored: the shown board always
// matches the shown words.
func TestBoardSearchIgnoresAStaleBoard(t *testing.T) {
	m, _ := apiModel(t, cardFixture(t), 120, 32)
	m.search.box = newField("review", maxSearchRunes)
	stale := cardFixture(t).Board
	stale.Search, stale.Columns = "rev", stale.Columns[:1]
	m = send(t, m, dataMsg{board: stale, search: "rev", at: testNow})
	if len(m.board.Columns) != 4 {
		t.Errorf("took a stale board: %d columns", len(m.board.Columns))
	}
}

// A paste types into the board's search, on one line.
func TestBoardSearchPaste(t *testing.T) {
	m, _ := apiModel(t, cardFixture(t), 120, 32)
	next, cmd := press(t, m, "/").Update(tea.PasteMsg{Content: "SRE\nreview"})
	if m = settle(t, next.(Model), cmd); m.search.words() != "SRE review" || !slices.Equal(shownTitles(m), []string{"SRE review notes"}) {
		t.Errorf("pasted %q, found %q", m.search.words(), shownTitles(m))
	}
	// When not typing, a paste goes nowhere.
	next, cmd = press(t, m, "enter").Update(tea.PasteMsg{Content: "x"})
	if cmd != nil || next.(Model).search.words() != "SRE review" {
		t.Errorf("a paste on the board: %q", next.(Model).search.words())
	}
}

// Search is a board binding: rebinding it changes the hints and keys, and /
// then does nothing on the board.
func TestBoardSearchKeyIsYours(t *testing.T) {
	m := withKeys(t, boardModel(t, cardFixture(t), 200, 32), yourKeys(map[string][]string{keys.Search: {"f"}}))
	if m = press(t, m, "/"); m.search.typing {
		t.Error("/ searched")
	}
	if got := words(m); !strings.Contains(got, "a archived → ? keys") || !strings.Contains(statusWords(m), "f search") {
		t.Errorf("the hints:\n%s", got)
	}
	if m = press(t, m, "f"); !m.search.typing {
		t.Error("f didn't search")
	}
	if got := words(press(t, m, "esc", "?")); !strings.Contains(got, "f search as you type yours") {
		t.Errorf("the keys:\n%s", got)
	}
}

// A daemon without board search serves the whole board whatever the search,
// and the search binding only in Archived: / still opens the box, the board
// saying where its own bindings act; a toast says the daemon can't search,
// the board stays whole, and the box takes every key until Enter or Esc
// closes it, keeping nothing, so no binding fires on a word still being
// typed. / says so again at once; a reconnect, maybe to another build, tries
// search again.
func TestBoardSearchOnAnOlderDaemon(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.noBoardSearch = true
	m = settle(t, m, m.requestFetch())
	if b, _ := m.keys.binding(keys.Search); !slices.Contains(b.Views, model.KeyViewBoard) {
		t.Fatalf("search acts in %v: the daemon's views, not the board's", b.Views)
	}
	m = typeText(t, press(t, m, "/"), "x")
	if !m.search.typing || len(m.boardOrder()) != 12 || len(m.toasts) != 1 || m.toasts[0].text != cantSearchBoard {
		t.Fatalf("typing %v, %d agents, toasts %+v", m.search.typing, len(m.boardOrder()), m.toasts)
	}
	fetched := len(api.boardSearches)
	m = typeText(t, m, "pDew")
	if !m.search.typing || m.search.words() != "xpDew" || len(api.acts) != 0 || m.form != nil || m.editor != nil {
		t.Errorf("typed on: %q, typing %v, acts %+v, form %v, editor %v", m.search.words(), m.search.typing, api.acts, m.form != nil, m.editor != nil)
	}
	if len(api.boardSearches) != fetched || len(m.toasts) != 1 {
		t.Errorf("fetched %q more, toasts %+v", api.boardSearches[fetched:], m.toasts)
	}
	if got := headers(m); !slices.Equal(got, []string{"5", "3", "2", "2"}) {
		t.Errorf("headers %q", got)
	}
	if got := statusWords(m); got != "/xpDew esc close" {
		t.Errorf("the hints: %q", got)
	}
	if m = press(t, m, "enter"); m.search.typing || m.search.on() || strings.Contains(words(m), "/xpDew") {
		t.Errorf("enter: typing %v, %q kept", m.search.typing, m.search.words())
	}

	m = press(t, m, "/")
	if !m.search.typing || len(m.toasts) != 2 || m.toasts[1].text != cantSearchBoard {
		t.Errorf("/ again: typing %v, toasts %+v", m.search.typing, m.toasts)
	}
	if m = press(t, typeText(t, m, "p"), "esc"); m.search.typing || m.search.on() || len(api.acts) != 0 {
		t.Errorf("esc: typing %v, %q, acts %+v", m.search.typing, m.search.words(), api.acts)
	}

	api.noBoardSearch = false
	next, cmd := m.Update(connectedMsg{})
	m = typeText(t, press(t, settle(t, next.(Model), cmd), "/"), "review")
	if m.searchUnsupported || !slices.Equal(shownTitles(m), []string{"curio M5 review", "SRE review notes"}) {
		t.Errorf("after a reconnect: unsupported %v, found %q", m.searchUnsupported, shownTitles(m))
	}

	// A kept search is cleared when a reconnect finds an older daemon again: no
	// kept search may sit over the whole board.
	api.noBoardSearch = true
	next, cmd = press(t, m, "enter").Update(connectedMsg{})
	if m = settle(t, next.(Model), cmd); m.search.on() || strings.Contains(words(m), "/review") || len(m.boardOrder()) != 12 || len(m.toasts) != 3 {
		t.Errorf("kept, then an older daemon: %q, %d agents, toasts %+v", m.search.words(), len(m.boardOrder()), m.toasts)
	}
}

// Spaces alone are no search, as the daemon reads them: the selection stays,
// and Enter keeps nothing, emptying the box, on the board and in Archived.
func TestSearchOfSpacesAlone(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, m, "l", "l")
	was := selectedTitle(m)
	if m = typeText(t, press(t, m, "/"), "   "); m.search.on() || selectedTitle(m) != was {
		t.Errorf("spaces: on %v, on %q, want %q", m.search.on(), selectedTitle(m), was)
	}
	m, cmd := pressCmd(t, m, "enter")
	if m = settle(t, m, cmd); m.search.typing || m.search.words() != "" || strings.Contains(locationWords(m), "/") || selectedTitle(m) != was {
		t.Errorf("enter: typing %v, %q, on %q", m.search.typing, m.search.words(), selectedTitle(m))
	}
	if got := api.boardSearches[len(api.boardSearches)-1]; got != "" {
		t.Errorf("last fetched for %q", got)
	}

	m, _ = archivedModel(t, 120, 32)
	m = typeText(t, press(t, m, "/"), "  ")
	m, cmd = pressCmd(t, m, "enter")
	if m = settle(t, m, cmd); m.archived.search.typing || m.archived.search.words() != "" || strings.Contains(locationWords(m), "/") || len(m.archived.list.Agents) != 5 {
		t.Errorf("Archived, enter: typing %v, %q, %d agents", m.archived.search.typing, m.archived.search.words(), len(m.archived.list.Agents))
	}
}

// widest is the cell width of the widest line on m's screen.
func widest(m Model) int {
	n := 0
	for line := range strings.SplitSeq(m.View().Content, "\n") {
		n = max(n, ansi.StringWidth(line))
	}
	return n
}

// A long search, typed or kept, fits with its words cut at any width, on the
// board and in Archived: the box in the status bar, the kept search in the
// location bar.
func TestLongSearchFits(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("token ", 25))
	for _, w := range []int{40, 60, 80, 120} {
		m, _ := apiModel(t, cardFixture(t), w, 24)
		m = typeText(t, press(t, m, "/"), long)
		if bar := ansi.Strip(m.statusBar()); widest(m) > w || !strings.HasPrefix(bar, " /…") {
			t.Errorf("the board at %d, typing: %d cells\n%s", w, widest(m), bar)
		}
		m = press(t, m, "enter")
		if bar := ansi.Strip(m.locationBar()); widest(m) > w || !strings.Contains(bar, "/token tok") || !strings.Contains(bar, "…") {
			t.Errorf("the board at %d, kept: %d cells\n%s", w, widest(m), bar)
		}

		m, _ = archivedModel(t, w, 24)
		m = press(t, typeText(t, press(t, m, "/"), long), "enter")
		if bar := ansi.Strip(m.locationBar()); widest(m) > w || !strings.Contains(bar, "/token tok") {
			t.Errorf("Archived at %d, kept: %d cells\n%s", w, widest(m), bar)
		}
	}
}

// The staleness notice never hides a search: it replaces the location bar's
// hints, both while typing and once kept, cut to the room the search (and
// the crumbs under 24 rows) leave, and hidden when too little. On 24 rows or
// more the rule names the views regardless.
func TestNoticeKeepsTheSearch(t *testing.T) {
	for _, tt := range []struct {
		w, h       int
		keptNotice bool
	}{{40, 24, false}, {60, 24, true}, {80, 24, true}, {120, 24, true}, {40, 23, false}, {60, 23, true}, {80, 23, true}} {
		has := func(m Model, what string, want ...string) {
			t.Helper()
			bar := ansi.Strip(m.locationBar())
			if tt.h < roomyHeight {
				want = append(want, "board")
			} else if ruleWords(m) != narrowRule(tt.w) {
				t.Errorf("at %dx%d, %s, the rule %q", tt.w, tt.h, what, ruleWords(m))
			}
			for _, s := range want {
				if !strings.Contains(bar, s) {
					t.Errorf("at %dx%d, %s, no %q:\n%s", tt.w, tt.h, what, s, bar)
				}
			}
			if widest(m) > tt.w {
				t.Errorf("at %dx%d, %s: %d cells", tt.w, tt.h, what, widest(m))
			}
		}
		m, _ := apiModel(t, cardFixture(t), tt.w, tt.h)
		m.outdated = func(model.DaemonInfo) bool { return true }
		m = run(t, m, m.fetchCmd())
		has(m, "no search", "attn was up")
		m = typeText(t, press(t, m, "/"), "review")
		has(m, "typing", "attn was up")
		if bar := ansi.Strip(m.statusBar()); !strings.HasPrefix(bar, " /review"+endCursor) {
			t.Errorf("at %dx%d, typing, the status bar %q", tt.w, tt.h, bar)
		}
		kept := []string{"/review · 2 of 12 match"}
		if tt.keptNotice {
			kept = append(kept, "attn was up")
		}
		m = press(t, m, "enter")
		has(m, "kept", kept...)
		if tt.keptNotice {
			kept[1] = "showing the bo"
		}
		has(send(t, m, disconnectedMsg{err: "EOF", at: testNow}), "disconnected", kept...)
	}
	m, _ := archivedModel(t, 80, 24)
	m.outdated = func(model.DaemonInfo) bool { return true }
	m = typeText(t, press(t, run(t, m, m.fetchCmd()), "/"), "token")
	if bar := ansi.Strip(m.locationBar()); !strings.Contains(bar, "attn was upgraded") || strings.Contains(bar, "token") || ruleWords(m) != "board › archived" {
		t.Errorf("Archived, typing:\n%s", bar)
	}
}

// An agent brought back from Archived while the board keeps a search is
// selected on the whole board: the search, which might hide it, is cleared,
// and the toast says so.
func TestBringBackClearsTheBoardSearch(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.archived = archivedAgents()
	m, cmd := pressCmd(t, press(t, typeText(t, press(t, m, "/"), "review"), "enter"), "a")
	m = settle(t, m, cmd)
	back := m.archived.list.Agents[0]
	back.State, back.Intent, back.Left = model.StateNeedsYou, model.IntentActive, nil
	back.Display = model.DisplayFor(model.StateNeedsYou, model.BecauseTurnDone)
	api.mu.Lock()
	needs := &api.f.Board.Columns[0]
	needs.Rows, needs.Count = append([]model.Agent{back}, needs.Rows...), needs.Count+1
	api.result = model.ActionResult{Agent: back, Change: 9}
	api.mu.Unlock()

	m, cmd = pressCmd(t, m, "u")
	m = settle(t, m, cmd)
	if m.search.on() || api.boardSearches[len(api.boardSearches)-1] != "" ||
		m.toasts[len(m.toasts)-1].text != "“fix token refresh race” is back on the board: needs you; the board's search is cleared, to show it" {
		t.Errorf("search %q, fetched for %q, toasts %+v", m.search.words(), api.boardSearches[len(api.boardSearches)-1], m.toasts)
	}
	if m = press(t, m, "esc"); selectedTitle(m) != back.Title || len(m.boardOrder()) != 13 {
		t.Errorf("back on the board: on %q, %d agents", selectedTitle(m), len(m.boardOrder()))
	}
}

// An agent opened from a searched board is among the matches: its place says
// so, and [ and ] step through them.
func TestBoardSearchThenTheAgentView(t *testing.T) {
	m, _ := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, typeText(t, press(t, m, "/"), "atlas"), "enter")
	m, cmd := pressCmd(t, m, "d")
	m = settle(t, m, cmd)
	if got := words(m); !strings.Contains(got, "agent 1 of 4 on the board that match") {
		t.Errorf("the agent view:\n%s", got)
	}
	m, cmd = pressCmd(t, m, "]")
	if m = settle(t, m, cmd); m.open.id != "a-000000000008" {
		t.Errorf("] opened %s, want bump protos", m.open.id)
	}
}

// The search sits at the bottom, as in vim and less, on the board and in
// Archived, in zen and full, narrow and wide: while typing, the status bar is
// the box, then right-aligned the match count and, in full only, how to end
// it, with the rule saying where you are and the location bar empty. Enter
// leaves /words and the count at the location bar's left, and the status bar
// shows, in full, the keys to edit and clear it (behind the zen key in zen).
// Esc clears it.
func TestSearchAtTheBottom(t *testing.T) {
	for _, w := range []int{80, 200} {
		for _, zen := range []bool{true, false} {
			for _, where := range []string{"board", "archived"} {
				name := fmt.Sprintf("%s at %d, zen %v", where, w, zen)
				m, api := zenModel(t, cardFixture(t), w, 24)
				api.archived = archivedAgents()
				if !zen {
					m = switchZen(t, m)
				}
				path, words, match := boardRule, "review", "2 of 12 match"
				if zen {
					path = "board"
				}
				if where == "archived" {
					var cmd tea.Cmd
					m, cmd = pressCmd(t, m, "a")
					m = settle(t, m, cmd)
					path, words, match = "board › archived", "token", "2 of 5 off the board match"
				}
				m = typeText(t, press(t, m, "/"), words)
				ends := " enter keep · esc clear"
				if zen {
					ends = ""
				}
				bar := ansi.Strip(m.statusBar())
				if got := statusWords(m); got != "/"+words+" "+match+ends || ansi.StringWidth(bar) != w || !strings.HasPrefix(bar, " /"+words+endCursor) {
					t.Errorf("%s, typing: the status bar %q", name, bar)
				}
				if got := locationWords(m); got != "" || ruleWords(m) != path {
					t.Errorf("%s, typing: the location bar %q, the rule %q, want %q alone", name, got, ruleWords(m), path)
				}

				m = press(t, m, "enter")
				kept := "/" + words + " · " + match
				if where == "archived" {
					// The count is the box's: archived (2 of 5).
					kept = "/" + words
				}
				if got := locationWords(m); !strings.HasPrefix(got, kept) || zen && got != kept || ruleWords(m) != path {
					t.Errorf("%s, kept: the location bar %q, the rule %q", name, got, ruleWords(m))
				}
				got := statusWords(m)
				switch {
				case zen && got != "ctrl+z show more":
					t.Errorf("%s, kept: the status bar %q, want the zen key alone", name, got)
				case !zen && !strings.Contains(got, "esc clear"):
					t.Errorf("%s, kept: the status bar %q, want esc clear", name, got)
				case !zen && w == 200 && !strings.Contains(got, "/ edit"):
					t.Errorf("%s, kept: the status bar %q, want / edit", name, got)
				}

				m, cmd := pressCmd(t, m, "esc")
				if m = settle(t, m, cmd); strings.Contains(locationWords(m), "/") {
					t.Errorf("%s, cleared: the location bar %q", name, locationWords(m))
				}
			}
		}
	}
}

// The / search hint is in the status bar, in full, beside the board's other
// keys, not in the location bar; zen shows none.
func TestSearchHintAtTheBottom(t *testing.T) {
	m, _ := zenModel(t, cardFixture(t), 200, 24)
	if strings.Contains(statusWords(m), "search") || strings.Contains(locationWords(m), "search") {
		t.Errorf("zen: the status bar %q, the location bar %q", statusWords(m), locationWords(m))
	}
	m = switchZen(t, m)
	if !strings.Contains(statusWords(m), "/ search N new agent") || strings.Contains(locationWords(m), "search") {
		t.Errorf("full: the status bar %q, the location bar %q", statusWords(m), locationWords(m))
	}
}

// The status message and the zen key's hint step aside while you type a
// search, and return as soon as Enter or Esc ends it.
func TestSearchHidesTheMessage(t *testing.T) {
	for _, end := range []string{"enter", "esc"} {
		m, _ := zenModel(t, cardFixture(t), 120, 24)
		m = send(t, m, disconnectedMsg{err: "EOF", at: testNow})
		lost := "⚠ disconnected from the daemon since " + clock(testNow) + " · retrying"
		if bar := ansi.Strip(m.statusBar()); !strings.HasSuffix(bar, "ctrl+z  show more   "+lost+" ") {
			t.Fatalf("disconnected: %q", bar)
		}
		m = press(t, m, "/", "r")
		if bar := ansi.Strip(m.statusBar()); strings.Contains(bar, "disconnected") || strings.Contains(bar, "ctrl+z") || !strings.HasPrefix(bar, " /r") {
			t.Errorf("typing: %q", bar)
		}
		if bar := ansi.Strip(press(t, m, end).statusBar()); !strings.HasSuffix(bar, "ctrl+z  show more   "+lost+" ") {
			t.Errorf("after %s: %q", end, bar)
		}
	}
}

func TestBoardSearchGolden(t *testing.T) {
	typing := func(w, h int) Model {
		m, _ := apiModel(t, cardFixture(t), w, h)
		return press(t, typeText(t, press(t, m, "/"), "review"), "left", "left")
	}
	golden(t, "board_search_typing_120x32", typing(120, 32))
	golden(t, "board_search_typing_80x24", typing(80, 24))
	m, _ := apiModel(t, cardFixture(t), 120, 32)
	golden(t, "board_search_kept_120x32", press(t, typeText(t, press(t, m, "/"), "atlas"), "enter", "l"))
	m, _ = apiModel(t, cardFixture(t), 200, 50)
	golden(t, "board_search_kept_200x50", press(t, typeText(t, press(t, m, "/"), "curio"), "enter"))
	m, _ = zenModel(t, cardFixture(t), 80, 24)
	golden(t, "zen_search_typing_80x24", typeText(t, press(t, m, "/"), "review"))
	m, _ = zenModel(t, cardFixture(t), 120, 32)
	golden(t, "zen_search_kept_120x32", press(t, typeText(t, press(t, m, "/"), "atlas"), "enter"))
	m, api := zenModel(t, cardFixture(t), 120, 32)
	api.archived = archivedAgents()
	m, cmd := pressCmd(t, m, "a")
	m = settle(t, m, cmd)
	golden(t, "zen_archived_search_typing_120x32", typeText(t, press(t, m, "/"), "token"))
	m, _ = archivedModel(t, 120, 32)
	golden(t, "archived_search_kept_120x32", press(t, typeText(t, press(t, m, "/"), "token"), "enter"))
}

// search reports the words it holds, typed or kept, and a box opened without
// words takes as many as the daemon reads.
func TestSearchBox(t *testing.T) {
	var s search
	s.start()
	for range maxSearchRunes + 5 {
		s.key(key("x"))
	}
	if n := len(s.words()); n != maxSearchRunes || !s.on() || !s.typing {
		t.Errorf("%d runes, on %v, typing %v", n, s.on(), s.typing)
	}
	if got := s.key(key("esc")); got != typedWords || s.on() || s.typing {
		t.Errorf("esc: %v, on %v, typing %v", got, s.on(), s.typing)
	}
	if got := s.key(key("esc")); got != typedNothing {
		t.Errorf("esc on nothing: %v", got)
	}
}
