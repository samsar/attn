package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
)

// Search as you type, on the board, in Archived, in Search, in the library, on a
// table of agents and in a transcript (docs/ui.md): / opens a box in the status bar, as in vim
// and less, and each key re-runs the search, selecting the first match, or a
// transcript's nearest (find.go): on the daemon, or over a table's own rows.
// ↑ and ↓ move through matches meanwhile, since ← and → edit the words. Enter
// keeps the search, shown as /words in the location bar, and returns keys to
// the view; Esc clears it.

// maxSearchRunes caps a search box: the daemon reads at most 200.
const maxSearchRunes = 200

// search is a view's search: its box, and whether the box has the keys. A
// search is on while the box holds non-space words, as the daemon reads them.
type search struct {
	box    field
	typing bool
}

func (s *search) start() {
	s.typing = true
	s.box.limit = maxSearchRunes
}

func (s *search) clear() { s.box = newField("", maxSearchRunes) }

// words is what the box holds, as sent to the daemon.
func (s search) words() string { return s.box.value() }

func (s search) on() bool { return strings.TrimSpace(s.words()) != "" }

// typed is what a key typed into a search asks of the searched view.
type typed int

const (
	typedNothing typed = iota // nothing more
	typedWords                // the words changed: search again
	typedUp                   // move the selection up a match
	typedDown                 // and down
)

// key handles a key while the box has the keys: Enter keeps the search, Esc
// clears it, both returning keys to the view; ↑ and ↓ move through matches;
// every other key edits. No view binding acts while you type.
func (s *search) key(msg tea.KeyPressMsg) typed {
	switch msg.String() {
	case "enter":
		return s.end(s.on())
	case keys.Esc:
		return s.end(false)
	case "up":
		return typedUp
	case "down":
		return typedDown
	default:
		if s.box.key(msg) {
			return typedWords
		}
	}
	return typedNothing
}

// end returns the keys to the view, keeping the search if keep, else clearing
// the box, spaces included, so no empty search is kept.
func (s *search) end(keep bool) typed {
	s.typing = false
	if keep || s.box.empty() {
		return typedNothing
	}
	s.clear()
	return typedWords
}

// paste pastes into the box and reports whether the words changed.
func (s *search) paste(text string) bool { return s.box.paste(text) }

// typingBar is the status bar while you type a search, as in vim and less:
// the box after its /, then right-aligned the match count and, in full, how
// to end it (Enter keeps it only if keeps). When space runs short, the end
// hint goes first, then the count. Other hints step aside, since no binding
// acts while you type.
func (m Model) typingBar(s search, count string, keeps bool) string {
	left := " " + lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render("/") +
		s.box.line(m.searchWidth(), m.pal.fieldStyle(m.pal.strong))
	var ends string
	switch {
	case m.zen():
	case keeps:
		ends = "enter keep · esc clear"
	default:
		ends = "esc close"
	}
	var parts []string
	if count != "" {
		parts = append(parts, lipgloss.NewStyle().Foreground(m.pal.subtle).Render(count))
	}
	if ends != "" {
		parts = append(parts, lipgloss.NewStyle().Foreground(m.pal.faint).Render(ends))
	}
	right := strings.Join(parts, "   ")
	for len(parts) > 0 && lipgloss.Width(left)+lipgloss.Width(right)+3 > m.w { // the margin, and two cells between
		parts = parts[:len(parts)-1]
		right = strings.Join(parts, "   ")
	}
	return fit(spread(left, right+" ", m.w), m.w)
}

// searchWidth is the widest a search box gets in the status bar, and a kept
// search's words in the location bar.
func (m Model) searchWidth() int { return max(m.w/3, 12) }

// minNotice is the narrowest a notice is cut to beside a kept search, and
// beside the crumbs under 24 rows.
const minNotice = 12

// kept is a kept search as the location bar shows it: /words, cut to the
// box's width so it takes no more room than the box did.
func (m Model) kept(s search) string {
	words := ansi.Truncate(strings.TrimSpace(s.words()), m.searchWidth()-1, "…")
	return lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render("/" + words)
}

// locationEnd is the right side of the location bar for a searchable view,
// beside fixed (its left side): the navigation hints after the chief's, as
// many as fit, none in zen or while typing. A notice of how stale the screen
// is replaces the hints, cut to the room left, or hidden when too little.
func (m Model) locationEnd(s search, fixed, chief string, hints ...[]string) string {
	switch {
	case m.notice() != "":
		return m.noticeAfter(fixed)
	case s.typing:
		return ""
	}
	return m.navFit(m.navRoom(fixed), chief, hints...)
}

// noticeAfter is how old the screen's content is (notice), cut to the room
// the location bar leaves after fixed, or "" where that is too little.
func (m Model) noticeAfter(fixed string) string {
	room := m.w - lipgloss.Width(fixed) - 5 // the margins, the gap, and the … that cuts what follows fixed
	if room < minNotice {
		return ""
	}
	return ansi.Truncate(m.notice(), room, "…")
}

