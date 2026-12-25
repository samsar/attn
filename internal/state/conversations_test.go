package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

type conversationRow struct {
	session string
	number  int
	started time.Time
	ended   time.Time
	end     model.ConversationEnd
}

func (f *fixture) conversations(id string) []conversationRow {
	f.t.Helper()
	cs, err := f.Conversations(id)
	if err != nil {
		f.t.Fatal(err)
	}
	if cs.Agent != id {
		f.t.Errorf("conversations of %q, want %q", cs.Agent, id)
	}
	out := make([]conversationRow, len(cs.Conversations))
	for i, c := range cs.Conversations {
		out[i] = conversationRow{c.SessionID, c.Number, c.StartedAt, c.EndedAt, c.End}
	}
	return out
}

// An agent's conversations, most recent first, each ended as the event log
// tells: /clear ends one, its process ending (with the hooks saying how) ends
// another, a resume begins one again, and an end the hooks don't explain is
// put down to its process.
func TestConversationEnds(t *testing.T) {
	f := newFixture(t)
	id := AgentID("local", "a")
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	hooked := func(s node.Snapshot) node.Snapshot {
		s.Health = withClaude(s.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
		return s
	}

	f.Apply(snapshot(run("a", model.ActivityRunning, "")), at(0))
	f.Apply(snapshot(withSession(run("a", model.ActivityRunning, ""), "session-a2")), at(1)) // /clear
	if got, want := f.conversations(id), []conversationRow{
		{"session-a2", 2, at(1), time.Time{}, model.EndCurrent},
		{"session-a", 1, at(0), at(1), model.EndNext},
	}; !slices.Equal(got, want) {
		t.Fatalf("after a /clear:\n%+v\nwant %+v", got, want)
	}

	// Its terminal closes, as its hooks tell.
	gone := hooked(snapshot())
	gone.Exits = map[string]model.Exit{"a": model.ExitClosed}
	f.Apply(gone, at(2))
	// Resumed in a new process, then cleared there.
	resumed := withSession(run("b", model.ActivityRunning, ""), "session-a2")
	f.Apply(snapshot(resumed), at(3))
	if got := f.conversations(id); got[0].end != model.EndCurrent || got[0].session != "session-a2" {
		t.Fatalf("resumed: %+v", got)
	}
	f.Apply(snapshot(withSession(resumed, "session-b2")), at(4))
	// It ends with nothing said of how.
	f.Apply(snapshot(), at(5))
	if got, want := f.conversations(id), []conversationRow{
		{"session-b2", 3, at(4), at(5), model.EndProcessEnded},
		{"session-a2", 2, at(1), at(4), model.EndNext},
		{"session-a", 1, at(0), at(1), model.EndNext},
	}; !slices.Equal(got, want) {
		t.Errorf("after it ended:\n%+v\nwant %+v", got, want)
	}

	if _, err := f.Conversations("a-ffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown agent: %v", err)
	}
}

// How each conversation ended, from the lifecycle events alone: every way one
// ends, a pane closing that ends none, and a conversation begun again.
func TestConversationEndsFromTheLog(t *testing.T) {
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ev := func(m int, typ, session string, payload any) store.Event {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return store.Event{At: at(m), Type: typ, SessionID: session, Payload: b}
	}
	none := struct{}{}
	life := []store.Event{
		ev(0, store.EventAdopted, "s1", none),
		ev(1, store.EventConversationStarted, "s2", none), // /clear: s1 ends
		ev(2, store.EventRunParked, "fork", none),         // ←: s2 ends, its fork goes on
		ev(3, store.EventRunEnded, "fork", runPayload{Run: "pane", Pane: true}),
		ev(4, store.EventRunEnded, "fork", runPayload{Run: "job", Exit: model.ExitVanished}),
		ev(5, store.EventRunStarted, "s3", none),
		ev(6, store.EventRunUnparked, "s4", none), // s3 was a job's: its session took it back
		ev(7, store.EventRunEnded, "s4", runPayload{Run: "r", Exit: model.ExitOnPurpose}),
		ev(8, store.EventRunStarted, "s1", none), // s1 resumed: it hasn't ended since
		ev(9, store.EventRunEnded, "", runPayload{Run: "r2"}),
	}
	want := map[string]ending{
		"s2":   {model.EndParked, at(2)},
		"fork": {model.EndVanished, at(4)},
		"s3":   {model.EndUnparked, at(6)},
		"s4":   {model.EndExited, at(7)},
	}
	if got := conversationEnds(life); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("ends:\n%v\nwant %v", got, want)
	}
	if got := endOf(model.ExitClosed); got != model.EndClosed {
		t.Errorf("a closed terminal: %s", got)
	}
}

func TestAgentEvents(t *testing.T) {
	f := newFixture(t)
	id := AgentID("local", "a")
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	f.act("a", model.ActionEdit, model.ActionRequest{Goal: new("ship the parser")}, t0.Add(2*time.Minute))
	f.act("a", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0.Add(3*time.Minute))

	page, err := f.Events(id, 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ source, typ, summary string }
	got := make([]row, 0, len(page.Events))
	for _, e := range page.Events {
		got = append(got, row{e.Source, e.Type, e.Summary})
	}
	want := []row{
		{"you", store.EventIntent, "active → waiting on ci"},
		{"you", store.EventCard, "you wrote on its card: goal · version 1"},
		{"poll", store.EventActivity, "needs you · turn done"},
	}
	if !slices.Equal(got, want) || !page.More || page.Agent != id {
		t.Errorf("the newest 3, more %v:\n%+v\nwant %+v", page.More, got, want)
	}
	older, err := f.Events(id, page.Events[2].Seq, 10)
	if err != nil || len(older.Events) != 1 || older.More || older.Events[0].Summary != "attn found it: running" || older.Events[0].SessionID != "session-a" {
		t.Errorf("before them: %+v, %v", older, err)
	}
	if !json.Valid(older.Events[0].Payload) {
		t.Errorf("payload %s", older.Events[0].Payload)
	}
	if _, err := f.Events("a-ffffffffffff", 0, 10); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown agent: %v", err)
	}
}

