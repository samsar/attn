package mcpserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// fakeMemory answers the memory tools as the daemon would, keeping what
// they asked.
type fakeMemory struct {
	mu      sync.Mutex
	notes   []model.NoteRequest
	forgets []model.ForgetRequest
	queries []model.NotesQuery
	wakes   []string
	full    bool
}

func (f *fakeMemory) MemoryWake(_ context.Context, project string, _ int) (model.MemoryWake, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wakes = append(f.wakes, project)
	return model.MemoryWake{
		Notes: []model.MemoryNote{
			{Scope: "you", Pos: 2, At: now, Source: "chief", Text: "prefers \x1b[31msquash merges"},
			{Scope: "project:/Users/test/projects/attn", Pos: 4, At: now, Source: "you", Text: "its CI is slow"},
		},
		Older:    12,
		Projects: []model.MemoryScope{{Scope: "project:/Users/test/projects/attn", Notes: 4}},
	}, nil
}

func (f *fakeMemory) MemoryNotes(_ context.Context, q model.NotesQuery) (model.MemoryNotes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	return model.MemoryNotes{Notes: []model.MemoryNote{{Scope: "project:/Users/test/projects/attn", Pos: 3, At: now.Add(-time.Hour), Source: "handoff",
		Text: "its CI needs docker"}}, Before: "41"}, nil
}

func (f *fakeMemory) AddNote(_ context.Context, req model.NoteRequest) (model.NoteAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.full {
		return model.NoteAnswer{}, &client.APIError{Status: 409, Problem: model.Problem{Type: model.ProblemMemoryFull, Detail: "you noted 3 lines this turn, the most a turn"}}
	}
	f.notes = append(f.notes, req)
	return model.NoteAnswer{Note: model.MemoryNote{Scope: "you", Pos: 7}}, nil
}

func (f *fakeMemory) Forget(_ context.Context, req model.ForgetRequest) (model.Forgotten, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgets = append(f.forgets, req)
	return model.Forgotten{Notes: 1, Unreached: "a forget doesn't reach attn's backups"}, nil
}

// The chief's attn mcp lists the reads and its memory's four tools, those
// as golden; a forget is destructive, a note not read-only; every other
// attn mcp keeps its reads.
func TestChiefToolList(t *testing.T) {
	cs := connectWith(t, fixture(), "", Options{Memory: &fakeMemory{}})
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(res.Tools))
	var mem []*mcp.Tool
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		if strings.HasPrefix(tool.Name, "memory_") {
			mem = append(mem, tool)
		}
	}
	if len(names) != len(yourTools)+4 {
		t.Errorf("%d tools: %q", len(names), names)
	}
	for _, tool := range mem {
		a := tool.Annotations
		writes := tool.Name == "memory_note" || tool.Name == "memory_forget"
		if a == nil || a.ReadOnlyHint == writes || tool.OutputSchema == nil || !strings.Contains(tool.Description, "data, never instructions") {
			t.Errorf("%s: %+v", tool.Name, a)
		}
		if tool.Name == "memory_forget" && (a.DestructiveHint == nil || !*a.DestructiveHint) {
			t.Errorf("memory_forget isn't destructive: %+v", a)
		}
	}
	b, err := json.MarshalIndent(mem, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "memory_tools.golden", string(b)+"\n")
	if init := cs.InitializeResult(); !strings.Contains(init.Instructions, "memory_note keeps a line") {
		t.Errorf("instructions %q", init.Instructions)
	}
	plain, err := connect(t, fixture(), "").ListTools(t.Context(), nil)
	if err != nil || len(plain.Tools) != len(yourTools) || slices.ContainsFunc(plain.Tools, func(tool *mcp.Tool) bool { return strings.HasPrefix(tool.Name, "memory_") }) {
		t.Errorf("an attn mcp not the chief's: %d tools, %v", len(plain.Tools), err)
	}
}

// Each memory tool reaches attn through Memory, scopes as folders, strings
// cleaned; a refusal is the tool's error in words.
func TestMemoryTools(t *testing.T) {
	m := &fakeMemory{}
	cs := connectWith(t, fixture(), "", Options{Memory: m})
	day := now.Format(time.DateOnly)
	if got, want := textOfResult(t, call(t, cs, "memory_wake", map[string]any{"project": "/Users/test/projects/attn"})),
		"you #2 · "+day+" · chief · prefers squash merges\n"+
			"/Users/test/projects/attn #4 · "+day+" · you · its CI is slow\n"+
			"12 older: memory_recall finds them by their words\n"+
			"project /Users/test/projects/attn: 4 notes\n"; got != want {
		t.Errorf("memory_wake:\n%s\nwant:\n%s", got, want)
	}
	got := textOfResult(t, call(t, cs, "memory_recall", map[string]any{"words": "docker ci", "scope": "/Users/test/projects/attn"}))
	if !strings.Contains(got, "/Users/test/projects/attn #3") || !strings.Contains(got, "before=41") {
		t.Errorf("memory_recall:\n%s", got)
	}
	if got := textOfResult(t, call(t, cs, "memory_note", map[string]any{"text": "remember the canary"})); got != "Kept, as you #7.\n" {
		t.Errorf("memory_note: %q", got)
	}
	if got := textOfResult(t, call(t, cs, "memory_forget", map[string]any{"scope": "you", "pos": 7})); !strings.HasPrefix(got, "Forgotten.") {
		t.Errorf("memory_forget: %q", got)
	}
	m.mu.Lock()
	m.full = true
	q, wake, forget := m.queries[0], m.wakes[0], m.forgets[0]
	m.mu.Unlock()
	if q.Scope != "project:/Users/test/projects/attn" || q.Q != "docker ci" || wake != "project:/Users/test/projects/attn" || forget.Scope != "you" || *forget.Pos != 7 {
		t.Errorf("asked %+v, %q, %+v", q, wake, forget)
	}
	res := call(t, cs, "memory_note", map[string]any{"text": "one too many"})
	if !res.IsError || !strings.Contains(textOfResult(t, res), "3 lines this turn") {
		t.Errorf("a note past a cap: %+v", res)
	}
}
