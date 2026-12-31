package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The library, a top-level view beside the board, opened by its key (7 by
// default) or the palette: your rules, workflows and notes, each a markdown
// file. Enter reads the one selected, one level in; e opens it in your editor,
// n adds one and X removes it (libraryacts.go). / finds by any word in an item,
// on the daemon, as you type. The files are yours to change by any means, so
// the view reads them again while it is open. Switching away keeps the search
// and the selection.

// viewLibrary is the library's name in the rule, and the palette's row for it.
const viewLibrary = "library"

// libraryAgain is how soon the library is read again while its view is open.
const libraryAgain = 2 * time.Second

const (
	// minItemTitle and minItemAbout are the narrowest an item's title and its
	// first paragraph are cut to.
	minItemTitle = 20
	minItemAbout = 16
	// maxItemWidth is the widest an item's text is drawn: longer lines are hard
	// to read.
	maxItemWidth = 100
)

// libraryView is the library, kept for the board's run: whether it shows, its
// search, the items as last read and for which words, how many there are in all,
// why the last read failed, and the selection. asking: a read is in flight;
// again: read once more after it; due: one waits for libraryAgain. wants is the
// key of an item to select once it is listed, and read the item open one level
// in.
type libraryView struct {
	open               bool
	search             search
	lib                model.Library
	words              string
	total              int
	have               bool
	err                string
	list               tableState
	wants              string
	asking, again, due bool
	read               itemView
}

// itemView is an item read full screen: which, its text once read, why the last
// read failed, and the first line shown.
type itemView struct {
	item   model.LibraryItem
	text   string
	have   bool
	err    string
	scroll int
}

// reading reports whether an item is open one level in.
func (v libraryView) reading() bool { return v.read.item.Name != "" }

// wanted is the words to find items by, "" for all of them.
func (v libraryView) wanted() string { return strings.TrimSpace(v.search.words()) }

type (
	// libraryMsg is the items that hold words, and the item open, where one is.
	libraryMsg struct {
		words string
		lib   model.Library
		err   error
		item  *itemMsg
	}
	// itemMsg is an item read again, of the one it was.
	itemMsg struct {
		of  model.LibraryItem
		now model.LibraryText
		err error
	}
	// libraryDueMsg: read the library again, while it is open.
	libraryDueMsg struct{}
)

// itemID names an item among the others: a file attn doesn't read can have
// the name of one it does.
func itemID(it model.LibraryItem) string {
	return strings.Join([]string{it.Kind, it.Name, it.Path}, "/")
}

// libraryItem is the palette's row that opens the library, showing key's key.
func libraryItem(key string) paletteItem {
	it := newItem(kindView, viewLibrary, "Library", key, viewSynonyms[viewLibrary])
	it.detail = "your rules, workflows and notes"
	return it
}

// openLibrary switches to the library with the search and selection you left,
// reading it again; from an item, it goes back to the list.
func (m Model) openLibrary() (Model, tea.Cmd) {
	if m.topViewShown() == viewLibrary {
		return m, nil
	}
	var closed tea.Cmd
	if m.open.id != "" {
		closed = m.closeAgent()
	}
	m.archived = archivedView{}
	m.leaveViews()
	m.library.open = true
	m.library.search.typing = false
	read := m.readLibrary()
	return m, tea.Batch(closed, read)
}

// readLibrary reads the items the search keeps, and the one open; with a read in
// flight, it queues exactly one more.
func (m *Model) readLibrary() tea.Cmd {
	if m.library.asking {
		m.library.again = true
		return nil
	}
	m.library.asking = true
	ctx, api, words, open, reading := m.ctx, m.api, m.library.wanted(), m.library.read.item, m.library.reading()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		msg := libraryMsg{words: words}
		msg.lib, msg.err = api.Library(ctx, words)
		if reading {
			now, err := api.LibraryItem(ctx, open.Kind, open.Name)
			msg.item = &itemMsg{of: open, now: now, err: err}
		}
		return msg
	}
}

// onLibrary takes in what a read found, unless the words changed since, then
// makes the one queued, or, while the library is open, another in a while.
func (m Model) onLibrary(msg libraryMsg) (tea.Model, tea.Cmd) {
	m.library.asking = false
	if msg.words == m.library.wanted() {
		m.takeLibrary(msg)
	}
	if msg.item != nil {
		m.takeItem(*msg.item)
	}
	m.refreshPalette()
	switch {
	case m.library.again:
		m.library.again = false
		return m, m.readLibrary()
	case !m.library.open || m.library.due:
		return m, nil
	}
	m.library.due = true
	return m, m.later(libraryAgain, libraryDueMsg{})
}

