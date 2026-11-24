package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

const (
	altScrollQuery = "\x1b[?1007$p"
	altScrollSet   = "\x1b[?1007h"
	altScrollReset = "\x1b[?1007l"
)

// rawSent is the raw output cmd and its batched commands send the terminal;
// other messages are dropped.
func rawSent(t *testing.T, cmd tea.Cmd) string {
	t.Helper()
	if cmd == nil {
		return ""
	}
	switch msg := cmd().(type) {
	case tea.RawMsg:
		return fmt.Sprint(msg.Msg)
	case tea.BatchMsg:
		var b strings.Builder
		for _, c := range msg {
			b.WriteString(rawSent(t, c))
		}
		return b.String()
	}
	return ""
}

// The board starts by querying the terminal's alternate scroll mode, then
// setting it as the default mouse (wheel) wants. Each mouse change sends only
// what it changes, restoring the terminal's own mode (or resetting it, if
// unknown) for on and off. When the board ends, the mode is restored as the
// terminal had it, whenever its answer came and whatever the board sent last,
// which a quit may have left unwritten.
func TestAlternateScrollMode(t *testing.T) {
	// A step is the terminal answering the query with had, or else the daemon
	// serving mouse; what the board sends for it; and the mouse its view
	// reports after.
	type step struct {
		answered bool
		had      ansi.ModeSetting
		mouse    model.Mouse
		sent     string
		view     tea.MouseMode
	}
	tests := []struct {
		name    string
		steps   []step
		restore string
	}{
		{name: "the wheel throughout", restore: altScrollReset},
		{name: "the wheel served", steps: []step{{mouse: model.MouseWheel}}, restore: altScrollReset},
		{name: "on, then back to the wheel", steps: []step{
			{mouse: model.MouseOn, sent: altScrollReset, view: tea.MouseModeCellMotion},
			{mouse: model.MouseOn, view: tea.MouseModeCellMotion},
			{mouse: model.MouseWheel, sent: altScrollSet},
		}, restore: altScrollReset},
		{name: "off", steps: []step{{mouse: model.MouseOff, sent: altScrollReset}, {mouse: model.MouseOff}}, restore: altScrollReset},
		{name: "a terminal that has it on, as Ghostty does", steps: []step{
			{answered: true, had: ansi.ModeSet},
			{mouse: model.MouseOff},
			{mouse: model.MouseOn, view: tea.MouseModeCellMotion},
			{mouse: model.MouseWheel},
		}, restore: altScrollSet},
		{name: "its answer after a reset", steps: []step{
			{mouse: model.MouseOn, sent: altScrollReset, view: tea.MouseModeCellMotion},
			{answered: true, had: ansi.ModePermanentlySet, sent: altScrollSet, view: tea.MouseModeCellMotion},
		}, restore: altScrollSet},
		{name: "a terminal that has it off", steps: []step{
			{answered: true, had: ansi.ModeReset},
			{mouse: model.MouseOff, sent: altScrollReset},
		}, restore: altScrollReset},
		{name: "a terminal that doesn't know it", steps: []step{{answered: true, had: ansi.ModeNotRecognized}, {mouse: model.MouseOff, sent: altScrollReset}},
			restore: altScrollReset},
		{name: "none served, by a daemon from before", steps: []step{{mouse: model.MouseOn, sent: altScrollReset, view: tea.MouseModeCellMotion}, {mouse: "", sent: altScrollSet}},
			restore: altScrollReset},
		{name: "one this board doesn't know", steps: []step{{mouse: model.MouseOff, sent: altScrollReset}, {mouse: "drag", sent: altScrollSet}},
			restore: altScrollReset},
	}
	if got := startScroll(); got != altScrollQuery+altScrollSet {
		t.Fatalf("the board starts by sending %q", got)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
			for i, s := range tt.steps {
				var cmd tea.Cmd
				if s.answered {
					var next tea.Model
					next, cmd = m.Update(tea.ModeReportMsg{Mode: ansi.DECMode(1007), Value: s.had})
					m = next.(Model)
				} else {
					cmd = m.takeMouse(s.mouse)
				}
				if got := rawSent(t, cmd); got != s.sent {
					t.Errorf("step %d: sent %q, want %q", i, got, s.sent)
				}
				if got := m.View().MouseMode; got != s.view {
					t.Errorf("step %d: the view's mouse %v, want %v", i, got, s.view)
				}
			}
			if got := m.scroll.restore(); got != tt.restore {
				t.Errorf("once it ends, it sends %q, want %q", got, tt.restore)
			}
		})
	}
}

