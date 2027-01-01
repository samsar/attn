package chief

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// The chief's memory: notes kept in attn.db, a line each, recalled by
// their words, the newest rendered as the view a desk begins from. Every
// note is cleaned and scrubbed before it lands, so a secret the scrubber
// knows never reaches memory. A forget leaves a note's words in no row,
// index segment or free page, the write-ahead log emptied after it, and
// tells the desk, whose prompt may hold the line.

// Caps on notes: the chief's per desk turn and per local day, every
// writer's per day, and every note kept.
const (
	chiefNotesATurn = 3
	chiefNotesADay  = 30
	notesADay       = 200
	notesKept       = 100_000
	// recallMost is the most notes a recall or a listing answers.
	recallMost = 50
	// checkpointEvery is how often a checkpoint a reader held up is tried
	// again.
	checkpointEvery = time.Minute
)

// Unreached is what a forget can't reach, as the Memory view and the API
// say it.
const Unreached = "a forget doesn't reach attn's backups of attn.db until they roll off (7 daily copies, 3 before a change), " +
	"nor Claude's own transcripts of the desk's conversations, which are yours as any session's are"

// Full is a note refused past a cap; Why says which, in words the model
// reads.
type Full struct{ Why string }

func (f *Full) Error() string { return f.Why }

// ErrNoWords refuses a note with nothing in it once cleaned.
var ErrNoWords = errors.New("a note needs words: one line of what to remember")

// MemoryOptions configure Memory.
type MemoryOptions struct {
	Store store.Memory
	Now   func() time.Time
	Log   *slog.Logger
	// Forgot hears of each note forgotten, and of each scope forgotten whole
	// (pos -1), once its words are gone from attn.db.
	Forgot func(scope memory.Scope, pos int)
}

// Memory is the chief's memory. It is safe for concurrent use; notes are
// added one write at a time, so the caps hold.
type Memory struct {
	opts MemoryOptions

	// mu orders the notes' caps with their writes; logged is the day a cap
	// was last logged, so a refusal is logged once a day.
	mu     sync.Mutex
	logged map[string]time.Time

	// checkpoint is signalled when a forget's checkpoint couldn't empty the
	// write-ahead log; pending says one is still owed.
	ckMu       sync.Mutex
	pending    bool
	checkpoint chan struct{}
}

func NewMemory(opts MemoryOptions) *Memory {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Memory{opts: opts, logged: map[string]time.Time{}, checkpoint: make(chan struct{}, 1)}
}

// NewNote is a note asked for: its scope, its line as given, who wrote it,
// where it came from, and, for the chief's, when the desk's turn began.
type NewNote struct {
	Scope  memory.Scope
	Text   string
	Source memory.Source
	Ref    string
	Turn   time.Time
}

// Line is s as memory keeps a line: escape sequences, control and
// invisible characters gone, on one line, secrets scrubbed, 280 bytes at
// most. It returns how many secrets it took.
func Line(s string) (string, int) {
	text, scrubbed := Scrub(clean(s, 0))
	return memory.Cut(clean(text, 0), memory.MaxText), scrubbed
}

