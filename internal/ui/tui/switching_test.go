package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// viewsModel is the board in full at w×h with the daemon serving the chief's
// desk, its memory and notes, and the agents off the board.
func viewsModel(t *testing.T, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api := memoryServed(t, w, h)
	api.archived = archivedAgents()
	return m, api
}

// chiefWithProposals is viewsModel in the chief's view, its proposals read.
func chiefWithProposals(t *testing.T, w, h int) Model {
	t.Helper()
	m, api := viewsModel(t, w, h)
	withProposals(api, proposalsFor(m.board.Columns[0].Rows[1]))
	return chiefRead(t, m)
}

// switchBy presses k and answers every read it starts.
func switchBy(t *testing.T, m Model, pressed ...string) Model {
	t.Helper()
	for _, k := range pressed {
		var cmd tea.Cmd
		if m, cmd = pressCmd(t, m, k); cmd != nil {
			m = settle(t, m, cmd)
		}
	}
	return m
}

// shownView names the view m shows: a top-level view's name, archived or agent.
func shownView(m Model) string {
	switch {
	case m.open.id != "":
		return "agent"
	case m.archived.open:
		return viewArchived
	}
	return m.topView()
}

// showing is viewsModel showing view, reached by its keys from the board.
func showing(t *testing.T, view string, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api := viewsModel(t, w, h)
	switch view {
	case viewArchived:
		m = switchBy(t, m, "a")
	case viewHosts:
		m = switchBy(t, m, "3")
	case viewChief:
		m = switchBy(t, m, "4")
	case memoryRow:
		m = switchBy(t, m, "5")
	case viewAgents:
		m = switchBy(t, m, "2")
	case viewSearch:
		m = switchBy(t, m, "6")
	case viewLibrary:
		m = switchBy(t, m, "7")
	}
	if shownView(m) != view {
		t.Fatalf("at %s: %s shows", view, shownView(m))
	}
	return m, api
}

// 1, 3, 4, 5, 6 and 7 switch to the board, Hosts, the chief's view, its memory,
// Search and the library from each of them and from Archived; the rule names the views,
// and the keys act in the view switched to.
func TestViewKeysSwitch(t *testing.T) {
	keyViews := map[string]model.KeyView{viewBoard: model.KeyViewBoard, viewChief: model.KeyViewChief, memoryRow: model.KeyViewMemory, viewHosts: model.KeyViewHosts, viewSearch: model.KeyViewSearch, viewLibrary: model.KeyViewLibrary}
	for _, from := range []string{viewBoard, viewArchived, viewHosts, viewChief, memoryRow, viewSearch, viewLibrary} {
		for _, to := range []struct{ key, view string }{{"1", viewBoard}, {"3", viewHosts}, {"4", viewChief}, {"5", memoryRow}, {"6", viewSearch}, {"7", viewLibrary}} {
			t.Run(fmt.Sprintf("%s from %s", to.view, from), func(t *testing.T) {
				m, _ := showing(t, from, 120, 32)
				m = switchBy(t, m, to.key)
				if shownView(m) != to.view || m.keyView() != keyViews[to.view] {
					t.Fatalf("%s from %s: %s shows, keys of %s", to.key, from, shownView(m), m.keyView())
				}
				if words := ruleWords(m); words != boardRule {
					t.Errorf("the rule %q, want %q", words, boardRule)
				}
				if to.view == memoryRow && !strings.Contains(ansi.Strip(m.View().Content), "prefers squash merges, never rebases") {
					t.Errorf("memory's notes not read:\n%s", ansi.Strip(m.View().Content))
				}
			})
		}
	}
}

