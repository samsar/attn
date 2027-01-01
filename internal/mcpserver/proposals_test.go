package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// fakeProposals answers the change tools as the daemon would, keeping what
// they asked.
type fakeProposals struct {
	mu       sync.Mutex
	queries  []model.ProposalsQuery
	proposed []model.ProposeRequest
	writes   []model.CardPatch
	refuse   bool
	review   model.SessionsReview
	asked    []string // of sessions_review: days and folder
}

func (f *fakeProposals) SessionsReview(_ context.Context, days int, folder string) (model.SessionsReview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, strconv.Itoa(days)+" "+folder)
	return f.review, nil
}

// planted is a value with an escape and an invisible character, which no
// answer may carry.
const planted = "tests \x1b[31mfail\u200b"

func (f *fakeProposals) Proposals(_ context.Context, q model.ProposalsQuery) (model.Proposals, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	return model.Proposals{Proposals: []model.Proposal{{
		ID: "p-000000000001", Agent: "a-000000000001", Title: "fix " + planted, Kind: model.ProposalField, Target: model.FieldStands,
		Does: "a new line on where it stands", Field: &model.FieldChange{Name: model.FieldStands, To: model.FieldValue{Text: planted}, Now: model.FieldValue{Text: "tests pass"}},
		Why: "CI went red", State: model.ProposalDeclined, MadeAt: testTime, ExpiresAt: testTime.Add(24 * time.Hour), EndedAt: testTime.Add(time.Hour),
	}}}, nil
}

func (f *fakeProposals) Propose(_ context.Context, req model.ProposeRequest) (model.Proposed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse {
		return model.Proposed{}, &client.APIError{Status: http.StatusConflict, Problem: model.Problem{
			Type: model.ProblemDeclinedRecently, Detail: "the person declined this on Oct 2 12:00: don't propose it again before Oct 9 12:00"}}
	}
	f.proposed = append(f.proposed, req)
	return model.Proposed{Proposal: model.Proposal{ID: "p-000000000002", Target: req.Field, State: model.ProposalOpen, ExpiresAt: testTime.Add(24 * time.Hour)},
		Superseded: "p-000000000001"}, nil
}

func (f *fakeProposals) WriteCard(_ context.Context, id string, p model.CardPatch) (model.Card, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, p)
	return model.Card{Agent: id, Version: *p.Version + 1, Versions: []model.CardVersion{{Version: *p.Version + 1, By: model.AuthorChief, Fields: []string{model.FieldNextStep}}},
		Proposals: []model.Proposed{{Proposal: model.Proposal{ID: "p-000000000003", Target: model.FieldStands, State: model.ProposalOpen, ExpiresAt: testTime}}}}, nil
}

// testTime is the change tools' answers' time.
var testTime = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

// The change tools reach attn through Proposals: proposals lists every
// state unless asked, propose sends its status, write_card its version and
// lines; each answer is cleaned and in words; a refusal is the tool's error
// in the daemon's words.
func TestProposalTools(t *testing.T) {
	p := &fakeProposals{}
	cs := connectWith(t, fixture(), "", Options{Memory: &fakeMemory{}, Proposals: p})
	got := textOfResult(t, call(t, cs, "proposals", map[string]any{}))
	if !strings.Contains(got, "p-000000000001 · declined · fix tests fail: a new line on where it stands · CI went red") || strings.ContainsAny(got, "\x1b\u200b") {
		t.Errorf("proposals:\n%q", got)
	}
	res := call(t, cs, "propose", map[string]any{"agent": "a-000000000001", "kind": "status", "why": "merged",
		"status": map[string]any{"action": "wait", "on": "other", "note": "the review"}, "events": []int64{4}})
	if got := textOfResult(t, res); !strings.Contains(got, "Proposed, as p-000000000002, in place of p-000000000001") {
		t.Errorf("propose: %q", got)
	}
	var made proposalMade
	if b, err := json.Marshal(res.StructuredContent); err != nil || json.Unmarshal(b, &made) != nil || made.ID != "p-000000000002" || made.Superseded != "p-000000000001" {
		t.Errorf("propose's content %+v, %v", res.StructuredContent, err)
	}
	res = call(t, cs, "write_card", map[string]any{"agent": "a-000000000001", "version": 4, "next_step": "fix it", "stands": "tests fail", "why": "CI went red"})
	if got := textOfResult(t, res); got != "Wrote next_step; the card is at version 5.\nThe person wrote its stands: proposed, as p-000000000003.\n" {
		t.Errorf("write_card: %q", got)
	}
	p.mu.Lock()
	q, proposed, write := p.queries[0], p.proposed[0], p.writes[0]
	p.refuse = true
	p.mu.Unlock()
	if q.State != model.ProposalsAll || q.Limit != 200 || proposed.Kind != model.ProposalStatus || proposed.Status.On != model.WaitingOnOther ||
		proposed.Status.Note != "the review" || !slices.Equal(proposed.Events, []int64{4}) || *write.Version != 4 || *write.NextStep != "fix it" ||
		write.Why != "CI went red" || write.Title != nil {
		t.Errorf("asked %+v, %+v, %+v", q, proposed, write)
	}
	res = call(t, cs, "propose", map[string]any{"agent": "a-000000000001", "kind": "field", "field": "stands", "value": "x", "why": "y"})
	if !res.IsError || !strings.Contains(textOfResult(t, res), "declined this on") {
		t.Errorf("a refused proposal: %+v", res)
	}
	if res := call(t, cs, "propose", map[string]any{"agent": "a-000000000001", "kind": "message", "why": "y"}); !res.IsError {
		t.Error("a kind the tool doesn't take")
	}
}