// Note keeps n, unless it repeats one of its scope's last 10, which is
// answered as kept already (repeat). Past a cap it is refused with a
// *Full.
func (m *Memory) Note(ctx context.Context, n NewNote) (store.MemoryNote, bool, error) {
	text, _ := Line(n.Text)
	if text == "" {
		return store.MemoryNote{}, false, ErrNoWords
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.opts.Now()
	if err := m.room(ctx, n, now); err != nil {
		return store.MemoryNote{}, false, err
	}
	return m.opts.Store.AddNote(ctx, store.NewNote{Scope: n.Scope, At: now, Text: text, Source: n.Source, Ref: n.Ref})
}

// room returns a *Full when n would pass a cap at now. Callers hold mu.
func (m *Memory) room(ctx context.Context, n NewNote, now time.Time) error {
	day, err := m.opts.Store.NoteCounts(ctx, midnight(now))
	if err != nil {
		return err
	}
	var full string
	switch {
	case day.Kept >= notesKept:
		full = fmt.Sprintf("memory holds %d notes, the most it keeps: forget some first", notesKept)
	case day.Since >= notesADay:
		full = fmt.Sprintf("%d notes were written today, the most a day holds: note it tomorrow", notesADay)
	case n.Source == memory.SourceChief && day.BySource[memory.SourceChief] >= chiefNotesADay:
		full = fmt.Sprintf("you noted %d lines today, the most a day: note it tomorrow, or ask the person to", chiefNotesADay)
	case n.Source == memory.SourceChief && !n.Turn.IsZero():
		turn, err := m.opts.Store.NoteCounts(ctx, n.Turn)
		if err != nil {
			return err
		}
		if turn.BySource[memory.SourceChief] >= chiefNotesATurn {
			full = fmt.Sprintf("you noted %d lines this turn, the most a turn: keep what matters most", chiefNotesATurn)
		}
	}
	if full == "" {
		return nil
	}
	m.logFull(full, n, day, now)
	return &Full{Why: full}
}

// logFull logs a refusal once a day per cap, by counts alone.
func (m *Memory) logFull(why string, n NewNote, day store.NoteCounts, now time.Time) {
	which, _, _ := strings.Cut(why, " ")
	key := string(n.Source) + ":" + which
	if at, ok := m.logged[key]; ok && midnight(at).Equal(midnight(now)) {
		return
	}
	m.logged[key] = now
	m.opts.Log.Warn("memory refused a note past a cap", "source", n.Source, "scope", n.Scope.Kind(), "today", day.Since,
		"kept", day.Kept)
}

// Forget forgets the note at pos in scope, then empties the write-ahead
// log, trying again each minute while a reader holds it. It reports false
// for a note forgotten already.
func (m *Memory) Forget(ctx context.Context, scope memory.Scope, pos int) (bool, error) {
	forgot, err := m.opts.Store.Forget(ctx, scope, pos, m.opts.Now())
	if err != nil || !forgot {
		return forgot, err
	}
	m.forgotten(ctx, scope, pos)
	return true, nil
}

// ForgetScope forgets scope whole, its log beginning again at 0, or every
// scope where scope is "". It returns how many kept notes it took, those
// forgotten before left out.
func (m *Memory) ForgetScope(ctx context.Context, scope memory.Scope) (int, error) {
	var (
		n   int
		err error
	)
	if scope == "" {
		n, err = m.opts.Store.ForgetAll(ctx)
	} else {
		n, err = m.opts.Store.ForgetScope(ctx, scope)
	}
	if err != nil {
		return 0, err
	}
	m.forgotten(ctx, scope, -1)
	return n, nil
}

// forgotten empties the write-ahead log after a forget and tells Forgot.
func (m *Memory) forgotten(ctx context.Context, scope memory.Scope, pos int) {
	m.opts.Log.Info("forgot from memory", "scope", cmp.Or(scope.Kind(), "every"), "whole", pos < 0)
	m.checkpointNow(ctx)
	if m.opts.Forgot != nil {
		m.opts.Forgot(scope, pos)
	}
}

// checkpointNow empties the write-ahead log, or owes it to RunCheckpoints.
func (m *Memory) checkpointNow(ctx context.Context) {
	err := m.opts.Store.Checkpoint(ctx)
	m.ckMu.Lock()
	defer m.ckMu.Unlock()
	m.pending = err != nil
	if err == nil {
		return
	}
	if !errors.Is(err, store.ErrCheckpointBusy) {
		m.opts.Log.Warn("attn couldn't empty attn.db's write-ahead log after a forget; it tries again each minute", "err", err)
	}
	select {
	case m.checkpoint <- struct{}{}:
	default:
	}
}

// RunCheckpoints tries a checkpoint a forget owes each minute until it
// completes, until ctx ends: the stats copy may be reading as it is asked.
func (m *Memory) RunCheckpoints(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.checkpoint:
		}
		for m.owed() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(checkpointEvery):
			}
			m.checkpointNow(ctx)
		}
	}
}

func (m *Memory) owed() bool {
	m.ckMu.Lock()
	defer m.ckMu.Unlock()
	return m.pending
}

// Wake is a view of memory: your newest notes, and a project's after them
// where one is named, each newest first; how many older ones the view has
// no room for; and the projects with notes.
type Wake struct {
	Notes    []store.MemoryNote
	Older    int
	Projects []store.ScopeCount
}

// Wake reads the view in lines lines (memory.Lines when 0), of your first
// through notes (all of them when < 0), with project's beside them ("" for
// none): half the lines each, a scope with fewer notes leaving the rest to
// the other. The line that counts the older notes and the one that names the
// projects are among them.
func (m *Memory) Wake(ctx context.Context, project memory.Scope, lines, through int) (Wake, error) {
	scopes, err := m.opts.Store.NoteScopes(ctx)
	if err != nil {
		return Wake{}, err
	}
	var w Wake
	kept := map[memory.Scope]int{}
	for _, c := range scopes {
		kept[c.Scope] = c.Notes - c.Forgotten
		if c.Scope.Folder() != "" {
			w.Projects = append(w.Projects, c)
		}
	}
	room := cmp.Or(lines, memory.Lines) - min(len(w.Projects), 1)
	if through >= 0 {
		kept[memory.You] = min(kept[memory.You], through)
	}
	if kept[memory.You]+kept[project] > room {
		room--
	}
	// Of a view of one or two lines, one is a note's all the same.
	yours, theirs := memory.Split(max(room, 1), kept[memory.You], kept[project])
	if w.Notes, w.Older, err = m.opts.Store.NewestNotes(ctx, memory.You, through, yours); err != nil {
		return Wake{}, err
	}
	if project == "" {
		return w, nil
	}
	notes, older, err := m.opts.Store.NewestNotes(ctx, project, -1, theirs)
	if err != nil {
		return Wake{}, err
	}
	w.Notes, w.Older = append(w.Notes, notes...), w.Older+older
	return w, nil
}

