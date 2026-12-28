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

// agentsAt is Agents at w×h, in zen or full: viewsModel's board, or, with
// hosts, hostsModel's, three of its agents on other hosts.
func agentsAt(t *testing.T, w, h int, zen, hosts bool) (Model, *fakeAPI) {
	t.Helper()
	var m Model
	var api *fakeAPI
	if hosts {
		m, api = hostsModel(t, w, h, zen)
	} else {
		m, api = viewsModel(t, w, h)
		if zen {
			api.view = model.ViewZen
			m = refetched(t, m, api)
		}
	}
	return switchBy(t, m, "2"), api
}

// titles is the titles of the agents Agents shows, in order.
func titles(m Model) []string {
	t, s, _ := m.agentList()
	rows := t.shownRows(*s)
	out := make([]string, 0, len(rows))
	for _, a := range rows {
		out = append(out, a.Title)
	}
	return out
}

// Agents in full and zen, with and without agents on other hosts, at
// 120×32, 80×24 and 200×50; with no agents; with a search typed, kept, and
// matching none; an agent opened from it; and sorted by time in its state
// reversed, by folder in zen (which hides it) and by context reversed at
// 80×24.
func TestAgentsGolden(t *testing.T) {
	for _, c := range []struct {
		w, h        int
		zen, hosts  bool
		name, setup string
	}{
		{120, 32, false, false, "full", ""}, {120, 32, true, false, "zen", ""}, {80, 24, false, false, "full", ""}, {80, 24, true, false, "zen", ""},
		{200, 50, false, false, "full", ""}, {120, 32, false, true, "hosts_full", ""}, {120, 32, true, true, "hosts_zen", ""},
		{80, 24, false, true, "hosts_full", ""}, {200, 50, false, true, "hosts_full", ""},
		{120, 32, false, true, "typing", "/atla"}, {120, 32, false, true, "kept", "/atlas\n"}, {120, 32, false, false, "none", "/nothing like it\n"},
		{120, 32, false, false, "agent", "jd"},
		{120, 32, false, true, "sorted", "jjSS"}, {120, 32, true, false, "sorted_zen", "W"}, {80, 24, false, false, "sorted", "CC"},
	} {
		name := fmt.Sprintf("agents_%s_%dx%d", c.name, c.w, c.h)
		t.Run(name, func(t *testing.T) {
			m, _ := agentsAt(t, c.w, c.h, c.zen, c.hosts)
			for k := range strings.SplitSeq(c.setup, "") {
				if k == "\n" {
					k = "enter"
				}
				m = switchBy(t, m, k)
			}
			golden(t, name, m)
		})
	}
	m, api := viewsModel(t, 120, 32)
	api.f = empty(t)
	golden(t, "agents_empty_120x32", switchBy(t, refetched(t, m, api), "2"))
}

