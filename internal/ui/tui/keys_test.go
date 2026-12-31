package tui

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// words is m's frame as single-spaced words.
func words(m Model) string {
	return strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " ")
}

// keyWords is the words of the keys' own panel, one space apart.
func keyWords(m Model) string { return wordsIn(m.helpBox()) }

// yourKeys is the defaults with set's keys replacing theirs, as a daemon
// serves them from a config.yaml that sets them.
func yourKeys(set map[string][]string) *model.KeyMap {
	b := keys.With(keys.Defaults(registry()), set, nil)
	return &model.KeyMap{Bindings: b, Reserved: keys.ReservedKeys(), Config: model.ConfigFile{
		Path: "/Users/test/.attn/config.yaml", Exists: true, ReadAt: testNow, Yours: len(set),
	}}
}

// withKeys is m after the daemon served km.
func withKeys(t *testing.T, m Model, km *model.KeyMap) Model {
	t.Helper()
	return send(t, m, dataMsg{board: m.board, status: m.status, usage: &m.usage, keys: km, at: testNow})
}

// selectRow moves the keys selection down to binding name's row.
func selectRow(t *testing.T, m Model, name string) Model {
	t.Helper()
	for range len(m.selectable()) {
		if r := m.selectable()[m.help.row]; r.name == name {
			return m
		}
		m = press(t, m, "down")
	}
	t.Fatalf("no row of %s in the keys", name)
	return m
}

// ? shows the keys of the board, Archived and the agent view from the
// daemon's bindings, over any of them; Esc, q and ? close them, and nothing
// else acts beneath.
func TestHelp(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, m, "?")
	if !m.help.open {
		t.Fatal("? showed nothing")
	}
	got := keyWords(m)
	for _, want := range []string{"ON THE BOARD", "IN THE ARCHIVED VIEW", "IN THE AGENT VIEW", "ON THE AGENT, IN ALL FOUR VIEWS", "ANYWHERE",
		"h ← column left", "j ↓ move down", "g home first", "d details →", "a archived →", "/ search as you type", "u bring it back",
		"[ previous agent", "] next agent", "j ↓ scroll down", "ctrl+f ⇟ page down", "ctrl+b ⇞ page up", "N new agent", "⏎ open here, zoom, go to ↗",
		"o open in a tab ↗", "? these keys", "esc back ←, always", "ctrl+c quit, always",
		"j k move", "/ search", "r rebind", "⌫ back to default", "esc close", "/ a key, what it does, or where it acts",
		"Column left · on the board · default"} {
		if !strings.Contains(got, want) {
			t.Errorf("the keys lack %q:\n%s", want, got)
		}
	}
	// The registry's last row, and the keys view's own, scrolled to at
	// 120×32.
	if got := words(selectRow(t, m, model.ActionEdit)); !strings.Contains(got, "X drop (asks first)") || !strings.Contains(got, "e edit card") ||
		!strings.Contains(got, "IN THE KEYS VIEW") || !strings.Contains(got, "r rebind the one selected") || !strings.Contains(got, "⌫ back to default") {
		t.Errorf("the keys, scrolled to the end, lack the registry's last or their own:\n%s", got)
	}
	golden(t, "help_120x32", m)
	// No row offers park-until or a reply box.
	for _, sec := range m.keySections() {
		for _, r := range sec.rows {
			if strings.Contains(r.does, "park until") || strings.Contains(r.does, "reply") {
				t.Errorf("%s lists %s, %q", sec.title, r.name, r.does)
			}
		}
	}
	if m, cmd := pressCmd(t, m, "p"); cmd != nil || !m.help.open || len(api.acts) != 0 {
		t.Errorf("p under the keys: cmd %v, help %v", cmd != nil, m.help.open)
	}
	for _, k := range []string{"esc", "q", "?"} {
		if m := press(t, m, k); m.help.open {
			t.Errorf("%s left the keys open", k)
		}
	}
	m = press(t, send(t, press(t, m, "esc"), tea.WindowSizeMsg{Width: 80, Height: 24}), "d", "?")
	golden(t, "help_agent_80x24", m)
}

// c and P are bound to nothing: neither does anything on the board, in
// Archived or on any agent view tab, even on an attn-hosted agent waiting at
// its prompt and open nowhere; no hint offers either.
func TestRemovedKeysDoNothing(t *testing.T) {
	board, boardAPI := apiModel(t, atPromptFixture(t), 120, 32)
	view, viewAPI := openModel(t, atPromptFixture(t), 120, 32, 0, 1)
	archived, archivedAPI := archivedModel(t, 120, 32)
	type place struct {
		name string
		m    Model
		api  *fakeAPI
	}
	tabs := []string{"Overview", "Transcript", "Conversations", "Events", "Background"}
	places := make([]place, 0, 2+len(tabs))
	places = append(places, place{"the board", press(t, board, "j"), boardAPI}, place{"Archived", archived, archivedAPI})
	for i, tab := range tabs {
		places = append(places, place{"the agent's " + tab, press(t, view, strconv.Itoa(i+1)), viewAPI})
	}
	for _, p := range places {
		acts := len(p.api.acts)
		for _, k := range []string{"c", "P"} {
			next, cmd := pressCmd(t, p.m, k)
			if cmd != nil || next.overlaid() || len(next.toasts) != len(p.m.toasts) || next.View().Content != p.m.View().Content {
				t.Errorf("%s on %s: cmd %v, overlaid %v, toasts %q; want nothing", k, p.name, cmd != nil, next.overlaid(), toastTexts(next))
			}
		}
		if bar := ansi.Strip(p.m.statusBar()); strings.Contains(bar, "reply") || strings.Contains(bar, "park until") {
			t.Errorf("the status bar on %s offers them: %q", p.name, bar)
		}
		if len(p.api.acts) != acts {
			t.Errorf("%s: acted %+v", p.name, p.api.acts[acts:])
		}
	}
}