// takeLibrary shows the items read, the selection staying on its item, or on
// the one just made. A failed read leaves what one for the same words found
// before.
func (m *Model) takeLibrary(msg libraryMsg) {
	if msg.err != nil {
		if m.library.words != msg.words {
			m.library.lib.Items = nil
		}
		m.library.words, m.library.err = msg.words, whyNotLibrary(msg.err)
		return
	}
	m.library.lib, m.library.words, m.library.err, m.library.have = cleanLibrary(msg.lib), msg.words, "", true
	if msg.words == "" {
		m.library.total = len(msg.lib.Items)
	}
	t := m.libraryTable()
	if slices.ContainsFunc(t.rows, func(it model.LibraryItem) bool { return itemID(it) == m.library.wants }) {
		m.library.list.key, m.library.wants = m.library.wants, ""
	}
	t.pick(&m.library.list, t.at(m.library.list, t.shown(m.library.list)))
}

// takeItem shows the item open as read again; one that is gone closes, a toast
// saying so.
func (m *Model) takeItem(msg itemMsg) {
	r := &m.library.read
	if itemID(r.item) != itemID(msg.of) {
		return
	}
	apiErr, ok := errors.AsType[*client.APIError](msg.err)
	switch {
	case ok && apiErr.Status == http.StatusNotFound:
		m.addToast(toastInfo, quote(r.item.Title)+" is no longer in your library")
		m.library.read = itemView{}
		return
	case msg.err != nil:
		r.err = cleanErr(msg.err)
		return
	}
	text, _ := textutil.Text(msg.now.Text, 0)
	r.item, r.text, r.have, r.err = cleanItem(msg.now.LibraryItem), text, true, ""
	r.scroll = min(r.scroll, m.maxItemScroll())
}

// onLibraryDue reads the library again while it is open. Under an agent's view,
// or with the daemon gone, it only waits for the next time.
func (m Model) onLibraryDue() (tea.Model, tea.Cmd) {
	m.library.due = false
	switch {
	case !m.library.open:
		return m, nil
	case m.open.id != "" || !m.disconnectedAt.IsZero():
		m.library.due = true
		return m, m.later(libraryAgain, libraryDueMsg{})
	}
	return m, m.readLibrary()
}

// whyNotLibrary is why the library can't be read.
func whyNotLibrary(err error) string {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		return "this daemon runs an attn from before the library: attn daemon restart runs this one"
	}
	return cleanErr(err)
}

// cleanLibrary cleans every string of l that gets drawn, but for its paths,
// which are opened as they are and cleaned where they are drawn.
func cleanLibrary(l model.Library) model.Library {
	items := make([]model.LibraryItem, len(l.Items))
	for i, it := range l.Items {
		items[i] = cleanItem(it)
	}
	l.Items, l.Problems = items, cleanAll(l.Problems)
	return l
}

func cleanItem(it model.LibraryItem) model.LibraryItem {
	it.Kind, it.Name, it.Title, it.About, it.Problem = clean(it.Kind), clean(it.Name), clean(it.Title), clean(it.About), clean(it.Problem)
	return it
}

// itemSelected is the item the library's keys act on: the one open, else the
// one selected.
func (m Model) itemSelected() (model.LibraryItem, bool) {
	if m.library.reading() {
		return m.library.read.item, true
	}
	return m.libraryTable().selected(m.library.list)
}

// ── Keys ────────────────────────────────────────────────────────────────

// onLibraryKey handles a key in the library: the box while it has the keys,
// then back, moving, /, Enter and the item's keys. Esc clears a kept search
// before it goes back.
func (m Model) onLibraryKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch {
	case m.library.reading():
		return m.onItemKey(k)
	case m.library.search.typing:
		return m.onLibraryTyping(msg)
	case k == keys.Esc && m.library.search.on():
		m.library.search.clear()
		return m, m.readLibrary()
	case k == keys.Esc:
		m.leaveViews()
		return m, nil
	}
	switch name := m.keys.in(model.KeyViewLibrary, k); name {
	case keys.Back:
		m.leaveViews()
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		m.moveLibrary(name)
	case keys.Search:
		m.library.search.start()
	case keys.OpenItem:
		return m.openItem()
	default:
		return m.onSharedKey(name)
	}
	return m, nil
}

