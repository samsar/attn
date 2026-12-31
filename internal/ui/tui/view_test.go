package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// Strings from the API can't reach the terminal as escape sequences: no
// OSC (a clipboard write), no screen clear, no C1 CSI, no stray newline.
func TestHostileStringsAreInert(t *testing.T) {
	m := boardModel(t, loadFixture(t, "hostile"), 100, 24)
	raw := m.View().Content
	for _, bad := range []string{"\x1b]", "\x1b[2J", "\u009b", "\u202e", "\a"} {
		if strings.Contains(raw, bad) {
			t.Errorf("the frame contains %q", bad)
		}
	}
	plain := ansi.Strip(raw)
	for _, r := range plain {
		if r != '\n' && (r < 0x20 || (r >= 0x7f && r <= 0x9f)) {
			t.Errorf("a control character %U survives stripping", r)
		}
	}
	if lines := strings.Count(plain, "\n") + 1; lines != 24 {
		t.Errorf("%d lines, want 24: an embedded newline broke the layout", lines)
	}
}

// The board takes the alt screen, and with the mouse on, clicks and the
// wheel, and nothing else of the terminal; under the pick-up panel, not the
// mouse, so a drag can select its commands. With wheel (the default) or off,
// the terminal keeps the mouse.
func TestViewLeavesTheTerminalAlone(t *testing.T) {
	for _, tt := range []struct {
		mouse model.Mouse
		want  tea.MouseMode
	}{
		{model.MouseWheel, tea.MouseModeNone},
		{model.MouseOn, tea.MouseModeCellMotion},
		{model.MouseOff, tea.MouseModeNone},
	} {
		m := withMouse(boardModel(t, loadFixture(t, "mixed"), 120, 32), tt.mouse)
		v := m.View()
		if !v.AltScreen || v.BackgroundColor != nil || v.MouseMode != tt.want || v.WindowTitle != "" || v.ProgressBar != nil {
			t.Errorf("%s: alt %v, background %v, mouse %v, title %q, progress %v; want the alt screen and mouse %v, nothing else",
				tt.mouse, v.AltScreen, v.BackgroundColor, v.MouseMode, v.WindowTitle, v.ProgressBar, tt.want)
		}
		a := m.board.Columns[0].Rows[0]
		a.Activity = model.ActivityEnded
		m.pickUp = &a
		if v := m.View(); v.MouseMode != tea.MouseModeNone {
			t.Errorf("%s: under the pick-up panel, mouse %v", tt.mouse, v.MouseMode)
		}
	}
	if m := boardModel(t, loadFixture(t, "mixed"), 120, 32); m.View().MouseMode != tea.MouseModeNone {
		t.Error("the default reports the mouse")
	}
}

func TestEveryFrameFillsTheWindow(t *testing.T) {
	for _, size := range [][2]int{{40, 8}, {80, 24}, {120, 32}, {200, 60}, {41, 23}} {
		w, h := size[0], size[1]
		plain := ansi.Strip(boardModel(t, loadFixture(t, "degraded"), w, h).View().Content)
		lines := strings.Split(plain, "\n")
		if len(lines) != h {
			t.Errorf("%dx%d: %d lines", w, h, len(lines))
		}
		for i, l := range lines {
			if n := ansi.StringWidth(l); n > w {
				t.Errorf("%dx%d: line %d is %d cells", w, h, i+1, n)
			}
		}
	}
}

func TestTooSmall(t *testing.T) {
	for _, size := range [][2]int{{39, 30}, {120, 7}} {
		if got := boardModel(t, loadFixture(t, "mixed"), size[0], size[1]).View().Content; got != "attn: window too small" {
			t.Errorf("%dx%d: %q", size[0], size[1], got)
		}
	}
}

