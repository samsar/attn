package tui

import (
	"fmt"
	"image/color"
	"slices"
	"strings"
	"testing"

	"charm.land/cvt"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// placesFixture is the ten-agent board with four attn-hosted agents first in
// Needs you: one in a tab, one in the board's split (with a long state), one
// detached, and one in a tab with a long folder; the rest, including the
// running one, are adopted, in your own tabs.
func placesFixture(t *testing.T) fixture {
	t.Helper()
	f := tenAgents(t)
	rows := f.Board.Columns[0].Rows
	for i, place := range []model.Place{model.PlaceTab, model.PlaceSplit, "", model.PlaceTab} {
		a := &rows[i]
		a.Terminal, a.Runtime, a.RunID = model.TerminalTmux, model.RuntimeTmux, fmt.Sprintf("r-%012x", i)
		a.Attached, a.AttachedIn = place != "", place
	}
	return f
}

// The board with attn-hosted agents at each golden size (TestLook covers the
// colors in every scheme), at 60, 88, 96 and 100 columns, and as one-line
// cards in a window too short for cards at 100, 120 and 200.
func TestPlacesGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}, {60, 24}, {88, 32}, {96, 32}, {100, 24}, {100, 13}, {120, 13}, {200, 13}} {
		golden(t, fmt.Sprintf("places_%dx%d", size[0], size[1]), boardModel(t, placesFixture(t), size[0], size[1]))
	}
	// The first agent shown in a board's own tab, as another board, or this one
	// on a poll after returning, shows it.
	f := placesFixture(t)
	f.Board.Columns[0].Rows[0].AttachedIn = model.PlaceBoard
	for _, size := range [][2]int{{120, 32}, {160, 40}} {
		golden(t, fmt.Sprintf("places_board_%dx%d", size[0], size[1]), boardModel(t, f, size[0], size[1]))
	}
}

// Where an attn-hosted agent is, in each form: the tab, split or board's tab
// a terminal shows it in, plainly attached when the daemon doesn't say
// which, or detached; nothing for an adopted agent, whatever its terminal.
func TestPlaceWords(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	hosted := model.Agent{Runtime: model.RuntimeTmux, Terminal: model.TerminalTmux, RunID: "r-0123456789ab"}
	at := func(a model.Agent, attached bool, in model.Place) model.Agent {
		a.Attached, a.AttachedIn = attached, in
		return a
	}
	adopted := model.Agent{Terminal: model.TerminalITerm2, Attached: true, AttachedIn: model.PlaceTab}
	tests := []struct {
		name        string
		a           model.Agent
		long, short string
	}{
		{"in a tab", at(hosted, true, model.PlaceTab), "attached in a tab", "in a tab"},
		{"in the split", at(hosted, true, model.PlaceSplit), "attached in a split", "in a split"},
		{"in a board's own tab", at(hosted, true, model.PlaceBoard), "attached in a board", "in a board"},
		{"detached", at(hosted, false, ""), "detached", "detached"},
		{"attached, the daemon saying no more", at(hosted, true, ""), "attached", "attached"},
		{"attached somewhere this board doesn't know", at(hosted, true, "window"), "attached", "attached"},
		{"adopted", adopted, "", ""},
	}
	for _, tt := range tests {
		for form, want := range map[placeForm]string{longPlace: tt.long, shortPlace: tt.short, noPlace: ""} {
			if got := ansi.Strip(m.place(tt.a, form)); got != want {
				t.Errorf("%s, form %d: %q, want %q", tt.name, form, got, want)
			}
		}
	}
}