// Keys taller than the screen scroll with the selection under a fixed
// title, counting rows above and below; reopened, they start at the top; a
// window that grows shows them whole.
func TestHelpScrollsWithTheSelection(t *testing.T) {
	m := press(t, boardModel(t, cardFixture(t), 60, 20), "?")
	text := func() string { return ansi.Strip(m.View().Content) }
	if got := text(); !strings.Contains(got, "more lines") || strings.Contains(got, "ANYWHERE") {
		t.Fatalf("at the top:\n%s", got)
	}
	golden(t, "help_60x20", m)
	for range len(m.selectable()) + 3 {
		m = press(t, m, "j")
	}
	if got := text(); !strings.Contains(got, "remove it") || !strings.Contains(got, "▲") || strings.Contains(got, "▼") {
		t.Errorf("at the end:\n%s", got)
	}
	if r := m.selectable()[m.help.row]; r.name != keys.RemoveItem {
		t.Errorf("selected %s at the end, want remove_item", r.name)
	}
	if m = press(t, m, "esc", "?"); m.help.row != 0 || m.help.start != 0 {
		t.Errorf("reopened at row %d, from line %d", m.help.row, m.help.start)
	}
	if m = press(t, send(t, m, tea.WindowSizeMsg{Width: 120, Height: 56}), "j"); strings.Contains(text(), "more lines") {
		t.Errorf("keys that fit scroll:\n%s", text())
	}
}

// The keys keep one size for a screen's size: the box's height and the
// list's room stay as the selection moves over bindings whose notes wrap to
// one, two or three lines, while a key is recorded, refused or asked about,
// and while a search narrows the rows or keeps none.
func TestKeysKeepOneSize(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}, {60, 20}, {40, 10}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			m, _ := apiModel(t, cardFixture(t), size[0], size[1])
			base := press(t, m, "?")
			height, room := lipgloss.Height(base.helpBox()), base.helpRoom()
			if height > size[1] {
				t.Fatalf("the box is %d lines on a screen of %d", height, size[1])
			}
			same := func(what string, m Model) {
				t.Helper()
				if h, r := lipgloss.Height(m.helpBox()), m.helpRoom(); h != height || r != room {
					t.Errorf("%s: the box %d lines with room %d, want %d with %d", what, h, r, height, room)
				}
			}
			wraps := map[int]bool{}
			m = base
			for _, r := range m.selectable() {
				wraps[len(m.helpNote(m.helpInner()))] = true
				same(r.section+" "+r.name, m)
				m = press(t, m, "j")
			}
			if size[1] > 10 && len(wraps) < 2 {
				t.Errorf("every note wraps to as many lines: %v", wraps)
			}
			recording := press(t, selectRow(t, base, keys.Details), "r")
			same("recording", recording)
			same("a refusal", send(t, recording, tea.KeyPressMsg{Code: 'x', Mod: tea.ModAlt}))
			same("asking", press(t, selectRow(t, base, model.ActionPark), "r", "s"))
			same("typing", press(t, base, "/"))
			same("searched", keysSearched(t, base, "page"))
			same("kept", press(t, keysSearched(t, base, "page"), "enter"))
			same("no match", keysSearched(t, base, "zzz"))
		})
	}
}

// keysSearched is m's keys (?) with words typed into their search.
func keysSearched(t *testing.T, m Model, words string) Model {
	t.Helper()
	return typeText(t, press(t, m, "/"), words)
}

// shownBindings is the bindings of the rows the keys' search keeps, in
// order.
func shownBindings(m Model) []string {
	rows := m.selectable()
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.name
	}
	return out
}

// / searches the keys as you type: a row stays if each word, whatever its
// case, is in its keys (as shown or typed), what it does, its section's
// title, or its binding's name, label or synonyms; a section left without
// rows goes.
func TestKeysSearch(t *testing.T) {
	base := press(t, boardModel(t, cardFixture(t), 120, 32), "?")
	for _, tt := range []struct {
		name, words string
		want        []string
		shows, not  []string
	}{
		{name: "a key", words: "ctrl+k", want: []string{keys.Palette}, shows: []string{"ANYWHERE", ": ctrl+k the command palette"}, not: []string{"ON THE BOARD"}},
		{name: "a key as typed", words: "backspace", want: []string{keys.Reset}, shows: []string{"IN THE KEYS VIEW", "⌫ back to default"}},
		{name: "its words, in any case", words: "PAGE Down", want: []string{keys.PageDown, keys.PageDown},
			shows: []string{"IN THE ARCHIVED VIEW", "IN THE AGENT VIEW"}, not: []string{"page up", "move down"}},
		{name: "its section's title", words: "outside", want: []string{keys.ViewBoard, keys.ViewAgents, keys.ViewHosts, keys.ViewChief, keys.ViewMemory, keys.ViewSearch, keys.ViewLibrary},
			shows: []string{"OUTSIDE AN AGENT'S VIEW", "1 the board"}, not: []string{"ON THE BOARD", "column left"}},
		{name: "words and the section", words: "archived view details", want: []string{keys.Details}, shows: []string{"IN THE ARCHIVED VIEW"},
			not: []string{"ON THE BOARD", "IN HOSTS"}},
		{name: "an action's synonym", words: "snooze", want: []string{model.ActionPark, model.ActionWait}},
		{name: "a view's synonym", words: "shortcuts", want: []string{keys.Help}},
		{name: "its binding's name", words: "next_needs", want: []string{keys.NextNeedsYou}},
		{name: "reserved keys alone", words: "always", shows: []string{"esc back ←, always", "ctrl+c quit, always"}, not: []string{"these keys", "default"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := keysSearched(t, base, tt.words)
			if got := shownBindings(m); !slices.Equal(got, tt.want) {
				t.Errorf("%q keeps %q, want %q", tt.words, got, tt.want)
			}
			got := words(m)
			for _, want := range tt.shows {
				if !strings.Contains(got, want) {
					t.Errorf("%q: the keys lack %q:\n%s", tt.words, want, got)
				}
			}
			for _, gone := range tt.not {
				if strings.Contains(got, gone) {
					t.Errorf("%q: the keys still show %q:\n%s", tt.words, gone, got)
				}
			}
		})
	}
	golden(t, "help_searched_120x32", keysSearched(t, base, "page"))
	golden(t, "help_searched_80x24", press(t, keysSearched(t, press(t, boardModel(t, cardFixture(t), 80, 24), "?"), "transcript"), "enter"))
}