// onLibraryTyping handles a key while you type: changed words are looked for,
// the first item found selected; ↑ and ↓ move through them.
func (m Model) onLibraryTyping(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.library.search.key(msg) {
	case typedWords:
		return m.findInLibrary()
	case typedUp:
		m.moveLibrary(keys.MoveUp)
	case typedDown:
		m.moveLibrary(keys.MoveDown)
	case typedNothing:
	}
	return m, nil
}

func (m Model) findInLibrary() (tea.Model, tea.Cmd) {
	m.library.list = tableState{}
	return m, m.readLibrary()
}

func (m *Model) moveLibrary(name string) {
	_, h := m.bodySize()
	m.libraryTable().move(&m.library.list, name, h)
}

// onItemKey handles a key while an item is read: back to the list, scrolling,
// then the item's keys and the shared ones.
func (m Model) onItemKey(k string) (tea.Model, tea.Cmd) {
	name := m.keys.in(model.KeyViewLibrary, k)
	switch {
	case k == keys.Esc || name == keys.Back:
		m.library.read = itemView{}
		return m, nil
	case slices.Contains([]string{keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last}, name):
		m.scrollItem(name, 1)
		return m, nil
	}
	return m.onSharedKey(name)
}

// scrollItem scrolls the item read as binding name moves, so many times.
func (m *Model) scrollItem(name string, times int) {
	_, h := m.bodySize()
	most := m.maxItemScroll()
	for range times {
		m.library.read.scroll = movedRow(name, m.library.read.scroll, most+1, max(h-itemHead-2, 1))
	}
}

// openItem reads the item selected.
func (m Model) openItem() (tea.Model, tea.Cmd) {
	it, ok := m.itemSelected()
	switch {
	case !ok:
		return m, nil
	case it.Problem != "":
		m.addToast(toastErr, quote(it.Title)+" "+it.Problem)
		return m, nil
	}
	m.library.read = itemView{item: it}
	return m, m.readLibrary()
}

// clickLibrary selects the item at line y of the library's box, or reads it if
// already selected.
func (m Model) clickLibrary(y int) (tea.Model, tea.Cmd) {
	if m.library.reading() {
		return m, nil
	}
	t, s := m.libraryTable(), &m.library.list
	_, h := m.bodySize()
	i, ok := t.rowAt(*s, y, h)
	switch {
	case !ok:
		return m, nil
	case i == t.at(*s, t.shown(*s)):
		return m.openItem()
	}
	t.pick(s, i)
	return m, nil
}

// wheelLibrary moves the selection, or scrolls the item read, as the wheel
// turns.
func (m Model) wheelLibrary(name string) (tea.Model, tea.Cmd) {
	if m.library.reading() {
		m.scrollItem(name, wheelLines)
	} else {
		m.moveLibrary(name)
	}
	return m, nil
}

// ── Drawing it ──────────────────────────────────────────────────────────

func (m Model) libraryBody(w, h int) string {
	if m.library.reading() {
		return m.itemBody(w, h)
	}
	return m.libraryTable().draw(m.library.list, w, h)
}

// libraryTable is the items as the daemon lists them, the rules first, then the
// workflows, then the notes: KIND, TITLE, ABOUT and how long ago each CHANGED. A
// file attn doesn't read is faint, but for why in place of what it is about. On a
// narrow screen CHANGED goes first. Under the rows: what of the folder isn't
// listed, or, without any item, what the library is.
func (m Model) libraryTable() table[model.LibraryItem] {
	text, subtle, stuck := fg(m.pal.text), fg(m.pal.subtle), fg(m.pal.stuck)
	l := m.library.lib
	t := table[model.LibraryItem]{title: viewLibrary, rows: l.Items, key: itemID, slim: m.narrow(), zen: m.zen(), pal: m.pal, counted: m.libraryCount(), cols: []column[model.LibraryItem]{
		{header: "KIND", width: fitUpTo(0), zen: true, slim: slimEnd, cell: func(it model.LibraryItem) string { return subtle.Render(it.Kind) }},
		{header: "TITLE", width: flexFrom(minItemTitle), zen: true, name: true, slim: slimText, cell: func(it model.LibraryItem) string {
			return text.Render(ansi.Truncate(it.Title, m.titleMost(), "…"))
		}},
		{header: "ABOUT", width: flexFrom(minItemAbout), zen: true, lit: true, most: 3, cell: func(it model.LibraryItem) string {
			if it.Problem != "" {
				return stuck.Render(it.Problem)
			}
			return subtle.Render(it.About)
		}},
		{header: "CHANGED", width: fitUpTo(0), right: true, zen: true, drop: 1, cell: func(it model.LibraryItem) string { return subtle.Render(m.changedAgo(it)) }},
	}}
	t.dim = func(it model.LibraryItem) bool { return it.Problem != "" }
	w, _ := m.bodySize()
	w -= 5 // the box's edges, the selection's bar and a cell each side
	for _, p := range l.Problems {
		t.foot = append(t.foot, wrapped(stuck, p, w)...)
	}
	var about []string
	t.empty, about = m.emptyLibrary()
	if len(l.Items) == 0 {
		for _, line := range about {
			t.foot = append(t.foot, wrapped(fg(m.pal.faint), line, w)...)
		}
	}
	if m.library.err != "" && len(l.Items) > 0 {
		t.foot = append(t.foot, wrapped(stuck, m.library.err, w)...)
	}
	return t
}

