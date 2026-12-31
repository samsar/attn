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

// narrowPages is an agent's page on each tab, on a conversation opened from one and on
// a piece of background work.
func narrowPages() []slimScreen {
	tab := func(ks ...string) func(t *testing.T, w, h int) Model {
		return func(t *testing.T, w, h int) Model {
			m, _ := tabsModel(t, w, h, ks...)
			return m
		}
	}
	return []slimScreen{
		{name: "overview", at: tab("d")},
		{name: "overview_finished", at: func(t *testing.T, w, h int) Model {
			m, _ := finishedModel(t, w, h, finishedFacts())
			return m
		}},
		{name: "overview_proposal", at: func(t *testing.T, w, h int) Model {
			m, _ := proposalsModel(t, w, h, proposalsFor)
			return m
		}},
		{name: "transcript", at: tab("t")},
		{name: "transcript_found", at: func(t *testing.T, w, h int) Model {
			m, _ := foundCommas(t, w, h, "enter")
			return m
		}},
		{name: "conversations", at: tab("d", "3")},
		{name: "conversation", at: tab("d", "3", "j", "enter")},
		{name: "events", at: tab("d", "4")},
		{name: "background", at: func(t *testing.T, w, h int) Model {
			m, _ := workModel(t, w, h, "d", "5")
			return m
		}},
		{name: "work", at: func(t *testing.T, w, h int) Model {
			m, _ := workModel(t, w, h, "d", "5", "j", "enter")
			return m
		}},
	}
}

// Each at the size of the phone with its keyboard up, and on a short screen; the three
// tables are TestSlimTableGolden's.
func TestNarrowAgentGolden(t *testing.T) {
	for _, s := range narrowPages() {
		if slices.Contains([]string{"conversations", "events", "background"}, s.name) {
			continue
		}
		for _, h := range []int{phoneH, 18} {
			name := fmt.Sprintf("narrow_agent_%s_%dx%d", s.name, phoneW, h)
			t.Run(name, func(t *testing.T) {
				m := s.at(t, phoneW, h)
				golden(t, name, m)
				fitsTheWindow(t, m)
			})
		}
	}
}

// Every page fits from 40 columns to 59, whatever the height, with where it is on its
// first line and a way out on its last.
func TestNarrowAgentSweep(t *testing.T) {
	for _, s := range narrowPages() {
		t.Run(s.name, func(t *testing.T) {
			m := s.at(t, phoneW, phoneH)
			for w := minWidth; w < narrowWidth; w++ {
				for _, h := range []int{minHeight, 12, 18, 24, phoneH, 60} {
					at := resized(t, m, w, h)
					fitsTheWindow(t, at)
					lines := frame(at)
					if !strings.Contains(lines[0], ansi.Truncate(at.openTitle(), 9, "")) {
						t.Errorf("%dx%d: the first line is %q", w, h, lines[0])
					}
					if last := lines[len(lines)-1]; !strings.Contains(last, "esc") {
						t.Errorf("%dx%d: the last line is %q", w, h, last)
					}
					if !at.open.drilled() {
						if strip := lines[at.bodyTop()]; !strings.Contains(strip, "Overview") || !strings.Contains(strip, "Work") && !strings.Contains(strip, "Background") {
							t.Errorf("%dx%d: the strip is %q", w, h, strip)
						}
					}
				}
			}
		})
	}
}

func (m Model) openTitle() string {
	a, _ := m.openAgentNow()
	return a.Title
}