// sessions_review is a week of what you typed unless asked for more, every text
// cleaned; and propose_library asks for the draft as it is.
func TestReviewTools(t *testing.T) {
	p := &fakeProposals{review: model.SessionsReview{
		Since: testTime, Prompts: 9, Older: 2, Note: "box isn't searched yet",
		Conversations: []model.ReviewedConversation{{Harness: "claude", Host: "box", Title: "fix " + planted, Folder: "/p/app", Said: []model.YourLine{{At: testTime, Text: "Keep it " + planted}}}},
		Repeats:       []model.Repeated{{Text: "Review " + planted, Times: 7, Conversations: 5, Folders: []string{"/p/app"}, First: testTime, Last: testTime}},
	}}
	cs := connectWith(t, fixture(), "", Options{Proposals: p})
	text := textOfResult(t, call(t, cs, "sessions_review", map[string]any{}))
	for _, want := range []string{"9 prompts since 2026-10-02 (the 2 oldest left out).", "box isn't searched yet", "in 5 conversations, 7 times, last on 2026-10-02: “Review tests fail”",
		"/p/app · fix tests fail · claude on box", ": Keep it tests fail"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	call(t, cs, "sessions_review", map[string]any{"days": 30, "folder": "/p/app"})
	if want := []string{"7 ", "30 /p/app"}; !slices.Equal(p.asked, want) {
		t.Errorf("asked %q, want %q", p.asked, want)
	}
	if res := call(t, cs, "propose_library", map[string]any{"kind": "note", "name": "x", "text": "x", "why": "x"}); !res.IsError {
		t.Error("took a note")
	}
	call(t, cs, "propose_library", map[string]any{"kind": "rule", "name": "x", "text": "# X\n\n- y", "why": "z"})
	if len(p.proposed) != 1 || p.proposed[0].Library == nil || *p.proposed[0].Library != (model.LibraryDraft{Kind: "rule", Name: "x", Text: "# X\n\n- y"}) {
		t.Errorf("proposed %+v", p.proposed)
	}
}

// The change tools are the chief's alone, each with an output schema and
// the data note; neither write is destructive, propose is idempotent and
// write_card isn't; proposals reads alone.
func TestProposalToolsAnnotations(t *testing.T) {
	cs := connectWith(t, fixture(), "", Options{Memory: &fakeMemory{}, Proposals: &fakeProposals{}})
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range list.Tools {
		byName[tool.Name] = tool
	}
	if want := len(yourTools) + 11; len(list.Tools) != want {
		t.Errorf("the chief's %d tools, want %d", len(list.Tools), want)
	}
	for name, want := range map[string]struct{ readOnly, idempotent bool }{
		"proposals": {true, false}, "propose": {false, true}, "propose_lesson": {false, true}, "propose_instructions": {false, true}, "propose_library": {false, true}, "sessions_review": {true, false}, "write_card": {false, false},
	} {
		tool := byName[name]
		if tool == nil {
			t.Fatalf("no %s", name)
		}
		a := tool.Annotations
		destructive := a.DestructiveHint != nil && *a.DestructiveHint
		if a.ReadOnlyHint != want.readOnly || (!want.readOnly && (a.IdempotentHint != want.idempotent || destructive)) ||
			tool.OutputSchema == nil || !strings.HasSuffix(tool.Description, dataNote) {
			t.Errorf("%s: %+v", name, a)
		}
	}
	plain, err := connect(t, fixture(), "").ListTools(t.Context(), nil)
	if err != nil || slices.ContainsFunc(plain.Tools, func(tool *mcp.Tool) bool {
		return slices.Contains([]string{"proposals", "propose", "propose_library", "sessions_review", "write_card"}, tool.Name)
	}) {
		t.Errorf("an attn mcp not the chief's has a change tool: %v", err)
	}
	if init := cs.InitializeResult(); !strings.Contains(init.Instructions, "write_card writes your own lines") {
		t.Errorf("instructions %q", init.Instructions)
	}
}