// Agents lists the board's agents in its order, attention order, with
// their hosts only while some runs off this Mac; each row says what the
// card does: its state, what is going on, its context, how long in its
// state and how old it is.
func TestAgentsRows(t *testing.T) {
	m, _ := agentsAt(t, 240, 40, false, false)
	board := make([]string, 0, len(m.boardOrder()))
	for _, a := range m.boardOrder() {
		board = append(board, a.Title)
	}
	if got := titles(m); !slices.Equal(got, board) {
		t.Errorf("Agents' order %q, want the board's %q", got, board)
	}
	screen := ansi.Strip(m.View().Content)
	for _, want := range []string{
		"╭─ agents (12) ─", "TITLE                    STATE         FOLDER      NOW                                       HARNESS   MODEL      CONTEXT   SINCE   AGE",
		"▌ M5 weekly digest", "◆ needs you   curio       input needed                              claude    opus 5.5       63%     14m    2d",
		"token refresh, safely    ◆ needs you   atlas       approve Bash: git push origin feat/auth",
		"flaky test hunt          ‖ paused      atlas       paused · ended", "–      2d    2d",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("Agents lack %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, "HOST") {
		t.Errorf("a HOST column with every agent on this machine:\n%s", screen)
	}
	hosted, _ := agentsAt(t, 240, 40, false, true)
	screen = ansi.Strip(hosted.View().Content)
	for _, want := range []string{"STATE         HOST    FOLDER", "◆ needs you   box     curio", "◆ needs you   local   atlas", "◌ waiting     lab     curio"} {
		if !strings.Contains(screen, want) {
			t.Errorf("Agents with hosts lack %q:\n%s", want, screen)
		}
	}
}

// 2 opens Agents from the board, Archived, the chief's view, memory and
// Hosts (a host's agents too), reading nothing; in Agents it does nothing;
// Esc and q go to the board, the others leave it; switching away and back
// keeps its selection and search. In an agent's view 2 is its Transcript
// tab, and while you type it is text.
func TestAgentsKey(t *testing.T) {
	for _, from := range []string{viewBoard, viewArchived, viewChief, memoryRow, viewHosts, "a host's agents"} {
		var m Model
		var api *fakeAPI
		if from == "a host's agents" {
			m, api = showing(t, viewHosts, 120, 32)
			m = switchBy(t, m, "enter")
		} else {
			m, api = showing(t, from, 120, 32)
		}
		api.mu.Lock()
		fetches := api.fetches
		api.mu.Unlock()
		m, cmd := pressCmd(t, m, "2")
		if shownView(m) != viewAgents || m.keyView() != model.KeyViewAgents || ruleWords(m) != boardRule || m.hostView.open {
			t.Errorf("2 from %s: %s shows, keys of %s, the rule %q", from, shownView(m), m.keyView(), ruleWords(m))
		}
		if cmd != nil && from != viewArchived && from != memoryRow {
			t.Errorf("2 from %s read something", from)
		}
		api.mu.Lock()
		if api.fetches != fetches {
			t.Errorf("2 from %s fetched the board", from)
		}
		api.mu.Unlock()
		if _, again := pressCmd(t, m, "2"); again != nil {
			t.Errorf("2 in Agents did something")
		}
	}
	m, _ := agentsAt(t, 120, 32, false, false)
	if s := styleAt(t, m, "agents"); !sameColor(s.Fg, m.pal.accent) {
		t.Errorf("the rule's agents isn't lit: %v", s.Fg)
	}
	m = typeText(t, press(t, switchBy(t, m, "j", "j"), "/"), "import")
	m = switchBy(t, m, "enter", "1", "3", "4", "5", "2")
	if a, _ := m.current(); a.Title != "nightly import" || m.agentsView.table.search.words() != "import" {
		t.Errorf("after switching away and back: on %q, search %q", a.Title, m.agentsView.table.search.words())
	}
	if at := press(t, m, "q"); shownView(at) != viewBoard {
		t.Errorf("q from Agents: %s", shownView(at))
	}
	if at := press(t, m, "esc", "esc"); shownView(at) != viewBoard {
		t.Errorf("esc, esc from Agents with a search kept: %s", shownView(at))
	}
	for _, to := range []struct{ key, view string }{{"1", viewBoard}, {"3", viewHosts}, {"4", viewChief}, {"5", memoryRow}} {
		if at := switchBy(t, m, to.key); shownView(at) != to.view || at.agentsView.open {
			t.Errorf("%s from Agents: %s, Agents open %v", to.key, shownView(at), at.agentsView.open)
		}
	}

	open, _ := openModel(t, cardFixture(t), 120, 32, 0, 1)
	if open = switchBy(t, open, "2"); shownView(open) != "agent" || open.open.tab != tabTranscript || open.agentsView.open {
		t.Errorf("2 in an agent's view: %s on %v", shownView(open), open.open.tab)
	}
	board, _ := showing(t, viewBoard, 120, 32)
	if typed := typeText(t, press(t, board, "/"), "2"); shownView(typed) != viewBoard || typed.search.words() != "2" {
		t.Errorf("the board's search: %s, %q", shownView(typed), typed.search.words())
	}
	if typed := press(t, switchBy(t, board, ":"), "2"); shownView(typed) != viewBoard || typed.command.words() != "2" {
		t.Errorf("the palette over the board: %s, %q", shownView(typed), typed.command.words())
	}
	if typed := typeText(t, press(t, m, "/"), "2"); shownView(typed) != viewAgents || typed.agentsView.table.search.words() != "import2" {
		t.Errorf("Agents' search: %s, %q", shownView(typed), typed.agentsView.table.search.words())
	}
	palette := typePalette(t, press(t, board, ":"), "agents")
	if at := press(t, palette, "enter"); shownView(at) != viewAgents {
		t.Errorf("the palette's Agents: %s", shownView(at))
	}
}

// A row takes the board's keys: d opens its agent's view, one level in,
// whose rule and place say so, [ and ] stepping through the table's rows,
// Esc back to the row; t its Transcript; the actions act on it; N opens the
// picker; the status bar says where Enter goes. The palette's agent rows
// select the agent here.
func TestAgentsRowKeys(t *testing.T) {
	m, api := agentsAt(t, 120, 32, false, false)
	m = switchBy(t, m, "j")
	if bar := statusWords(m); !strings.HasPrefix(bar, "⏎ go to its Ghostty tab ↗ d details → / search esc board ← p park") {
		t.Errorf("the status bar %q", bar)
	}
	open := switchBy(t, m, "d")
	if shownView(open) != "agent" || ruleWords(open) != "agents › agent token refresh, safely" {
		t.Fatalf("d: %s, the rule %q", shownView(open), ruleWords(open))
	}
	if bar := statusWords(open); !strings.Contains(bar, "esc agents ←") {
		t.Errorf("the agent's status bar %q", bar)
	}
	if words := locationWords(open); !strings.Contains(words, "agent 2 of 12") {
		t.Errorf("the agent's place %q", words)
	}
	if next := switchBy(t, open, "]"); ruleWords(next) != "agents › agent nightly import" {
		t.Errorf("]: %q", ruleWords(next))
	}
	back := press(t, switchBy(t, open, "]"), "esc")
	if a, _ := back.current(); shownView(back) != viewAgents || a.Title != "nightly import" {
		t.Errorf("esc after ]: %s, on %q", shownView(back), a.Title)
	}
	if tr := switchBy(t, m, "t"); shownView(tr) != "agent" || tr.open.tab != tabTranscript {
		t.Errorf("t: %s on %v", shownView(tr), tr.open.tab)
	}
	a, _ := m.current()
	switchBy(t, m, "p")
	if i := slices.IndexFunc(api.acts, func(x act) bool { return x.action == model.ActionPark }); i < 0 || api.acts[i].id != a.ID {
		t.Errorf("p parked %+v, want %s", api.acts, a.ID)
	}
	if at := switchBy(t, m, "N"); at.picker == nil || at.picker.host != model.HostLocal {
		t.Errorf("N: %+v", at.picker)
	}
	palette := typePalette(t, press(t, m, ":"), "flaky test hunt")
	if at := press(t, palette, "enter"); shownView(at) != viewAgents {
		t.Errorf("the palette's agent row: %s", shownView(at))
	} else if a, _ := at.current(); a.Title != "flaky test hunt" {
		t.Errorf("the palette's agent row selected %q", a.Title)
	}
}

// / searches the table as you type, each word in a title (yours or
// Claude's), folder or host, whatever the case, selecting the first match;
// ↑ and ↓ move meanwhile, and a paste goes into it; Enter keeps it, the
// location bar and the box's count saying so; Esc clears it, the agent
// selected staying so.
func TestAgentsSearch(t *testing.T) {
	m, _ := agentsAt(t, 120, 32, false, true)
	m = typeText(t, press(t, m, "/"), "BOX")
	if got := titles(m); !slices.Equal(got, []string{"M5 weekly digest", "ingest pipeline perf"}) {
		t.Errorf("box: %q", got)
	}
	if s := statusWords(m); !strings.HasPrefix(s, "/BOX") || !strings.Contains(s, "2 of 12 match") {
		t.Errorf("typing: %q", s)
	}
	m = press(t, m, "down")
	if a, _ := m.current(); a.Title != "ingest pipeline perf" {
		t.Errorf("down while typing: %q", a.Title)
	}
	m = typeText(t, m, " ingest")
	if a, _ := m.current(); a.Title != "ingest pipeline perf" {
		t.Errorf("box ingest: %q", a.Title)
	}
	m = press(t, m, "enter")
	if words, screen := locationWords(m), ansi.Strip(m.View().Content); words != "/BOX ingest" || !strings.Contains(screen, "agents (1 of 12)") {
		t.Errorf("kept: the location %q:\n%s", words, screen)
	}
	if got := statusWords(m); !strings.Contains(got, "/ edit esc clear") {
		t.Errorf("the status bar with a search kept %q", got)
	}
	m = press(t, m, "esc")
	if a, _ := m.current(); m.agentsView.table.search.on() || a.Title != "ingest pipeline perf" || len(titles(m)) != 12 {
		t.Errorf("esc: search %q, on %q", m.agentsView.table.search.words(), a.Title)
	}
	for _, c := range []struct{ words, first string }{{"token race", "token refresh, safely"}, {"git-repos", "git-repos-q6"}, {"LAB", "curio M5 review"}} {
		at := typeText(t, press(t, m, "/"), c.words)
		if got := titles(at); len(got) != 1 || got[0] != c.first {
			t.Errorf("%q: %q", c.words, got)
		}
	}
	if pasted := send(t, press(t, m, "/"), tea.PasteMsg{Content: "atlas"}); len(titles(pasted)) != 4 || pasted.agentsView.table.search.words() != "atlas" {
		t.Errorf("a paste into the search: %q, %q", pasted.agentsView.table.search.words(), titles(pasted))
	}
	if pasted := send(t, m, tea.PasteMsg{Content: "atlas"}); pasted.agentsView.table.search.on() {
		t.Error("a paste outside the search searched")
	}
	none := press(t, typeText(t, press(t, m, "/"), "nothing like it"), "enter")
	if screen := ansi.Strip(none.View().Content); !strings.Contains(screen, "│  no agents match “nothing like it”") {
		t.Errorf("no match:\n%s", screen)
	}
	if _, ok := none.current(); ok {
		t.Error("an agent selected among none")
	}
}

// With the mouse on, a click selects a row, and a click on the one
// selected opens its agent's view; the wheel moves as j and k do.
func TestAgentsMouse(t *testing.T) {
	m, _ := agentsAt(t, 120, 32, false, false)
	m = withMouse(m, model.MouseOn)
	if m = click(t, m, "design attn"); selectedTitleIn(m) != "design attn" {
		t.Errorf("a click: %q", selectedTitleIn(m))
	}
	if m = click(t, m, "design attn"); shownView(m) != "agent" {
		t.Errorf("a click on the one selected: %s", shownView(m))
	}
	m = press(t, m, "esc")
	m = send(t, m, tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelDown})
	if selectedTitleIn(m) != "git-repos-q6" {
		t.Errorf("the wheel down: %q", selectedTitleIn(m))
	}
}

