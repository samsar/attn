package chief

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// memoryOver is the chief's memory over a fresh attn.db, its clock now.
func memoryOver(t *testing.T, now func() time.Time) (*Memory, store.Memory) {
	t.Helper()
	db := sqlitetest.Open(t)
	return NewMemory(MemoryOptions{Store: db, Now: now, Log: slog.New(slog.DiscardHandler)}), db
}

// keep adds notes to db as they are, past no cap.
func keep(t *testing.T, db store.Memory, notes ...store.NewNote) {
	t.Helper()
	for _, n := range notes {
		if _, _, err := db.AddNote(t.Context(), n); err != nil {
			t.Fatal(err)
		}
	}
}

// A note is cleaned, its secrets scrubbed and cut to 280 bytes; a repeat is
// answered as kept; the chief's are 3 a turn and 30 a day, everyone's 200
// a day, each refusal a *Full in words.
func TestMemoryNoteCaps(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.Local)
	m, db := memoryOver(t, func() time.Time { return now })
	ctx := t.Context()
	secret := "sk-ant-" + strings.Repeat("x", 40)
	kept, repeat, err := m.Note(ctx, NewNote{Scope: memory.You, Text: "key " + secret + "\x1b[2J " + strings.Repeat("é", 300), Source: memory.SourceYou})
	if err != nil || repeat || strings.Contains(kept.Text, secret) || strings.Contains(kept.Text, "\x1b") || len(kept.Text) > memory.MaxText {
		t.Fatalf("a note: %+v %v %v", kept, repeat, err)
	}
	if _, again, err := m.Note(ctx, NewNote{Scope: memory.You, Text: kept.Text, Source: memory.SourceChief}); err != nil || !again {
		t.Errorf("a repeat: %v %v", again, err)
	}
	if _, _, err := m.Note(ctx, NewNote{Scope: memory.You, Text: " \x00 ", Source: memory.SourceYou}); !errors.Is(err, ErrNoWords) {
		t.Errorf("no words: %v", err)
	}
	turn := now
	for i := range chiefNotesATurn {
		if _, _, err := m.Note(ctx, NewNote{Scope: memory.You, Text: fmt.Sprintf("turn note %d", i), Source: memory.SourceChief, Turn: turn}); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = m.Note(ctx, NewNote{Scope: memory.You, Text: "one past the turn", Source: memory.SourceChief, Turn: turn})
	if full, ok := errors.AsType[*Full](err); !ok || !strings.Contains(full.Why, "this turn") {
		t.Errorf("past the turn: %v", err)
	}
	for i := range chiefNotesADay {
		keep(t, db, store.NewNote{Scope: memory.You, At: now, Text: fmt.Sprintf("chief %d", i), Source: memory.SourceChief})
	}
	_, _, err = m.Note(ctx, NewNote{Scope: memory.You, Text: "past the day", Source: memory.SourceChief})
	if full, ok := errors.AsType[*Full](err); !ok || !strings.Contains(full.Why, "today") {
		t.Errorf("past the chief's day: %v", err)
	}
	for i := range notesADay {
		keep(t, db, store.NewNote{Scope: memory.You, At: now, Text: fmt.Sprintf("yours %d", i), Source: memory.SourceYou})
	}
	if _, _, err := m.Note(ctx, NewNote{Scope: memory.You, Text: "past everyone's day", Source: memory.SourceYou}); !isFull(err) {
		t.Errorf("past the day's 200: %v", err)
	}
	if why, err := m.FullNow(ctx); err != nil || why == "" {
		t.Errorf("full now: %q, %v", why, err)
	}
	now = now.Add(24 * time.Hour)
	if _, _, err := m.Note(ctx, NewNote{Scope: memory.You, Text: "a new day", Source: memory.SourceChief}); err != nil {
		t.Errorf("the next day: %v", err)
	}
}

func isFull(err error) bool {
	_, ok := errors.AsType[*Full](err)
	return ok
}

// yours is n notes of yours, "note 0" the oldest, a minute apart from at.
func yours(at time.Time, n int) []store.NewNote {
	out := make([]store.NewNote, n)
	for i := range out {
		out[i] = store.NewNote{Scope: memory.You, At: at.Add(time.Duration(i) * time.Minute), Text: fmt.Sprintf("note %d", i), Source: memory.SourceChief}
	}
	return out
}