// The words for each kind of event, with payloads made as the state writes
// them.
func TestEventSummaries(t *testing.T) {
	payload := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	tests := []struct {
		typ     string
		payload any
		want    string
	}{
		{store.EventAdopted, adoptedPayload{Activity: model.ActivityRunning, Background: true}, "attn found it: running · in the background"},
		{store.EventRunStarted, runPayload{Run: "r"}, "a new process: its conversation resumed"},
		{store.EventRunEnded, runPayload{Run: "r", Exit: model.ExitOnPurpose}, "its process ended: you ended its session"},
		{store.EventRunEnded, runPayload{Run: "r", Pane: true}, "the pane showing its background job closed"},
		{store.EventRunParked, parkPayload{Run: "r", Job: "j"}, "parked: it went on in a background job"},
		{store.EventRunUnparked, parkPayload{Run: "r", Job: "j"}, "its session took it back; the background job goes on as another agent"},
		{store.EventMerged, mergedPayload{Agent: "a", Run: "r"}, "merged with the agent attn had made of its background job"},
		{store.EventConversationStarted, conversationPayload{SessionID: "s"}, "a new conversation in its process: /clear or /resume"},
		{store.EventConversationStarted, conversationPayload{SessionID: "s", First: true}, "it opened its conversation"},
		{store.EventIntent, intentPayload{From: store.Intent{Kind: model.IntentDone}, To: store.Intent{Kind: model.IntentActive}, Why: "it needs you again"}, "done → active · it needs you again"},
		{store.EventIntent, intentPayload{From: store.Intent{Kind: model.IntentActive}, To: store.Intent{Kind: model.IntentPaused, Until: time.Date(2026, 10, 9, 9, 0, 0, 0, time.Local)}}, "active → paused until Oct 9 09:00"},
		{store.EventSeen, seenPayload{Through: 4}, "marked read"},
		{store.EventUnread, seenPayload{Through: 4}, "marked unread"},
		{store.EventCard, cardPayload{Version: 3, Fields: []string{model.FieldGoal, model.FieldStands}}, "you wrote on its card: goal, where it stands · version 3"},
		{store.EventCard, editedPayload{To: editedCard{Title: "t", DoneWhen: "d"}}, "you edited its card: title, done when"},
		{store.EventCard, editedPayload{}, "you edited its card"},
		{"future.kind", struct{}{}, "future kind"},
	}
	for _, tt := range tests {
		if got := summary(store.Event{Type: tt.typ, Source: store.SourceYou, Payload: payload(tt.payload)}, model.HarnessClaude); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.typ, got, tt.want)
		}
	}
	chief := store.Event{Type: store.EventCard, Source: store.SourceChief, Payload: payload(cardPayload{Version: 4, Fields: []string{model.FieldNeeds}})}
	if got, want := summary(chief, model.HarnessClaude), "the chief of staff wrote on its card: needs from you · version 4"; got != want {
		t.Errorf("the chief's write: %q, want %q", got, want)
	}
}

// A transcript is the agent's current conversation or one of its others, of
// its harness, in the folder it ran in; never another agent's conversation.
func TestTranscriptOf(t *testing.T) {
	f := newFixture(t)
	id := AgentID("local", "a")
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, "")), t0)
	f.Apply(snapshot(withSession(run("a", model.ActivityRunning, ""), "session-a2"), run("b", model.ActivityRunning, "")), t0.Add(time.Minute))
	for _, tt := range []struct{ ask, session string }{{"", "session-a2"}, {"session-a", "session-a"}, {"session-a2", "session-a2"}} {
		q, err := f.Transcript(id, tt.ask)
		if want := (node.TranscriptQuery{Harness: "claude", SessionID: tt.session, Cwd: "/Users/test/projects/a"}); err != nil || q != want {
			t.Errorf("Transcript(%q) = %+v, %v; want %+v", tt.ask, q, err, want)
		}
	}
	for _, ask := range []string{"session-b", "nonsense"} {
		if _, err := f.Transcript(id, ask); !errors.Is(err, ErrNotFound) {
			t.Errorf("Transcript(%q): %v", ask, err)
		}
	}
	if _, err := f.Transcript("a-ffffffffffff", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown agent: %v", err)
	}
}

// A run attn found again says on its run.started what it was doing when
// found, which the stats replay its status from.
func TestRunStartedSaysWhatItDoes(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	f.Apply(snapshot(), t0.Add(time.Second))
	again := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
	again.Key = "pid:2:2"
	f.Apply(snapshot(again), t0.Add(2*time.Second))
	events := f.rec.eventsOf(AgentID("local", "a"), store.EventRunStarted)
	if p := payloadOf[runPayload](t, events, store.EventRunStarted); len(events) != 1 || p.Activity != model.ActivityNeedsYou || p.Because != model.BecauseTurnDone {
		t.Errorf("run.started %+v of %d", p, len(events))
	}
}
