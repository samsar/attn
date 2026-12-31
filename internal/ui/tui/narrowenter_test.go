package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// enterKinds make an agent each kind Enter tells apart.
var enterKinds = []struct {
	name  string
	make  func(a *model.Agent)
	reads bool   // on a narrow screen Enter opens its transcript
	hint  string // Enter's on a wide screen, and on a narrow one where it doesn't read
}{
	{"your own session, in iTerm2", func(a *model.Agent) { a.Terminal = model.TerminalITerm2 }, true, "go to its iTerm2 tab ↗"},
	{"your own, in a terminal attn can't switch", func(a *model.Agent) { a.Terminal = "" }, true, "where is it"},
	{"hosted, open nowhere", func(a *model.Agent) { host(a, false, "") }, false, "open here"},
	{"hosted, open in a tab", func(a *model.Agent) { host(a, true, model.PlaceTab) }, true, "go to it ↗"},
	{"hosted, open in another board", func(a *model.Agent) { host(a, true, model.PlaceBoard) }, true, "go to it ↗"},
	{"hosted, in the split beside the board", func(a *model.Agent) { host(a, true, model.PlaceSplit) }, false, "zoom"},
	{"background, shown by nothing", func(a *model.Agent) { a.Kind, a.Terminal = model.KindBackground, "" }, false, "how to open it"},
	{"background, shown in a hosted tab", func(a *model.Agent) {
		a.Kind, a.Terminal = model.KindBackground, ""
		a.ShownBy = &model.ShownBy{RunID: "r-0123456789ab", Attached: true, AttachedIn: model.PlaceTab}
	}, true, "go to it ↗"},
	{"hosted on another host", func(a *model.Agent) { host(a, false, ""); a.Host = "box" }, false, "open here"},
	{"hosted there, and open somewhere", func(a *model.Agent) { host(a, true, model.PlaceTab); a.Host = "box" }, false, "go to it ↗"},
	{"in a terminal of another host", func(a *model.Agent) { a.Host, a.Terminal = "box", "" }, true, "where is it"},
	{"on a host that doesn't answer", func(a *model.Agent) { a.Host, a.Terminal, a.Activity = "box", "", model.ActivityUnknown }, false, "where is it"},
	{"ended", func(a *model.Agent) { a.Activity, a.Terminal = model.ActivityEnded, model.TerminalITerm2 }, false, "where is it"},
}

// host makes a one attn hosts, attached in a terminal or in none.
func host(a *model.Agent, attached bool, in model.Place) {
	a.Terminal, a.Runtime, a.RunID, a.Attached, a.AttachedIn = model.TerminalTmux, model.RuntimeTmux, "r-0123456789ab", attached, in
}

// kindModel is the board at w×h with its first agent made as change does, selected.
func kindModel(t *testing.T, change func(*model.Agent), w, h int) (Model, *fakeTerminal) {
	t.Helper()
	f := cardFixture(t)
	change(&f.Board.Columns[0].Rows[0])
	m, _, term := enterModel(t, f, w, h)
	return m, term
}

// On a narrow screen Enter opens the transcript of an agent in a terminal of its own, on
// the board, in Agents and on its page, and moves no terminal; the rest open as they do
// on a wide one, where nothing changes. Its hints say so, and o goes to it as ever.
func TestNarrowEnter(t *testing.T) {
	for _, tt := range enterKinds {
		t.Run(tt.name, func(t *testing.T) {
			wide, _ := kindModel(t, tt.make, narrowWidth, 30)
			a, _ := wide.current()
			if got := wide.enterHint(a); got != tt.hint || wide.readsInstead(a) {
				t.Errorf("at %d columns Enter's hint is %q, want %q; reads %v", narrowWidth, got, tt.hint, wide.readsInstead(a))
			}
			for name, on := range map[string]func(Model) Model{
				"the board":     func(m Model) Model { return m },
				"Agents":        func(m Model) Model { return press(t, m, "2") },
				"its page":      func(m Model) Model { return press(t, m, "d") },
				"its events":    func(m Model) Model { return pressAll(t, m, "d", "4") },
				"a short board": func(m Model) Model { return resized(t, m, phoneW, 18) },
			} {
				m, term := kindModel(t, tt.make, phoneW, phoneH)
				m = on(m)
				a, ok := m.current()
				if !ok || m.readsInstead(a) != tt.reads {
					t.Fatalf("%s: reads %v, want %v", name, m.readsInstead(a), tt.reads)
				}
				if last := frame(m)[m.h-1]; strings.Contains(last, "transcript →") != tt.reads {
					t.Errorf("%s: the last line is %q", name, last)
				}
				if !tt.reads {
					if got := m.enterHint(a); got != tt.hint {
						t.Errorf("%s: Enter's hint is %q, want %q", name, got, tt.hint)
					}
					if at := press(t, m, "enter"); at.open.id != m.open.id || at.open.tab != m.open.tab {
						t.Errorf("%s: Enter opened the page of %q", name, at.open.id)
					}
					continue
				}
				at := press(t, m, "enter")
				if at.open.id != a.ID || at.open.tab != tabTranscript || at.opening != nil || len(at.toasts) > 0 {
					t.Errorf("%s: after Enter, agent %q, tab %d, opening %v, toasts %+v", name, at.open.id, at.open.tab, at.opening, at.toasts)
				}
				if len(term.refs) != 0 || len(openerOf(m).asked()) != 0 {
					t.Errorf("%s: Enter moved a terminal: %v, %v", name, term.refs, openerOf(m).asked())
				}
				if back := press(t, at, "esc"); back.open.id != "" {
					t.Errorf("%s: esc stays on the page", name)
				}
				if got := m.keys.cap(keys.OpenTab); len(m.tabPair(a)) != 2 || m.tabPair(a)[0] != got || m.tabPair(a)[1] != tt.hint {
					t.Errorf("%s: o's hint is %v, want %q", name, m.tabPair(a), tt.hint)
				}
			}
		})
	}
}