// T, W, H, S, A and C sort Agents by title, folder, host, time in its
// state, age and context: titles, folders and hosts A to Z first, times
// and context the longest, oldest and fullest first, a context attn can't
// tell last either way; the header says which way, the same key again
// reverses it, and 0 goes back to attention order. The agent selected
// stays selected, the status bar offers 0 while sorted, and an agent's
// view opened from it steps through the rows in the order shown.
func TestAgentsSort(t *testing.T) {
	m, _ := agentsAt(t, 200, 50, false, true)
	m = switchBy(t, m, "j", "j")
	attention := titles(m)
	for _, c := range []struct {
		key, header string
		first, last []string
	}{
		{"T", "TITLE↑", []string{"bump protos in 4 repos", "curio M5 review", "deploy atlas"}, []string{"SRE review notes", "token refresh, safely", "~"}},
		{"T", "TITLE↓", []string{"~", "token refresh, safely", "SRE review notes"}, []string{"curio M5 review", "bump protos in 4 repos"}},
		{"W", "FOLDER↑", []string{"token refresh, safely", "bump protos in 4 repos", "deploy atlas", "flaky test hunt", "design attn"}, []string{"git-repos-q6", "~"}},
		{"H", "HOST↑", []string{"M5 weekly digest", "ingest pipeline perf", "curio M5 review", "token refresh, safely"}, []string{"flaky test hunt"}},
		{"S", "SINCE↓", []string{"SRE review notes", "flaky test hunt", "ingest pipeline perf", "nightly import"}, []string{"design attn", "~"}},
		{"S", "SINCE↑", []string{"~", "design attn"}, []string{"flaky test hunt", "SRE review notes"}},
		{"C", "CONTEXT↓", []string{"ingest pipeline perf", "bump protos in 4 repos", "M5 weekly digest"}, []string{"nightly import", "git-repos-q6", "~", "flaky test hunt"}},
		{"C", "CONTEXT↑", []string{"nightly import", "deploy atlas"}, []string{"bump protos in 4 repos", "git-repos-q6", "~", "flaky test hunt"}},
		{"A", "AGE↓", attention[:3], attention[len(attention)-2:]},
	} {
		m = switchBy(t, m, c.key)
		got := titles(m)
		if !slices.Equal(got[:len(c.first)], c.first) || !slices.Equal(got[len(got)-len(c.last):], c.last) {
			t.Errorf("%s (%s): %q", c.key, c.header, got)
		}
		if head := headerLine(m); !strings.Contains(head, c.header) || strings.Count(head, "↑")+strings.Count(head, "↓") != 1 {
			t.Errorf("%s: the header %q, want %s marked", c.key, head, c.header)
		}
		if selectedTitleIn(m) != "nightly import" {
			t.Errorf("%s: %q selected, want nightly import still", c.key, selectedTitleIn(m))
		}
		if bar := statusWords(m); !strings.Contains(bar, "0 attention order") {
			t.Errorf("%s: the status bar %q", c.key, bar)
		}
	}
	m = switchBy(t, m, "0")
	if got := titles(m); !slices.Equal(got, attention) || strings.ContainsAny(headerLine(m), "↑↓") || strings.Contains(statusWords(m), "attention order") {
		t.Errorf("0: %q, the header %q, the status bar %q", got, headerLine(m), statusWords(m))
	}

	m = switchBy(t, m, "T", "g", "d")
	if a, _ := m.openAgentNow(); a.Title != "bump protos in 4 repos" || !strings.Contains(ansi.Strip(m.View().Content), "agent 1 of 12") {
		t.Errorf("d on the first sorted by title: %q", a.Title)
	}
	if m = switchBy(t, m, "]"); selectedTitleIn(m) != "curio M5 review" {
		t.Errorf("] from the first sorted by title: %q", selectedTitleIn(m))
	}
	if m = switchBy(t, m, "esc", "1", "2"); m.agentsView.table.sorted != keys.SortTitle || titles(m)[0] != "bump protos in 4 repos" {
		t.Errorf("switching away and back: sorted by %q", m.agentsView.table.sorted)
	}
}

