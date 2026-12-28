package tui

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The chief's memory, a top-level view beside the board and the chief's,
// opened by its key (5 by default) or the palette (Memory): every note,
// newest first, in a table in a box titled memory with how many notes it
// holds, its date, scope, writer and line, a page read as the selection
// nears the end of those read; the rest of what it holds at a glance is in
// the location bar. /
// searches them through recall, x forgets the one selected after asking,
// and its foot says what a forget can't reach. It shows in the chief's
// frame (chiefOpen), so the app and location bars are the chief's; Esc goes
// to the board. Switching away keeps its search, notes and selection for
// the next switch to it. It reads memory again only as memory at a glance
// changes, not at every update, and as you switch to it.

// memoryRow is the palette's row that opens the chief's memory.
const memoryRow = "memory"

// The notes' columns: the widest a scope grows, and the narrowest a note is
// cut to.
const (
	maxScopeWidth = 14
	minNoteWidth  = 24
	// maxMemoryNotes caps how many notes the Memory view keeps in memory (and
	// re-fetches on refresh); older notes remain reachable via / search.
	maxMemoryNotes = 1000
)

// memoryView is the chief's memory, kept for the board's run: whether it
// shows, what it holds, the notes as last fetched for the search kept, the
// before that reads on past them ("" for none left) and whether that page is
// on its way, how many reads of it are on their way, the list's selection,
// the search, a note being asked about forgetting, and why the last fetch
// failed.
type memoryView struct {
	open    bool
	info    *model.Memory
	notes   []model.MemoryNote
	before  string
	paging  bool
	reads   int
	list    tableState
	search  search
	forgets *model.MemoryNote
	err     string
}

// memoryMsg is a fetch of the chief's memory for the words q.
type memoryMsg struct {
	q      string
	info   model.Memory
	notes  []model.MemoryNote
	before string
	err    error
}

// notesPageMsg is the page of notes for the words q read on from before
// from.
type notesPageMsg struct {
	q, from string
	page    model.MemoryNotes
	err     error
}

// forgotMsg is the answer to forgetting a note.
type forgotMsg struct {
	note model.MemoryNote
	res  model.Forgotten
	err  error
}

// memoryItem is the palette's row that opens the chief's memory, showing
// key's key.
func (Model) memoryItem(key string) paletteItem {
	it := newItem(kindView, memoryRow, "Memory", key, viewSynonyms[memoryRow])
	it.detail = "the chief's notes, newest first: / searches, x forgets one"
	return it
}

// openMemory switches to the chief's memory, in the chief's frame, as you
// left it: its search, notes and selection. It reads memory again, unless a
// read is on its way already, keeping the pages read; there already, it
// does nothing.
func (m Model) openMemory() (Model, tea.Cmd) {
	if m.topViewShown() == memoryRow {
		return m, nil
	}
	var closed, read tea.Cmd
	if m.open.id != "" {
		closed = m.closeAgent()
	}
	m.archived = archivedView{}
	m.leaveViews()
	m.chiefOpen, m.mem.open = true, true
	if m.mem.reads == 0 {
		read = m.fetchMemory(len(m.mem.notes))
	}
	return m, tea.Batch(closed, read)
}

// closeMemory goes to the board, the memory keeping its state for the next
// switch to it.
func (m *Model) closeMemory() { m.leaveViews() }

// fetchMemory reads memory and its notes for the search kept: want of them,
// a page at least, so reading again keeps the pages read. The read counts as
// on its way until its answer comes (onMemory).
func (m *Model) fetchMemory(want int) tea.Cmd {
	m.mem.reads++
	ctx, api, q := m.ctx, m.api, strings.TrimSpace(m.mem.search.words())
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		info, err := api.Memory(ctx)
		if err != nil {
			return memoryMsg{q: q, err: err}
		}
		notes, before, err := readNotes(ctx, api, q, want)
		return memoryMsg{q: q, info: info, notes: notes, before: before, err: err}
	}
}

