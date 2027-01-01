package tui

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// The board's cards (docs/ui.md): each agent is a box of raised gray inside
// an outline of thin edge blocks drawn on the board's background, corners
// left open, so no gray shows outside and the corners read as rounded. The
// outline is dim; the selected card's takes its state's color. In zen a
// card is two lines. A window too short for one card shows each agent on
// one line instead.

// density is how the board draws its agents.
type density int

const (
	// framedCards: three lines inside an outline, cards touching (their edges
	// are the gap); a column scrolls by whole cards.
	framedCards density = iota
	// zenCards: framedCards of two lines, for the zen view.
	zenCards
	// lineCards: one line per agent behind a bar in its state's color, when
	// the window is too short for a card and its ▲ and ▼ rows.
	lineCards
	// barCards: two lines per agent, with no outline, on a narrow board too short
	// for cards (narrow.go).
	barCards
)

const (
	// cardLines is a card's text: title and time in state, folder and place,
	// then activity and context. A zen card has title, then activity.
	cardLines    = 3
	zenCardLines = 2
	// cardHeight is a card's rows: its lines plus the outline above and below.
	cardHeight = cardLines + 2
)

func (d density) lines() int {
	switch d {
	case zenCards, barCards:
		return zenCardLines
	case lineCards:
		return 1
	case framedCards:
	}
	return cardLines
}

func (d density) stack() stack {
	switch d {
	case lineCards:
		return rowStack
	case barCards:
		return stack{size: d.lines()}
	case framedCards, zenCards:
	}
	return stack{size: d.lines() + 2}
}

// The outline's edges: eighth blocks hugging a card's gray from outside.
const (
	edgeTop    = "▁"
	edgeBottom = "▔"
	edgeLeft   = "▕"
	edgeRight  = "▏"
)

// outline is a card's border, its corners left blank.
var outline = lipgloss.Border{
	Top: edgeTop, Bottom: edgeBottom, Left: edgeLeft, Right: edgeRight,
	TopLeft: " ", TopRight: " ", BottomLeft: " ", BottomRight: " ",
}

// card renders a as a d card w cells wide: its lines on the raised gray (or
// selection gray) inside the outline, on the board's background. The outline
// is dim, or in a's state color when selected.
func (m Model) card(a model.Agent, w int, d density, selected bool) string {
	return m.cardWith(a, w, d, selected, m.manyHarnesses())
}

func (m Model) cardWith(a model.Agent, w int, d density, selected, manyH bool) string {
	bg := m.pal.raised
	borderStyle := m.pal.styles().cardBorder
	if selected {
		bg = m.pal.selected
		borderStyle = lipgloss.NewStyle().Border(outline).BorderForeground(m.pal.token(a.Display.Token))
	}
	lines := m.cardBodyWith(a, w-2, d.lines(), selected, manyH)
	bgSeq := m.pal.bgSeq(bg)
	for i, l := range lines {
		lines[i] = withBgSeq(l, w-2, bgSeq)
	}
	return borderStyle.Render(strings.Join(lines, "\n"))
}

// lineCard renders a on one line, w cells, behind a bar in its state's
// color; bright on the selection gray when selected.
func (m Model) lineCard(a model.Agent, w int, selected bool) string {
	col := m.pal.token(a.Display.Token)
	bar, bg := lipgloss.NewStyle().Foreground(lipgloss.Darken(col, 0.5)).Render("▏"), m.pal.raised
	if selected {
		bar, bg = lipgloss.NewStyle().Foreground(col).Render("▌"), m.pal.selected
	}
	return bar + m.pal.withBg(m.cardBody(a, w-1, 1, selected)[0], w-1, bg)
}

// Floors for a card line's text past its indent (" ◆ " or three spaces),
// which context and place never cut below: the title must stay readable; a
// folder needs less: minFolder when the width sets the place form for a
// whole column, placeFolder (four letters and …, atla…) when each card
// decides; and the common state "turn done" stays whole beside the widest
// context form.
const (
	cardIndent  = 3
	minTitle    = 12
	minFolder   = 8
	placeFolder = 5
	minState    = 9
	// sinceSlot fits the widest time-in-state.
	sinceSlot = 3
	// cardMargin ends a card's lines, before the outline.
	cardMargin = " "
	// placeGap is the minimum gap between a card's folder and its place, and
	// what separates a one-line card's title from its place.
	placeGap = "  "
)