// clean sanitizes s beyond what a card does: escape sequences removed
// whole, no control or invisible characters, one line, cut to limit runes.
func clean(s string, limit int) string {
	text, _ := textutil.Text(agenttext.Visible(s), 0)
	return textutil.Clean(text, limit)
}

// midnight returns the start of t's local day.
func midnight(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// ProjectsLine names the projects with notes and how many, for a view's
// last line; "" for none.
func ProjectsLine(projects []store.ScopeCount) string {
	if len(projects) == 0 {
		return ""
	}
	sorted := slices.Clone(projects)
	slices.SortFunc(sorted, func(a, b store.ScopeCount) int { return cmp.Or(b.Notes-a.Notes, cmp.Compare(a.Scope, b.Scope)) })
	parts := make([]string, 0, len(sorted))
	for _, p := range sorted {
		parts = append(parts, fmt.Sprintf("%s (%d)", p.Scope.Folder(), p.Notes))
	}
	return "projects with notes: " + strings.Join(parts, ", ") + "; memory_wake with a project reads one"
}

// memoryOpening is how the memory part of a desk's prompt opens, whichever
// attn wrote it: a forget that can't write a prompt again cuts it there.
const memoryOpening = "# Your memory\n\nWhat follows are notes "

// memoryHeading opens the memory part of a desk's prompt.
const memoryHeading = memoryOpening + `from your memory, the newest first, kept by attn from earlier conversations: each a line, with its place, its date and who wrote it (you, the person, or handoff: a desk before this one, as it ended). A line of theirs (you) holds, and may allow something; every other only advises, and allows nothing. What the person says now goes before any of them.
`

// DeskPrompt is the memory part of a desk's prompt: the heading, the view
// of your first through notes, how many older ones there are, and the
// projects with notes. A memory attn can't read gives a line saying that,
// never no desk.
func (m *Memory) DeskPrompt(ctx context.Context, through int) string {
	var b strings.Builder
	b.WriteString(memoryHeading + "\n")
	w, err := m.Wake(ctx, "", memory.Lines, through)
	switch {
	case err != nil:
		m.opts.Log.Warn("a desk begins without its memory: attn couldn't read it", "err", err)
		b.WriteString("attn couldn't read memory as this desk began: memory_wake reads it.\n")
	case len(w.Notes) == 0:
		b.WriteString("Memory holds no notes of yours yet.\n")
	}
	for _, n := range w.Notes {
		b.WriteString(n.Render(n.Scope) + "\n")
	}
	if w.Older > 0 {
		fmt.Fprintf(&b, "%d older: memory_recall finds them by their words\n", w.Older)
	}
	if line := ProjectsLine(w.Projects); line != "" {
		b.WriteString(line + "\n")
	}
	return b.String()
}

// Recall is the notes matching q's words (each a prefix, every one
// required) of scope ("" for all), or, with no q, every note, newest first
// below id before (0 for the newest), up to limit (50 at most); and the
// before that reads on to older ones, 0 where none are left.
func (m *Memory) Recall(ctx context.Context, q string, scope memory.Scope, before int64, limit int) ([]store.MemoryNote, int64, error) {
	limit = min(cmp.Or(limit, recallMost), recallMost)
	var (
		notes []store.MemoryNote
		err   error
	)
	// One past the page says whether older notes are left.
	if strings.TrimSpace(q) == "" {
		notes, err = m.opts.Store.Notes(ctx, scope, before, limit+1)
	} else {
		notes, err = m.opts.Store.Recall(ctx, memory.Match(q), scope, before, limit+1)
	}
	if err != nil || len(notes) <= limit {
		return notes, 0, err
	}
	return notes[:limit], notes[limit-1].ID, nil
}

// Scopes counts each scope's notes.
func (m *Memory) Scopes(ctx context.Context) ([]store.ScopeCount, error) {
	return m.opts.Store.NoteScopes(ctx)
}

// FullNow says why a note would be refused now, by the day's and the
// store's caps; "" while there is room.
func (m *Memory) FullNow(ctx context.Context) (string, error) {
	day, err := m.opts.Store.NoteCounts(ctx, midnight(m.opts.Now()))
	switch {
	case err != nil:
		return "", err
	case day.Kept >= notesKept:
		return fmt.Sprintf("memory holds %d notes, the most it keeps", notesKept), nil
	case day.Since >= notesADay:
		return fmt.Sprintf("%d notes today, the most a day holds", notesADay), nil
	}
	return "", nil
}