// → and ← go along the tabs and stop at the ends; h and l keep what they do. In a
// conversation opened from one, and from 60 columns, the arrows do nothing. A key of
// yours on an arrow is yours.
func TestNarrowTabArrows(t *testing.T) {
	m, _ := tabsModel(t, phoneW, phoneH, "d")
	go1 := func(k string, want agentTab) {
		t.Helper()
		if m = pressAll(t, m, k); m.open.tab != want {
			t.Errorf("%s: tab %d, want %d", k, m.open.tab, want)
		}
	}
	go1("left", tabOverview)
	for _, want := range []agentTab{tabTranscript, tabConversations, tabEvents, tabBackground, tabBackground} {
		go1("right", want)
	}
	go1("left", tabEvents)
	go1("l", tabTranscript)
	go1("h", tabTranscript)
	go1("right", tabConversations)
	if !m.open.conversations.have {
		t.Error("the arrow showed the tab and didn't read it")
	}
	m = pressAll(t, m, "j", "enter")
	if !m.open.drilled() {
		t.Fatal("no conversation opened")
	}
	if at := pressAll(t, m, "right"); !at.open.drilled() || at.open.tab != tabConversations {
		t.Errorf("→ in a conversation: tab %d", at.open.tab)
	}
	if m = pressAll(t, m, "esc"); m.open.drilled() || m.open.tab != tabConversations {
		t.Error("esc didn't go back to the conversations")
	}
	wide := resized(t, m, narrowWidth, phoneH)
	if at := pressAll(t, wide, "right"); at.open.tab != tabConversations {
		t.Errorf("→ at %d columns: tab %d", narrowWidth, at.open.tab)
	}
	yours := withKeys(t, m, yourKeys(map[string][]string{keys.OverviewTab: {"right"}}))
	if at := pressAll(t, yours, "right"); at.open.tab != tabOverview {
		t.Errorf("your →: tab %d", at.open.tab)
	}
	if last := frame(yours)[phoneH-1]; strings.Contains(last, "←→") {
		t.Errorf("the last line names arrows that aren't the tabs': %q", last)
	}
	// Typing a search, they move in it.
	typing := pressAll(t, m, "2", "/", "a", "left", "b")
	if typing.open.tab != tabTranscript || !strings.Contains(frame(typing)[phoneH-1], "ba") {
		t.Errorf("← in a search: tab %d, %q", typing.open.tab, frame(typing)[phoneH-1])
	}
}

// A tap on a tab's name, or beside it, shows it; the wheel scrolls the Overview and
// goes through a transcript; a tap on a record selects it and on the selected one shows
// the whole of its output. mouse: off keeps all of it off.
func TestNarrowAgentTaps(t *testing.T) {
	for _, h := range []int{18, phoneH} {
		m, _ := finishedModel(t, phoneW, h, finishedFacts())
		if m.View().MouseMode != tea.MouseModeCellMotion {
			t.Fatal("the page doesn't take the mouse")
		}
		if at := wheel(t, m, 5, h/2, tea.MouseWheelDown); at.open.scroll != wheelLines {
			t.Errorf("%d rows: the wheel scrolled the Overview %d", h, at.open.scroll)
		}
		if at := click(t, m, "began as"); stripped(at) != stripped(m) {
			t.Errorf("%d rows: a tap on the Overview acts", h)
		}
		m, _ = tabsModel(t, phoneW, h, "d")
		for i, name := range []string{"Transcript", "Chats", "Events", "Work", "Overview"} {
			x, y := cellOf(t, m, name)
			at := click(t, m, name)
			if want := agentTab((i + 1) % len(tabs)); at.open.tab != want {
				t.Errorf("%d rows: a tap on %s: tab %d", h, name, at.open.tab)
			}
			next, cmd := m.Update(tea.MouseClickMsg{X: x + len(name), Y: y, Button: tea.MouseLeft})
			if beside := settle(t, next.(Model), cmd); beside.open.tab != at.open.tab {
				t.Errorf("%d rows: a tap beside %s: tab %d", h, name, beside.open.tab)
			}
			off := withMouse(m, model.MouseOff)
			if next, _ := off.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}); off.View().MouseMode != tea.MouseModeNone || next.(Model).open.tab != m.open.tab {
				t.Errorf("%d rows: mouse: off, and a tap on %s acts", h, name)
			}
			m = at
		}
		m = pressAll(t, m, "2")
		end := m.open.transcript.sel
		if at := wheel(t, m, 5, h/2, tea.MouseWheelUp); stripped(at) == stripped(m) {
			t.Errorf("%d rows: the wheel doesn't move the transcript", h)
		}
		if m = click(t, m, "Done: a trailing"); m.open.transcript.sel == end || !strings.Contains(slimLine(m), "Done: a trailing") {
			t.Errorf("%d rows: a tap on a record selected %q", h, slimLine(m))
		}
	}
	m, _ := tabsModel(t, phoneW, phoneH, "t")
	m = click(t, m, "Read(internal")
	if m = click(t, m, "Read(internal"); strings.Contains(stripped(m), "+59 lines") {
		t.Errorf("a second tap left the output folded:\n%s", stripped(m))
	}
}