// searchHints are a view's search keys in the status bar, in full: how to
// start one, or how to edit and clear a kept one.
func (m Model) searchHints(s search) []string {
	if !s.on() {
		return m.keys.pair(keys.Search, "search")
	}
	return append(m.keys.pair(keys.Search, "edit"), keys.Esc, "clear")
}

// archivedTypingCount is what the status bar says of Archived while you type
// its search: the match count once the list is for one, or why it can't be
// refreshed, or that it is loading.
func (m Model) archivedTypingCount() string {
	if m.archived.have && m.archived.err == "" && m.archived.list.Search == "" {
		return ""
	}
	return m.archivedCount()
}

// typing is the search being typed on the shown screen, with the match count
// and whether Enter keeps it.
func (m Model) typing() (s search, count string, keeps, ok bool) {
	if tv := m.shownTranscript(); tv != nil && tv.find.search.typing {
		return tv.find.search, tv.foundCount(), true, true
	}
	switch {
	case m.chiefOpen && m.mem.open && m.mem.search.typing:
		return m.mem.search, m.memoryMatches(), true, true
	case m.open.id != "" || m.chiefOpen:
	case m.agentsView.open || m.hostView.open:
		if _, s, ok := m.agentList(); ok && s.search.typing {
			return s.search, m.listMatches(), true, true
		}
	case m.said.open:
		if m.said.search.typing {
			return m.said.search, m.saidTypingCount(), true, true
		}
	case m.library.open:
		if m.library.search.typing {
			return m.library.search, m.libraryTypingCount(), true, true
		}
	case m.archived.open:
		if m.archived.search.typing {
			return m.archived.search, m.archivedTypingCount(), true, true
		}
	case m.search.typing:
		return m.search, m.boardCount(), !m.searchUnsupported, true
	}
	return search{}, "", false, false
}

// ── The board's search ──────────────────────────────────────────────────

// cantSearchBoard is the toast when the daemon serves the whole board
// regardless of the search.
const cantSearchBoard = "this daemon can't search the board: it runs an attn from before board search (attn daemon restart runs this one)"

// onBoardSearchKey handles a key while you type the board's search. On a
// daemon that can't search the board, the box still takes keys until Enter
// or Esc closes it, keeping nothing.
func (m Model) onBoardSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	did := m.search.key(msg)
	if m.searchUnsupported && !m.search.typing {
		m.search.clear()
	}
	switch did {
	case typedWords:
		return m, m.searchBoard()
	case typedUp:
		m.stepMatch(-1)
	case typedDown:
		m.stepMatch(1)
	case typedNothing:
	}
	return m, nil
}

// searchBoard fetches the board for the typed words and selects the first
// match when it arrives; with no words, it fetches the whole board, keeping
// the selection. A daemon that can't search already serves the whole board.
func (m *Model) searchBoard() tea.Cmd {
	if m.searchUnsupported {
		return nil
	}
	m.firstMatch = m.search.on()
	return m.requestFetch()
}

// boardWords is the words the board is fetched for: the search's, or none on
// a daemon that can't search.
func (m Model) boardWords() string {
	if m.searchUnsupported {
		return ""
	}
	return m.search.words()
}

// clearBoardSearch clears a kept search and fetches the whole board.
func (m *Model) clearBoardSearch() tea.Cmd {
	m.search.clear()
	return m.searchBoard()
}

// stepMatch moves the selection d agents along the board's order, column to
// column, so ↑ and ↓ reach every match while typing.
func (m *Model) stepMatch(d int) {
	order := m.boardOrder()
	i := -1
	for j, a := range order {
		if a.ID == m.selID {
			i = j
		}
	}
	if i < 0 {
		return
	}
	if ci, ri, ok := m.find(order[max(min(i+d, len(order)-1), 0)].ID); ok {
		m.col, m.rows[ci] = ci, ri
	}
	m.track()
}

// selectFirstMatch selects the first agent in board order (the first match
// of a fresh search), with every column scrolled to its top.
func (m *Model) selectFirstMatch() {
	m.firstMatch = false
	for i := range m.board.Columns {
		m.rows[i], m.starts[i] = 0, 0
	}
	for i, c := range m.board.Columns {
		if len(c.Rows) > 0 {
			m.col = i
			break
		}
	}
	m.track()
}

// searched reports whether the daemon says the shown board is narrowed by a
// search.
func (m Model) searched() bool { return m.board.Search != "" }

// boardCount is how many agents match the board's search, of how many are on
// the board; "" without a search.
func (m Model) boardCount() string {
	if !m.searched() {
		return ""
	}
	return fmt.Sprintf("%d of %d match", len(m.boardOrder()), m.board.Counts.Total)
}