// In an agent's view the numbers pick its tabs, whether it was opened from
// the board or the chief's view; the views stay as they were behind it.
func TestViewKeysPickAnAgentsTabs(t *testing.T) {
	open, _ := openModel(t, cardFixture(t), 120, 32, 0, 1)
	for _, k := range []struct {
		key string
		tab agentTab
	}{{"3", tabConversations}, {"4", tabEvents}, {"5", tabBackground}, {"1", tabOverview}} {
		if open = switchBy(t, open, k.key); shownView(open) != "agent" || open.open.tab != k.tab || open.chiefOpen {
			t.Errorf("%s in an agent's view: %s on %v, chief's frame %v", k.key, shownView(open), open.open.tab, open.chiefOpen)
		}
	}

	m := switchBy(t, chiefWithProposals(t, 120, 32), "enter", "4", "1")
	if shownView(m) != "agent" || m.open.tab != tabOverview || !m.chiefOpen || m.mem.open {
		t.Fatalf("an agent opened from the chief's view: %s on %v", shownView(m), m.open.tab)
	}
	if words := ruleWords(m); !strings.HasPrefix(words, "chief › agent ") {
		t.Errorf("the rule %q, want chief › agent and its title", words)
	}
	if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, "esc  chief ←") {
		t.Errorf("the status bar %q, want Esc back to the chief", bar)
	}
	if m = press(t, m, "esc"); shownView(m) != viewChief {
		t.Errorf("Esc from an agent opened from the chief's view: %s", shownView(m))
	}
}

// While you type, in a search, the palette or the card's editor, the
// numbers are text, and no view switches.
func TestViewKeysTypeWhileYouType(t *testing.T) {
	board, _ := showing(t, viewBoard, 120, 32)
	if m := typeText(t, press(t, board, "/"), "3"); shownView(m) != viewBoard || m.search.words() != "3" {
		t.Errorf("the board's search: %s, %q", shownView(m), m.search.words())
	}
	archived, _ := showing(t, viewArchived, 120, 32)
	if m := typeText(t, press(t, archived, "/"), "4"); shownView(m) != viewArchived || m.archived.search.words() != "4" {
		t.Errorf("Archived's search: %s, %q", shownView(m), m.archived.search.words())
	}
	memory, _ := showing(t, memoryRow, 120, 32)
	if m := typeText(t, press(t, memory, "/"), "1"); shownView(m) != memoryRow || m.mem.search.words() != "1" {
		t.Errorf("memory's search: %s, %q", shownView(m), m.mem.search.words())
	}
	chief, _ := showing(t, viewChief, 120, 32)
	if m := press(t, chief, ":", "1"); shownView(m) != viewChief || !m.command.open || m.command.words() != "1" {
		t.Errorf("the palette: %s, open %v, %q", shownView(m), m.command.open, m.command.words())
	}
	if m := press(t, switchBy(t, board, "e"), "4"); shownView(m) != viewBoard || m.editor == nil {
		t.Errorf("the card's editor: %s, open %v", shownView(m), m.editor != nil)
	}
}

// Esc and q go to the board from the chief's view, its memory and Hosts,
// however you came; a search kept in memory is cleared first.
func TestEscGoesToTheBoard(t *testing.T) {
	for _, path := range [][]string{{"4"}, {"5"}, {"3"}, {"6"}, {"4", "5"}, {"5", "4"}, {"4", "3"}, {"a", "4"}, {"a", "5"}, {"a", "3"}} {
		for _, back := range []string{"esc", "q"} {
			m, _ := viewsModel(t, 120, 32)
			m = switchBy(t, m, path...)
			if m = press(t, m, back); shownView(m) != viewBoard {
				t.Errorf("%s after %v: %s", back, path, shownView(m))
			}
		}
	}
	m, _ := showing(t, memoryRow, 120, 32)
	m = typeText(t, press(t, m, "/"), "canary")
	m = switchBy(t, m, "enter", "esc")
	if shownView(m) != memoryRow || m.mem.search.on() {
		t.Errorf("Esc over a kept search: %s, %q", shownView(m), m.mem.search.words())
	}
	if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, "esc  board ←") {
		t.Errorf("the status bar %q, want Esc to the board", bar)
	}
}

