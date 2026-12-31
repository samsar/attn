package tui

import (
	"fmt"
	"image/color"
	"slices"
	"strings"
	"testing"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// The look in every scheme: the board, an agent view, Archived and the
// chief view, and the board's top line saying the desk waits, at each
// checked size, painted cell by cell and compared with
// testdata/<frame>.paint (whose text is the frame's .golden).
// One paint holds for dark, light, and auto over dark and light terminals:
// each surface and edge plays the same role in all of them, whatever its
// color.
func TestLook(t *testing.T) {
	frames := []struct {
		name string
		make func(t *testing.T, w, h int) Model
	}{
		{"ten_agents", func(t *testing.T, w, h int) Model { return boardModel(t, tenAgents(t), w, h) }},
		{"places", func(t *testing.T, w, h int) Model { return boardModel(t, placesFixture(t), w, h) }},
		{"agent_approval", func(t *testing.T, w, h int) Model {
			m, _ := openModel(t, cardFixture(t), w, h, 0, 1)
			return m
		}},
		{"agent_hosted", func(t *testing.T, w, h int) Model {
			m, _ := openModel(t, hostedFixture(t), w, h, 0, 1)
			return m
		}},
		{"hosted_selected", func(t *testing.T, w, h int) Model {
			m, _, _ := hostedModel(t, model.TerminalITerm2, w, h)
			return m
		}},
		{"archived", func(t *testing.T, w, h int) Model {
			m, _ := archivedModel(t, w, h)
			if w == 80 {
				m = press(t, m, "j", "j")
			}
			return m
		}},
		{"archived_card", func(t *testing.T, w, h int) Model {
			m, _ := archivedModelOf(t, carded(), w, h)
			return m
		}},
		{"transcript", func(t *testing.T, w, h int) Model {
			m, _ := tabsModel(t, w, h, "t")
			return m
		}},
		{"find", func(t *testing.T, w, h int) Model {
			m, _ := findModel(t, w, h, "/")
			return switchBy(t, typeFind(t, m, "lexer"), "enter", "g")
		}},
		{"events", func(t *testing.T, w, h int) Model {
			m, _ := tabsModel(t, w, h, "d", "4", "j")
			return m
		}},
		{"background", func(t *testing.T, w, h int) Model {
			m, _ := workModel(t, w, h, "d", "5", "j")
			return m
		}},
		{"background_subagent", func(t *testing.T, w, h int) Model {
			m, _ := workModel(t, w, h, "d", "5", "G", "k", "enter")
			return m
		}},
		{"background_output", func(t *testing.T, w, h int) Model {
			m, _ := workModel(t, w, h, "d", "5", "j", "j", "j", "j", "enter")
			return m
		}},
		{"hosted_open", func(t *testing.T, w, h int) Model {
			m, _, _ := openElsewhereModel(t, w, h, nil)
			return m
		}},
		{"new_agent", func(t *testing.T, w, h int) Model {
			m, _ := pickerModel(t, w, h)
			return m
		}},
		{"add_host", func(t *testing.T, w, h int) Model {
			m, _, _ := addModel(t, w, h)
			return press(t, typedIn(t, switchBy(t, m, "A"), "Box"), "tab", "tab", "space")
		}},
		{"hosts_added", func(t *testing.T, w, h int) Model {
			m, api, attn := addModel(t, w, h)
			m = failedAdd(t, m, attn)
			m, _ = adds(t, typedIn(t, switchBy(t, m, "g", "A"), "sb4"), "sb4")
			return serve(t, m, api, func() { api.unheld = someUnheld() })
		}},
		{"end_working", endWorking},
		{"drop_hosted", dropHosted},
		{"chief_needs_you", chiefWaitingModel},
		{"chief_tasks", func(t *testing.T, w, h int) Model {
			m, _ := tasksModel(t, tasksFixture(), w, h)
			return press(t, m, "j")
		}},
		{"chief_task", func(t *testing.T, w, h int) Model {
			m, _ := taskOpen(t, "find the importer's leak", w, h)
			return m
		}},
		{"chief_desk", func(t *testing.T, w, h int) Model { return deskOpen(t, chiefViewModel(t, w, h)) }},
		{"memory", func(t *testing.T, w, h int) Model {
			m, _ := memoryModel(t, w, h)
			return press(t, m, "j")
		}},
		{"palette", func(t *testing.T, w, h int) Model { return press(t, boardModel(t, cardFixture(t), w, h), ":") }},
		{"palette_end", func(t *testing.T, w, h int) Model { return press(t, boardModel(t, cardFixture(t), w, h), ":", "up") }},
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
	}
	schemes := []struct {
		name string
		pal  palette
	}{
		{"dark", darkPalette()},
		{"light", lightPalette()},
		{"auto over a dark terminal", autoPalette(hex("#0d1117"))},
		{"auto over a light terminal", autoPalette(hex("#ffffff"))},
	}
	for _, f := range frames {
		for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}} {
			name := fmt.Sprintf("%s_%dx%d", f.name, size[0], size[1])
			t.Run(name, func(t *testing.T) {
				m := f.make(t, size[0], size[1])
				var dark string
				for _, s := range schemes {
					m.pal = s.pal
					got := paint(t, m.View().Content, size[0], size[1], s.pal)
					if dark == "" {
						dark = got
						checkTestdata(t, name+".paint", got)
					} else if got != dark {
						t.Errorf("%s paints the frame otherwise than dark:\n%s", s.name, lineDiff(dark, got))
					}
				}
			})
		}
	}
}