// A card's folder line holds the folder and, on the right, where an
// attn-hosted agent is: by width alone where it leaves every folder 8 cells,
// in full from 33 cells of text (148 columns, four columns), short from 24
// (112); below that, short on each card whose folder it leaves 5 cells
// (atla…), or whole, and none on the others. A folder too long is cut, never
// the place; an adopted agent's folder takes the whole line.
func TestFolderLine(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	hosted := model.Agent{Folder: "curio", Runtime: model.RuntimeTmux, Terminal: model.TerminalTmux, RunID: "r-0123456789ab", Attached: true, AttachedIn: model.PlaceSplit}
	in := func(a model.Agent, folder string, attached bool, place model.Place) model.Agent {
		a.Folder, a.Attached, a.AttachedIn = folder, attached, place
		return a
	}
	long := in(hosted, "atlas-platform-services", true, model.PlaceSplit)
	tab := in(hosted, long.Folder, true, model.PlaceTab)
	detached := in(hosted, long.Folder, false, "")
	adopted := long
	adopted.Runtime, adopted.RunID, adopted.Attached, adopted.AttachedIn = "", "", false, ""
	tests := []struct {
		name string
		a    model.Agent
		w    int
		want string
	}{
		{"in full", hosted, 36, "   curio        attached in a split "},
		{"in a tab in full, beside a long folder", tab, 36, "   atlas-platfo…  attached in a tab "},
		{"detached in full", in(hosted, "curio", false, ""), 36, "   curio                   detached "},
		{"attached in full, the daemon saying no more", in(hosted, "curio", true, ""), 36, "   curio                   attached "},
		{"in full, at its narrowest", long, 33, "   atlas-p…  attached in a split "},
		{"short", long, 32, "   atlas-platform-…  in a split "},
		{"short, at 120 columns", long, 26, "   atlas-pla…  in a split "},
		{"detached, the folder cut less", detached, 26, "   atlas-platf…  detached "},
		{"short, at 112 columns", hosted, 24, "   curio     in a split "},
		{"in a tab at 120 columns, a folder that fits whole", in(hosted, "curio", true, model.PlaceTab), 26, "   curio         in a tab "},
		{"short at 100 columns, the folder cut to 5 cells", long, 21, "   atla…  in a split "},
		{"in a tab at 100 columns, the folder cut less", tab, 21, "   atlas-…  in a tab "},
		{"in a tab at 96 columns", tab, 20, "   atlas…  in a tab "},
		{"none at 96 columns, the folder left 4 cells", hosted, 20, "   curio            "},
		{"short at 96 columns, a folder that fits whole", in(hosted, "api", true, model.PlaceSplit), 20, "   api   in a split "},
		{"detached at 88 columns, a folder that fits whole", in(hosted, "attn", false, ""), 18, "   attn  detached "},
		{"none at 88 columns", detached, 18, "   atlas-platfor… "},
		{"in a tab at 80 columns, a folder that fits whole", in(hosted, "ui", true, model.PlaceTab), 16, "   ui  in a tab "},
		{"none at 80 columns", in(hosted, "api", true, model.PlaceTab), 16, "   api          "},
		{"adopted", adopted, 26, "   atlas-platform-servic… "},
		{"adopted at 96 columns", in(adopted, "api", false, ""), 20, "   api              "},
	}
	for _, tt := range tests {
		if got := ansi.Strip(m.folderLine(tt.a, tt.w)); got != tt.want {
			t.Errorf("%s, %d cells: %q, want %q", tt.name, tt.w, got, tt.want)
		}
	}
}

// At every card width, a folder line is as wide as its card and shows the
// folder, whole or cut with …, then, at least two cells on, where an
// attn-hosted agent is, against the margin: in full from 33 cells of text
// (148 columns), on every card from 21 (100). Nothing overlaps.
func TestFolderLineAtEveryWidth(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	places := []struct {
		attached bool
		in       model.Place
	}{{true, model.PlaceTab}, {true, model.PlaceSplit}, {true, model.PlaceBoard}, {false, ""}, {true, ""}}
	for _, folder := range []string{"ui", "attn", "curio", "atlas-platform-services"} {
		for _, p := range places {
			a := model.Agent{Folder: folder, Runtime: model.RuntimeTmux, Terminal: model.TerminalTmux, RunID: "r-0123456789ab", Attached: p.attached, AttachedIn: p.in}
			for w := 12; w <= 46; w++ {
				checkFolderLine(t, a, w, ansi.Strip(m.folderLine(a, w)))
			}
		}
	}
}

// checkFolderLine checks line, a's folder line in w cells.
func checkFolderLine(t *testing.T, a model.Agent, w int, line string) {
	t.Helper()
	if got := ansi.StringWidth(line); got != w || !strings.HasSuffix(line, cardMargin) {
		t.Errorf("%s at %d cells: %q, %d cells, want %d ending in the margin", a.Folder, w, line, got, w)
		return
	}
	text, place := strings.TrimSuffix(line, cardMargin), ""
	for _, form := range []placeForm{longPlace, shortPlace} {
		if words := placeWords(a, form, "split"); strings.HasSuffix(text, placeGap+words) {
			text, place = strings.TrimSuffix(text, words), words
			break
		}
	}
	folder := strings.TrimSpace(text)
	cutFolder := strings.HasSuffix(folder, "…") && strings.HasPrefix(a.Folder, strings.TrimSuffix(folder, "…"))
	switch {
	case !strings.HasPrefix(text, strings.Repeat(" ", cardIndent)+folder):
		t.Errorf("%s at %d cells: %q, the folder not at the indent", a.Folder, w, line)
	case folder != a.Folder && !cutFolder:
		t.Errorf("%s at %d cells: %q, the folder neither whole nor cut", a.Folder, w, line)
	case w >= 21 && place == "":
		t.Errorf("%s at %d cells: %q, no place", a.Folder, w, line)
	case w >= 33 && place != placeWords(a, longPlace, "split"):
		t.Errorf("%s at %d cells: %q, want the place in full", a.Folder, w, line)
	}
}

// A card's right edge stacks its status against the margin: time in state,
// where it is, and its context, at each width from 100 columns (where every
// card shows where) to 200.
func TestCardStatusColumn(t *testing.T) {
	m := boardModel(t, placesFixture(t), 160, 40)
	for _, columns := range []int{200, 160, 148, 147, 120, 112, 111, 100} {
		w := (columns-8)/4 - 2
		for _, a := range m.board.Columns[0].Rows[:4] {
			for i, l := range m.cardBody(a, w, cardLines, false) {
				l = ansi.Strip(l)
				if text := strings.TrimSuffix(l, cardMargin); text == l || strings.HasSuffix(text, " ") {
					t.Errorf("%d columns, %q, line %d: %q, want it to end against the margin", columns, a.Title, i+1, l)
				}
			}
		}
	}
}

