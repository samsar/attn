package chief

import (
	"fmt"
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
)

func BenchmarkMemoryWake(b *testing.B) {
	ctx := b.Context()
	base := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	db, err := sqlite.Open(ctx, b.TempDir()+"/attn.db", "", base)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })

	for i := range 2048 {
		if _, _, err := db.AddNote(ctx, store.NewNote{
			Scope:  memory.You,
			At:     base.Add(time.Duration(i) * time.Minute),
			Text:   fmt.Sprintf("note number %d about project architecture and decisions", i),
			Source: memory.SourceChief,
		}); err != nil {
			b.Fatal(err)
		}
	}
	m := NewMemory(MemoryOptions{Store: db})

	for b.Loop() {
		w, err := m.Wake(ctx, "", memory.Lines, -1)
		if err != nil || len(w.Notes) != memory.Lines-1 || w.Older != 2048-memory.Lines+1 {
			b.Fatalf("%d notes and %d older, %v", len(w.Notes), w.Older, err)
		}
	}
}