// The selected card's outline is its state's color in every scheme: yellow
// for needs you, finished turn and error, green for running, blue for
// waiting, gray for paused; others get the dim outline.
func TestSelectedOutline(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 160, 40)
	for _, pal := range []palette{darkPalette(), lightPalette(), autoPalette(hex("#0d1117")), autoPalette(hex("#ffffff"))} {
		m.pal = pal
		for _, a := range m.boardOrder() {
			if got, want := edgeColor(t, m.card(a, 30, framedCards, true)), pal.token(a.Display.Token); !sameColor(got, want) {
				t.Errorf("%q selected (%s): outline %v, want %v", a.Title, a.Display.Token, got, want)
			}
			if got := edgeColor(t, m.card(a, 30, framedCards, false)); !sameColor(got, pal.outline) {
				t.Errorf("%q: outline %v, want the dim outline %v", a.Title, got, pal.outline)
			}
		}
	}
}

// The status line in the board's own tab shows what else needs you in the
// board's dark and light needs-you colors: internal/runtime/tmux, which the
// board imports, keeps its own copy of them.
func TestStatusLineNeedsColors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		pal    palette
		status string
	}{
		{"dark", darkPalette(), tmux.NeedsDark},
		{"light", lightPalette(), tmux.NeedsLight},
	} {
		if !sameColor(hex(tt.status), tt.pal.needs) {
			t.Errorf("%s: the status line's needs-you color %s, want the board's %v", tt.name, tt.status, tt.pal.needs)
		}
	}
}

