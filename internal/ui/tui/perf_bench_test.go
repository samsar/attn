package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

func benchModel(b *testing.B, nAgents int) Model {
	b.Helper()
	now := time.Date(2026, 10, 15, 14, 30, 0, 0, time.UTC)
	cols := []model.Column{
		{ID: model.ColumnNeedsYou, Label: "Needs you", Glyph: "◆", Token: model.TokenNeedsBlocking},
		{ID: model.ColumnRunning, Label: "Running", Glyph: "●", Token: model.TokenRunning},
		{ID: model.ColumnWaiting, Label: "Waiting", Glyph: "◔", Token: model.TokenWaiting},
		{ID: model.ColumnPaused, Label: "Paused", Glyph: "⏸", Token: model.TokenPaused},
	}
	harnesses := []string{model.HarnessClaude, model.HarnessOpenCode}
	for i := range nAgents {
		ci := i % len(cols)
		h := harnesses[i%len(harnesses)]
		a := model.Agent{
			ID:        fmt.Sprintf("a-%012d", i),
			Harness:   h,
			Host:      "local",
			Title:     fmt.Sprintf("Implement feature %d with detailed status", i),
			Folder:    fmt.Sprintf("project-%d", i%6),
			Cwd:       fmt.Sprintf("/Users/test/projects/project-%d", i%6),
			Since:     now.Add(-time.Duration(i*3+5) * time.Minute),
			CreatedAt: now.Add(-time.Duration(i+1) * time.Hour),
			Model:     "claude-opus-4-6",
			Detail:    "working on step 3 of the plan",
			Display: model.Display{
				Glyph: cols[ci].Glyph,
				Label: "turn done",
				Token: cols[ci].Token,
			},
			Context: &model.Context{UsedPercent: 32},
			Actions: []string{model.ActionDone, model.ActionDrop, model.ActionWait},
		}
		cols[ci].Rows = append(cols[ci].Rows, a)
		cols[ci].Count++
		cols[ci].Matching++
	}
	five := 42.0
	seven := 71.0
	m := newModel(b.Context(), nil, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return now })
	m.w, m.h = 160, 44
	m.view = model.ViewFull
	m.rows = make([]int, len(cols))
	m.starts = make([]int, len(cols))
	m.haveData = true
	m.board = model.Board{Columns: cols}
	m.usage = model.Usage{
		Accounts: []model.AccountUsage{
			{
				Harness: model.HarnessClaude,
				Limits: []model.UsageLimit{{
					ID: "claude", ReportedAt: now.Add(-2 * time.Minute),
					Windows: []model.LimitWindow{
						{Slot: "five_hour", Minutes: 300, UsedPercent: &five, ResetsAt: now.Add(2 * time.Hour)},
						{Slot: "seven_day", Minutes: 10080, UsedPercent: &seven, ResetsAt: now.Add(36 * time.Hour)},
					},
				}},
			},
			{
				Harness: model.HarnessCodex,
				Limits: []model.UsageLimit{{
					ID: "codex", ReportedAt: now.Add(-2 * time.Minute),
					Windows: []model.LimitWindow{
						{Slot: "five_hour", Minutes: 300, UsedPercent: &five, ResetsAt: now.Add(3 * time.Hour)},
					},
				}},
			},
		},
	}
	return m
}

func BenchmarkTUIRender(b *testing.B) {
	b.Run("Board30Agents", func(b *testing.B) {
		m := benchModel(b, 30)
		b.ResetTimer()
		for b.Loop() {
			v := m.View()
			if len(v.Content) == 0 {
				b.Fatal("empty view")
			}
		}
	})

	b.Run("AgentsTable50Agents", func(b *testing.B) {
		m := benchModel(b, 50)
		m.agentsView.open = true
		b.ResetTimer()
		for b.Loop() {
			v := m.View()
			if len(v.Content) == 0 {
				b.Fatal("empty view")
			}
		}
	})

	b.Run("ArchivedTable200Agents", func(b *testing.B) {
		m := benchModel(b, 10)
		archived := make([]model.Agent, 200)
		for i := range archived {
			leftAt := m.now.Add(-time.Duration(i+1) * time.Hour)
			archived[i] = model.Agent{
				ID:      fmt.Sprintf("arch-%04d", i),
				Harness: model.HarnessClaude,
				Title:   fmt.Sprintf("Archived agent task number %d", i),
				Folder:  fmt.Sprintf("repo-%d", i%8),
				Goal:    fmt.Sprintf("Finish goal %d cleanly", i),
				Left:    &model.Left{At: leftAt, How: model.LeftHow("done")},
				Display: model.Display{Glyph: "✓", Label: "done", Token: model.TokenDone},
			}
		}
		m.archived = archivedView{
			open: true,
			have: true,
			all:  archived,
			list: model.Archived{Total: 200, Matching: 200, Agents: archived},
		}
		b.ResetTimer()
		for b.Loop() {
			v := m.View()
			if len(v.Content) == 0 {
				b.Fatal("empty view")
			}
		}
	})

	b.Run("HelpOverlay", func(b *testing.B) {
		m := benchModel(b, 12)
		m.help.open = true
		b.ResetTimer()
		for b.Loop() {
			v := m.View()
			if len(v.Content) == 0 {
				b.Fatal("empty view")
			}
		}
	})

	b.Run("Transcript200Records", func(b *testing.B) {
		m := benchModel(b, 4)
		a := m.board.Columns[0].Rows[0]
		recs := make([]model.Record, 200)
		for i := range recs {
			recs[i] = model.Record{
				ID:   fmt.Sprintf("%d.0", i*100),
				At:   m.now.Add(-time.Duration(200-i) * time.Second),
				Kind: model.RecordText,
				Text: strings.Repeat("Assistant response paragraph with wrapped text and details. ", 3),
			}
		}
		m.open = agentView{
			id:  a.ID,
			tab: tabTranscript,
			transcript: transcriptView{
				agent:     a.ID,
				loaded:    true,
				following: true,
				records:   recs,
				sel:       len(recs) - 1,
			},
		}
		m.placeTranscript(&m.open.transcript)
		b.ResetTimer()
		for b.Loop() {
			v := m.View()
			if len(v.Content) == 0 {
				b.Fatal("empty view")
			}
		}
	})
}