// A search that keeps no row says so where the rows were, and the note is
// blank; nothing selects, rebinds or resets until Esc clears it.
func TestKeysSearchKeepsNone(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 80, 24)
	m = keysSearched(t, press(t, m, "?"), "zzz")
	if got := words(m); !strings.Contains(got, "No key matches “zzz”.") || strings.Contains(got, "ON THE BOARD") {
		t.Errorf("no match:\n%s", got)
	}
	if note := m.helpNote(m.helpInner()); len(m.selectable()) != 0 || len(note) != 0 {
		t.Errorf("rows %v, note %q", m.selectable(), note)
	}
	golden(t, "help_no_match_80x24", m)
	m = press(t, m, "enter", "j", "k", "ctrl+f", "ctrl+b", "r", "backspace", "A")
	if m.help.stage != browsing || !m.help.open || len(api.changes) != 0 || m.help.row != 0 {
		t.Errorf("keys over no match: stage %d, open %v, changes %+v, row %d", m.help.stage, m.help.open, api.changes, m.help.row)
	}
	if m = press(t, m, "esc"); m.help.search.on() || !m.help.open || m.selectedRef() != (keyRef{"ON THE BOARD", keys.MoveLeft}) {
		t.Errorf("esc: search %q, open %v, selected %+v", m.help.search.words(), m.help.open, m.selectedRef())
	}
}

// The selection stays on its row while the search keeps it, else goes to
// the first match; while you type, ↑ and ↓ (ctrl+p and ctrl+n) move among
// the matches, and j, k, q and ? are words.
func TestKeysSearchSelection(t *testing.T) {
	base := press(t, boardModel(t, cardFixture(t), 120, 32), "?")
	archivedDetails := keyRef{"IN THE ARCHIVED VIEW", keys.Details}
	m := base
	for m.selectedRef() != archivedDetails {
		m = press(t, m, "j")
	}
	if m = keysSearched(t, m, "details"); m.selectedRef() != archivedDetails {
		t.Errorf("details: selected %+v, want it kept on %+v", m.selectedRef(), archivedDetails)
	}
	if m = typeText(t, m, " board"); m.selectedRef() != (keyRef{"ON THE BOARD", keys.Details}) || m.help.row != 0 {
		t.Errorf("details board: selected %+v (row %d), want the first match", m.selectedRef(), m.help.row)
	}
	m = keysSearched(t, base, "page")
	for _, step := range []struct {
		key  string
		want keyRef
	}{
		{"down", keyRef{"IN THE ARCHIVED VIEW", keys.PageUp}},
		{"ctrl+n", keyRef{"IN THE AGENT VIEW", keys.PageDown}},
		{"ctrl+p", keyRef{"IN THE ARCHIVED VIEW", keys.PageUp}},
		{"up", keyRef{"IN THE ARCHIVED VIEW", keys.PageDown}},
		{"up", keyRef{"IN THE ARCHIVED VIEW", keys.PageDown}},
	} {
		if m = press(t, m, step.key); m.selectedRef() != step.want || !m.help.search.typing {
			t.Errorf("%s while typing: selected %+v, typing %v; want %+v", step.key, m.selectedRef(), m.help.search.typing, step.want)
		}
	}
	if m = press(t, m, "j", "k", "q", "?"); !m.help.open || m.help.search.words() != "pagejkq?" {
		t.Errorf("j k q ? while typing: open %v, words %q", m.help.open, m.help.search.words())
	}
}