// readNotes reads the notes matching q a page at a time until it has want
// (capped at maxMemoryNotes) or none are left, and the before that reads on.
func readNotes(ctx context.Context, api API, q string, want int) ([]model.MemoryNote, string, error) {
	want = min(want, maxMemoryNotes)
	var (
		notes  []model.MemoryNote
		before string
	)
	for {
		page, err := api.MemoryNotes(ctx, model.NotesQuery{Q: q, Before: before})
		if err != nil {
			return nil, "", err
		}
		notes, before = append(notes, page.Notes...), page.Before
		if len(notes) > maxMemoryNotes {
			notes = notes[:maxMemoryNotes]
			return notes, "", nil
		}
		if before == "" || len(notes) >= want {
			return notes, before, nil
		}
	}
}

// moreNotes reads the next page of notes once the selection is within a
// screen of the end of those read and more are left.
func (m *Model) moreNotes() tea.Cmd {
	if m.mem.before == "" || m.mem.paging || len(m.mem.notes) >= maxMemoryNotes || m.mem.list.row < len(m.mem.notes)-m.memoryRoom() {
		return nil
	}
	m.mem.paging = true
	ctx, api, q, from := m.ctx, m.api, strings.TrimSpace(m.mem.search.words()), m.mem.before
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		page, err := api.MemoryNotes(ctx, model.NotesQuery{Q: q, Before: from})
		return notesPageMsg{q: q, from: from, page: page, err: err}
	}
}

// onNotesPage adds a page of notes after those read, unless they were read
// again or for other words since it was asked; switched away from, the
// memory keeps it.
func (m Model) onNotesPage(msg notesPageMsg) (tea.Model, tea.Cmd) {
	if msg.q != strings.TrimSpace(m.mem.search.words()) || msg.from != m.mem.before {
		return m, nil
	}
	m.mem.paging = false
	if msg.err != nil {
		m.mem.err = cleanErr(msg.err)
		return m, nil
	}
	m.mem.notes, m.mem.before = append(m.mem.notes, cleanNotes(msg.page.Notes)...), msg.page.Before
	if len(m.mem.notes) >= maxMemoryNotes {
		m.mem.notes = m.mem.notes[:maxMemoryNotes]
		m.mem.before = ""
	}
	return m, nil
}

// cleanNotes is notes with every string the daemon served cleaned.
func cleanNotes(notes []model.MemoryNote) []model.MemoryNote {
	out := make([]model.MemoryNote, len(notes))
	for i, n := range notes {
		n.Scope, n.Source, n.Text = clean(n.Scope), clean(n.Source), clean(n.Text)
		out[i] = n
	}
	return out
}

// memoryMoved reports whether memory at a glance changed from was to now,
// so the Memory view reads its notes again.
func memoryMoved(was, now *model.ChiefMemory) bool {
	if was == nil || now == nil {
		return was != now
	}
	return was.Notes != now.Notes || was.Due != now.Due || !was.MergedAt.Equal(now.MergedAt) || was.Waits != now.Waits
}

// onMemory takes in a fetch, unless it was for words since changed;
// switched away from, the memory keeps it.
func (m Model) onMemory(msg memoryMsg) (tea.Model, tea.Cmd) {
	m.mem.reads = max(m.mem.reads-1, 0)
	if msg.q != strings.TrimSpace(m.mem.search.words()) {
		return m, nil
	}
	if msg.err != nil {
		m.mem.err = cleanErr(msg.err)
		return m, nil
	}
	info := msg.info
	info.Waits, info.Off, info.Full, info.Unreached = clean(info.Waits), clean(info.Off), clean(info.Full), clean(info.Unreached)
	notes := cleanNotes(msg.notes)
	m.mem.info, m.mem.notes, m.mem.before, m.mem.paging, m.mem.err = &info, notes, msg.before, false, ""
	m.mem.list.row = max(min(m.mem.list.row, len(notes)-1), 0)
	return m, nil
}

// onMemoryKey handles a key in the chief's memory: the search box while it
// has the keys, the answer while a forget is asked about, else moving, /,
// x, and back.
func (m Model) onMemoryKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch {
	case m.mem.forgets != nil:
		note := *m.mem.forgets
		m.mem.forgets = nil
		if k != "y" {
			return m, nil
		}
		return m, m.forgetCmd(note)
	case m.mem.search.typing:
		was := m.mem.search.words()
		m.mem.search.key(msg)
		if m.mem.search.words() != was {
			m.mem.list = tableState{}
			read := m.fetchMemory(0)
			return m, read
		}
		return m, nil
	case k == keys.Esc && m.mem.search.on():
		m.mem.search.clear()
		m.mem.list = tableState{}
		read := m.fetchMemory(0)
		return m, read
	case k == keys.Esc:
		m.closeMemory()
		return m, nil
	}
	switch name := m.keys.in(model.KeyViewMemory, k); name {
	case keys.Back:
		m.closeMemory()
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		_, h := m.bodySize()
		m.notesTable().move(&m.mem.list, name, h)
		return m, m.moreNotes()
	case keys.Search:
		m.mem.search.start()
	case keys.ForgetNote:
		if n, ok := m.noteSelected(); ok && !n.Forgotten {
			m.mem.forgets = &n
		}
	default:
		return m.onSharedKey(name)
	}
	return m, nil
}

