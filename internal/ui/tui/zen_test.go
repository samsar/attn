package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// zenModel is apiModel with the daemon serving the zen view, its default.
func zenModel(t *testing.T, f fixture, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, f, w, h)
	api.view = model.ViewZen
	return refetched(t, m, api), api
}

// refetched is m after fetching the board and keys as api serves them now.
func refetched(t *testing.T, m Model, api *fakeAPI) Model {
	t.Helper()
	km := api.keyMap()
	return send(t, m, dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, keys: &km, at: testNow})
}

func onlyView(changes []model.KeyChange, v model.View) bool {
	return len(changes) == 1 && changes[0].View == v && changes[0].Set == nil && changes[0].Reset == nil &&
		changes[0].Theme == "" && changes[0].Mouse == "" && changes[0].StatusLine == ""
}

// switchZen presses the zen key and runs the resulting save against the
// daemon.
func switchZen(t *testing.T, m Model) Model {
	t.Helper()
	m, cmd := pressCmd(t, m, "ctrl+z")
	if cmd == nil {
		return m
	}
	return run(t, m, cmd)
}

// statusWords is m's status bar as space-separated words.
func statusWords(m Model) string {
	return strings.Join(strings.Fields(ansi.Strip(m.statusBar())), " ")
}

func inChief(m Model) Model {
	m.chiefOpen = true
	return m
}

// A board opens in zen. With a daemon that serves no view (older), the key
// switches it locally without asking the daemon; one serving zen opens in
// it.
func TestZenByDefault(t *testing.T) {
	if m := newModel(t.Context(), &fakeAPI{}, nil, nil, func() time.Time { return testNow }); !m.zen() {
		t.Error("a new board isn't in zen")
	}
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.noView = true
	if m = refetched(t, m, api); m.viewServed || m.zen() {
		t.Errorf("a daemon serving no view: served %v, zen %v; want the view as the board had it, full", m.viewServed, m.zen())
	}
	if m = switchZen(t, m); !m.zen() || len(api.changes) != 0 {
		t.Errorf("the key, from a daemon serving no view: zen %v, changes %+v; want zen, asked of no daemon", m.zen(), api.changes)
	}
	if m, _ := zenModel(t, cardFixture(t), 120, 32); !m.zen() || !m.viewServed {
		t.Error("a daemon serving zen: not in zen")
	}
	m, api = zenModel(t, cardFixture(t), 120, 32)
	api.view = "compact"
	if m = refetched(t, m, api); !m.zen() {
		t.Error("a view this board doesn't know isn't shown as zen")
	}
}

// The zen key switches every screen (the board, an agent's view, the chief's,
// Archived) between zen, whose status bar's only key is its own ("show
// more"), and full, which shows every hint and says "show less". Each switch
// saves the view, which a later board reads back. Under the keys (?) it
// switches too, its row saying what it does there.
func TestZenSwitchesEveryScreen(t *testing.T) {
	for _, screen := range []struct {
		name string
		open func(t *testing.T, m Model) Model
		hint string // a hint full shows there
	}{
		{"board", func(_ *testing.T, m Model) Model { return m }, "N new agent"},
		{"agent", func(t *testing.T, m Model) Model { return press(t, m, "d") }, "esc board ←"},
		{"chief", func(_ *testing.T, m Model) Model { return inChief(m) }, "esc board ←"},
		{"archived", func(_ *testing.T, m Model) Model { return inArchived(m) }, "esc board ←"},
	} {
		t.Run(screen.name, func(t *testing.T) {
			m, api := zenModel(t, cardFixture(t), 200, 50)
			m = screen.open(t, m)
			if got := statusWords(m); got != "ctrl+z show more" {
				t.Errorf("zen: the status bar %q, want ctrl+z show more alone", got)
			}
			if bar := ansi.Strip(m.locationBar()); strings.Contains(bar, "?  keys") {
				t.Errorf("zen: the location bar names keys: %q", bar)
			}
			m = switchZen(t, m)
			if m.zen() || !onlyView(api.changes, model.ViewFull) {
				t.Fatalf("after the key: zen %v, changes %+v; want full, saved", m.zen(), api.changes)
			}
			if got := statusWords(m); !strings.Contains(got, screen.hint) || !strings.HasSuffix(got, "ctrl+z show less") {
				t.Errorf("full: the status bar %q, want %s, and ctrl+z show less at the right", got, screen.hint)
			}
			if bar := ansi.Strip(m.locationBar()); !strings.Contains(bar, "?  keys") && !m.boxed() {
				t.Errorf("full: the location bar %q, want ?  keys", bar)
			}
			if bar := statusWords(m); m.boxed() && !strings.Contains(bar, "? keys") {
				t.Errorf("full, a table in a box: the status bar %q, want ? keys", bar)
			}
			if len(m.toasts) != 0 {
				t.Errorf("a view saved toasts %+v", m.toasts)
			}
			if reopened, _ := apiModel(t, api.f, 200, 50); refetched(t, reopened, api).zen() {
				t.Error("a board opened after the switch is in zen, not the full view saved")
			}
			if m = switchZen(t, m); !m.zen() || len(api.changes) != 2 || api.changes[1].View != model.ViewZen {
				t.Errorf("the key again: zen %v, changes %+v", m.zen(), api.changes)
			}
		})
	}
	m, api := zenModel(t, cardFixture(t), 120, 32)
	keysSay := func(m Model) string {
		for _, s := range m.keySections() {
			for _, r := range s.rows {
				if r.name == keys.Zen {
					return r.does
				}
			}
		}
		return ""
	}
	if got := keysSay(press(t, m, "?")); got != "show more" {
		t.Errorf("the keys (?) in zen say %q, want show more", got)
	}
	if m = switchZen(t, press(t, m, "?")); !m.help.open || m.zen() || len(api.changes) != 1 {
		t.Errorf("the key under the keys (?): open %v, zen %v, changes %+v", m.help.open, m.zen(), api.changes)
	}
	if got := keysSay(m); got != "show less" {
		t.Errorf("the keys (?) in full say %q, want show less", got)
	}
}