func (m Model) changedAgo(it model.LibraryItem) string {
	if it.ChangedAt.IsZero() {
		return "–"
	}
	return model.FormatSince(m.now.Sub(it.ChangedAt))
}

// libraryCount is how many items there are, or how many of them a search keeps.
func (m Model) libraryCount() string {
	n := len(m.library.lib.Items)
	switch {
	case !m.library.have:
		return "(–)"
	case m.library.words == "":
		return fmt.Sprintf("(%d)", n)
	}
	return fmt.Sprintf("(%d of %d)", n, max(m.library.total, n))
}

// emptyLibrary is the line in place of the items, that there are none, and what
// goes under it: why they can't be read, or, where nothing has been put in the
// library yet, what it is, how to add to it, and what to keep out of it.
func (m Model) emptyLibrary() (empty string, about []string) {
	switch {
	case m.library.err != "":
		return "the library can't be read", []string{m.library.err}
	case !m.library.have:
		return "reading the library…", nil
	case m.library.words != "":
		return "nothing in the library holds “" + clean(m.library.words) + "”", nil
	}
	adds := "Put one in rules, workflows or notes there."
	if says := m.keys.says(keys.NewItem, "adds one"); says != "" {
		adds = says + ", or put a file in rules, workflows or notes there."
	}
	return "no rules, workflows or notes yet", []string{
		"The library is one place for how you want work done: rules for every task, workflows for one kind of task, and notes on why.",
		"Each is a markdown file in " + m.homely(m.library.lib.Dir) + ". " + adds,
		"They are plain text: keep passwords, keys and tokens out of them.",
	}
}

// homely is path with your home as ~, safe to draw.
func (m Model) homely(path string) string { return clean(textutil.Tilde(path, m.homeDir)) }

// itemHead is the rows over an item's text: where its file is, and a blank one.
const itemHead = 2

// itemBody is the item open, w×h: where its file is and when it changed, or why
// it can't be read now, over its text, which scrolls.
func (m Model) itemBody(w, h int) string {
	r := m.library.read
	if m.narrow() {
		return strings.Join(m.scrolled(m.itemPage(w), h, r.scroll), "\n")
	}
	left := fg(m.pal.subtle).Render(m.homely(r.item.Path))
	if r.err != "" {
		left = fg(m.pal.stuck).Render(ansi.Truncate(r.err, w, "…"))
	}
	head := spread(left, fg(m.pal.faint).Render("changed "+m.changedAgo(r.item)+" ago"), w)
	return head + "\n\n" + strings.Join(m.scrolled(m.itemSays(w), max(h-itemHead, 1), r.scroll), "\n")
}

// itemSays is itemLines, or that there are none.
func (m Model) itemSays(w int) []string {
	text := m.itemLines(w)
	switch {
	case !m.library.read.have:
		return []string{fg(m.pal.faint).Render("reading it…")}
	case len(text) == 0:
		return []string{fg(m.pal.faint).Render("nothing but its title yet")}
	}
	return text
}

// itemPage is the item open on a narrow screen, w wide, all of which scrolls: its title
// where the first line cuts it, where its file is, what it is and when it changed, or why
// it can't be read now, then its text.
func (m Model) itemPage(w int) []string {
	r := m.library.read
	var lines []string
	if m.titleCut(r.item.Title) {
		lines = wrapped(m.pal.styles().strongBold, r.item.Title, w)
	}
	for l := range strings.SplitSeq(ansi.Hardwrap(m.homely(r.item.Path), w, false), "\n") {
		lines = append(lines, fg(m.pal.subtle).Render(l))
	}
	lines = append(lines, fg(m.pal.faint).Render(r.item.Kind+" · changed "+m.changedAgo(r.item)+" ago"))
	if r.err != "" {
		lines = append(lines, wrapped(fg(m.pal.stuck), r.err, w)...)
	}
	return slices.Concat(lines, []string{""}, m.itemSays(w))
}

