package tui

import (
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	whatsnew "github.com/samsar/attn/internal/news"
)

// After an upgrade the daemon moves to the new attn by itself, and a board open
// since before then opens itself again as the new one, in the same view on the
// same agent, once you have left it alone for a moment. It never does while you
// type, are inside an agent or a panel, or a command it runs goes on. The new
// board says once what is new, and the palette says the rest.

// reopenAfter is how long you leave the board alone before it opens itself again.
const reopenAfter = 5 * time.Second

// Place is where a board stands: its top-level view, and the agent selected.
type Place struct{ View, Agent string }

// ReopenError ends a board that is to open again as the attn now at its path, at
// Place.
type ReopenError struct{ Place }

func (*ReopenError) Error() string { return "attn was upgraded: open the board again" }

// renewal is what the board keeps of opening itself again.
type renewal struct {
	at    Place  // where the one before it stood, taken with the first data
	again *Place // shared by the board's copies: set, it opens again there
	keyed time.Time
	news  *newsPanel
}

// standing is where the board stands now, false where it can't be opened again as
// it is.
func (m Model) standing() (Place, bool) {
	view := m.topViewShown()
	if view == "" || m.overlaid() || m.opening != nil || m.fetchErr != "" || !m.disconnectedAt.IsZero() {
		return Place{}, false
	}
	if _, _, _, typing := m.typing(); typing || len(m.runs.add)+len(m.runs.act) > 0 || m.setup.putsBack {
		return Place{}, false
	}
	p := Place{View: view, Agent: m.selID}
	if a, ok := m.current(); ok {
		p.Agent = a.ID
	}
	return p, true
}

// updateRenewal is update with opening the board again around it.
func (m Model) updateRenewal(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg, tea.MouseClickMsg, tea.MouseWheelMsg:
		m.renews.keyed = m.now
	}
	next, cmd := m.updateSetup(msg)
	n, ok := next.(Model)
	if !ok {
		return next, cmd
	}
	switch msg.(type) {
	case dataMsg:
		if at := n.renews.at; n.haveData && at != (Place{}) {
			n.renews.at = Place{}
			opened, look := n.standAt(at)
			return opened, tea.Batch(cmd, look)
		}
	case tickMsg:
		if n.oldBuild && n.renews.again != nil && n.now.Sub(n.renews.keyed) >= reopenAfter {
			if at, ok := n.standing(); ok {
				*n.renews.again = at
				quits, quit := n.quit()
				return quits, tea.Batch(cmd, quit)
			}
		}
	}
	return n, cmd
}

// standAt puts the board where the one before it stood.
func (m Model) standAt(at Place) (tea.Model, tea.Cmd) {
	if _, _, there := m.find(at.Agent); there {
		m.selID = at.Agent
		m.follow()
	}
	if at.View == "" || at.View == viewBoard {
		return m, nil
	}
	next, cmd := m.goTo(at.View)
	if n, ok := next.(Model); ok && at.View == viewAgents {
		n.agentsView.table.key = at.Agent
		return n, cmd
	}
	return next, cmd
}

// ── What is new ─────────────────────────────────────────────────────────

// newsRow is the palette's row that says what is new.
const newsRow = "news"

// maxNews is how many releases the panel tells of.
const maxNews = 3

type newsPanel struct{}

func newsItem() paletteItem {
	return newItem(kindAction, newsRow, "What's new in attn", "", []string{"news", "changes", "release", "version", "upgrade", "changelog"})
}

func (m Model) onNewsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if slices.Contains([]string{"esc", "enter", "q"}, msg.String()) {
		m.renews.news = nil
	}
	return m, nil
}

func (m Model) newsBox() string {
	w := min(maxSetupWidth, m.w-4)
	title, text := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true), lipgloss.NewStyle().Foreground(m.pal.text)
	hints := []string{"", m.pal.keyHints("esc", "close")}
	var lines []string
	for i, r := range whatsnew.Releases[:min(len(whatsnew.Releases), maxNews)] {
		block := []string{title.Render("New in "+r.Version) + text.Render(": "+r.Headline)}
		if i > 0 {
			block = append([]string{""}, block...)
		}
		for _, l := range r.Lines {
			for j, part := range wrapped(text, l, w-7) {
				block = append(block, map[bool]string{true: "  · ", false: "    "}[j == 0]+part)
			}
		}
		if i > 0 && len(lines)+len(block)+len(hints)+2 > m.h {
			break
		}
		lines = append(lines, block...)
	}
	room := max(m.h-len(hints)-2, 1)
	return m.panel(append(lines[:min(len(lines), room)], hints...), w, m.pal.accent)
}

// takeNotes shows what setup's glance has to tell you, once.
func (m *Model) takeNotes(notes []string) {
	for _, n := range notes {
		m.addToast(toastOK, strings.TrimSpace(clean(n)))
	}
}