// The board shows the requested view while the daemon saves it; a failed save
// reverts, saying why.
func TestZenSaveRefused(t *testing.T) {
	m, api := zenModel(t, cardFixture(t), 120, 32)
	api.keysErr = errors.New("config.yaml is read-only")
	m, cmd := pressCmd(t, m, "ctrl+z")
	if m.zen() {
		t.Error("full isn't shown while the daemon saves it")
	}
	m = run(t, m, cmd)
	if !m.zen() || len(m.toasts) != 1 || m.toasts[0].kind != toastErr || m.toasts[0].text != "view full: config.yaml is read-only" {
		t.Errorf("refused: zen %v, toasts %+v", m.zen(), m.toasts)
	}
}

// The palette's view row says what it does (Show more in zen, Show less in
// full), and its words, zen included, find it.
func TestZenFromThePalette(t *testing.T) {
	m, _ := zenModel(t, cardFixture(t), 120, 32)
	for _, words := range []string{"zen", "zen view", "full", "minimal", "details", "keys", "show more", "less"} {
		if got := paletteList(typePalette(t, press(t, m, ":"), words)); !slices.Contains(got, "action Show more ctrl+z") {
			t.Errorf("%q: the palette %q lacks the Show more row", words, got)
		}
	}
	m, api := zenModel(t, cardFixture(t), 120, 32)
	if m = runPalette(t, m, "zen"); m.zen() || !onlyView(api.changes, model.ViewFull) {
		t.Errorf("the row run: zen %v, changes %+v", m.zen(), api.changes)
	}
	if got := paletteList(typePalette(t, press(t, m, ":"), "zen")); !slices.Contains(got, "action Show less ctrl+z") {
		t.Errorf("full: the palette %q lacks the Show less row", got)
	}
}

// The status bar's right end is the zen key's hint, then any message,
// right-aligned, in zen and full, narrow and wide; in zen nothing is at the
// left; all well says nothing.
func TestZenStatusBarEnd(t *testing.T) {
	for _, w := range []int{80, 200} {
		for _, zen := range []bool{true, false} {
			for _, lost := range []bool{false, true} {
				name := fmt.Sprintf("%d wide, zen %v, disconnected %v", w, zen, lost)
				m, _ := zenModel(t, cardFixture(t), w, 24)
				hint := "ctrl+z  show more"
				if !zen {
					m, hint = switchZen(t, m), "ctrl+z  show less"
				}
				want := hint + " "
				if lost {
					m = send(t, m, disconnectedMsg{err: "EOF", at: testNow})
					want = hint + "   ⚠ disconnected from the daemon since " + clock(testNow) + " · retrying "
				}
				bar := ansi.Strip(m.statusBar())
				if ansi.StringWidth(bar) != w || !strings.HasSuffix(bar, want) {
					t.Errorf("%s: %q, want it %d cells, ending %q", name, bar, w, want)
				}
				if left := strings.TrimSpace(strings.TrimSuffix(bar, want)); zen != (left == "") {
					t.Errorf("%s: the keys at the left %q", name, left)
				}
				if strings.Contains(bar, "reporting") {
					t.Errorf("%s: all well is said: %q", name, bar)
				}
			}
		}
	}
}