func slimLine(m Model) string { _, l := slimBar(m); return l }

// The last of the Overview can be reached, and the whole of its runtime is there.
func TestNarrowOverviewEnds(t *testing.T) {
	for _, h := range []int{minHeight, 18, phoneH} {
		m, a := finishedModel(t, phoneW, h, finishedFacts())
		for range 100 {
			m = press(t, m, "j")
		}
		if m.open.scroll != m.maxScroll() || !strings.Contains(stripped(m), "╰──") || strings.Contains(stripped(m), "▼") {
			t.Errorf("%d rows: scrolled %d of %d:\n%s", h, m.open.scroll, m.maxScroll(), stripped(m))
		}
		text := ansi.Strip(strings.Join(m.narrowOverview(a, phoneW-2), "\n"))
		for _, want := range []string{"model", "context", "folder", "host", "started", "process", "running"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d rows: the Overview lacks %q:\n%s", h, want, text)
			}
		}
	}
}

// A title the first line cuts is whole at the top of the Overview, and one that fits
// isn't said twice.
func TestNarrowAgentTitle(t *testing.T) {
	const long = "make the token refresh safe when two tabs both see an expired one"
	for title, twice := range map[string]bool{"short one": false, long: true} {
		f := loadFixture(t, "mixed")
		f.Board.Columns[0].Rows[0].Title = title
		m, _ := openModelWith(t, f, phoneW, phoneH, 0, 0, nil)
		body := strings.Join(frame(m)[m.bodyTop():], " ")
		if got := strings.Contains(strings.Join(strings.Fields(body), " "), title); got != twice {
			t.Errorf("%q in the page: %v\n%s", title, got, stripped(m))
		}
	}
}

// Crossing 60 columns and back keeps the tab, the row and the record.
func TestCrossingNarrowKeepsThePage(t *testing.T) {
	for _, s := range narrowPages() {
		m := s.at(t, phoneW, phoneH)
		if s.name != "overview" {
			m = pressAll(t, m, "k")
		}
		back := resized(t, resized(t, m, 120, phoneH), phoneW, phoneH)
		if back.open.tab != m.open.tab || back.open.drilled() != m.open.drilled() || slimLine(back) != slimLine(m) {
			t.Errorf("%s: back on tab %d, %q; was on %d, %q", s.name, back.open.tab, slimLine(back), m.open.tab, slimLine(m))
		}
	}
}

// A kept search of a transcript leaves the way out on the last line: how many matches
// are in tool calls goes first, then the end of its words, never the count.
func TestNarrowKeptFind(t *testing.T) {
	m, _ := foundCommas(t, phoneW, phoneH, "enter")
	for w := minWidth; w < narrowWidth; w++ {
		at := resized(t, m, w, phoneH)
		last := frame(at)[phoneH-1]
		if !strings.Contains(last, "esc") || !strings.Contains(last, "/comma · 1 of 4") {
			t.Errorf("%d columns: %q", w, last)
		}
		at.open.transcript.find.found.Total = 12345
		at.open.transcript.find.search.box = newField(strings.Repeat("a long search ", 5), maxSearchRunes)
		if last := frame(at)[phoneH-1]; !strings.Contains(last, "esc") || !strings.Contains(last, "…") || !strings.Contains(last, " of 12345") {
			t.Errorf("%d columns, a long search: %q", w, last)
		}
	}
}