// The chrome is flat on the page in every scheme: on the top's two lines,
// the location bar and the status bar, only chips and key caps (accent,
// key-cap gray) have a background, and from 24 rows, where the rule shows
// the path, nothing has the accent's. At 24 rows, rules set off the top
// (with the path), and the status bar, inside the margin, in the card
// outline color on the page, but where a table's box runs down to the
// status bar; 23 rows have no rule, nor do 13, where cards are one line;
// a box's edges are its own.
func TestFlatChromeAndFaintRules(t *testing.T) {
	screens := []struct {
		name  string
		boxed bool
		// frames: a box of its own, the runtime's, in a page that is no table.
		frames bool
		make   func(t *testing.T, w, h int) Model
	}{
		{"the board", false, false, func(t *testing.T, w, h int) Model { return boardModel(t, loadFixture(t, "mixed"), w, h) }},
		{"Archived", true, false, func(t *testing.T, w, h int) Model {
			m, _ := archivedModel(t, w, h)
			return m
		}},
		{"an agent's Overview", false, true, func(t *testing.T, w, h int) Model {
			m, _ := openModel(t, cardFixture(t), w, h, 0, 1)
			return m
		}},
		{"an agent's Transcript", false, false, func(t *testing.T, w, h int) Model {
			m, _ := tabsModel(t, w, h, "t")
			return m
		}},
	}
	schemes := []struct {
		name string
		pal  palette
	}{
		{"dark", paletteFor(model.ThemeDark, background{})},
		{"light", paletteFor(model.ThemeLight, background{})},
		{"auto over a dark terminal", paletteFor(model.ThemeAuto, background{color: hex("#0d1117")})},
		{"auto over a light terminal", paletteFor(model.ThemeAuto, background{color: hex("#ffffff")})},
	}
	const w = 80
	for _, s := range screens {
		for _, h := range []int{24, 23, 13} {
			m := s.make(t, w, h)
			location, rules := appBarRows, []int(nil)
			switch {
			case h >= 24 && s.boxed:
				location, rules = appBarRows+1, []int{appBarRows}
			case h >= 24:
				location, rules = appBarRows+1, []int{appBarRows, h - 2}
			}
			for _, sc := range schemes {
				m.pal = sc.pal
				screen := emulate(m.View().Content, w, h)
				where := fmt.Sprintf("%s at %d rows, %s", s.name, h, sc.name)
				for _, y := range []int{0, 1, location, h - 1} {
					for x := range w {
						c := screen.CellAt(x, y)
						if c == nil || c.Style.Bg == nil || sameColor(c.Style.Bg, sc.pal.keyBg) || sameColor(c.Style.Bg, sc.pal.accent) && (h < roomyHeight || y != location) {
							continue
						}
						t.Errorf("%s: row %d, column %d on %v, not on the page", where, y+1, x+1, c.Style.Bg)
						break
					}
				}
				for y := range h {
					text := screenLine(screen, y)
					switch rule := slices.Contains(rules, y); {
					case rule && y == appBarRows && !pathRuleOn(screen, y, sc.pal):
						t.Errorf("%s: row %d isn't a faint rule saying where you are: %q", where, y+1, text)
					case rule && y != appBarRows && !ruleOn(screen, y, sc.pal):
						t.Errorf("%s: row %d isn't a faint rule: %q", where, y+1, text)
					case !rule && strings.Contains(text, "─") && (!s.boxed && !s.frames || !strings.ContainsAny(text, "╭╰")):
						t.Errorf("%s: row %d has a rule: %q", where, y+1, text)
					}
				}
			}
		}
	}
}

// ruleOn reports whether screen row y is a rule: ─ in the outline color on
// the page from the second cell to the second-last, a blank page cell at
// each end.
func ruleOn(screen *cvt.Emulator, y int, p palette) bool {
	w := screen.Width()
	for x := range w {
		c := screen.CellAt(x, y)
		want := "─"
		if x == 0 || x == w-1 {
			want = " "
		}
		if c == nil || c.Content != want || c.Style.Bg != nil || want == "─" && !sameColor(c.Style.Fg, p.outline) {
			return false
		}
	}
	return true
}

// pathRuleOn reports whether screen row y is the rule under the top showing
// the path: a blank page cell at each end, two outline-colored dashes, a
// blank, the path without dashes, a blank, then at least two dashes up to
// the second-last cell, all on the page.
func pathRuleOn(screen *cvt.Emulator, y int, p palette) bool {
	w := screen.Width()
	dash := func(x int) bool {
		c := screen.CellAt(x, y)
		return c != nil && c.Content == "─" && sameColor(c.Style.Fg, p.outline)
	}
	blank := func(x int) bool {
		c := screen.CellAt(x, y)
		return c != nil && c.Content == " "
	}
	for x := range w {
		if c := screen.CellAt(x, y); c == nil || c.Style.Bg != nil {
			return false
		}
	}
	tail := w - 2
	for tail > 4 && dash(tail) {
		tail--
	}
	if !blank(0) || !dash(1) || !dash(2) || !blank(3) || w-2-tail < 2 || !blank(tail) {
		return false
	}
	words := strings.TrimSpace(strings.Join(func() []string {
		var s []string
		for x := 4; x < tail; x++ {
			s = append(s, screen.CellAt(x, y).Content)
		}
		return s
	}(), ""))
	return words != "" && !strings.Contains(words, "─")
}

// screenLine is the text of screen row y.
func screenLine(screen *cvt.Emulator, y int) string {
	var b strings.Builder
	for x := range screen.Width() {
		if c := screen.CellAt(x, y); c != nil {
			b.WriteString(c.Content)
		}
	}
	return b.String()
}