// Once the board ends, its final model writes what restores the terminal,
// then pops the titles. Nothing more for a board Bubble Tea returns unchanged
// (failed before starting). For one that ran: scheme notices off and
// alternate scroll restored, then, if the terminal answered the status probe,
// the tab status cleared, and, if it reported synchronized updates, an update
// ended, then the title cleared. After a panic, with no board: everything
// reset regardless of what the terminal answered.
func TestPutTerminalBack(t *testing.T) {
	started := func(msgs ...tea.Msg) tea.Model {
		m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
		for _, msg := range msgs {
			m = send(t, m, msg)
		}
		return m
	}
	scrollOn := tea.ModeReportMsg{Mode: ansi.DECMode(1007), Value: ansi.ModeSet}
	syncsOff := tea.ModeReportMsg{Mode: ansi.ModeSynchronizedOutput, Value: ansi.ModeReset}
	tests := []struct {
		name  string
		final tea.Model
		want  string
	}{
		{"a board that never started", newModel(t.Context(), &fakeAPI{}, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow }), popTitle},
		{"a board that ran", started(), noticesOff + altScrollReset + titlesBack},
		{"one whose terminal has it on", started(scrollOn), noticesOff + altScrollSet + titlesBack},
		{"one whose terminal has it off", started(tea.ModeReportMsg{Mode: ansi.DECMode(1007), Value: ansi.ModeReset}), noticesOff + altScrollReset + titlesBack},
		{"one whose terminal shows its status", started(tea.ProgramStatusSupportMsg{}), noticesOff + altScrollReset + statusClear + titlesBack},
		{"one whose terminal has it on and shows its status", started(scrollOn, tea.ProgramStatusSupportMsg{}), noticesOff + altScrollSet + statusClear + titlesBack},
		{"one whose terminal draws in synchronized updates", started(syncsOff), noticesOff + altScrollReset + ansi.ResetModeSynchronizedOutput + titlesBack},
		{"one whose terminal has them on, which Bubble Tea doesn't draw in", started(tea.ModeReportMsg{Mode: ansi.ModeSynchronizedOutput, Value: ansi.ModeSet}), noticesOff + altScrollReset + titlesBack},
		{"none, after a panic", nil, noticesOff + altScrollReset + statusClear + ansi.ResetModeSynchronizedOutput + titlesBack},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out strings.Builder
			if err := putTerminalBack(&out, tt.final); err != nil || out.String() != tt.want {
				t.Errorf("wrote %q, %v; want %q", out.String(), err, tt.want)
			}
		})
	}

	errClosed := errors.New("the terminal is closed")
	if err := putTerminalBack(failingWriter{errClosed}, nil); !errors.Is(err, errClosed) {
		t.Errorf("a failed write: %v", err)
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// Another mode's report leaves alternate scroll mode alone.
func TestOtherModesReports(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	next, cmd := m.Update(tea.ModeReportMsg{Mode: ansi.ModeSynchronizedOutput, Value: ansi.ModeSet})
	if cmd != nil || next.(Model).scroll != m.scroll {
		t.Errorf("a report of 2026 changed the mode: %+v", next.(Model).scroll)
	}
}

// A config.yaml saved while the board runs changes the mouse without a
// restart: the change notice's refetch serves it and the board switches modes
// accordingly; a bad save, answered with the last good mouse setting, changes
// nothing.
func TestTheMouseFollowsTheDaemon(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	serve := func(mouse model.Mouse, problems ...model.ConfigProblem) {
		api.mu.Lock()
		defer api.mu.Unlock()
		km := api.keyMap()
		km.Mouse, km.Config.Problems = mouse, problems
		km.Config.ReadAt = km.Config.ReadAt.Add(1)
		api.keys = &km
	}
	refetch := func(what string, want string, view tea.MouseMode) {
		t.Helper()
		next, cmd := m.Update(noticeMsg{event: client.Event{Type: client.EventChange}})
		m = next.(Model)
		next, cmd = m.Update(cmd())
		m = next.(Model)
		if got := rawSent(t, cmd); got != want || m.View().MouseMode != view {
			t.Errorf("%s: sent %q, mouse %v; want %q and %v", what, got, m.View().MouseMode, want, view)
		}
	}
	serve(model.MouseOn)
	refetch("on", altScrollReset, tea.MouseModeCellMotion)
	serve(model.MouseOn, model.ConfigProblem{Line: 1, Column: 8, Message: `mouse: there is no "of"`})
	refetch("a bad save", "", tea.MouseModeCellMotion)
	serve(model.MouseWheel)
	refetch("the wheel", altScrollSet, tea.MouseModeNone)
	serve(model.MouseOff)
	refetch("off", altScrollReset, tea.MouseModeNone)
}

// With the mouse not on, mouse events the terminal still sends (while it
// catches up with a setting change) do nothing: no click selects or opens,
// no wheel moves.
func TestTheMouseOnlyWhenOn(t *testing.T) {
	for _, mouse := range []model.Mouse{model.MouseWheel, model.MouseOff} {
		m, _ := tabsModel(t, 120, 32)
		m = withMouse(m, mouse)
		x, y := cellOf(t, m, "ingest pipeline")
		col, row := m.col, m.rows[m.col]
		for _, msg := range []tea.Msg{tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft},
			tea.MouseWheelMsg{X: x, Y: y, Button: tea.MouseWheelDown}, tea.MouseWheelMsg{X: x, Y: y, Button: tea.MouseWheelUp}} {
			next, cmd := m.Update(msg)
			m = settle(t, next.(Model), cmd)
		}
		if m.col != col || m.rows[col] != row || m.open.id != "" {
			t.Errorf("%s: column %d, row %d, open %q", mouse, m.col, m.rows[m.col], m.open.id)
		}
	}
}