// Esc while you type clears the search, keeping the selected row; Enter
// keeps it, and Esc then clears it, then closes the keys. The hints say
// what each key does meanwhile.
func TestKeysSearchEsc(t *testing.T) {
	base := press(t, boardModel(t, cardFixture(t), 120, 32), "?")
	if got := words(base); !strings.Contains(got, "r rebind j k move / search") || !strings.Contains(got, "esc close") {
		t.Errorf("the hints before a search:\n%s", got)
	}
	m := press(t, keysSearched(t, base, "page"), "down")
	if got := words(m); !strings.Contains(got, "enter keep ↑↓ move esc clear") || !strings.Contains(got, "/ page") {
		t.Errorf("the hints while typing:\n%s", got)
	}
	if m = press(t, m, "esc"); m.help.search.typing || m.help.search.on() || !m.help.open ||
		m.selectedRef() != (keyRef{"IN THE ARCHIVED VIEW", keys.PageUp}) || len(m.selectable()) != len(base.selectable()) {
		t.Errorf("esc while typing: typing %v, search %q, open %v, selected %+v", m.help.search.typing, m.help.search.words(), m.help.open, m.selectedRef())
	}
	m = press(t, keysSearched(t, base, "page"), "enter")
	if !m.help.open || m.help.search.typing || m.help.search.words() != "page" || len(m.selectable()) != 5 {
		t.Fatalf("enter: open %v, typing %v, search %q, rows %d", m.help.open, m.help.search.typing, m.help.search.words(), len(m.selectable()))
	}
	if got := words(m); !strings.Contains(got, "/ search") || !strings.Contains(got, "esc clear") || strings.Contains(got, "esc close") {
		t.Errorf("the hints with a search kept:\n%s", got)
	}
	if m = press(t, m, "j", "esc"); !m.help.open || m.help.search.on() || m.selectedRef() != (keyRef{"IN THE ARCHIVED VIEW", keys.PageUp}) {
		t.Errorf("esc with a search kept: open %v, search %q, selected %+v", m.help.open, m.help.search.words(), m.selectedRef())
	}
	if m = press(t, m, "esc"); m.help.open {
		t.Error("esc without a search left the keys open")
	}
	if m = press(t, keysSearched(t, base, "page"), "enter", "/"); !m.help.search.typing || m.help.search.words() != "page" {
		t.Errorf("/ on a kept search: typing %v, words %q", m.help.search.typing, m.help.search.words())
	}
}

// A row found by search rebinds and resets as from the whole list, the
// search and the selection kept.
func TestKeysSearchRebind(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = press(t, keysSearched(t, press(t, m, "?"), "page"), "enter", "j", "r")
	if !strings.Contains(words(m), "Press the new key for Page up.") {
		t.Fatalf("r on a found row:\n%s", words(m))
	}
	m, cmd := pressCmd(t, m, "K")
	m = run(t, m, cmd)
	if len(api.changes) != 1 || len(api.changes[0].Set[keys.PageUp]) == 0 || api.changes[0].Set[keys.PageUp][0] != "K" {
		t.Fatalf("changes %+v", api.changes)
	}
	found := keyRef{"IN THE ARCHIVED VIEW", keys.PageUp}
	if m.help.search.words() != "page" || m.selectedRef() != found || len(m.toasts) != 1 || !strings.HasPrefix(m.toasts[0].text, "Page up is K") {
		t.Errorf("after the save: search %q, selected %+v, toasts %+v", m.help.search.words(), m.selectedRef(), m.toasts)
	}
	m = run(t, m, cmdOf(t, m, "backspace"))
	if len(api.changes) != 2 || strings.Join(api.changes[1].Reset, " ") != keys.PageUp || m.selectedRef() != found {
		t.Errorf("⌫ on a found row: changes %+v, selected %+v", api.changes, m.selectedRef())
	}
}

// A paste goes into the search while you type it, and nowhere otherwise.
func TestKeysSearchPaste(t *testing.T) {
	base := press(t, boardModel(t, cardFixture(t), 120, 32), "?")
	if m := send(t, press(t, base, "/"), tea.PasteMsg{Content: "snooze"}); !slices.Equal(shownBindings(m), []string{model.ActionPark, model.ActionWait}) {
		t.Errorf("a paste while typing keeps %q", shownBindings(m))
	}
	if m := send(t, base, tea.PasteMsg{Content: "snooze"}); m.help.search.words() != "" || len(m.selectable()) != len(base.selectable()) {
		t.Errorf("a paste while browsing searched %q", m.help.search.words())
	}
}

// The wheel moves the selection among the rows a search keeps, stopping at
// either end.
func TestKeysWheelOverASearch(t *testing.T) {
	m, _ := tabsModel(t, 120, 32, "?")
	m = press(t, keysSearched(t, withMouse(m, model.MouseOn), "page"), "enter")
	for _, want := range []keyRef{{"IN THE ARCHIVED VIEW", keys.PageUp}, {"IN THE AGENT VIEW", keys.PageDown}, {"IN THE AGENT VIEW", keys.PageUp},
		{"IN THE CHIEF'S VIEW", keys.OpenTask}, {"IN THE CHIEF'S VIEW", keys.OpenTask}} {
		if m = wheel(t, m, 60, 10, tea.MouseWheelDown); m.selectedRef() != want {
			t.Errorf("the wheel down: selected %+v, want %+v", m.selectedRef(), want)
		}
	}
	if m = wheel(t, m, 60, 10, tea.MouseWheelUp); m.selectedRef() != (keyRef{"IN THE AGENT VIEW", keys.PageUp}) {
		t.Errorf("the wheel up: selected %+v", m.selectedRef())
	}
}