// o goes to the tab from the board and from the transcript Enter opened.
func TestNarrowOpenTab(t *testing.T) {
	for _, first := range []string{"", "enter"} {
		m, term := kindModel(t, func(a *model.Agent) { a.Terminal = model.TerminalITerm2 }, phoneW, phoneH)
		if first != "" {
			m = press(t, m, first)
		}
		run(t, m, cmdOf(t, m, "o"))
		if len(term.refs) != 1 {
			t.Errorf("after %q, o focused %d tabs, want 1", first, len(term.refs))
		}
		m, _ = kindModel(t, func(a *model.Agent) { host(a, true, model.PlaceTab) }, phoneW, phoneH)
		if first != "" {
			m = press(t, m, first)
		}
		run(t, m, cmdOf(t, m, "o"))
		if got := openerOf(m).asked(); len(got) != 1 {
			t.Errorf("after %q, o went to %v", first, got)
		}
	}
}

// After o says a hosted agent is open in a terminal attn can't bring forward, Enter
// brings it here, as the toast offers.
func TestNarrowEnterTakesTheOffer(t *testing.T) {
	m, _ := kindModel(t, func(a *model.Agent) { host(a, true, model.PlaceTab) }, phoneW, phoneH)
	openerOf(m).err = terminal.ErrShownElsewhere
	m = run(t, m, cmdOf(t, m, "o"))
	a, _ := m.current()
	if !m.offered(a) || m.enterHint(a) != "bring it here" || m.readsInstead(a) {
		t.Errorf("offered %v, Enter's hint %q", m.offered(a), m.enterHint(a))
	}
}

// Enter on a task in the chief's view, and on its page, does what it does on the board.
func TestNarrowEnterOnATask(t *testing.T) {
	for _, own := range []bool{true, false} {
		tasks := tasksFixture()
		var a model.Agent
		for _, r := range tasks.Requests {
			for i := range r.Tasks {
				if r.Tasks[i].Title != "find the importer's leak" {
					continue
				}
				a = *r.Tasks[i].Agent
				if own {
					a.Runtime, a.RunID, a.Terminal = "", "", model.TerminalITerm2
				}
				r.Tasks[i].Agent = &a
			}
		}
		for _, page := range []bool{false, true} {
			m, _ := tasksModel(t, tasks, phoneW, phoneH)
			m = onItem(t, m, "find the importer's leak")
			if page {
				m = press(t, m, "g")
				if got := strings.Contains(stripped(m), "⏎ opens its transcript"); got != own {
					t.Errorf("own %v: the page says it opens the transcript: %v", own, got)
				}
			}
			if at := press(t, m, "enter"); (at.open.id == a.ID && at.open.tab == tabTranscript) != own {
				t.Errorf("own %v, page %v: Enter opened %q, tab %d", own, page, at.open.id, at.open.tab)
			}
		}
	}
}

// Crossing 60 columns changes what Enter does, and nothing else.
func TestNarrowEnterCrossing(t *testing.T) {
	m, term := kindModel(t, func(a *model.Agent) { a.Terminal = model.TerminalITerm2 }, phoneW, phoneH)
	wide := send(t, m, tea.WindowSizeMsg{Width: 120, Height: phoneH})
	run(t, wide, cmdOf(t, wide, "enter"))
	if len(term.refs) != 1 {
		t.Errorf("at 120 columns Enter focused %d tabs, want 1", len(term.refs))
	}
	if back := press(t, resized(t, wide, phoneW, phoneH), "enter"); back.open.tab != tabTranscript || back.open.id == "" {
		t.Error("back at 48 columns Enter doesn't open the transcript")
	}
}