// Zen cards are two lines, title and what the agent is doing, without folder,
// age or context; full cards are three; line cards are the same in both. Zen
// fits more cards in a column.
func TestZenCards(t *testing.T) {
	zen, _ := zenModel(t, cardFixture(t), 200, 50)
	full := switchZen(t, zen)
	a := zen.board.Columns[0].Rows[0]
	lines := strings.Split(ansi.Strip(zen.card(a, 40, zenCards, false)), "\n")
	if len(lines) != zenCardLines+2 {
		t.Fatalf("a zen card is %d rows: %q", len(lines), lines)
	}
	if !strings.Contains(lines[1], a.Title) || !strings.Contains(lines[2], a.Detail) {
		t.Errorf("a zen card: %q, want its title, then %q", lines, a.Detail)
	}
	for _, gone := range []string{a.Folder, model.FormatSince(testNow.Sub(a.Since)), "ctx", "%"} {
		if strings.Contains(strings.Join(lines, "\n"), gone) {
			t.Errorf("a zen card says %q: %q", gone, lines)
		}
	}
	if got := strings.Split(ansi.Strip(full.card(a, 40, framedCards, false)), "\n"); len(got) != cardLines+2 || !strings.Contains(got[2], a.Folder) {
		t.Errorf("a full card: %q", got)
	}
	if zl, fl := ansi.Strip(zen.lineCard(a, 60, false)), ansi.Strip(full.lineCard(a, 60, false)); zl != fl {
		t.Errorf("a line card in zen %q, in full %q", zl, fl)
	}
	for _, tt := range []struct{ w, h, zen, full int }{{80, 24, 3, 2}, {120, 32, 5, 4}, {200, 50, 10, 8}} {
		z, _ := zenModel(t, tenAgents(t), tt.w, tt.h)
		f := switchZen(t, z)
		zd, zh := z.density()
		fd, fh := f.density()
		if zd != zenCards || fd != framedCards || fits(zd, zh) != tt.zen || fits(fd, fh) != tt.full {
			t.Errorf("%dx%d: zen %d, %d shown; full %d, %d shown; want %d and %d", tt.w, tt.h, zd, fits(zd, zh), fd, fits(fd, fh), tt.zen, tt.full)
		}
	}
}

// fits is how many agents a column of density d, h rows under its header,
// shows from the first.
func fits(d density, h int) int {
	start, end := d.stack().window(100, h, 0, 0)
	return end - start
}

// In zen the usage line shows only while some window is at 80% or more (as
// rounded); in full always. Its row stays either way.
func TestZenUsageLine(t *testing.T) {
	for _, tt := range []struct {
		pct   float64
		shows bool
	}{{79, false}, {79.4, false}, {79.5, true}, {80, true}, {97, true}} {
		f := withUsage(t, window(12, testNow.Add(2*time.Hour)), window(tt.pct, testNow.Add(5*24*time.Hour)))
		m, _ := zenModel(t, f, 120, 32)
		bar := m.appBar()
		if len(bar) != appBarRows || strings.Contains(ansi.Strip(bar[1]), "7d") != tt.shows {
			t.Errorf("zen at %v%%: %q, want the usage shown %v", tt.pct, ansi.Strip(bar[1]), tt.shows)
		}
		if full := switchZen(t, m).appBar(); !strings.Contains(ansi.Strip(full[1]), "7d") {
			t.Errorf("full at %v%%: %q, want the usage", tt.pct, ansi.Strip(full[1]))
		}
	}
	f := withUsage(t, window(12, testNow.Add(2*time.Hour)), window(90, testNow.Add(-time.Minute)))
	if m, _ := zenModel(t, f, 120, 32); strings.TrimSpace(ansi.Strip(m.appBar()[1])) != logoRows[1] {
		t.Errorf("a window past its reset at 90%%: %q, want no usage", ansi.Strip(m.appBar()[1]))
	}
}

// The board's rule says only board in zen, every view's name in full; its
// location bar shows only keys, none while typing a search, and a kept
// search's /words and count; the app bar's counts appear off the board only,
// in both views.
func TestZenBoardBars(t *testing.T) {
	for _, zen := range []bool{true, false} {
		m, _ := zenModel(t, cardFixture(t), 120, 32)
		if !zen {
			m = switchZen(t, m)
		}
		rule := boardRule
		if zen {
			rule = "board"
		}
		if words := locationWords(m); ruleWords(m) != rule || zen && words != "" || !zen && !strings.HasPrefix(words, "~ chief") {
			t.Errorf("zen %v: the rule %q, the location bar %q", zen, ruleWords(m), words)
		}
		searched := typeText(t, press(t, m, "/"), "review")
		if words := locationWords(searched); words != "" || ruleWords(searched) != rule {
			t.Errorf("zen %v, searching: %q", zen, words)
		}
		if words := locationWords(press(t, searched, "enter")); !strings.HasPrefix(words, "/review · 2 of 12 match") {
			t.Errorf("zen %v, searched: %q", zen, words)
		}
		if top := topWords(m); top != logoRows[0] {
			t.Errorf("zen %v, the board's top line %q, want the logo alone", zen, top)
		}
		for name, other := range map[string]Model{"agent": press(t, m, "d"), "archived": inArchived(m), "chief": inChief(m)} {
			if top := topWords(other); !strings.HasSuffix(top, "◆ 5 ● 3 ◌ 2 ‖ 2") {
				t.Errorf("zen %v, %s's top line %q, want the counts", zen, name, top)
			}
		}
	}
}
