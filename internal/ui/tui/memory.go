package tui

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The chief's memory, a top-level view beside the board and the chief's,
// opened by its key (4 by default) or the palette (Memory): what it holds
// at a glance, then every note, newest first, with its date, scope, writer
// and line, a page read as the selection nears the end of those read. /
// searches them through recall, x forgets the one selected after asking,
// and its foot says what a forget can't reach. It shows in the chief's
// frame (chiefOpen), so the app and location bars are the chief's; Esc goes
// to the board. Switching away keeps its search, notes and selection for
// the next switch to it. It reads memory again only as memory at a glance
// changes, not at every update, and as you switch to it.

// memoryRow is the palette's row that opens the chief's memory.
const memoryRow = "memory"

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
	list    listView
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
	m.archived, m.chiefOpen, m.mem.open = archivedView{}, true, true
	if m.mem.reads == 0 {
		read = m.fetchMemory(len(m.mem.notes))
	}
	return m, tea.Batch(closed, read)
}

// closeMemory goes to the board, the memory keeping its state for the next
// switch to it.
func (m *Model) closeMemory() { m.leaveChief() }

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
// or none are left, and the before that reads on.
func readNotes(ctx context.Context, api API, q string, want int) ([]model.MemoryNote, string, error) {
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
		if before == "" || len(notes) >= want {
			return notes, before, nil
		}
	}
}

// moreNotes reads the next page of notes once the selection is within a
// screen of the end of those read and more are left.
func (m *Model) moreNotes() tea.Cmd {
	if m.mem.before == "" || m.mem.paging || m.mem.list.row < len(m.mem.notes)-m.memoryRoom() {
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
			m.mem.list = listView{}
			read := m.fetchMemory(0)
			return m, read
		}
		return m, nil
	case k == keys.Esc && m.mem.search.on():
		m.mem.search.clear()
		m.mem.list = listView{}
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
		m.mem.list.row, m.mem.list.start = moved(name, m.mem.list.row, m.mem.list.start, len(m.mem.notes), m.memoryRoom())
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

// memoryRoom is the rows the notes get under the memory view's head: the
// page size.
func (m Model) memoryRoom() int {
	w, h := m.bodySize()
	return max(h-len(m.memoryHead(w))-len(m.memoryFoot(w)), 1)
}

// memoryBody is the chief's memory, w×h: its head, the notes, its foot.
func (m Model) memoryBody(w, h int) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	head, foot := m.memoryHead(w), m.memoryFoot(w)
	lines := head
	room := max(h-len(head)-len(foot), 1)
	switch {
	case m.mem.info == nil && m.mem.err != "":
		lines = append(lines, faint.Render(ansi.Truncate("can't read it: "+m.mem.err, w, "…")))
	case m.mem.info == nil:
		lines = append(lines, faint.Render("reading it…"))
	case len(m.mem.notes) == 0 && m.mem.search.on():
		lines = append(lines, faint.Render("no note holds those words"))
	case len(m.mem.notes) == 0:
		lines = append(lines, wrapped(faint, "no notes yet: the chief keeps a line when you say remember, and its handoffs keep what should outlast a desk", w)...)
	default:
		start, end := rowStack.window(len(m.mem.notes), room, m.mem.list.row, m.mem.list.start)
		for i := start; i < end; i++ {
			lines = append(lines, m.noteRow(m.mem.notes[i], w, i == m.mem.list.row))
		}
	}
	for len(lines) < h-len(foot) {
		lines = append(lines, "")
	}
	return strings.Join(append(lines[:min(len(lines), h-len(foot))], foot...), "\n")
}

// memoryHead is what memory holds, above the notes.
func (m Model) memoryHead(w int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	lines := []string{m.sectionTitle("MEMORY")}
	if i := m.mem.info; i != nil {
		lines[0] += faint.Render("  " + memoryWords(*i, m.now))
		lines[0] = ansi.Truncate(lines[0], w, "…")
		if why := cmp.Or(i.Off, i.Full); why != "" {
			lines = append(lines, wrapped(faint, why, w)...)
		}
	}
	return lines
}

// memoryFoot is what a forget can't reach, or the question of a forget.
func (m Model) memoryFoot(w int) []string {
	if n := m.mem.forgets; n != nil {
		ask := lipgloss.NewStyle().Foreground(m.pal.stuck)
		return wrapped(ask, fmt.Sprintf("forget “%s”? y forgets it, any other key keeps it", n.Text), w)
	}
	if m.mem.info == nil || m.mem.info.Unreached == "" {
		return nil
	}
	return wrapped(lipgloss.NewStyle().Foreground(m.pal.faint), upper(m.mem.info.Unreached)+".", w)
}

// memoryWords is what memory holds in words: "412 notes · 3 to merge ·
// merged 10:42", or why the compactor waits.
func memoryWords(i model.Memory, now time.Time) string {
	forgotten := 0
	for _, s := range i.Scopes {
		forgotten += s.Forgotten
	}
	parts := []string{countOf(i.Notes-forgotten, "note")}
	if i.Due > 0 {
		parts = append(parts, fmt.Sprintf("%d to merge", i.Due))
	}
	if !i.MergedAt.IsZero() {
		parts = append(parts, "merged "+clockOrDay(i.MergedAt, now))
	}
	if i.Waits != "" {
		parts = append(parts, i.Waits)
	}
	return strings.Join(parts, " · ")
}

// noteRow is one note, w cells wide: its date, scope, writer and line;
// bright behind a bar when selected.
func (m Model) noteRow(n model.MemoryNote, w int, selected bool) string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	if selected {
		text = lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true)
	}
	words := n.Text
	if n.Forgotten {
		words, text = "(forgotten)", lipgloss.NewStyle().Foreground(m.pal.faint)
	}
	cells := []string{
		subtle.Render(fit(n.At.Local().Format(time.DateOnly), 10)),
		subtle.Render(fit(scopeWords(n.Scope), 14)),
		subtle.Render(fit(n.Source, 7)),
	}
	line := ansi.Truncate(" "+strings.Join(cells, " ")+"  "+text.Render(words), w, "…")
	if !selected {
		return line
	}
	bar := lipgloss.NewStyle().Foreground(m.pal.accent).Render("▌")
	return bar + withBg(strings.TrimPrefix(line, " "), w-1, m.pal.selected)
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

// memoryLocation is the memory's location bar.
func (m Model) memoryLocation() string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	rest := subtle.Render("the chief's notes, newest first")
	if m.mem.search.on() && !m.mem.search.typing {
		rest = m.kept(m.mem.search)
	}
	return spread(" "+m.barLeft(rest, memoryRow), m.navHints()+" ", m.w)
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
