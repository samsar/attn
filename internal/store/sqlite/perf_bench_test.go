package sqlite

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// seedPerfDB populates a realistic aged attn.db for repeatable before/after
// query and concurrency benchmarks.
func seedPerfDB(b *testing.B) *DB {
	b.Helper()
	dir := b.TempDir()
	ctx := b.Context()
	db, err := open(ctx, dir+"/attn.db", dir+"/backups", migrations.FS, t0)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })

	const (
		numAgents    = 200
		convsPer     = 10 // 2,000 conversations
		hostedPer    = 10 // 2,000 hosted rows
		proposalsPer = 10 // 2,000 proposals
		notesCount   = 3000
	)

	err = db.Write(ctx, func(tx store.Tx) error {
		for i := range numAgents {
			id := fmt.Sprintf("a-%012d", i)
			a := agent(id)
			a.Cwd = fmt.Sprintf("/work/proj-%d", i%20)
			if err := tx.PutAgent(a); err != nil {
				return err
			}
			for j := range convsPer {
				sid := fmt.Sprintf("sess-%04d-%02d", i, j)
				if err := tx.PutConversation(sid, id, t0.Add(time.Duration(j)*time.Minute)); err != nil {
					return err
				}
			}
			for j := range hostedPer {
				dirPath := fmt.Sprintf("/work/proj-%d", (i+j)%50)
				if i == 0 && j < 5 {
					dirPath = "/work/chief-home"
				}
				h := store.Hosted{
					RunID:     fmt.Sprintf("r-%04d-%02d", i, j),
					AgentID:   id,
					Harness:   "claude",
					Dir:       dirPath,
					State:     store.HostedEnded,
					CreatedAt: t0.Add(time.Duration(j) * time.Hour),
					EndedAt:   t0.Add(time.Duration(j)*time.Hour + time.Minute),
				}
				if err := tx.PutHosted(h); err != nil {
					return err
				}
			}
			for j := range 4 {
				field := []string{model.FieldTitle, model.FieldGoal, model.FieldStands, model.FieldHealth}[j]
				if err := tx.PutCardField(id, store.CardField{
					Name: field, Value: "value", By: model.AuthorChief, At: t0, Version: int64(j + 1),
				}); err != nil {
					return err
				}
				if err := tx.PutCardVersion(store.CardVersion{
					AgentID: id, Version: int64(j + 1), By: model.AuthorChief,
					At: t0.Add(time.Duration(j) * time.Minute), Fields: []string{field},
				}); err != nil {
					return err
				}
			}
			for j := range proposalsPer {
				state := model.ProposalAccepted
				ended := t0.Add(time.Duration(j)*time.Minute + time.Second)
				if j == 0 {
					state = model.ProposalOpen
					ended = time.Time{}
				}
				p := store.Proposal{
					ID:        fmt.Sprintf("p-%04d-%02d", i, j),
					AgentID:   id,
					Kind:      model.ProposalField,
					Target:    model.FieldStands,
					Payload:   `{"value":"x"}`,
					Hash:      fmt.Sprintf("h-%04d-%02d", i, j),
					Why:       "reason",
					By:        model.AuthorChief,
					Against:   "v1",
					State:     state,
					MadeAt:    t0.Add(time.Duration(j) * time.Minute),
					ExpiresAt: t0.Add(24 * time.Hour),
					EndedAt:   ended,
				}
				if err := tx.PutProposal(p); err != nil {
					return err
				}
			}
			for j := range 5 {
				runKey := fmt.Sprintf("pid:%d:%d", i, j)
				if err := tx.PutRun(store.Run{
					Key: runKey, AgentID: id, PID: i*10 + j, StartedAt: t0.Add(time.Duration(j) * time.Minute),
				}); err != nil {
					return err
				}
				if err := tx.PutRunArgs(runKey, []string{"claude", "--resume"}); err != nil {
					return err
				}
				if err := tx.EndRun(runKey, t0.Add(time.Duration(j)*time.Minute+30*time.Second)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}

	notes := make([]store.NewNote, 0, notesCount)
	for i := range notesCount {
		scope := memory.Scope(fmt.Sprintf("project:/work/proj-%d", i%15))
		if i%5 == 0 {
			scope = memory.You
		}
		src := memory.SourceChief
		ref := ""
		if i%30 == 0 {
			src = memory.SourceHandoff
			ref = fmt.Sprintf("sess-%04d-00#%d", i%20, i)
		}
		notes = append(notes, store.NewNote{
			Scope:  scope,
			At:     t0.Add(time.Duration(i) * time.Second),
			Text:   fmt.Sprintf("memory note number %d about project %d", i, i%15),
			Source: src,
			Ref:    ref,
		})
	}
	if _, _, err := db.AddNotes(ctx, notes, nil); err != nil {
		b.Fatal(err)
	}
	return db
}

func BenchmarkSQLiteQueries(b *testing.B) {
	db := seedPerfDB(b)
	ctx := b.Context()
	targetAgent := "a-000000000042"

	b.Run("Conversations", func(b *testing.B) {
		for b.Loop() {
			if _, err := db.Conversations(ctx, targetAgent); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("HostedIn", func(b *testing.B) {
		for b.Loop() {
			if _, err := db.HostedIn(ctx, "/work/chief-home"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("CardFieldsNamed", func(b *testing.B) {
		for b.Loop() {
			if _, err := db.CardFieldsNamed(ctx, model.FieldHealth); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("ProposalListEndedByAgent", func(b *testing.B) {
		for b.Loop() {
			if _, err := db.ProposalList(ctx, model.ProposalsEnded, targetAgent, "", 20); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("MemoryNotesByScope", func(b *testing.B) {
		for b.Loop() {
			if _, err := db.Notes(ctx, memory.Project("/work/proj-3"), 2500, 50); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("MemoryStats", func(b *testing.B) {
		for b.Loop() {
			if _, err := db.MemoryStats(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("HandoffLines", func(b *testing.B) {
		for b.Loop() {
			if _, err := db.HandoffLines(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("DueNodes", func(b *testing.B) {
		for b.Loop() {
			if _, err := db.DueNodes(ctx, 16); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("PruneNoOp", func(b *testing.B) {
		for b.Loop() {
			if err := db.Prune(ctx, t0.Add(time.Hour), "/work/chief-home"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("ConversationAgentsAll", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			m, err := db.ConversationAgents(ctx)
			if err != nil || len(m) == 0 {
				b.Fatal(err)
			}
		}
	})
	b.Run("ConversationAgentsOf10", func(b *testing.B) {
		want := make([]string, 10)
		for i := range 10 {
			want[i] = fmt.Sprintf("sess-%04d-00", i*20)
		}
		b.ReportAllocs()
		for b.Loop() {
			m, err := db.ConversationAgentsOf(ctx, want)
			if err != nil || len(m) != 10 {
				b.Fatalf("got %d, %v", len(m), err)
			}
		}
	})
	b.Run("ConcurrentReads4", func(b *testing.B) {
		b.ResetTimer()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range max(1, b.N/4) {
					if _, err := db.Conversations(ctx, targetAgent); err != nil {
						b.Error(err)
						return
					}
				}
			})
		}
		wg.Wait()
	})
}