// In zen, or on a narrow screen, a sort by a column that doesn't show is
// named in the box's top edge; H with every agent on this Mac, where no
// HOST column shows, says so and changes nothing.
func TestAgentsSortHidden(t *testing.T) {
	zen, _ := agentsAt(t, 120, 32, true, false)
	zen = switchBy(t, zen, "W")
	if screen := ansi.Strip(zen.View().Content); !strings.Contains(screen, "╭─ agents (12) · by folder ↑ ─") || titles(zen)[0] != "token refresh, safely" {
		t.Errorf("W in zen:\n%s", screen)
	}
	narrow, _ := agentsAt(t, 80, 24, false, false)
	if screen := ansi.Strip(switchBy(t, narrow, "A").View().Content); !strings.Contains(screen, "· by age ↓") {
		t.Errorf("A at 80 columns:\n%s", screen)
	}
	mac, _ := agentsAt(t, 120, 32, false, false)
	if at := switchBy(t, mac, "H"); at.agentsView.table.sorted != "" || !slices.Contains(toastTexts(at), "No HOST column to sort by: every agent here is on one host") {
		t.Errorf("H with every agent on this machine: sorted by %q, toasts %q", at.agentsView.table.sorted, toastTexts(at))
	}
}

// A host's agents sort as Agents do, and keep their sort from host to
// host for the board's run; Agents' sort is its own.
func TestHostAgentsSort(t *testing.T) {
	m, _ := hostsModel(t, 120, 32, false)
	m = switchBy(t, onHost(t, switchBy(t, m, "3"), "local"), "enter", "T")
	if got := titles(m); got[0] != "bump protos in 4 repos" || !strings.Contains(ansi.Strip(m.View().Content), "TITLE↑") {
		t.Errorf("T on local's agents: %q", got)
	}
	m = switchBy(t, onHost(t, switchBy(t, m, "esc"), "box"), "enter")
	if got := titles(m); !slices.Equal(got, []string{"ingest pipeline perf", "M5 weekly digest"}) {
		t.Errorf("box's agents after local's sorted by title: %q", got)
	}
	if at := switchBy(t, m, "H"); at.hostView.agents.sorted != keys.SortTitle || len(toastTexts(at)) == 0 {
		t.Errorf("H on a host's agents: sorted by %q", at.hostView.agents.sorted)
	}
	if agents := switchBy(t, m, "2"); agents.agentsView.table.sorted != "" {
		t.Errorf("Agents sorted by %q, a host's agents' sort", agents.agentsView.table.sorted)
	}
	// Sorted by a column the table no longer has (Agents' HOST, its other
	// hosts' agents gone): attention order, and no 0 offered.
	m.hostView.agents.sorted = keys.SortHost
	if got := titles(m); !slices.Equal(got, []string{"M5 weekly digest", "ingest pipeline perf"}) || strings.Contains(statusWords(m), "attention order") {
		t.Errorf("sorted by a column it lacks: %q, the status bar %q", got, statusWords(m))
	}
}

