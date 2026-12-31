package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// chiefProposes has the chief ask you something, say something, and propose two things.
func chiefProposes(api *fakeAPI) {
	api.chief = sayingChief(true)
	withProposals(api, proposalsFor(api.f.Board.Columns[0].Rows[1])[:2])
}

// narrowChiefPages are the chief's view and what is one level into it, and the pages of
// the library and Search that are no agent's.
func narrowChiefPages() []slimScreen {
	tree := func(on string, setup ...func(*fakeAPI)) func(t *testing.T, w, h int) Model {
		return func(t *testing.T, w, h int) Model {
			m, _ := tasksModel(t, tasksFixture(), w, h, setup...)
			if on != "" {
				m = onItem(t, m, on)
			}
			return m
		}
	}
	desk := func(setup ...func(*fakeAPI)) func(t *testing.T, w, h int) Model {
		return func(t *testing.T, w, h int) Model {
			m, _ := deskModel(t, w, h, setup...)
			return deskOpen(t, m)
		}
	}
	return []slimScreen{
		{name: "chief", at: tree("")},
		{name: "chief_task", at: tree("find the importer's leak")},
		{name: "chief_proposals", at: tree("", chiefProposes)},
		{name: "chief_none", at: func(t *testing.T, w, h int) Model {
			m, _ := tasksModel(t, model.Tasks{}, w, h)
			return m
		}},
		{name: "task", at: func(t *testing.T, w, h int) Model {
			m, _ := taskOpen(t, "find the importer's leak", w, h)
			return m
		}},
		{name: "task_failed", at: func(t *testing.T, w, h int) Model {
			m, _ := taskOpen(t, "upgrade the formatter", w, h)
			return m
		}},
		{name: "desk", at: desk()},
		{name: "desk_ended", at: desk(deskEnds)},
		{name: "library_item", at: func(t *testing.T, w, h int) Model {
			m, _ := libraryModel(t, linkless(t, libraryFiles(t)), w, h, "enter")
			return m
		}},
		{name: "search_alone", at: func(t *testing.T, w, h int) Model {
			m, _ := foundCommas(t, w, h, "G", "enter")
			return m
		}},
	}
}