func TestTranscriptExtendEmptyNoCloneAndTrimPrunesExpanded(t *testing.T) {
	recs := make([]model.Record, 10)
	for i := range recs {
		recs[i] = model.Record{ID: fmt.Sprintf("r-%d", i), Kind: model.RecordText, Text: "line"}
	}
	tv := transcriptView{
		loaded:    true,
		following: true,
		records:   recs,
		end:       "10.0",
		sel:       9,
	}
	beforePtr := &tv.records[0]
	tv.extend(model.Transcript{End: "10.0"})
	if &tv.records[0] != beforePtr {
		t.Fatalf("empty extend cloned records slice")
	}

	// Build > maxRecords with an expanded entry in the dropped prefix and one kept.
	many := make([]model.Record, maxRecords+100)
	for i := range many {
		many[i] = model.Record{ID: fmt.Sprintf("m-%d", i), Kind: model.RecordText}
	}
	tv = transcriptView{
		loaded:    true,
		following: true,
		records:   many,
		pages:     []pageStart{{at: 200, cursor: "c-200"}, {at: 400, cursor: "c-400"}},
		sel:       len(many) - 1,
		expanded:  map[string]bool{"m-5": true, "m-2050": true},
	}
	origCap := cap(many)
	origAddr := &many[200]
	tv.trim()
	if tv.expanded["m-5"] {
		t.Errorf("trimmed record m-5 remained in expanded map")
	}
	if !tv.expanded["m-2050"] {
		t.Errorf("kept record m-2050 was dropped from expanded map")
	}
	if &tv.records[0] == origAddr || cap(tv.records) >= origCap {
		t.Errorf("trimmed records slice not compacted: len=%d cap=%d (origCap=%d)", len(tv.records), cap(tv.records), origCap)
	}
}

func TestMemoryAndEventsCaps(t *testing.T) {
	m := newModel(t.Context(), nil, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	m.mem.notes = make([]model.MemoryNote, maxMemoryNotes)
	m.mem.before = "999"
	if cmd := m.moreNotes(); cmd != nil {
		t.Errorf("moreNotes should stop paging once maxMemoryNotes is reached")
	}

	m.open = agentView{id: "a-1", events: eventsView{
		list: make([]model.AgentEvent, maxAgentEvents),
		more: true,
	}}
	if cmd := m.fetchEvents(true); cmd != nil {
		t.Errorf("fetchEvents(true) should stop paging once maxAgentEvents is reached")
	}
}

func TestAdaptiveTickInterval(t *testing.T) {
	now := testNow
	m := newModel(t.Context(), nil, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return now })
	// Agent aged > 1h: idle interval backs off to toastFor (4s).
	m.board = model.Board{Columns: []model.Column{{Rows: []model.Agent{{ID: "a-1", Since: now.Add(-2 * time.Hour)}}}}}
	if d := m.nextTickDelay(); d != toastFor {
		t.Errorf("idle >1h delay = %v, want %v", d, toastFor)
	}
	// Agent aged 1m 58s: flips to 2m in 2s.
	m.board.Columns[0].Rows[0].Since = now.Add(-118 * time.Second)
	if d := m.nextTickDelay(); d != 2*time.Second {
		t.Errorf("1m58s delay = %v, want 2s", d)
	}
	// Agent aged 20s: flips every 1s.
	m.board.Columns[0].Rows[0].Since = now.Add(-20 * time.Second)
	if d := m.nextTickDelay(); d != time.Second {
		t.Errorf("20s delay = %v, want 1s", d)
	}
}