// With the wheel setting, the wheel arrives as ↑ and ↓, which move through
// every view the mouse wheel scrolls, via your movement keys: a board column,
// Archived's rows, the keys (?), the Overview, a transcript (↑ pausing it),
// the conversations and the events.
func TestTheArrowsScrollAsTheWheel(t *testing.T) {
	tests := []struct {
		name  string
		model func(t *testing.T) Model
		at    func(m Model) int
	}{
		{"a column", func(t *testing.T) Model { m, _ := tabsModel(t, 120, 32); return m }, func(m Model) int { return m.rows[m.col] }},
		{"archived", func(t *testing.T) Model { m, _ := archivedModel(t, 120, 32); return m }, func(m Model) int { return m.archived.table.row }},
		{"the keys", func(t *testing.T) Model { m, _ := tabsModel(t, 120, 32, "?"); return m }, func(m Model) int { return m.help.row }},
		{"the overview", func(t *testing.T) Model { m, _ := openModel(t, cardFixture(t), 80, 24, 0, 1); return m }, func(m Model) int { return m.open.scroll }},
		{"a transcript", func(t *testing.T) Model { m, _ := tabsModel(t, 120, 32, "t", "k"); return m }, func(m Model) int { return m.open.transcript.sel }},
		{"the conversations", func(t *testing.T) Model { m, _ := tabsModel(t, 120, 32, "d", "3"); return m }, func(m Model) int { return m.open.conversations.row }},
		{"the events", func(t *testing.T) Model { m, _ := tabsModel(t, 120, 32, "d", "4"); return m }, func(m Model) int { return m.open.events.row }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := tt.model(t)
			if m.mouse != model.MouseWheel {
				t.Fatalf("the mouse is %q", m.mouse)
			}
			from := tt.at(m)
			if m = pressAll(t, m, "down"); tt.at(m) != from+1 {
				t.Errorf("↓: %d, from %d", tt.at(m), from)
			}
			if m = pressAll(t, m, "up"); tt.at(m) != from {
				t.Errorf("↑: %d, from %d", tt.at(m), from)
			}
		})
	}

	m, _ := tabsModel(t, 120, 32, "t")
	if !m.open.transcript.following {
		t.Fatal("the transcript isn't followed")
	}
	if m = pressAll(t, m, "up"); m.open.transcript.following {
		t.Error("↑ still follows")
	}
}