// Switching away and back keeps memory's search, notes and selection for the
// board's run; the chief's view opens on what needs you first.
func TestViewsKeepTheirState(t *testing.T) {
	m, api := showing(t, memoryRow, 120, 32)
	m = switchBy(t, m, "j", "j", "1", "4", "5")
	if n, _ := m.noteSelected(); m.mem.list.row != 2 || n.Pos != 1 {
		t.Errorf("memory's selection after switching: row %d", m.mem.list.row)
	}
	m = typeText(t, press(t, m, "/"), "canary")
	m = switchBy(t, m, "enter", "1", "5")
	if !m.mem.search.on() || m.mem.search.words() != "canary" || len(m.mem.notes) != 1 || !strings.Contains(locationWords(m), "/canary") {
		t.Errorf("memory's search after switching: %q, %d notes, the location bar %q", m.mem.search.words(), len(m.mem.notes), locationWords(m))
	}
	if got := api.recalls[len(api.recalls)-1]; got != "canary" {
		t.Errorf("memory read again for %q, want the search kept", got)
	}

	m = switchBy(t, chiefWithProposals(t, 120, 32), "j", "1", "5", "4")
	if m.chiefRow != 0 {
		t.Errorf("the chief's view opened again on card %d, want the first for you", m.chiefRow)
	}
}

// Switching starts no read of a kind while one is on its way: 5, 1 and 5
// again read memory once.
func TestSwitchingReadsOnce(t *testing.T) {
	m, _ := viewsModel(t, 120, 32)
	m, read := pressCmd(t, m, "5")
	m = press(t, m, "1")
	m, again := pressCmd(t, m, "5")
	if read == nil || again != nil || m.mem.reads != 1 {
		t.Fatalf("5, 1, 5: first read %v, second %v, %d on their way", read != nil, again != nil, m.mem.reads)
	}
	m = settle(t, m, read)
	if m.mem.reads != 0 || len(m.mem.notes) != 4 {
		t.Errorf("the read in: %d on their way, %d notes", m.mem.reads, len(m.mem.notes))
	}
	if _, cmd := pressCmd(t, m, "5"); cmd != nil {
		t.Error("5 in memory read it again")
	}
}