// The top and its rule in their intended colors in every scheme (the logo's
// in TestLogoColors): the account subtle, 5h and 7d bright and not bold,
// empty meter segments faint; in the rule, on the page, dashes in the outline
// color, earlier levels subtle, the current one bold in the accent,
// separators faint, the agent title bright; at a top-level view, in full, the
// other views' names faint, and each view's key before its name faint too.
// Below 24 rows, without the rule, the location bar has the levels as chips:
// earlier ones subtle on key caps, the current one bold ink on the accent.
func TestLookColors(t *testing.T) {
	type want struct {
		row  int // 0 and 1 the top, 2 the rule, or below 24 rows the location bar
		text string
		fg   func(palette) color.Color
		bg   func(palette) color.Color // nil: not checked here
		bold bool
	}
	var (
		ink     = func(p palette) color.Color { return p.ink }
		strong  = func(p palette) color.Color { return p.strong }
		subtle  = func(p palette) color.Color { return p.subtle }
		faint   = func(p palette) color.Color { return p.faint }
		accent  = func(p palette) color.Color { return p.accent }
		keyBg   = func(p palette) color.Color { return p.keyBg }
		outline = func(p palette) color.Color { return p.outline }
		page    = func(palette) color.Color { return nil }
	)
	top := []want{
		{1, "claude", subtle, nil, false},
		{1, "5h", strong, nil, false},
		{1, "7d", strong, nil, false},
		{1, "▱", faint, nil, false},
	}
	board := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	archived, _ := archivedModel(t, 120, 32)
	opened, cmd := pressCmd(t, press(t, archived, "j", "j"), "d")
	opened = settle(t, opened, cmd)
	a, _ := opened.openAgentNow()
	short, _ := archivedModel(t, 120, 23)
	shortOpened, cmd := pressCmd(t, press(t, short, "j", "j"), "d")
	shortOpened = settle(t, shortOpened, cmd)
	chief, _ := showing(t, viewChief, 120, 32)
	fromChief := switchBy(t, chiefWithProposals(t, 120, 32), "enter")
	hosts, _ := showing(t, viewHosts, 120, 32)
	frames := []struct {
		name  string
		m     Model
		wants []want
	}{
		{"the board", board, slices.Concat(top, []want{
			{2, "─", outline, page, false}, {2, "1", faint, page, false}, {2, "board", accent, page, true}, {2, "3", faint, page, false},
			{2, "hosts", faint, page, false}, {2, "4", faint, page, false}, {2, "chief", faint, page, false}, {2, "5", faint, page, false},
			{2, "memory", faint, page, false},
		})},
		{"Hosts", hosts, slices.Concat(top, []want{
			{2, "board", faint, page, false}, {2, "3", faint, page, false}, {2, "hosts", accent, page, true},
		})},
		{"the chief's view", chief, slices.Concat(top, []want{
			{2, "board", faint, page, false}, {2, "chief", accent, page, true}, {2, "memory", faint, page, false},
		})},
		{"an agent opened from the chief's view", fromChief, slices.Concat(top, []want{
			{2, "chief", subtle, page, false},
			{2, "›", faint, page, false},
			{2, "agent", accent, page, true},
		})},
		{"an agent opened from Archived", opened, slices.Concat(top, []want{
			{2, "─", outline, page, false},
			{2, "board", subtle, page, false},
			{2, "›", faint, page, false},
			{2, "archived", subtle, page, false},
			{2, "agent", accent, page, true},
			{2, strings.Fields(a.Title)[0], strong, page, false},
		})},
		{"an agent opened from Archived, 23 rows", shortOpened, slices.Concat(top, []want{
			{2, "board", subtle, keyBg, false},
			{2, "›", faint, nil, false},
			{2, "archived", subtle, keyBg, false},
			{2, "agent", ink, accent, true},
			{2, strings.Fields(a.Title)[0], strong, nil, false},
		})},
	}
	for _, f := range frames {
		for _, pal := range []palette{darkPalette(), lightPalette(), autoPalette(hex("#0d1117")), autoPalette(hex("#ffffff"))} {
			f.m.pal = pal
			screen := emulate(f.m.View().Content, f.m.w, f.m.h)
			for _, w := range f.wants {
				s := styleOf(t, screen, w.row, w.text)
				if !sameColor(s.Fg, w.fg(pal)) {
					t.Errorf("%s: %q in %v, want %v", f.name, w.text, s.Fg, w.fg(pal))
				}
				if w.bg != nil && !sameColor(s.Bg, w.bg(pal)) {
					t.Errorf("%s: %q on %v, want %v", f.name, w.text, s.Bg, w.bg(pal))
				}
				if bold := s.Attrs&uv.AttrBold != 0; bold != w.bold {
					t.Errorf("%s: %q bold %v, want %v", f.name, w.text, bold, w.bold)
				}
			}
		}
	}
}