func (m Model) noteSelected() (model.MemoryNote, bool) {
	if m.mem.list.row >= len(m.mem.notes) {
		return model.MemoryNote{}, false
	}
	return m.mem.notes[m.mem.list.row], true
}

// forgetCmd forgets note.
func (m Model) forgetCmd(note model.MemoryNote) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		pos := note.Pos
		res, err := api.Forget(ctx, model.ForgetRequest{Scope: note.Scope, Pos: &pos})
		return forgotMsg{note: note, res: res, err: err}
	}
}

// onForgot says how a forget went, and reads memory again.
func (m Model) onForgot(msg forgotMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.addToast(toastErr, "Couldn't forget the note: "+cleanErr(msg.err))
		return m, nil
	}
	m.addToast(toastOK, "Forgot the note")
	read := m.fetchMemory(len(m.mem.notes))
	return m, read
}

// memoryRoom is the rows the notes get in their box: the page size.
func (m Model) memoryRoom() int {
	_, h := m.bodySize()
	return m.notesTable().room(h)
}

// memoryBody is the chief's memory, w×h: its notes in a box, or, before
// the first read, that it reads them or why it can't.
func (m Model) memoryBody(w, h int) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	center := func(s string) string { return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render(s)) }
	switch {
	case m.mem.info == nil && m.mem.err != "":
		return center(ansi.Truncate("can't read the chief's memory: "+m.mem.err, w, "…"))
	case m.mem.info == nil:
		return center("reading the chief's memory…")
	}
	return m.notesTable().draw(m.mem.list, w, h)
}

// notesTable is the notes read, newest first, as a table, a log's way, the
// date first: DATE, SCOPE (you, or the project's folder), BY (who wrote it)
// and NOTE, a forgotten one faint; selected by its place, as the memory
// keeps it. The count is the notes memory holds, of which a search matched
// those read (and more, while more are left to read). Under the rows: why
// memory is off or full, and what a forget can't reach, or the question of
// a forget.
func (m Model) notesTable() table[model.MemoryNote] {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	t := table[model.MemoryNote]{title: memoryRow, rows: m.mem.notes, pal: m.pal, cols: []column[model.MemoryNote]{
		{header: "DATE", width: fitUpTo(0), zen: true, cell: func(n model.MemoryNote) string { return subtle.Render(n.At.Local().Format(time.DateOnly)) }},
		{header: "SCOPE", width: fitUpTo(maxScopeWidth), zen: true, drop: 2, cell: func(n model.MemoryNote) string { return subtle.Render(scopeWords(n.Scope)) }},
		{header: "BY", width: fitUpTo(0), zen: true, drop: 1, cell: func(n model.MemoryNote) string { return subtle.Render(n.Source) }},
		{header: "NOTE", width: flexFrom(minNoteWidth), zen: true, name: true, cell: func(n model.MemoryNote) string {
			if n.Forgotten {
				return "(forgotten)"
			}
			return text.Render(n.Text)
		}},
	}}
	t.dim = func(n model.MemoryNote) bool { return n.Forgotten }
	w, _ := m.bodySize()
	w -= 5 // the box's edges, the selection's bar and a cell each side
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	t.empty = "no notes yet"
	if m.mem.search.on() {
		t.empty = "no note holds those words"
	}
	var held int
	if i := m.mem.info; i != nil {
		held = heldNotes(*i)
		if why := cmp.Or(i.Off, i.Full); why != "" {
			t.foot = append(t.foot, wrapped(faint, why, w)...)
		}
	}
	t.counted = fmt.Sprintf("(%d)", held)
	if m.mem.search.on() {
		found := strconv.Itoa(len(m.mem.notes))
		if m.mem.before != "" {
			found += "+"
		}
		t.counted = fmt.Sprintf("(%s of %d)", found, held)
	}
	if len(m.mem.notes) == 0 && !m.mem.search.on() {
		t.foot = append(t.foot, wrapped(faint, "the chief keeps a line when you say remember, and its handoffs keep what should outlast a desk", w)...)
	}
	switch n := m.mem.forgets; {
	case n != nil:
		ask := lipgloss.NewStyle().Foreground(m.pal.stuck)
		t.foot = append(t.foot, wrapped(ask, fmt.Sprintf("forget “%s”? y forgets it, any other key keeps it", n.Text), w)...)
	case m.mem.info != nil && m.mem.info.Unreached != "":
		t.foot = append(t.foot, wrapped(faint, upper(m.mem.info.Unreached)+".", w)...)
	}
	return t
}