// The keys (?) list the view keys in a section of their own, where they
// don't switch; the palette's view rows show them, or back where back goes
// there.
func TestViewKeysListed(t *testing.T) {
	m, _ := viewsModel(t, 120, 40)
	i := slices.IndexFunc(m.keySections(), func(s keySection) bool { return s.title == "OUTSIDE AN AGENT'S VIEW" })
	if i < 0 {
		t.Fatal("the keys have no section for the view keys")
	}
	rows := m.keySections()[i].rows
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, r.name+" "+r.does)
	}
	if want := []string{keys.ViewBoard + " the board", keys.ViewAgents + " every agent", keys.ViewHosts + " the hosts", keys.ViewChief + " the chief's view", keys.ViewMemory + " the chief's memory", keys.ViewSearch + " search conversations", keys.ViewLibrary + " your library"}; !slices.Equal(names, want) {
		t.Errorf("the section %q, want %q", names, want)
	}
	help := press(t, m, "?")
	screen := ansi.Strip(help.View().Content)
	for _, want := range []string{"1         the board", "2         every agent", "3         the hosts", "4         the chief's view", "5         the chief's memory", "6         search conversations", "7         your library"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the keys lack %q:\n%s", want, screen)
		}
	}
	if help = switchBy(t, help, "3"); !help.help.open || shownView(help) != viewBoard {
		t.Errorf("3 over the keys: open %v, %s", help.help.open, shownView(help))
	}

	views := func(m Model) []string {
		var out []string
		for _, it := range press(t, m, ":").command.items {
			if s := rowText(m, it); it.kind == kindView && !it.ofAgent {
				out = append(out, s)
			}
		}
		return out
	}
	for _, c := range []struct {
		from string
		want []string
	}{
		{viewBoard, []string{"view Agents 2", "view Archived a", "view Hosts 3", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Keys ?"}},
		{viewAgents, []string{"view Board 1", "view Archived", "view Hosts 3", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Keys ?"}},
		{viewHosts, []string{"view Board 1", "view Agents 2", "view Archived", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Keys ?"}},
		{viewChief, []string{"view Board 1", "view Agents 2", "view Archived", "view Hosts 3", "view Memory 5", "view Search conversations… 6", "view Library 7", "view Keys ?"}},
		{memoryRow, []string{"view Board 1", "view Agents 2", "view Archived", "view Hosts 3", "view Chief 4", "view Search conversations… 6", "view Library 7", "view Keys ?"}},
		{viewSearch, []string{"view Board 1", "view Agents 2", "view Archived", "view Hosts 3", "view Chief 4", "view Memory 5", "view Library 7", "view Keys ?"}},
		{viewLibrary, []string{"view Board 1", "view Agents 2", "view Archived", "view Hosts 3", "view Chief 4", "view Memory 5", "view Search conversations… 6", "view Keys ?"}},
	} {
		m, _ := showing(t, c.from, 120, 32)
		if got := views(m); !slices.Equal(got, c.want) {
			t.Errorf("from %s: %q, want %q", c.from, got, c.want)
		}
	}
	m = switchBy(t, chiefWithProposals(t, 120, 32), "enter")
	if got, want := views(m), []string{"view Board", "view Agents", "view Archived", "view Hosts", "view Chief q", "view Memory", "view Search conversations…", "view Library", "view Keys ?"}; !slices.Equal(got, want) {
		t.Errorf("from an agent opened from the chief's view: %q, want %q", got, want)
	}
}

// The view keys are yours to rebind: a key of yours replaces the default,
// which then does nothing there.
func TestViewKeysRebound(t *testing.T) {
	m, api := viewsModel(t, 120, 32)
	km := api.keyMap()
	i := slices.IndexFunc(km.Bindings, func(b model.Binding) bool { return b.Name == keys.ViewChief })
	km.Bindings[i].Keys, km.Bindings[i].Yours = []string{"K"}, true
	api.keys = &km
	m = refetched(t, m, api)
	if m = switchBy(t, m, "4"); shownView(m) != viewBoard {
		t.Errorf("4 rebound away: %s", shownView(m))
	}
	palette := press(t, m, ":")
	if i := slices.IndexFunc(palette.command.items, func(it paletteItem) bool { return it.kind == kindView && it.name == viewChief }); i < 0 || rowText(palette, palette.command.items[i]) != "view Chief K" {
		t.Errorf("the palette's Chief row, %d: %q", i, offered(palette))
	}
	if m = switchBy(t, m, "K"); shownView(m) != viewChief {
		t.Errorf("K, yours: %s", shownView(m))
	}
}

// The rule under the app bar at each top-level view and one level in from
// the chief's, in both views, with the location bar under it; and, under 24
// rows, the location bar's crumbs.
func TestViewsRuleGolden(t *testing.T) {
	for _, zen := range []bool{false, true} {
		for _, view := range []string{viewBoard, viewAgents, viewHosts, viewChief, memoryRow, viewSearch, viewLibrary, "agent"} {
			look := "full"
			if zen {
				look = "zen"
			}
			name := fmt.Sprintf("views_%s_%s_100x24", view, look)
			t.Run(name, func(t *testing.T) {
				m := viewAt(t, view, zen, 100, 24)
				checkGolden(t, name, topLines(m, 4))
			})
		}
	}
	for _, view := range []string{viewAgents, viewHosts, viewChief, memoryRow, viewSearch, viewLibrary} {
		name := fmt.Sprintf("views_%s_full_100x23", view)
		t.Run(name, func(t *testing.T) {
			checkGolden(t, name, topLines(viewAt(t, view, false, 100, 23), 3))
		})
	}
}

// viewAt is viewsModel at w×h, in zen or full, showing view: a top-level
// view, or agent, the agent of the chief's first proposal.
func viewAt(t *testing.T, view string, zen bool, w, h int) Model {
	t.Helper()
	m, api := viewsModel(t, w, h)
	if zen {
		api.view = model.ViewZen
		m = refetched(t, m, api)
	}
	switch view {
	case viewHosts:
		m = switchBy(t, m, "3")
	case viewChief:
		m = switchBy(t, m, "4")
	case memoryRow:
		m = switchBy(t, m, "5")
	case viewAgents:
		m = switchBy(t, m, "2")
	case viewSearch:
		m = switchBy(t, m, "6")
	case viewLibrary:
		m = switchBy(t, m, "7")
	case "agent":
		withProposals(api, proposalsFor(m.board.Columns[0].Rows[1]))
		m = switchBy(t, chiefRead(t, m), "enter")
	}
	return m
}

// topLines is the first n lines of m's screen, as plain text.
func topLines(m Model, n int) string {
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	return strings.Join(lines[:min(n, len(lines))], "\n")
}