// The logo at the app bar's top left on every screen and scheme: two rows,
// one color per column, the same in both, flat on the page, not bold; in
// full the theme's six stops from accent to cyan, in zen each halfway to
// faint; likewise while the daemon is unreachable.
func TestLogoColors(t *testing.T) {
	board := func(t *testing.T) Model { return boardModel(t, loadFixture(t, "mixed"), 120, 32) }
	screens := []struct {
		name string
		make func(t *testing.T) Model
	}{
		{"the board", board},
		{"an agent's view", func(t *testing.T) Model { return press(t, board(t), "d") }},
		{"Archived", func(t *testing.T) Model { m, _ := archivedModel(t, 120, 32); return m }},
		{"the chief's view", func(t *testing.T) Model { return chiefViewModel(t, 120, 32) }},
		{"disconnected", func(t *testing.T) Model { return send(t, board(t), disconnectedMsg{err: "EOF", at: testNow}) }},
	}
	schemes := []struct {
		name string
		pal  palette
	}{
		{"dark", paletteFor(model.ThemeDark, background{})},
		{"light", paletteFor(model.ThemeLight, background{})},
		{"auto over a dark terminal", paletteFor(model.ThemeAuto, background{color: hex("#0d1117")})},
		{"auto over a light terminal", paletteFor(model.ThemeAuto, background{color: hex("#ffffff")})},
	}
	for _, sc := range screens {
		for _, zen := range []bool{true, false} {
			m := sc.make(t)
			if m.zen() != zen {
				m = switchZen(t, m)
			}
			if m.zen() != zen {
				t.Fatalf("%s: zen %v, want %v", sc.name, m.zen(), zen)
			}
			for _, s := range schemes {
				m.pal = s.pal
				screen := emulate(m.View().Content, m.w, m.h)
				where := fmt.Sprintf("%s, zen %v, %s", sc.name, zen, s.name)
				for y, row := range logoRows {
					for x, want := range strings.Split(row, "") {
						c := screen.CellAt(1+x, y)
						stop := s.pal.logoStop(x, 6, zen)
						switch {
						case c == nil || c.Content != want:
							t.Errorf("%s: row %d, column %d is %+v, want %q", where, y+1, x+2, c, want)
						case !sameColor(c.Style.Fg, stop) || c.Style.Bg != nil || c.Style.Attrs&uv.AttrBold != 0:
							t.Errorf("%s: %q at row %d, column %d in %v on %v, bold %v; want %v on the page, not bold",
								where, want, y+1, x+2, c.Style.Fg, c.Style.Bg, c.Style.Attrs&uv.AttrBold != 0, stop)
						}
					}
				}
				if c := screen.CellAt(0, 0); c == nil || c.Content != " " {
					t.Errorf("%s: no margin before the logo: %+v", where, c)
				}
			}
		}
	}
	// The stops themselves in dark and light: accent to cyan in full, zen
	// halfway to faint.
	for _, tt := range []struct {
		pal  palette
		ends [2]string
	}{
		{darkPalette(), [2]string{"#b48cff", "#5fd7ff"}},
		{lightPalette(), [2]string{"#6f42c1", "#0a6c8f"}},
	} {
		for i, want := range map[int]string{0: tt.ends[0], 5: tt.ends[1]} {
			if got := tt.pal.logoStop(i, 6, false); !sameColor(got, hex(want)) {
				t.Errorf("stop %d in %v, want %s", i, got, want)
			}
			if got, want := tt.pal.logoStop(i, 6, true), mix(hex(want), tt.pal.faint, 0.5); !sameColor(got, want) {
				t.Errorf("stop %d in zen in %v, want %v", i, got, want)
			}
		}
		if got, want := tt.pal.logoStop(2, 6, false), mix(tt.pal.accent, tt.pal.cyan, 0.4); !sameColor(got, want) {
			t.Errorf("stop 2 in %v, want %v", got, want)
		}
	}
}