// Agents are cards wherever a column has room for one plus its ▲ and ▼ rows,
// three lines in full and two in zen; in a shorter window, a line each, or, on a
// narrow board, two.
func TestDensity(t *testing.T) {
	tests := []struct {
		w, h    int
		zen     bool
		want    density
		columnH int
	}{
		{200, 50, false, framedCards, 41},
		{120, 32, false, framedCards, 23},
		{80, 24, false, framedCards, 15},
		{80, 23, false, framedCards, 17}, // under 24 rows, no blank rows around the body
		{80, 13, false, framedCards, 7},
		{80, 12, false, lineCards, 6},
		{60, 8, false, lineCards, 2},
		{40, 8, false, barCards, 4}, // a narrow board's two lines, under its one line and the usage
		{120, 32, true, zenCards, 23},
		{80, 12, true, zenCards, 6},
		{80, 11, true, lineCards, 5},
		{60, 8, true, lineCards, 2},
		{40, 8, true, barCards, 5},
	}
	for _, tt := range tests {
		m := boardModel(t, loadFixture(t, "mixed"), tt.w, tt.h)
		if tt.zen {
			m, _ = zenModel(t, loadFixture(t, "mixed"), tt.w, tt.h)
		}
		if d, columnH := m.density(); d != tt.want || columnH != tt.columnH {
			t.Errorf("%dx%d, zen %v: density %d, %d rows a column; want %d, %d", tt.w, tt.h, tt.zen, d, columnH, tt.want, tt.columnH)
		}
	}
}

// At 80×24, a column of many agents shows two whole cards, the rows counting
// those above and below, and the selected one among them however far down
// it is: moving, ! (from another column, then through the column, wrapping),
// and ] in an agent's view, back on the board, each scroll to it.
func TestColumnsScrollByCards(t *testing.T) {
	m := boardModel(t, tenAgents(t), 80, 24)
	// shown is how long each shown Needs you card has been in its state (the
	// last word before its right edge), which tells them apart.
	shown := func(m Model) []string {
		var since []string
		for l := range strings.SplitSeq(ansi.Strip(m.View().Content), "\n") {
			if _, card, ok := strings.Cut(l, "▕ ◆ "); ok {
				card, _, _ = strings.Cut(card, "▏")
				words := strings.Fields(card)
				since = append(since, words[len(words)-1])
			}
		}
		return since
	}
	if got := shown(m); len(got) != 2 {
		t.Fatalf("%d cards in Needs you at 80×24, want 2: %q", len(got), got)
	}
	steps := slices.Concat([]string{"j", "j", "j", "G", "g", "G", "l", "!"}, slices.Repeat([]string{"!"}, 9), []string{"g", "d", "]", "]", "]", "]", "]", "esc"})
	for i, k := range steps {
		if m = press(t, m, k); m.open.id != "" || m.col != 0 {
			continue
		}
		a, _ := m.selected()
		if got := shown(m); !slices.Contains(got, model.FormatSince(testNow.Sub(a.Since))) || len(got) != 2 {
			t.Errorf("after %s (#%d), on %q: the cards shown are %q", k, i+1, a.Title, got)
		}
	}
	if a, _ := m.selected(); a.Title != "q6 planning notes" {
		t.Errorf("back from the agent view on %q, want the sixth agent", a.Title)
	}
	m = press(t, m, "g")
	plain := ansi.Strip(press(t, m, "j", "j", "j").View().Content)
	if !strings.Contains(plain, "▲ 2 more") || !strings.Contains(plain, "▼ 5 more") {
		t.Errorf("the column doesn't say how many more are above and below:\n%s", plain)
	}
}

// One level in, the status bar keeps Esc, the way back, whatever else it
// drops for room: nothing else on screen names it.
func TestStatusBarKeepsEsc(t *testing.T) {
	agentView := func(w int) func(t *testing.T) Model {
		return func(t *testing.T) Model {
			m, _ := openModel(t, cardFixture(t), w, 24, 0, 1)
			return m
		}
	}
	archived := func(w int, keys ...string) func(t *testing.T) Model {
		return func(t *testing.T) Model {
			m, _ := archivedModel(t, w, 24)
			return press(t, m, keys...)
		}
	}
	tests := []struct {
		name string
		make func(t *testing.T) Model
		want string
	}{
		{"the agent view at 60", agentView(60), "esc  board ←"},
		{"the agent view at 80", agentView(80), "esc  board ←"},
		{"Archived at 60, a row selected", archived(60, "j", "j"), "esc  board ←"},
		{"Archived at 80, a row selected", archived(80, "j", "j"), "esc  board ←"},
		{"Archived at 60, a search kept", archived(60, "/", "t", "o", "k", "enter"), "esc  clear"},
		{"Archived at 60, a search typed", archived(60, "/", "t"), "esc clear"},
		{"an agent opened from Archived, before attn has it", func(t *testing.T) Model {
			m, _ := pressCmd(t, archived(80, "j", "j")(t), "d")
			return m
		}, "esc  archived ←"},
	}
	for _, tt := range tests {
		m := tt.make(t)
		if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, tt.want) || ansi.StringWidth(bar) != m.w {
			t.Errorf("%s: %q, want %q in it", tt.name, bar, tt.want)
		}
	}
}