// cardBody is a's card text, in lines of w cells. A card has glyph, title
// and time in state; folder, and place when attn hosts it; then activity.
// Its right edge is its status: time, place and context stacked. A zen card
// has glyph and title, then activity. A one-line card has the first line,
// with place after the title and context before the time, in forms that
// keep the title readable. Only the selected card's title is bold; unread
// draws nothing.
func (m Model) cardBody(a model.Agent, w, lines int, selected bool) []string {
	return m.cardBodyWith(a, w, lines, selected, m.manyHarnesses())
}

func (m Model) cardBodyWith(a model.Agent, w, lines int, selected, manyH bool) []string {
	st := m.pal.styles()
	title := st.text
	if selected {
		title = st.strongBold
	}
	glyph := " " + m.statusStyle(a.Display.Token).Render(a.Display.Glyph) + " "
	since := st.subtle.Render(model.FormatSince(m.now.Sub(a.Since)))
	switch lines {
	case 1:
		return []string{m.lineBody(a, glyph, title, since, w)}
	case zenCardLines:
		if m.narrow() {
			return m.narrowCardBody(a, glyph, title, since, w)
		}
		return []string{
			fit(glyph+m.titleText(a, title, w-len(cardMargin)-cardIndent), w-len(cardMargin)) + cardMargin,
			fit(spaces(cardIndent)+m.detailText(a), w-len(cardMargin)) + cardMargin,
		}
	}
	tail := since + cardMargin
	if w-lipgloss.Width(tail)-1 <= cardIndent {
		tail = cardMargin // time in state goes before the glyph: a card always says its state
	}
	return []string{
		spread(glyph+m.titleText(a, title, w-lipgloss.Width(tail)-1-cardIndent), tail, w),
		m.folderLineWith(a, w, manyH),
		m.stateLine(a, w),
	}
}

// chiefsMark follows the title of an agent the chief of staff started.
const chiefsMark = "◇"

// titleText is a's title in style, and after it, for one the chief started, its
// mark, the title cut for it to show in w cells. Any other's is whole: what draws
// it cuts it.
func (m Model) titleText(a model.Agent, style lipgloss.Style, w int) string {
	if a.Task == "" {
		return style.Render(a.Title)
	}
	mark := " " + m.pal.styles().accent.Render(chiefsMark)
	return style.Render(cut(a.Title, w-lipgloss.Width(mark))) + mark
}

func (m Model) folderLine(a model.Agent, w int) string {
	return m.folderLineWith(a, w, m.manyHarnesses())
}

func (m Model) folderLineWith(a model.Agent, w int, manyH bool) string {
	room := w - cardIndent - len(cardMargin)
	folder, place := folderOf(a, room, manyH), ""
	// A host's name makes its cards' places wider than any form's widest,
	// so each is checked against its own folder too.
	for _, form := range []placeForm{m.placeFormAt(room - minFolder - len(placeGap)), shortPlace} {
		p := m.place(a, form)
		if p != "" && room-len(placeGap)-lipgloss.Width(p) >= min(placeFolder, lipgloss.Width(folder)) {
			place = p
			break
		}
	}
	subtle := m.pal.styles().subtle
	indent := spaces(cardIndent)
	if place == "" {
		return fit(indent+subtle.Render(folder), w-len(cardMargin)) + cardMargin
	}
	left := room - len(placeGap) - lipgloss.Width(place)
	folder = cut(folderOf(a, left, manyH), left)
	return spread(indent+subtle.Render(folder), place+cardMargin, w)
}

func folderOf(a model.Agent, w int, manyH bool) string {
	lead := ""
	if manyH {
		lead = a.Harness + folderSep
	}
	if a.Tab != nil && a.Tab.Of > 1 {
		for _, marked := range []string{lead + a.Tab.Words(), a.Tab.Words()} {
			if left := w - lipgloss.Width(marked+folderSep); left >= min(placeFolder, lipgloss.Width(a.Folder)) {
				return marked + folderSep + cut(a.Folder, left)
			}
			if lipgloss.Width(marked) <= w {
				return marked
			}
		}
	}
	return lead + a.Folder
}

// folderSep separates harness, tab and folder on a card's folder line.
const folderSep = " · "

