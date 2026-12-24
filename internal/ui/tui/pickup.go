package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Picking up an agent whose process ended, when attn can't resume it itself
// (no resumable conversation, or no tmux): attn types into no terminal, so it
// shows the command to run. The agent rejoins the board by its conversation
// when that session starts.

// minPickUpWidth is the pick-up panel's minimum width; it grows to show the
// commands whole where the screen allows.
const minPickUpWidth = 56

// pickUpBox is the panel that says how to pick a up. Each command stays on
// one line, since a line break copied into a shell would run it in halves; a
// command too wide is cut short, and the panel says where to read it whole.
func (m Model) pickUpBox(a model.Agent) string {
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	accent := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true)
	commands := a.PickUp()
	w := minPickUpWidth
	for _, c := range commands {
		w = max(w, lipgloss.Width(c)+8)
	}
	w = min(w, m.w-4)
	lines := []string{accent.Render("Pick up") + "  " + text.Render(ansi.Truncate(a.Title, w-14, "…")), ""}
	addText := func(s string) {
		for l := range strings.SplitSeq(ansi.Wrap(s, w-4, ""), "\n") {
			lines = append(lines, text.Render(l))
		}
	}
	addText(pickUpText(a, m.harnessWord(a), m.now))
	lines = append(lines, "")
	command := lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true)
	cut := false
	for _, c := range commands {
		if lipgloss.Width(c) > w-6 {
			c, cut = ansi.Truncate(c, w-6, "…"), true
		}
		lines = append(lines, "  "+command.Render(c))
	}
	if cut {
		whole := "its folder and session"
		if a.SessionID == "" {
			whole = "its folder"
		}
		lines = append(lines, "")
		addText("Cut short to fit: attn agent show " + a.ID + " has " + whole + " whole.")
	}
	lines = append(lines, "", m.pal.keyHints(keys.Esc, "close"))
	return m.panel(lines, w, m.pal.accent)
}

// pickUpText says why a needs picking up, and where, and what happens once
// you do. harness names a's harness in words ("Claude").
func pickUpText(a model.Agent, harness string, now time.Time) string {
	why, then := "Its process has ended", "the same agent goes on"
	here, terminal := "here", "in a terminal"
	if a.Remote() {
		here, terminal = "on "+a.Host, "in a terminal on "+a.Host
	}
	if a.Left != nil {
		why, then = capitalize(a.Left.How.Words())+" "+leftAgo(a, now)+", and its process has ended since", "it comes back to the board"
		if a.Left.How == model.LeftProcessEnded || a.Left.How == model.LeftEndedSession {
			why = capitalize(a.Left.How.Words()) + " " + leftAgo(a, now)
		}
	}
	if a.SessionID == "" {
		return why + ". It has no session attn can resume: this goes to its folder."
	}
	if model.HarnessWordsOf(a.Harness).ResumeCommand() == "" {
		return why + ". attn can't start " + harness + " " + here + ": this goes to its folder."
	}
	return why + ". attn can't start " + harness + " " + here + ": run this " + terminal + ", and " + then + " as its conversation resumes."
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// onPickUpKey closes the panel on Esc, a back key, or Enter's or resume's
// key; no other key acts under it.
func (m Model) onPickUpKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == keys.Esc || m.keys.has(keys.Back, k) || m.keys.has(keys.GoToTab, k) || m.keys.has(model.ActionResume, k) {
		m.pickUp = nil
	}
	return m, nil
}