// An empty board where no coding agent is installed says so, and which attn runs;
// once one is, N offers it alone, and the board is as any.
func TestNoneInstalled(t *testing.T) {
	f := empty(t)
	f.Status.Harnesses = []model.HarnessStatus{{ID: "claude", Name: "Claude Code", Missing: true}, {ID: "codex", Name: "Codex", Missing: true}}
	const words = "no coding agent found here: attn shows claude, codex once one is installed"
	for _, w := range []int{60, 100, 160} {
		plain := ansi.Strip(boardModel(t, f, w, 24).View().Content)
		if got := strings.Join(strings.Fields(plain), " "); !strings.Contains(got, words) || strings.Count(plain, "\n") != 23 {
			t.Errorf("at %d cells:\n%s", w, plain)
		}
	}
	f.Status.Harnesses[1].Missing = false
	m := boardModel(t, f, 100, 24)
	if plain := ansi.Strip(m.View().Content); strings.Contains(plain, "no coding agent") {
		t.Errorf("with one installed:\n%s", plain)
	}
	if got := m.startHarnesses(model.HostLocal); !slices.Equal(got, []string{"codex"}) {
		t.Errorf("N offers %q, want codex alone", got)
	}
}

func TestLoadingBeforeData(t *testing.T) {
	m := newModel(t.Context(), &fakeAPI{}, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	m = send(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "loading the board…") || strings.Contains(plain, "nothing needs you") {
		t.Errorf("before any data the board claims to know something:\n%s", plain)
	}
}

// Where you are, in the rule under the top on 24 rows or more: two dashes,
// the path in words, two cells, the title cut with … so at least two dashes
// follow, then dashes to the margin. When the path alone doesn't fit, its
// earlier levels give way to …, then the current level is cut. Under 24 rows
// there is no rule, and the location bar shows the path as chips.
func TestPathRule(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("token refresh, safely ", 8))
	m := pressAll(t, func() Model { m, _ := tabsModel(t, 120, 32, "d", "3"); return m }(), "j", "enter")
	m.open.detail.Agent.Title = long
	got := ansi.Strip(m.pathRule())
	if ansi.StringWidth(got) != 120 || !strings.HasPrefix(got, " ── board › agent › conversation 4c1e2f3a  token refresh, safely token") ||
		!strings.HasSuffix(got, "… ── ") {
		t.Errorf("at 120, a long title: %q", got)
	}

	for _, tt := range []struct {
		w    int
		want string
	}{
		{40, " ── … › conversation 4c1e2f3a  toke… ── "},
		{33, " ── … › conversation 4c1e2f3a ── "},
	} {
		n, _ := tabsModel(t, tt.w, 24, "d", "3")
		n = pressAll(t, n, "j", "enter")
		if got := ansi.Strip(n.pathRule()); got != tt.want {
			t.Errorf("at %d: %q, want %q", tt.w, got, tt.want)
		}
	}

	for _, tt := range []struct {
		room int
		want string
	}{
		{48, "board › archived › agent › conversation 4c1e2f3a"},
		{47, "… › archived › agent › conversation 4c1e2f3a"},
		{43, "… › agent › conversation 4c1e2f3a"},
		{25, "… › conversation 4c1e2f3a"},
		{24, "conversation 4c1e2f3a"},
		{20, "conversation 4c1e2f…"},
	} {
		if got := ansi.Strip(darkPalette().path(tt.room, "board", "archived", "agent", "conversation 4c1e2f3a")); got != tt.want {
			t.Errorf("in %d cells: %q, want %q", tt.room, got, tt.want)
		}
	}

	short, _ := tabsModel(t, 120, 23, "t")
	if lines := strings.Split(stripped(short), "\n"); strings.Contains(stripped(short), "─") || !strings.HasPrefix(lines[appBarRows], "  board  ›  agent   ") {
		t.Errorf("under 24 rows:\n%s", stripped(short))
	}
}