// manyHarnesses reports whether the board mixes harnesses.
func (m Model) manyHarnesses() bool {
	first := ""
	for _, c := range m.board.Columns {
		for _, a := range c.Rows {
			switch {
			case first == "":
				first = a.Harness
			case a.Harness != first:
				return true
			}
		}
	}
	return false
}

// stateLine is a card's last line, w cells: activity in its state's color,
// then context fill at the right.
func (m Model) stateLine(a model.Agent, w int) string {
	return m.withContext(a.Context, strings.Repeat(" ", cardIndent)+m.detailText(a), cardMargin, contextForms(a, cardMetersAt(w)), w)
}

// detailText is what is going on with a, in its state's color: a card's
// line of it, and Agents' NOW.
func (m Model) detailText(a model.Agent) string {
	return lipgloss.NewStyle().Foreground(m.pal.token(a.Display.Token)).Render(a.Detail)
}

// lineBody is a's one-line card, w cells: glyph and title, its place in the
// widest form that leaves the title minTitle cells beside its context, then
// context and time in state. The place goes after the title, not at the
// right as on a card: a one-line card's context has a gauge only when the
// title stays whole, so right-side places wouldn't line up.
func (m Model) lineBody(a model.Agent, glyph string, title lipgloss.Style, since string, w int) string {
	forms, tail := contextForms(a, lineMetersAt(w)), sinceTail(since)
	room := w - lipgloss.Width(glyph) - lipgloss.Width(tail) - len(placeGap)
	if len(forms) > 0 {
		room -= 1 + forms[len(forms)-1].slot()
	}
	place := m.place(a, m.placeFormAt(room-minTitle))
	if place != "" {
		room -= lipgloss.Width(place)
		a.Title = cut(a.Title, room)
		place = placeGap + place
	} else {
		room += len(placeGap)
	}
	return m.withContext(a.Context, glyph+m.titleText(a, title, room)+place, tail, forms, w)
}

// sinceTail is time in state at a card line's right, two cells after the
// context, right-aligned in its slot so a column's contexts line up, then
// the margin.
func sinceTail(since string) string {
	return "  " + strings.Repeat(" ", max(sinceSlot-lipgloss.Width(since), 0)) + since + cardMargin
}

// cardMetersAt are the context forms a card w cells wide may use, widest
// first: from the widest leaving the state minState cells down to the bare
// number; each card takes the first that keeps its state whole. None when
// even the number would cut the state below minState.
func cardMetersAt(w int) []meterForm {
	room := w - cardIndent - 1 - len(cardMargin) - minState
	for i, f := range cardMeters {
		if f.slot() <= room {
			return cardMeters[i:]
		}
	}
	return nil
}

// lineMetersAt are the context forms for a one-line card w cells wide:
// labeled with a gauge, when that leaves the title minTitle cells; else
// none, since a bare number would have no label. They depend only on the
// width, so a column's contexts line up.
func lineMetersAt(w int) []meterForm {
	if room := w - lipgloss.Width(sinceTail("")) - 1 - cardIndent - minTitle; room >= labeledMeters[len(labeledMeters)-1].slot() {
		return labeledMeters
	}
	return nil
}

// showsContext reports whether a's card shows context: only while its run
// is live.
func showsContext(a model.Agent) bool { return a.Activity != model.ActivityEnded }

// contextForms is forms while a's run is live, none once it has ended.
func contextForms(a model.Agent, forms []meterForm) []meterForm {
	if !showsContext(a) {
		return nil
	}
	return forms
}

// withContext is a w-cell card line: left, then c in the first form that
// keeps left whole, then tail at the right (at least a cell after left).
// The last form cuts left when none fits; with no forms the tail goes to
// the right edge.
func (m Model) withContext(c *model.Context, left, tail string, forms []meterForm, w int) string {
	meter := m.contextMeter(c, forms, w-lipgloss.Width(tail)-1-lipgloss.Width(left))
	if meter == "" {
		return spread(left, strings.TrimLeft(tail, " "), w)
	}
	return spread(left, meter+tail, w)
}

// ── Where an agent attn hosts is ────────────────────────────────────────

// placeForm is how a card says where an attn-hosted agent is.
type placeForm int

const (
	noPlace placeForm = iota
	// shortPlace: "in a tab", "in a split" (or "in a window", as besideIs
	// has it), "detached".
	shortPlace
	// longPlace: "attached in a tab", "attached in a split", "detached".
	longPlace
)