// itemLines is the text of the item open as lines at most w wide, without the
// heading that is its title, which the rule says.
func (m Model) itemLines(w int) []string {
	return m.prose(joined(untitled(m.library.read.text, m.library.read.item.Title)), min(w, maxItemWidth))
}

// maxItemScroll is the furthest the item open scrolls: until its end shows.
func (m Model) maxItemScroll() int {
	w, h := m.bodySize()
	if m.narrow() {
		return max(len(m.itemPage(w))-h, 0)
	}
	return max(len(m.itemLines(w))-max(h-itemHead, 1), 0)
}

// untitled is text less its first line where that is a heading that says title.
func untitled(text, title string) string {
	first, rest, _ := strings.Cut(text, "\n")
	if h := headingMark.FindStringSubmatch(first); h != nil && clean(plainText(h[1])) == clean(plainText(title)) {
		return rest
	}
	return text
}

// ownLine matches a line of markdown that begins something of its own, rather
// than going on with the paragraph over it.
var ownLine = regexp.MustCompile("^\\s*([-*•+]|\\d+[.)]|#{1,6}|>|\\||```|~~~|---|===)")

// joined is markdown with each paragraph on one line, as it means: a file is
// often wrapped by hand, to another width than the screen's.
func joined(text string) string {
	var out []string
	code, open := false, false // in a block of code; the line before can go on
	for l := range strings.SplitSeq(text, "\n") {
		words := strings.TrimSpace(l)
		fence := strings.HasPrefix(words, "```") || strings.HasPrefix(words, "~~~")
		if fence {
			code = !code
		}
		own := ownLine.MatchString(l)
		if open && !code && words != "" && !own {
			out[len(out)-1] += " " + words
		} else {
			out = append(out, l)
			// One indented and going on with nothing is code.
			indented := strings.HasPrefix(l, "    ") || strings.HasPrefix(l, "\t")
			open = !code && !fence && words != "" && (own || !indented) && !headingMark.MatchString(l) && !tableRow.MatchString(l)
		}
		// Two spaces at a line's end break it there.
		open = open && !strings.HasSuffix(l, "  ")
	}
	return strings.Join(out, "\n")
}

// libraryLocation is the library's location bar: a search kept, or, for an item,
// under roomyHeight rows, where it is and its title.
func (m Model) libraryLocation() string {
	if m.library.reading() {
		it := m.library.read.item
		fixed := m.barLeft("", viewLibrary, it.Kind)
		if !m.roomy() {
			fixed += "  " + fg(m.pal.strong).Render(ansi.Truncate(it.Title, minLocationTitle, "…"))
		}
		return spread(" "+fixed, cmp.Or(m.noticeAfter(fixed), m.navHints())+" ", m.w)
	}
	var kept string
	if s := m.library.search; s.on() && !s.typing {
		kept = m.kept(s)
	}
	fixed := m.barLeft(kept, viewLibrary)
	return spread(" "+fixed, m.noticeAfter(fixed)+" ", m.w)
}

// libraryTypingCount is what the status bar says of the library while you type.
func (m Model) libraryTypingCount() string {
	switch {
	case m.library.wanted() == "":
		return ""
	case m.library.err != "":
		return "not searched"
	case m.library.words != m.library.wanted():
		return "searching…"
	}
	return countOf(len(m.library.lib.Items), "item")
}

// libraryKeys are the library's status-bar keys: Enter on an item, then what
// can be done to it, a new one, the search's (Esc clearing one kept), then Esc
// to the board; or an item's, Esc going back to the list.
func (m Model) libraryKeys() []string {
	var pairs []string
	_, ok := m.itemSelected()
	if m.library.reading() {
		pairs = m.keys.moves(keys.MoveDown, keys.MoveUp)
	} else if ok {
		pairs = m.keys.pair(keys.OpenItem, "read →")
	}
	if ok {
		pairs = append(pairs, m.keys.pair(keys.EditItem, "edit")...)
	}
	pairs = append(pairs, m.keys.pair(keys.NewItem, "new")...)
	if ok {
		pairs = append(pairs, m.keys.pair(keys.RemoveItem, "remove")...)
	}
	if m.library.reading() {
		return append(pairs, keys.Esc, viewLibrary+" ←")
	}
	pairs = append(pairs, m.searchHints(m.library.search)...)
	if m.library.search.on() {
		return pairs
	}
	return append(pairs, keys.Esc, "board ←")
}
