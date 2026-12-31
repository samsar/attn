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

// pickUpBox is the popup that says how to pick a up, as wide as its commands
// where the screen allows. Each command stays on one line, since a line break
// copied into a shell would run it in halves; a command too wide is cut short,
// and the note says where to read it whole.
func (m Model) pickUpBox(a model.Agent) string {
	commands := a.PickUp()
	width := popMid
	for _, c := range commands {
		width = max(width, lipgloss.Width(c)+4+popEdges)
	}
	k := m.kit(width, 0)
	out := pop{width: width, title: "Pick up", subject: a.Title, leave: "close"}
	out.body = append(k.para(pickUpText(a, m.harnessWord(a), m.now)), "", k.well(""))
	cut := false
	for _, c := range commands {
		cut = cut || lipgloss.Width(c) > k.w-4
		out.body = append(out.body, k.well("  "+k.strong(ansi.Truncate(c, k.w-4, "…"))))
	}
	out.body = append(out.body, k.well(""))
	if cut {
		whole := "its folder and session"
		if a.SessionID == "" {
			whole = "its folder"
		}
		show := "attn agent show " + a.ID
		if m.narrow() {
			show = unbroken.Replace(show)
		}
		out.note = k.help("Cut short to fit: " + show + " has " + whole + " whole.")
		for i, l := range out.note {
			out.note[i] = asWritten.Replace(l)
		}
	}
	out.noteRows = len(out.note)
	return m.popup(out)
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
	if model.HarnessWordsOf(a.Harness).ByHand() == "" {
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