// placeFormAt is the widest place form that fits room cells for any place,
// so a column's cards match. The widest place is what opens beside the board.
func (m Model) placeFormAt(room int) placeForm {
	widest := model.Agent{Attached: true, AttachedIn: model.PlaceSplit}
	switch {
	case room >= lipgloss.Width(placeWords(widest, longPlace, m.besideIs())):
		return longPlace
	case room >= lipgloss.Width(placeWords(widest, shortPlace, m.besideIs())):
		return shortPlace
	}
	return noPlace
}

// place is where a is, in form: on another host, that host, faint ("on
// box", or "box" in shortPlace), or, while its machine isn't running, the
// host and its machine ("box asleep"), faint, but missing in the needs-you
// color; for an attn-hosted agent, then where it shows, cyan while a
// terminal shows it, faint when none does. "" for an adopted agent on this
// Mac (its own tab is its place), but for one attn can't tell the terminal
// of, and for noPlace.
func (m Model) place(a model.Agent, form placeForm) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	switch {
	case form == noPlace:
		return ""
	case unplaced(a) && form == longPlace:
		return faint.Render("terminal unknown")
	case unplaced(a):
		return faint.Render("terminal ?")
	case !a.Hosted() && !a.Remote():
		return ""
	}
	var words []string
	if a.Remote() {
		on := a.Host
		switch machine := machineWord(a.Machine); {
		case machine != "":
			on += " " + machine
		case form == longPlace:
			on = "on " + on
		}
		words = append(words, lipgloss.NewStyle().Foreground(m.machineColor(a)).Render(on))
	}
	if a.Hosted() {
		c := m.pal.faint
		if a.Attached {
			c = m.pal.cyan
		}
		words = append(words, lipgloss.NewStyle().Foreground(c).Render(placeWords(a, form, m.besideIs())))
	}
	return strings.Join(words, faint.Render(folderSep))
}

// unplaced reports whether a runs in a server whose terminals can't be told
// apart, so that attn can't say which shows it.
func unplaced(a model.Agent) bool {
	return live(a) && model.HarnessFactsOf(a.Harness).Unplaced && a.PID == 0 && a.TTY == "" && a.Terminal == ""
}

// machineWord is how the board says a host's machine that isn't running
// ("asleep"); "" while it runs, for a host of no provider, and for a state
// this board doesn't know.
func machineWord(s model.MachineState) string {
	switch s {
	case model.MachineAsleep, model.MachineStopped, model.MachineStarting, model.MachineMissing:
		return string(s)
	case model.MachineError:
		return "in error"
	case model.MachineRunning, model.MachineUnknown:
	}
	return ""
}

// machineText is where a is while its host's machine isn't running: "with
// box, asleep since 10:42:00"; "" otherwise.
func machineText(a model.Agent) string {
	word := machineWord(a.Machine)
	switch {
	case word == "":
		return ""
	case !a.MachineSince.IsZero():
		word += " since " + clock(a.MachineSince)
	}
	return "with " + a.Host + ", " + word
}

// machineColor is the color the board names a's host in: the needs-you
// color while its provider lists its machine no more, else faint.
func (m Model) machineColor(a model.Agent) color.Color {
	if a.Machine == model.MachineMissing {
		return m.pal.needs
	}
	return m.pal.faint
}

// placeWords is where attn-hosted a is shown, in form: the tab, split (called
// beside, besideIs's word) or
// board tab a terminal shows it in, or detached; plain "attached" when the
// daemon doesn't say which. A board that shows an agent in its own place is
// out of sight, so "in a board" is another board's card, or this one's for
// the poll after it returns.
func placeWords(a model.Agent, form placeForm, beside string) string {
	if !a.Attached {
		return "detached"
	}
	var where string
	switch a.AttachedIn {
	case model.PlaceTab:
		where = "in a tab"
	case model.PlaceSplit:
		where = "in a " + beside
	case model.PlaceBoard:
		where = "in a board"
	default:
		return "attached"
	}
	if form == longPlace {
		return "attached " + where
	}
	return where
}

// cut is s in at most w cells, ending in … when cut.
func cut(s string, w int) string {
	if lipgloss.Width(s) <= w {
		return s
	}
	return ansi.Truncate(s, max(w, 0), "…")
}