// styleOf is the style of the first cell of text's first appearance on
// screen row y.
func styleOf(t *testing.T, screen *cvt.Emulator, y int, text string) uv.Style {
	t.Helper()
	row := make([]string, screen.Width())
	for x := range row {
		if c := screen.CellAt(x, y); c != nil {
			row[x] = c.Content
		}
	}
	cells := strings.Split(text, "")
	for x := 0; x+len(cells) <= len(row); x++ {
		if slices.Equal(row[x:x+len(cells)], cells) {
			return screen.CellAt(x, y).Style
		}
	}
	t.Fatalf("no %q on row %d: %q", text, y+1, strings.Join(row, ""))
	return uv.Style{}
}

// A card shows its state at any width: time in state is dropped before its
// glyph.
func TestNarrowCardKeepsItsGlyph(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 40, 24)
	a := m.board.Columns[0].Rows[0]
	glyph := a.Display.Glyph
	for w, want := range map[int]string{
		8:  "▕ " + glyph + " …  ▏",
		10: "▕ " + glyph + " " + ansi.Truncate(a.Title, 2, "") + "…  ▏",
		11: "▕ " + glyph + " … " + model.FormatSince(testNow.Sub(a.Since)) + " ▏",
	} {
		if got := strings.Split(ansi.Strip(m.card(a, w, framedCards, false)), "\n")[1]; got != want {
			t.Errorf("%d cells: %q, want %q", w, got, want)
		}
	}
}

// edgeColor is the color of a card's top-left edge block.
func edgeColor(t *testing.T, card string) color.Color {
	t.Helper()
	screen := emulate(card, 30, cardHeight)
	cell := screen.CellAt(0, 1)
	if cell == nil || cell.Content != edgeLeft {
		t.Fatalf("no left edge where the card's first line is: %q", card)
	}
	return cell.Style.Fg
}

// emulate draws frame, w×h, in a terminal emulator.
func emulate(frame string, w, h int) *cvt.Emulator {
	screen := cvt.NewEmulator(w, h)
	for y, line := range strings.Split(frame, "\n") {
		_, _ = fmt.Fprintf(screen, "\x1b[%d;1H%s", y+1, line)
	}
	return screen
}

// paint renders frame as surfaces, one letter per cell: the background in
// capitals (R raised gray, S selection, K key caps, A accent, * other); on
// the terminal's own background, an outline edge block is o in the dim
// outline color and + in any other, else a space. It shows where a card's
// gray stops, which the text can't.
func paint(t *testing.T, frame string, w, h int, p palette) string {
	t.Helper()
	edges := []string{edgeTop, edgeBottom, edgeLeft, edgeRight}
	screen := emulate(frame, w, h)
	surfaces := []struct {
		c      color.Color
		letter byte
	}{{p.raised, 'R'}, {p.selected, 'S'}, {p.keyBg, 'K'}, {p.accent, 'A'}}
	var b strings.Builder
	for y := range h {
		row := make([]byte, w)
		for x := range w {
			row[x] = ' '
			cell := screen.CellAt(x, y)
			switch {
			case cell == nil:
			case cell.Style.Bg != nil:
				row[x] = '*'
				for _, s := range surfaces {
					if sameColor(cell.Style.Bg, s.c) {
						row[x] = s.letter
						break
					}
				}
			case slices.Contains(edges, cell.Content):
				row[x] = '+'
				if sameColor(cell.Style.Fg, p.outline) {
					row[x] = 'o'
				}
			}
		}
		b.Write(row)
		if y < h-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func sameColor(a, b color.Color) bool {
	if a == nil || b == nil {
		return a == b
	}
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	return ar>>8 == br>>8 && ag>>8 == bg>>8 && ab>>8 == bb>>8
}