// The status bar, location bar and keys show your keys, and the board takes
// them instead of the defaults they replace.
func TestYourKeys(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 200, 50)
	m = withKeys(t, m, yourKeys(map[string][]string{
		keys.Archived: {"A"}, keys.MoveDown: {"x", "down"}, model.ActionDone: {"ctrl+d"}, keys.GoToTab: {"z"}, keys.OpenTab: {"O"}, keys.Quit: {"Q"},
	}))
	got := words(m)
	for _, want := range []string{"A archived →", "? keys", "z go to its", "x/k ↓/↑", "Q quit"} {
		if !strings.Contains(got, want) {
			t.Errorf("the board lacks %q:\n%s", want, got)
		}
	}
	for _, gone := range []string{"a archived", "j/k", "q quit", "⏎ go to"} {
		if strings.Contains(got, gone) {
			t.Errorf("the board still shows %q", gone)
		}
	}
	golden(t, "your_keys_200x50", m)

	if next := press(t, m, "a"); next.archived.open {
		t.Error("a still opens Archived")
	}
	if next := press(t, m, "A"); !next.archived.open {
		t.Error("A doesn't open Archived")
	}
	if next := press(t, m, "x"); selectedTitle(next) != "fix token refresh race" {
		t.Errorf("x moved to %q", selectedTitle(next))
	}
	if next := press(t, m, "j"); selectedTitle(next) != selectedTitle(m) {
		t.Error("j still moves")
	}
	if _, cmd := pressCmd(t, m, "q"); cmd != nil {
		t.Error("q still quits")
	}
	if _, cmd := pressCmd(t, m, "Q"); cmd == nil {
		t.Error("Q doesn't quit")
	}
	if _, cmd := pressCmd(t, m, "O"); cmd == nil || m.keys.in(model.KeyViewBoard, "o") != "" {
		t.Error("O doesn't open the agent in a tab, or o still does")
	}
	m = run(t, m, cmdOf(t, m, "ctrl+d"))
	if len(api.acts) != 1 || api.acts[0].action != model.ActionDone {
		t.Errorf("ctrl+d took %+v", api.acts)
	}

	// The keys view lists yours, marked.
	m = press(t, m, "?")
	if got := words(m); !strings.Contains(got, "A archived →  yours") && !strings.Contains(got, "A archived → yours") {
		t.Errorf("the keys don't mark yours:\n%s", got)
	}
	m = selectRow(t, m, keys.Archived)
	if got := words(m); !strings.Contains(got, "Archived · on the board · yours; a by default") {
		t.Errorf("the note on Archived:\n%s", got)
	}
}

// Move hints show arrows beside letters as your keys have them: your
// letter, then the arrows still bound; letters alone with no arrow; arrows
// alone with no letter. The agent view's scroll markers name them the same.
func TestMoveHints(t *testing.T) {
	tests := []struct {
		name      string
		set       map[string][]string
		lr, ud    []string
		down, top string
	}{
		{name: "the defaults", lr: []string{"h/l", "←/→"}, ud: []string{"j/k", "↓/↑"},
			down: "j or ↓ scrolls down", top: "k or ↑ scrolls up"},
		{name: "a letter of yours", set: map[string][]string{keys.MoveDown: {"x", "down"}}, lr: []string{"h/l", "←/→"}, ud: []string{"x/k", "↓/↑"},
			down: "x or ↓ scrolls down", top: "k or ↑ scrolls up"},
		{name: "an arrow first", set: map[string][]string{keys.MoveDown: {"down", "j"}}, lr: []string{"h/l", "←/→"}, ud: []string{"j/k", "↓/↑"},
			down: "j or ↓ scrolls down", top: "k or ↑ scrolls up"},
		{name: "one arrow left", set: map[string][]string{keys.MoveDown: {"x"}}, lr: []string{"h/l", "←/→"}, ud: []string{"x/k", "↑"},
			down: "x scrolls down", top: "k or ↑ scrolls up"},
		{name: "no arrows", set: map[string][]string{keys.MoveLeft: {"s"}, keys.MoveRight: {"f"}, keys.MoveDown: {"x"}, keys.MoveUp: {"y"}},
			lr: []string{"s/f", ""}, ud: []string{"x/y", ""}, down: "x scrolls down", top: "y scrolls up"},
		{name: "arrows alone", set: map[string][]string{keys.MoveDown: {"down"}, keys.MoveUp: {"up"}}, lr: []string{"h/l", "←/→"}, ud: []string{"↓/↑", ""},
			down: "↓ scrolls down", top: "↑ scrolls up"},
		{name: "no keys", set: map[string][]string{keys.MoveLeft: {}, keys.MoveRight: {}, keys.MoveDown: {}, keys.MoveUp: {"k", "up"}},
			ud: []string{"k", "↑"}, top: "k or ↑ scrolls up"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			km := servedKeymap(*yourKeys(tt.set), registry())
			if got := km.moves(keys.MoveLeft, keys.MoveRight); !slices.Equal(got, tt.lr) {
				t.Errorf("left and right %q, want %q", got, tt.lr)
			}
			if got := km.moves(keys.MoveDown, keys.MoveUp); !slices.Equal(got, tt.ud) {
				t.Errorf("down and up %q, want %q", got, tt.ud)
			}
			lines := (Model{keys: km}).scrolled(make([]string, 10), 4, 3)
			top, down := ansi.Strip(lines[0]), ansi.Strip(lines[3])
			if top != "▲ 4 more lines"+said(tt.top) || down != "▼ 4 more lines"+said(tt.down) {
				t.Errorf("the scroll markers %q and %q, want them to say %q and %q", top, down, tt.top, tt.down)
			}
		})
	}
}

// said is what follows a scroll marker's count: its keys, if any.
func said(says string) string {
	if says == "" {
		return ""
	}
	return " · " + says
}

// ctrl+c quits from anywhere, including a form, the editor, the search box,
// the pick-up panel and the keys; your keys can't take it away. Recording a
// new key refuses it instead (TestRebindRefusesTheReservedKeys).
func TestCtrlCQuitsFromAnywhere(t *testing.T) {
	base := boardModel(t, cardFixture(t), 120, 32)
	for name, m := range map[string]Model{
		"the board":           base,
		"a form":              press(t, base, "X"),
		"the editor":          press(t, base, "e"),
		"the keys":            press(t, base, "?"),
		"the keys' search":    press(t, base, "?", "/", "x"),
		"asking about a swap": press(t, base, "?", "r", "a"),
		"the archived search": press(t, base, "a", "/"),
		"the board's search":  press(t, base, "/", "x"),
		"a form's text":       press(t, base, "w", "6", "x"),
		"your keys":           withKeys(t, base, yourKeys(map[string][]string{keys.Quit: {}})),
	} {
		if next, cmd := m.Update(key("ctrl+c")); !beginsToQuit(next, cmd) {
			t.Errorf("%s: ctrl+c doesn't quit", name)
		}
	}
}

