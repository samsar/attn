package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/model"
)

// The ask for a star (docs/ui.md, Status bar): once attn keeps
// model.StarAgents agents, the first board at rest to draw asks, once, in
// place of the status bar's hints, until the next key. * opens attn's
// repository in your browser; any other key does what it always does, and
// the ask goes. The palette's row opens it from every view, for good. The
// daemon says when to ask (the board's ask_star) and keeps that it asked,
// which a board records as it first draws the ask, so a board closed
// without a key never asks again. attn makes no connection for it, and
// never checks whether you starred.

// starKey stars attn while the ask shows. It binds nowhere else, so no
// binding in config.yaml names it.
const starKey = "*"

// starRow is the palette's row that opens attn's repository, as * does.
const starRow = "star"

// repoShown is attn's repository as the ask writes it, without its scheme.
var repoShown = strings.TrimPrefix(model.RepoURL, "https://")

// starState is where this board's run is with the ask.
type starState int

const (
	starUnasked starState = iota // this board hasn't asked
	starAsking                   // the ask shows, until the next key
	starAsked                    // asked, or starred, for the rest of the run
)

type (
	// starMarkedMsg is the daemon's answer to the ask being recorded.
	starMarkedMsg struct{ err error }
	// starOpenedMsg is how opening attn's repository went.
	starOpenedMsg struct{ err error }
)

// updateStar is update with the ask around it: while the ask shows, *
// stars attn and any other key takes the ask away before doing what it
// does; a key while it is hidden (a click opened a view, the daemon went
// out of reach) leaves it for when the board is back at rest. After a
// fetch or a tick, a board at rest that the daemon says should ask draws
// the ask and records it.
func (m Model) updateStar(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if m.asksStar() {
			m.star = starAsked
			if msg.String() == starKey {
				return m.starAttn()
			}
		}
	case starMarkedMsg:
		// A record that failed leaves the ask due: a later board asks again,
		// which beats never asking.
		return m, nil
	case starOpenedMsg:
		return m.onStarOpened(msg), nil
	}
	next, cmd := m.update(msg)
	n, ok := next.(Model)
	if !ok || !n.starDue(msg) {
		return next, cmd
	}
	n.star = starAsking
	return n, tea.Batch(cmd, n.markStar())
}

// starDue reports whether the board asks for a star after msg: a fetch or
// the clock, so a board comes to ask within a second of coming to rest; the
// daemon says to (which a daemon from before the ask never does); and this
// board hasn't.
func (m Model) starDue(msg tea.Msg) bool {
	switch msg.(type) {
	case dataMsg, tickMsg:
		return m.star == starUnasked && m.board.AskStar && m.atRest()
	}
	return false
}

// atRest reports whether the board shows whole and still, where an ask
// can't take a key meant for something else: no other view, no overlay,
// nothing typed, no agent on its way to a terminal, the daemon in reach
// and answering, and room to draw it.
func (m Model) atRest() bool {
	return m.open.id == "" && !m.chiefOpen && !m.archived.open && !m.hostView.open && !m.agentsView.open && !m.overlaid() && !m.search.typing && m.opening == nil &&
		m.disconnectedAt.IsZero() && m.fetchErr == "" && m.w >= minWidth && m.h >= minHeight
}

// asksStar reports whether the status bar is the ask now.
func (m Model) asksStar() bool { return m.star == starAsking && m.atRest() }

// starBar is the status bar while the board asks: ★, then the longest of
// the ask's words that fits beside *'s hint, the star and the key alone at
// the narrowest; on the right, what keeps attn from trusting the board, as
// ever.
func (m Model) starBar() string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	star := " " + lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render("★")
	key := "   " + m.pal.keyHints(starKey, "star ↗")
	right := m.trust() + " "
	helps := "if attn helps, a star helps it"
	agents := fmt.Sprintf("%d agents in — %s", model.StarAgents, helps)
	left := star + key
	for _, ask := range []string{
		subtle.Render(agents+": ") + lipgloss.NewStyle().Foreground(m.pal.strong).Render(repoShown),
		subtle.Render(agents),
		subtle.Render(helps),
	} {
		if l := star + " " + ask + key; lipgloss.Width(l)+1+lipgloss.Width(right) <= m.w {
			left = l
			break
		}
	}
	return fit(spread(left, right, m.w), m.w)
}

// markStar has the daemon record that the board asked.
func (m Model) markStar() tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		_, err := api.AskedStar(ctx)
		return starMarkedMsg{err: err}
	}
}

// starAttn opens attn's repository in your browser and records the ask
// made, so this board and any other won't ask: * while the ask shows, and
// the palette's row from any view.
func (m Model) starAttn() (tea.Model, tea.Cmd) {
	m.star = starAsked
	ctx, browse := m.ctx, m.browse
	open := func() tea.Msg { return starOpenedMsg{err: browse(ctx, model.RepoURL)} }
	return m, tea.Batch(open, m.markStar())
}

// onStarOpened thanks you once the browser has the repository, or says why
// it didn't open, with the address to open yourself.
func (m Model) onStarOpened(msg starOpenedMsg) Model {
	if msg.err != nil {
		m.addToast(toastErr, "Your browser didn't open ("+cleanErr(msg.err)+"): attn is at "+model.RepoURL)
		return m
	}
	m.addToast(toastStar, "thanks — opened GitHub")
	return m
}

// starItem is the palette's row that opens attn's repository, as * does,
// from every view.
func starItem() paletteItem {
	it := newItem(kindAction, starRow, "Star attn on GitHub ↗", "", []string{"repository", "repo", "support", "like", "browser"})
	it.detail = "opens " + repoShown + " in your browser"
	return it
}