// A one-line card shows where an attn-hosted agent is after its title, in the
// widest form leaving the title 12 cells beside its context: none under 42
// cells of text (four columns of 160), short from 42, in full from 51. The
// title is cut for it, never the place, and a title that fits keeps the
// place two cells after it, not at the right edge as cards do.
func TestOneLinePlace(t *testing.T) {
	m := boardModel(t, placesFixture(t), 200, 13)
	split := m.board.Columns[0].Rows[1]
	split.Detail, split.Context = "turn done", &model.Context{UsedPercent: 70}
	for w, want := range map[int]string{
		42: "▏ ◆ review the parser fix …  ctx 70%  10m ",
		43: "▏ ◆ review the …  in a split  ctx 70%  10m ",
		52: "▏ ◆ review the …  attached in a split  ctx 70%  10m ",
		60: "▏ ◆ review the parser f…  attached in a split  ctx 70%  10m ",
		80: "▏ ◆ review the parser fix round  attached in a split          ctx ━━━━ 70%  10m ",
	} {
		if got := ansi.Strip(m.lineCard(split, w, false)); got != want {
			t.Errorf("%d cells: %q, want %q", w, got, want)
		}
	}
	adopted := m.board.Columns[0].Rows[5]
	if got := ansi.Strip(m.lineCard(adopted, 60, false)); strings.Contains(got, "attached") || strings.Contains(got, "detached") {
		t.Errorf("an adopted agent: %q, want no place", got)
	}
}

// Where an attn-hosted agent is shows in cyan while a terminal shows it and
// faint once none does, on a card and on the selected card, in every scheme;
// the cyan contrasts at least 4.5:1 on both.
func TestPlaceColors(t *testing.T) {
	m := boardModel(t, placesFixture(t), 160, 40)
	for _, pal := range []palette{darkPalette(), lightPalette(), autoPalette(hex("#0d1117")), autoPalette(hex("#ffffff"))} {
		m.pal = pal
		for _, bg := range []color.Color{pal.raised, pal.selected} {
			if r := contrast(pal.cyan, bg); r < 4.5 {
				t.Errorf("cyan %v on %v: %.2f:1, want 4.5:1 at least", pal.cyan, bg, r)
			}
		}
		screen := emulate(m.View().Content, m.w, m.h)
		for text, want := range map[string]color.Color{"attached in a tab": pal.cyan, "attached in a split": pal.cyan, "detached": pal.faint} {
			if s := styleOf(t, screen, rowOf(t, screen, text), text); !sameColor(s.Fg, want) {
				t.Errorf("%q in %v, want %v", text, s.Fg, want)
			}
		}
	}
}

// rowOf is the first row of screen that holds text.
func rowOf(t *testing.T, screen *cvt.Emulator, text string) int {
	t.Helper()
	for y := range screen.Height() {
		var row strings.Builder
		for x := range screen.Width() {
			if c := screen.CellAt(x, y); c != nil {
				row.WriteString(c.Content)
			}
		}
		if strings.Contains(row.String(), text) {
			return y
		}
	}
	t.Fatalf("no row holds %q", text)
	return 0
}

// contrast is the WCAG contrast ratio of a and b.
func contrast(a, b color.Color) float64 {
	la, lb := luminance(a), luminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// The place follows the daemon: a board fetched after a terminal attached
// says where, and after it detached, detached.
func TestPlaceFollowsTheBoard(t *testing.T) {
	f := placesFixture(t)
	m := boardModel(t, f, 160, 40)
	moved := func(attached bool, in model.Place) Model {
		next := f.Board
		next.Columns = slices.Clone(f.Board.Columns)
		next.Columns[0].Rows = slices.Clone(f.Board.Columns[0].Rows)
		next.Columns[0].Rows[2].Attached, next.Columns[0].Rows[2].AttachedIn = attached, in
		next.Seq++
		return send(t, m, dataMsg{board: next, status: f.Status, at: testNow})
	}
	card := func(m Model) string {
		return strings.Split(ansi.Strip(m.card(m.board.Columns[0].Rows[2], 38, framedCards, false)), "\n")[2]
	}
	if got := card(m); got != "▕   curio                   detached ▏" {
		t.Fatalf("before: %q", got)
	}
	for _, tt := range []struct {
		attached bool
		in       model.Place
		want     string
	}{
		{true, model.PlaceTab, "▕   curio          attached in a tab ▏"},
		{true, model.PlaceSplit, "▕   curio        attached in a split ▏"},
		{true, model.PlaceBoard, "▕   curio        attached in a board ▏"},
		{false, "", "▕   curio                   detached ▏"},
	} {
		if got := card(moved(tt.attached, tt.in)); got != tt.want {
			t.Errorf("attached %v in %q: %q, want %q", tt.attached, tt.in, got, tt.want)
		}
	}
}