// heldNotes is how many notes memory holds, those forgotten left out.
func heldNotes(i model.Memory) int {
	forgotten := 0
	for _, s := range i.Scopes {
		forgotten += s.Forgotten
	}
	return i.Notes - forgotten
}

// mergeWords is what memory holds besides its notes: how many wait to be
// merged, when they last were, or why the compactor waits.
func mergeWords(i model.Memory, now time.Time) []string {
	var parts []string
	if i.Due > 0 {
		parts = append(parts, fmt.Sprintf("%d to merge", i.Due))
	}
	if !i.MergedAt.IsZero() {
		parts = append(parts, "merged "+clockOrDay(i.MergedAt, now))
	}
	if i.Waits != "" {
		parts = append(parts, i.Waits)
	}
	return parts
}

// scopeWords names a note's scope on its row: you, or the project's
// folder's last name.
func scopeWords(scope string) string {
	folder, ok := strings.CutPrefix(scope, "project:")
	if !ok {
		return scope
	}
	return folder[strings.LastIndexByte(folder, '/')+1:]
}

// memoryLocation is the memory's location bar, over its box: a search
// kept, then what memory holds besides its notes (how many wait to be
// merged, when they last were, or why the compactor waits); on the right,
// how old the board is, when that matters. The box's top edge has the
// count, and the status bar names ? here.
func (m Model) memoryLocation() string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	var rest []string
	if m.mem.search.on() && !m.mem.search.typing {
		rest = append(rest, m.kept(m.mem.search))
	}
	if i := m.mem.info; i != nil {
		if words := mergeWords(*i, m.now); len(words) > 0 {
			rest = append(rest, subtle.Render(strings.Join(words, " · ")))
		}
	}
	fixed := m.barLeft(strings.Join(rest, subtle.Render(" · ")), memoryRow)
	return spread(" "+fixed, m.noticeAfter(fixed)+" ", m.w)
}

// memoryKeys are the memory's status-bar keys: its search's (Esc clearing
// one kept), forgetting, then Esc to the board while no search is kept.
func (m Model) memoryKeys() []string {
	pairs := m.searchHints(m.mem.search)
	if n, ok := m.noteSelected(); ok && !n.Forgotten {
		pairs = append(pairs, m.keys.pair(keys.ForgetNote, "forget")...)
	}
	if m.mem.search.on() {
		return pairs
	}
	return append(pairs, keys.Esc, "board ←")
}

// memoryMatches is how many notes match while you type memory's search:
// "3 notes match", or "50+ notes match" while more are left to read.
func (m Model) memoryMatches() string {
	switch n := len(m.mem.notes); {
	case m.mem.before != "":
		return fmt.Sprintf("%d+ notes match", n)
	case n == 1:
		return "1 note matches"
	default:
		return fmt.Sprintf("%d notes match", n)
	}
}

// countOf is n and noun, made plural unless n is 1: "1 note", "3 notes".
func countOf(n int, noun string) string {
	return fmt.Sprintf("%d %s", n, plural(n, noun, noun+"s"))
}

// clockOrDay is t as a clock where it is today, else its day.
func clockOrDay(t, now time.Time) string {
	if t.Local().Format(time.DateOnly) == now.Local().Format(time.DateOnly) {
		return t.Local().Format("15:04")
	}
	return t.Local().Format("Jan 2")
}

// upper is s with its first letter upper case.
func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
