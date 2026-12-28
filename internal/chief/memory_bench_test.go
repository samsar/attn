package chief

import (
	"fmt"
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
)

func BenchmarkMemoryWakeAndZoom(b *testing.B) {
	ctx := b.Context()
	base := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	db, err := sqlite.Open(ctx, b.TempDir()+"/attn.db", "", base)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })

	const n = 2048
	batch := make([]store.NewNote, 0, 128)
	for i := range n {
		batch = append(batch, store.NewNote{
			Scope:  memory.You,
			At:     base.Add(time.Duration(i) * time.Minute),
			Text:   fmt.Sprintf("note number %d about project architecture and decisions", i),
			Source: memory.SourceChief,
		})
		if len(batch) == 128 {
			if _, _, err := db.AddNotes(ctx, batch, nil); err != nil {
				b.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	// Mark all due summary nodes merged so Wake exercises the full binary tree.
	for {
		due, err := db.DueNodes(ctx, 256)
		if err != nil {
			b.Fatal(err)
		}
		if len(due) == 0 {
			break
		}
		merges := make([]store.Merge, len(due))
		for i, d := range due {
			merges[i] = store.Merge{
				Scope: d.Scope, Node: d.Node, Gen: d.Gen,
				Text: fmt.Sprintf("summary %s", d.Node), Model: "test", At: base,
			}
		}
		if _, err := db.Merge(ctx, merges, nil); err != nil {
			b.Fatal(err)
		}
	}

	m := NewMemory(MemoryOptions{Store: db})

	b.Run("Wake2048Notes", func(b *testing.B) {
		for b.Loop() {
			w, err := m.Wake(ctx, "", memory.Lines, -1)
			if err != nil || len(w.Lines) != memory.Lines {
				b.Fatalf("Wake: %d lines, %v", len(w.Lines), err)
			}
		}
	})

	b.Run("Zoom2048Notes", func(b *testing.B) {
		node := memory.Node{Level: 10, Idx: 0}
		for b.Loop() {
			lines, err := m.Zoom(ctx, memory.You, node)
			if err != nil || len(lines) != 2 {
				b.Fatalf("Zoom: %d lines, %v", len(lines), err)
			}
		}
	})
}