func TestNarrowChiefGolden(t *testing.T) {
	for _, s := range narrowChiefPages() {
		for _, h := range []int{phoneH, 18} {
			name := fmt.Sprintf("narrow_%s_%dx%d", s.name, phoneW, h)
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
func TestNarrowChiefSweep(t *testing.T) {
	where := map[string]string{"chief": "chief", "task": "find the", "task_failed": "upgrade the", "desk": "desk", "library_item": "Comments", "search_alone": "untitled"}
	for _, s := range narrowChiefPages() {
		t.Run(s.name, func(t *testing.T) {
			m := s.at(t, phoneW, phoneH)
			first, ok := where[s.name]
			if !ok {
				first, _, _ = strings.Cut(s.name, "_")
			}
			for w := minWidth; w < narrowWidth; w++ {
				for _, h := range []int{minHeight, 12, 18, 24, phoneH, 60} {
					at := resized(t, m, w, h)
					fitsTheWindow(t, at)
					lines := frame(at)
					if !strings.Contains(lines[0], first) {
						t.Errorf("%dx%d: the first line is %q", w, h, lines[0])
					}
					if last := lines[len(lines)-1]; !strings.Contains(last, "esc") {
						t.Errorf("%dx%d: the last line is %q", w, h, last)
					}
				}
			}
		})
	}
}

// A tap on a row of the list shows its card, a second or one on the card opens its
// task's page, and one on an answer gives it, but not as the view opens; mouse: off
// keeps it off. The keys go where they do on a wide
// screen.
func TestNarrowCardsTaps(t *testing.T) {
	m, _ := tasksModel(t, tasksFixture(), phoneW, phoneH)
	if m.View().MouseMode != tea.MouseModeCellMotion {
		t.Fatal("the chief's view doesn't take the mouse")
	}
	const row = "● fix the flaky import test"
	at := click(t, m, row)
	if got := selectedItem(at); got != "fix the flaky import test" {
		t.Fatalf("a tap selected %q", got)
	}
	next, _ := at.Update(tea.MouseClickMsg{X: 10, Y: at.bodyTop() + 3, Button: tea.MouseLeft})
	if in := next.(Model); in.chiefIn != chiefTask || in.task.id != "t-000000000012" {
		t.Errorf("a tap on the card: level %d, task %q", in.chiefIn, in.task.id)
	}
	asks, api := tasksModel(t, tasksFixture(), phoneW, phoneH, chiefProposes)
	x, y := cellOf(t, asks, "The next one")
	tap := tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}
	early := asks
	early.deck.fresh = true
	if _, cmd := early.Update(tap); cmd != nil {
		t.Error("a tap answers as the view opens")
	}
	next, cmd := asks.Update(tap)
	settle(t, next.(Model), cmd)
	if len(api.lineAnswers) != 1 || !strings.HasSuffix(api.lineAnswers[0], "The next one") {
		t.Errorf("a tap on an answer gave %q", api.lineAnswers)
	}
	off := withMouse(at, model.MouseOff)
	_, y = cellOf(t, off, row)
	if next, _ := off.Update(tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseLeft}); off.View().MouseMode != tea.MouseModeNone || next.(Model).chiefIn != chiefCards {
		t.Error("mouse: off, and a tap acts")
	}
	if up := wheel(t, at, 10, y, tea.MouseWheelUp); selectedItem(up) != "find the importer's leak" {
		t.Errorf("the wheel went to %q", selectedItem(up))
	}
	if in := click(t, at, row); in.chiefIn != chiefTask || in.task.id != "t-000000000012" {
		t.Errorf("a second tap: level %d, task %q", in.chiefIn, in.task.id)
	}
	if in := pressAll(t, at, "g"); in.chiefIn != chiefTask {
		t.Errorf("g: level %d", in.chiefIn)
	}
	if in := pressAll(t, at, "d"); in.chiefIn != chiefDesk {
		t.Errorf("d: level %d", in.chiefIn)
	}
}

// A task's page, the desk's and a library file scroll to their ends, by the keys and the
// wheel, with nothing kept in view.
func TestNarrowPagesScroll(t *testing.T) {
	ends := map[string]string{"task": "opus-5-5", "desk": "attn attach chief", "library_item": "short as it can be"}
	for _, s := range narrowChiefPages() {
		end, ok := ends[s.name]
		if !ok {
			continue
		}
		for _, h := range []int{minHeight, 18, phoneH} {
			m := s.at(t, phoneW, h)
			by := map[string]func(Model) Model{
				"j":         func(m Model) Model { return press(t, m, "j") },
				"the wheel": func(m Model) Model { return wheel(t, m, 10, h/2, tea.MouseWheelDown) },
			}
			for name, down := range by {
				at := m
				for range 100 {
					at = down(at)
				}
				if screen := stripped(at); !strings.Contains(screen, end) || strings.Contains(screen, "▼") {
					t.Errorf("%s, %d rows, %s: the end doesn't show:\n%s", s.name, h, name, screen)
				}
				if up := press(t, at, "home"); stripped(up) != stripped(m) {
					t.Errorf("%s, %d rows: home doesn't go to the top:\n%s", s.name, h, stripped(up))
				}
			}
		}
	}
	long, _ := libraryModel(t, linkless(t, libraryFiles(t)), phoneW, 18, "enter")
	long.library.read.text = strings.Repeat("one more thing to know\n\n", 40) + "the very last word"
	if long = press(t, long, "G"); !strings.Contains(stripped(long), "the very last word") {
		t.Errorf("the end of a long library file doesn't show:\n%s", stripped(long))
	}
	m, _ := deskModel(t, phoneW, 18)
	m = deskOpen(t, m)
	if at := wheel(t, m, 10, 9, tea.MouseWheelDown); at.desk.start != wheelLines {
		t.Errorf("the wheel scrolled the desk's page %d", at.desk.start)
	}
}

// A tap selects an earlier desk on the desk's page, and a second asks whether to resume
// it.
func TestNarrowDeskTaps(t *testing.T) {
	m, _ := deskModel(t, phoneW, phoneH)
	m = deskOpen(t, m)
	if m = click(t, m, "“summarize what"); m.desk.row != 1 || m.resuming != nil {
		t.Fatalf("a tap: row %d, asking %v", m.desk.row, m.resuming != nil)
	}
	if m = click(t, m, "“summarize what"); m.resuming == nil {
		t.Error("a second tap doesn't ask")
	}
}

// Of a page's title the first line cuts, the whole is at its top; one that fits isn't
// said twice.
func TestNarrowPageTitles(t *testing.T) {
	const long = "make the importer read its batches without keeping every one of them"
	for title, whole := range map[string]bool{"short one": false, long: true} {
		tasks := tasksFixture()
		tasks.Requests[1].Tasks[0].Title = title
		m, _ := tasksModel(t, tasks, phoneW, phoneH)
		m = pressAll(t, onItem(t, m, title), "g")
		read, _ := libraryModel(t, linkless(t, libraryFiles(t)), phoneW, phoneH, "enter")
		read.library.read.item.Title = title
		for name, m := range map[string]Model{"a task's page": m, "a library file": read} {
			lines := frame(m)
			body := strings.Join(strings.Fields(strings.Join(lines[m.bodyTop():], " ")), " ")
			if strings.Contains(body, title) != whole || !strings.Contains(lines[0], ansi.Truncate(title, 9, "")) {
				t.Errorf("%s, %q:\n%s", name, title, stripped(m))
			}
		}
	}
}

// Why a library file can't be read now shows with the text there was, and on the last
// line wherever the page is scrolled.
func TestNarrowItemUnread(t *testing.T) {
	m, _ := libraryModel(t, linkless(t, libraryFiles(t)), phoneW, phoneH, "enter")
	m.library.read.err = cleanErr(errors.New("open comments.md: permission denied"))
	lines := frame(m)
	if s := stripped(m); !strings.Contains(s, "permission denied") || !strings.Contains(s, "Prefer none") || !strings.Contains(lines[phoneH-1], "can't read it now") {
		t.Errorf("it lacks why:\n%s", s)
	}
}

// A conversation no agent had takes taps under its line, which has as many rows as the
// tabs would.
func TestNarrowSearchAloneTaps(t *testing.T) {
	for _, h := range []int{18, phoneH} {
		m, _ := foundCommas(t, phoneW, h, "G", "enter")
		was := m.said.read.sel
		if m = click(t, m, "I'll look at the parser"); m.said.read.sel == was || !strings.Contains(slimLine(m), "I'll look") {
			t.Errorf("%d rows: a tap selected %q", h, slimLine(m))
		}
		// The blank line over the reply is the reply's: a line off, it would be the prompt's.
		prompt := click(t, m, "› Make the widget")
		x, y := cellOf(t, prompt, "I'll look at the parser")
		next, _ := prompt.Update(tea.MouseClickMsg{X: x, Y: y - 1, Button: tea.MouseLeft})
		if got := next.(Model).said.read.sel; prompt.said.read.sel == m.said.read.sel || got != m.said.read.sel {
			t.Errorf("%d rows: a tap a line over the reply selected %v", h, got)
		}
		if at := wheel(t, m, 5, h-3, tea.MouseWheelUp); at.said.read.following {
			t.Errorf("%d rows: the wheel follows", h)
		}
	}
}

// Crossing 60 columns and back keeps the page and what is selected on it.
func TestCrossingNarrowKeepsTheChief(t *testing.T) {
	for _, s := range narrowChiefPages() {
		m := s.at(t, phoneW, phoneH)
		if s.name != "library_item" {
			m = press(t, m, "j")
		}
		back := resized(t, resized(t, m, 120, phoneH), phoneW, phoneH)
		if back.chiefIn != m.chiefIn || back.chiefRow != m.chiefRow || back.desk.row != m.desk.row || slimLine(back) != slimLine(m) {
			t.Errorf("%s: back at row %d, %q; was at %d, %q", s.name, back.chiefRow, slimLine(back), m.chiefRow, slimLine(m))
		}
	}
}