// A key free wherever the binding acts is saved at once as its first key,
// and the board takes it from the daemon's answer; the pressed key is
// recorded, never acted on.
func TestRebindToAFreeKey(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = selectRow(t, press(t, m, "?"), keys.Archived)
	m = press(t, m, "r")
	if m.help.stage != recording || !strings.Contains(words(m), "Press the new key for Archived.") || !strings.Contains(words(m), "esc give up") {
		t.Fatalf("r: stage %d\n%s", m.help.stage, words(m))
	}
	m, cmd := pressCmd(t, m, "A")
	if m.help.stage != saving || cmd == nil || m.archived.open {
		t.Fatalf("A: stage %d, cmd %v, archived %v", m.help.stage, cmd != nil, m.archived.open)
	}
	m = run(t, m, cmd)
	if len(api.changes) != 1 || len(api.changes[0].Set) != 1 || strings.Join(api.changes[0].Set[keys.Archived], " ") != "A" {
		t.Fatalf("changes %+v", api.changes)
	}
	if m.keys.cap(keys.Archived) != "A" || m.help.stage != browsing || !m.help.open {
		t.Errorf("after the save: archived %q, stage %d, open %v", m.keys.cap(keys.Archived), m.help.stage, m.help.open)
	}
	if len(m.toasts) != 1 || m.toasts[0].text != "Archived is A now, saved in config.yaml" {
		t.Errorf("toasts %+v", m.toasts)
	}
	if got := words(press(t, m, "esc")); !strings.Contains(got, "A archived →") {
		t.Errorf("the location bar after:\n%s", got)
	}

	// A key the binding already has after its first moves to first place.
	m, api = apiModel(t, cardFixture(t), 120, 32)
	m = selectRow(t, press(t, m, "?"), keys.MoveDown)
	m = run(t, press(t, m, "r"), cmdOf(t, press(t, m, "r"), "down"))
	if got := api.changes[0].Set[keys.MoveDown]; strings.Join(got, " ") != "down" {
		t.Errorf("move down rebound to down: %q", got)
	}
}

// A key another binding has where this one acts is asked about at once,
// naming the holder and where: y swaps and saves both; n or esc keeps them.
func TestRebindToATakenKeySwaps(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = selectRow(t, press(t, m, "?"), model.ActionPark)
	m = press(t, m, "r", "s")
	if m.help.stage != asking || !strings.Contains(words(m), "s is already Shell beside the board on the board, in Agents, in Archived and in an agent's view: swap them?") || !strings.Contains(words(m), "y swap esc keep them") {
		t.Fatalf("stage %d:\n%s", m.help.stage, words(m))
	}
	golden(t, "help_swap_120x32", m)
	for _, k := range []string{"n", "esc"} {
		if next := press(t, m, k); next.help.stage != browsing || len(api.changes) != 0 || next.help.note != "" {
			t.Errorf("%s: stage %d, changes %+v", k, next.help.stage, api.changes)
		}
	}
	m, cmd := pressCmd(t, m, "y")
	m = run(t, m, cmd)
	if len(api.changes) != 1 {
		t.Fatalf("changes %+v", api.changes)
	}
	set := api.changes[0].Set
	if strings.Join(set[model.ActionPark], " ") != "s" || strings.Join(set[keys.Shell], " ") != "p" || len(set) != 2 {
		t.Errorf("swap set %v", set)
	}
	if len(m.toasts) != 1 || m.toasts[0].text != "Park is s now, and Shell beside the board p, saved in config.yaml" {
		t.Errorf("toasts %+v", m.toasts)
	}
}

// An impossible key is refused at once with why, and recording continues;
// esc gives up and is never recorded.
func TestRebindRefusals(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 80, 24)
	m = selectRow(t, press(t, m, "?"), keys.Details)
	m = press(t, m, "r")
	tests := []struct {
		name string
		key  tea.KeyPressMsg
		want string
	}{
		{"alt", tea.KeyPressMsg{Code: 'x', Mod: tea.ModAlt}, `"alt+x" isn't a key attn takes: macOS terminals type a character for Option+x (≈)`},
		{"ctrl+shift", tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl | tea.ModShift}, `"ctrl+shift+x" isn't a key attn takes`},
		{"shift+arrow", tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift}, `"shift+up" isn't a key attn takes: shift goes with tab alone`},
		{"its own", key("d"), "d is already Details's key"},
	}
	for _, tt := range tests {
		next := send(t, m, tt.key)
		if next.help.stage != recording || !strings.HasPrefix(next.help.note, tt.want) || len(api.changes) != 0 {
			t.Errorf("%s: stage %d, changes %d, note %q", tt.name, next.help.stage, len(api.changes), next.help.note)
		}
	}
	golden(t, "help_refused_80x24", send(t, m, tests[0].key))
	if m = press(t, m, "esc"); m.help.stage != browsing || !m.help.open || len(api.changes) != 0 {
		t.Errorf("esc while recording: stage %d, open %v, changes %d", m.help.stage, m.help.open, len(api.changes))
	}
}