// The desk's prompt holds a heading calling memory data, your notes from
// before it began, the newest first, whoever wrote them, and the projects
// with notes; a forgotten note isn't in it.
func TestDeskPrompt(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	m, db := memoryOver(t, func() time.Time { return now })
	ctx := t.Context()
	if got := m.DeskPrompt(ctx, 0); got != memoryHeading+"\nMemory holds no notes of yours yet.\n" {
		t.Errorf("an empty memory's part:\n%s", got)
	}
	keep(t, db,
		store.NewNote{Scope: memory.You, At: now, Text: "prefers squash merges", Source: memory.SourceChief},
		store.NewNote{Scope: memory.You, At: now, Text: "zebracorn is the codename", Source: memory.SourceYou},
		store.NewNote{Scope: memory.You, At: now, Text: "open: the sync PR waits on review", Source: "handoff"},
		store.NewNote{Scope: memory.Project("/src/attn"), At: now, Text: "tests need docker", Source: memory.SourceChief},
		store.NewNote{Scope: memory.You, At: now, Text: "written after the desk began", Source: memory.SourceYou},
	)
	if _, err := m.Forget(ctx, memory.You, 1); err != nil {
		t.Fatal(err)
	}
	want := memoryHeading + `
you #2 · 2026-11-17 · handoff · open: the sync PR waits on review
you #0 · 2026-11-17 · chief · prefers squash merges
projects with notes: /src/attn (1); memory_wake with a project reads one
`
	if got := m.DeskPrompt(ctx, 3); got != want {
		t.Errorf("the prompt's memory:\n%s\nwant:\n%s", got, want)
	}
}

// A desk begins from the newest notes that fit its 96 lines, the lines that
// count the older ones and name the projects among them.
func TestDeskPromptWithinItsLines(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name         string
		notes        int
		project      bool
		shown, older int
	}{
		{"all fit", memory.Lines, false, memory.Lines, 0},
		{"one too many", memory.Lines + 1, false, memory.Lines - 1, 2},
		{"beside a project", memory.Lines, true, memory.Lines - 2, 2},
		{"far too many", 300, true, memory.Lines - 2, 300 - memory.Lines + 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, db := memoryOver(t, func() time.Time { return now })
			keep(t, db, yours(now, tt.notes)...)
			if tt.project {
				keep(t, db, store.NewNote{Scope: memory.Project("/src/attn"), At: now, Text: "tests need docker", Source: memory.SourceChief})
			}
			view := strings.TrimPrefix(m.DeskPrompt(t.Context(), tt.notes), memoryHeading+"\n")
			lines := strings.Split(strings.TrimSuffix(view, "\n"), "\n")
			if len(lines) > memory.Lines {
				t.Errorf("%d lines, past the %d a desk begins from", len(lines), memory.Lines)
			}
			for i := range tt.shown {
				if want := fmt.Sprintf("you #%d ", tt.notes-1-i); !strings.HasPrefix(lines[i], want) {
					t.Fatalf("line %d is %q, want %s", i, lines[i], want)
				}
			}
			rest := lines[tt.shown:]
			if tt.older > 0 {
				if want := fmt.Sprintf("%d older: memory_recall finds them by their words", tt.older); len(rest) == 0 || rest[0] != want {
					t.Fatalf("after the notes: %q, want %q", rest, want)
				}
				rest = rest[1:]
			}
			if tt.project != (len(rest) == 1) {
				t.Errorf("the last lines are %q", rest)
			}
		})
	}
}

// A project's notes come beside yours, half the lines each, and what one
// doesn't need is the other's.
func TestWakeBesideAProject(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	m, db := memoryOver(t, func() time.Time { return now })
	attn := memory.Project("/src/attn")
	keep(t, db, yours(now, 20)...)
	for i := range 4 {
		keep(t, db, store.NewNote{Scope: attn, At: now, Text: fmt.Sprintf("attn's %d", i), Source: memory.SourceChief})
	}
	w, err := m.Wake(t.Context(), attn, 12, -1)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[memory.Scope]int{}
	for _, n := range w.Notes {
		counts[n.Scope]++
	}
	// Of 12 lines, one names the projects and one counts the older notes.
	if counts[memory.You] != 6 || counts[attn] != 4 || w.Older != 14 {
		t.Errorf("%v and %d older, want 6 of yours, 4 of the project's and 14 older", counts, w.Older)
	}
	if w.Notes[0].Pos != 19 || w.Notes[6].Scope != attn || w.Notes[6].Pos != 3 {
		t.Errorf("yours don't come first, newest first: %+v", w.Notes)
	}
}