// The palette offers a table of agents' sorts, each with its key: the one
// sorted by says again reverses it, HOST without a HOST column and
// attention order while in it say why not; a row sorts as its key does.
func TestAgentsSortPalette(t *testing.T) {
	m, _ := agentsAt(t, 120, 32, false, false)
	want := []string{"action Sort by title T", "action Sort by folder W", "action Sort by time in state S", "action Sort by age A", "action Sort by context C",
		"action Sort by host (every agent here is on one host)", "action Attention order (in attention order now)"}
	got := listed(press(t, m, ":"), "ACTIONS")
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("the palette lacks %q in %q", w, got)
		}
	}
	m = runPalette(t, m, "sort by time")
	if m.agentsView.table.sorted != keys.SortSince || !m.agentsView.table.desc {
		t.Errorf("the palette's Sort by time in state: %q desc %v", m.agentsView.table.sorted, m.agentsView.table.desc)
	}
	palette := press(t, m, ":")
	if got := listed(palette, "ACTIONS"); !slices.Contains(got, "action Sort by time in state S") || !slices.Contains(got, "action Attention order 0") {
		t.Errorf("sorted by time in state, the palette: %q", got)
	}
	if i := slices.IndexFunc(palette.command.items, func(it paletteItem) bool { return it.name == keys.SortSince }); i < 0 || palette.command.items[i].detail != "sorted so now ↓: again reverses it" {
		t.Errorf("the sorted row's detail: %d", i)
	}
	if board := press(t, switchBy(t, m, "1"), ":"); slices.ContainsFunc(offered(board), func(s string) bool { return strings.Contains(s, "Sort by") }) {
		t.Errorf("the board's palette offers sorts: %q", offered(board))
	}
	i := slices.IndexFunc(m.keySections(), func(s keySection) bool { return s.title == "IN AGENTS" })
	if i < 0 {
		t.Fatal("the keys have no section for Agents' sorting")
	}
	rows := make([]string, 0, len(m.keySections()[i].rows))
	for _, r := range m.keySections()[i].rows {
		rows = append(rows, m.keys.cap(r.name)+" "+r.does)
	}
	if want := []string{"T sort by title ↑↓", "W by folder ↑↓", "H by host ↑↓", "S by time in state ↑↓", "A by age ↑↓", "C by context ↑↓", "0 attention order"}; !slices.Equal(rows, want) {
		t.Errorf("the keys' IN AGENTS %q, want %q", rows, want)
	}
}

// MODEL says a Claude model id as its family and version, and any other
// model as it is.
func TestModelWords(t *testing.T) {
	for id, want := range map[string]string{
		"claude-opus-5-5": "opus 5.5", "claude-opus-4-1-20250805": "opus 4.1", "claude-sonnet-4-20250514": "sonnet 4",
		"claude-haiku-4-5": "haiku 4.5", "opencode/fake-model": "opencode/fake-model", "claude-3-5-sonnet-20241022": "claude-3-5-sonnet-20241022",
		"": "",
	} {
		if got := modelWords(id); got != want {
			t.Errorf("%q: %q, want %q", id, got, want)
		}
	}
}

// headerLine is the header row of the table of agents m shows, as text.
func headerLine(m Model) string {
	for l := range strings.SplitSeq(ansi.Strip(m.View().Content), "\n") {
		if strings.Contains(l, "TITLE") {
			return l
		}
	}
	return ""
}

// selectedTitleIn is the title of the agent the keys act on in m.
func selectedTitleIn(m Model) string {
	a, _ := m.current()
	return a.Title
}