// While recording, ctrl+c is a candidate key, never quit: reserved, it is
// refused with why and recording continues; esc gives up, and ctrl+c quits
// again.
func TestRebindRefusesTheReservedKeys(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 80, 24)
	m = press(t, selectRow(t, press(t, m, "?"), keys.Archived), "r")
	if got := ansi.Strip(strings.Join(m.helpNote(200), " ")); got != "Press the new key for Archived. esc and ctrl+c are reserved." {
		t.Errorf("the prompt: %q", got)
	}
	m, cmd := pressCmd(t, m, "ctrl+c")
	if cmd != nil || !m.help.open || m.help.stage != recording || len(api.changes) != 0 {
		t.Fatalf("ctrl+c while recording: cmd %v, open %v, stage %d, changes %d", cmd != nil, m.help.open, m.help.stage, len(api.changes))
	}
	if want := "ctrl+c always quits, so nothing else takes it"; m.help.note != want {
		t.Errorf("note %q, want %q", m.help.note, want)
	}
	golden(t, "help_reserved_80x24", m)
	m = press(t, m, "esc")
	if m.help.stage != browsing || !m.help.open {
		t.Fatalf("esc while recording: stage %d, open %v", m.help.stage, m.help.open)
	}
	if next, cmd := m.Update(key("ctrl+c")); !beginsToQuit(next, cmd) {
		t.Error("ctrl+c doesn't quit once the keys stop waiting")
	}
}

// While recording, a key that means something elsewhere is the new key,
// never its action: ? doesn't close the keys and a doesn't open Archived
// (each is asked about as another binding's); q doesn't quit, and is
// refused for belonging to two others.
func TestRecordingDoesntTakeTheKey(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = selectRow(t, press(t, m, "?"), keys.Details)
	for _, tt := range []struct {
		key  string
		want stage
		note string
	}{
		{"?", asking, "? is already Keys on the board, in Agents, in Archived, in the chief's view and in Hosts: swap them?"},
		{"a", asking, "a is already Archived on the board: swap them?"},
		{"q", recording, "q is already Back in Agents, in Archived, in the chief's view and in Hosts and Quit on the board: pick another key"},
	} {
		next, cmd := pressCmd(t, press(t, m, "r"), tt.key)
		if cmd != nil || !next.help.open || next.archived.open || len(api.acts) != 0 || len(api.changes) != 0 {
			t.Errorf("%s while recording: cmd %v, keys open %v", tt.key, cmd != nil, next.help.open)
		}
		if next.help.stage != tt.want || next.help.note != tt.note {
			t.Errorf("%s while recording: stage %d, note %q; want %d, %q", tt.key, next.help.stage, next.help.note, tt.want, tt.note)
		}
	}
}

// ⌫ restores your binding's defaults; a binding at its defaults has
// nothing to restore.
func TestResetToDefault(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = withKeys(t, m, yourKeys(map[string][]string{keys.Archived: {"A"}}))
	m = selectRow(t, press(t, m, "?"), keys.Archived)
	m = run(t, m, cmdOf(t, m, "backspace"))
	if len(api.changes) != 1 || strings.Join(api.changes[0].Reset, " ") != keys.Archived {
		t.Fatalf("changes %+v", api.changes)
	}
	if m.keys.cap(keys.Archived) != "a" || len(m.toasts) != 1 || m.toasts[0].text != "Archived is a again, back to default; config.yaml no longer sets it" {
		t.Errorf("after: %q, toasts %+v", m.keys.cap(keys.Archived), m.toasts)
	}
	if next := press(t, m, "backspace"); len(api.changes) != 1 || next.help.note != "Archived has default keys already" {
		t.Errorf("again: changes %d, note %q", len(api.changes), next.help.note)
	}
}

// ⌫ on one side of a swap, whose default the other now holds, asks to reset
// both: y resets both in one change; n or esc keeps them.
func TestResetASwap(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = withKeys(t, m, yourKeys(map[string][]string{model.ActionPark: {"s"}, keys.Shell: {"p"}}))
	m = press(t, selectRow(t, press(t, m, "?"), model.ActionPark), "backspace")
	if m.help.stage != asking || len(api.changes) != 0 || !strings.Contains(words(m), "p is Shell beside the board now: put both back to default?") || !strings.Contains(words(m), "y put both back esc keep them") {
		t.Fatalf("stage %d, changes %d:\n%s", m.help.stage, len(api.changes), words(m))
	}
	golden(t, "help_reset_swap_120x32", m)
	for _, k := range []string{"n", "esc"} {
		if next := press(t, m, k); next.help.stage != browsing || len(api.changes) != 0 || next.help.note != "" || !next.help.open {
			t.Errorf("%s: stage %d, changes %+v, note %q", k, next.help.stage, api.changes, next.help.note)
		}
	}
	m, cmd := pressCmd(t, m, "y")
	m = run(t, m, cmd)
	if len(api.changes) != 1 || strings.Join(api.changes[0].Reset, " ") != model.ActionPark+" "+keys.Shell || len(api.changes[0].Set) != 0 {
		t.Fatalf("changes %+v", api.changes)
	}
	if m.keys.cap(model.ActionPark) != "p" || m.keys.cap(keys.Shell) != "s" || m.help.stage != browsing {
		t.Errorf("after: park %q, shell %q, stage %d", m.keys.cap(model.ActionPark), m.keys.cap(keys.Shell), m.help.stage)
	}
	if len(m.toasts) != 1 || m.toasts[0].text != "Park is p again, and Shell beside the board s, back to default; config.yaml no longer sets them" {
		t.Errorf("toasts %+v", m.toasts)
	}
}

// ⌫ is refused with why when the default now belongs to another binding
// and resetting that one too would bind a key twice.
func TestResetRefused(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = withKeys(t, m, yourKeys(map[string][]string{model.ActionPark: {"d"}, keys.Details: {"a"}, keys.Archived: {"p"}}))
	m = press(t, selectRow(t, press(t, m, "?"), model.ActionPark), "backspace")
	if m.help.stage != browsing || len(api.changes) != 0 || m.help.note != "default would leave p bound to both Archived and Park on the board: rebind the other first" {
		t.Errorf("stage %d, changes %d, note %q", m.help.stage, len(api.changes), m.help.note)
	}
}

// A change the daemon refuses says why, in the keys view while open and in
// a toast once closed; the keys stay unchanged.
func TestRebindTheDaemonRefuses(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.keysErr = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Detail: "config.yaml has a problem to fix first: line 2: there is no \"archive\" to give keys to"}}
	m = selectRow(t, press(t, m, "?"), keys.Archived)
	m, cmd := pressCmd(t, press(t, m, "r"), "A")
	closed := press(t, m, "esc")
	m = run(t, m, cmd)
	if m.keys.cap(keys.Archived) != "a" || !strings.Contains(m.help.note, "rebind Archived: config.yaml has a problem to fix first") || len(m.toasts) != 0 {
		t.Errorf("open: %q, note %q, toasts %+v", m.keys.cap(keys.Archived), m.help.note, m.toasts)
	}
	closed = run(t, closed, cmd)
	if len(closed.toasts) != 1 || !strings.HasPrefix(closed.toasts[0].text, "rebind Archived: config.yaml has a problem") {
		t.Errorf("closed: toasts %+v", closed.toasts)
	}
}

// A freshly read config.yaml with problems toasts the first, once; the keys
// in use stay.
func TestBadConfigToast(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	bad := yourKeys(nil)
	bad.Config.Problems = []model.ConfigProblem{
		{Line: 3, Column: 9, Message: "x is both Park and Drop on the board"},
		{Line: 5, Column: 3, Message: `there is no "archive" to give keys to`},
	}
	m = withKeys(t, m, bad)
	if len(m.toasts) != 1 || m.toasts[0].text != "config.yaml, line 3, column 9: x is both Park and Drop on the board (and 1 more: attn keys check). Your keys and settings stay as they were" {
		t.Fatalf("toasts %+v", m.toasts)
	}
	if m = withKeys(t, m, bad); len(m.toasts) != 1 {
		t.Errorf("the same read toasted again: %+v", m.toasts)
	}
	again := *bad
	again.Config.ReadAt = testNow.Add(time.Minute)
	if m = withKeys(t, m, &again); len(m.toasts) != 2 {
		t.Errorf("a new save of a bad file: toasts %+v", m.toasts)
	}
}

// A daemon that serves no keys leaves the board on its defaults, from the
// registry's keys, and they are asked for again next time.
func TestKeysFromADaemonWithoutThem(t *testing.T) {
	api := &fakeAPI{f: loadFixture(t, "mixed"), noKeys: true}
	m := newModel(t.Context(), api, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
	m = send(t, m, m.fetchCmd()())
	if m.keys.served || m.keys.cap(model.ActionPark) != "p" || m.keys.cap(keys.Archived) != "a" {
		t.Fatalf("served %v, park %q", m.keys.served, m.keys.cap(model.ActionPark))
	}
	if m = press(t, m, "a"); !m.archived.open {
		t.Error("a doesn't open Archived")
	}
	api.noKeys = false
	api.keys = yourKeys(map[string][]string{keys.Archived: {"A"}})
	if m = send(t, m, m.fetchCmd()()); !m.keys.served || m.keys.cap(keys.Archived) != "A" {
		t.Error("the keys weren't asked for again")
	}
}

// Text naming a key in passing names yours, and omits it when you gave the
// binding none.
func TestTextNamesYourKeys(t *testing.T) {
	m := withKeys(t, boardModel(t, cardFixture(t), 120, 32), yourKeys(map[string][]string{
		model.ActionDone: {"F"}, model.ActionDrop: {}, model.ActionEdit: {"E"},
	}))
	if got := m.nothingArchived(); got != "nothing archived: F marks an agent done" {
		t.Errorf("empty Archived: %q", got)
	}
	a, _ := m.selected()
	long := model.Facts{Words: &model.Fact{Text: strings.Repeat("done\n", 60)}, Prompt: &model.Fact{Text: "go"}}
	m.open.facts = &long
	if got := overviewText(withKeys(t, m, yourKeys(map[string][]string{keys.TranscriptTab: {"T"}})), a, 120, 30); !strings.Contains(got, "more lines in T Transcript") {
		t.Errorf("a long answer: %q", got)
	}
	none := withKeys(t, m, yourKeys(map[string][]string{model.ActionDone: {}, model.ActionDrop: {}}))
	if got := none.nothingArchived(); got != "nothing archived" {
		t.Errorf("without done's and drop's keys: %q", got)
	}
}

// A daemon that serves no keys can't save them either: the keys view says
// so and records nothing.
func TestRebindWithADaemonWithoutKeys(t *testing.T) {
	api := &fakeAPI{f: cardFixture(t), noKeys: true}
	m := newModel(t.Context(), api, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
	m = send(t, m, m.fetchCmd()())
	m = press(t, m, "?", "r")
	if m.help.stage != browsing || !strings.HasPrefix(m.help.note, "this daemon can't save keys") {
		t.Errorf("stage %d, note %q", m.help.stage, m.help.note)
	}
	if m = press(t, m, "A"); len(api.changes) != 0 || m.help.stage != browsing {
		t.Errorf("changes %+v", api.changes)
	}
}
