package state

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// An errand may read the agents on the board whose conversation has begun,
// each with its news seq; never an agent off the board, one with no
// conversation, or the chief (isChief keeps it off every agent list).
func TestErrandAgents(t *testing.T) {
	f := newFixture(t)
	noConversation := run("fresh", model.ActivityNeedsYou, model.BecauseTurnDone)
	noConversation.Conversation = node.Conversation{}
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("done", model.ActivityRunning, ""), noConversation), t0)
	f.act("done", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	got := f.ErrandAgents()
	ids := make([]string, 0, len(got))
	for _, a := range got {
		ids = append(ids, a.Agent.ID)
	}
	if want := []string{AgentID("local", "a")}; !slices.Equal(ids, want) {
		t.Fatalf("errand agents %v, want %v", ids, want)
	}
	rec, err := f.rec.Agent(t.Context(), AgentID("local", "a"))
	if err != nil || got[0].News != rec.AttentionSeq || got[0].News == 0 {
		t.Errorf("its news %d, want its attention seq %d (%v)", got[0].News, rec.AttentionSeq, err)
	}
}

// No errand reads the chief's desk, though it needs you and its conversation
// has begun, nor a background job shown under the agent that started it.
func TestErrandAgentsLeaveOutTheChiefAndJobs(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(snapshot(desk, run("pid:43:1", model.ActivityRunning, ""), run("p", model.ActivityRunning, ""),
		startedJob("7c0ffee1", "p", model.ActivityRunning, "")), t0.Add(time.Second))
	rec, err := f.rec.Agent(t.Context(), AgentID("local", desk.Key))
	if err != nil || !rec.Begun || f.agent("bg:7c0ffee1").Parent != AgentID("local", "p") {
		t.Fatalf("the fixture: the desk's conversation hasn't begun (%v), or the job sits under no agent", err)
	}
	agents := f.ErrandAgents()
	ids := make([]string, 0, len(agents))
	for _, a := range agents {
		ids = append(ids, a.Agent.ID)
	}
	if want := []string{AgentID("local", "p"), AgentID("local", "pid:43:1")}; !slices.Equal(ids, want) {
		t.Errorf("errand agents %v, want %v", ids, want)
	}
}

// An errand is kept as it begins and as it ends; one a daemon left running
// is failed when the next starts, returning each agent's last; a page of
// errands names their agents' titles.
func TestErrandRecords(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	id := AgentID("local", "a")
	e := model.Errand{ID: "e-000000000001", Agent: id, Why: model.ErrandAfterTurn, Version: 0, Through: 3, Model: "sonnet",
		State: model.ErrandRunning, StartedAt: t0}
	if err := f.RecordErrand(e, t0); err != nil {
		t.Fatal(err)
	}
	last, err := f.FailRunningErrands(t0.Add(time.Minute))
	if err != nil || len(last) != 1 || last[0].State != model.ErrandFailed || last[0].Detail != whyDaemonStopped {
		t.Fatalf("after a daemon's restart: %+v, %v", last, err)
	}
	e.ID, e.State, e.StartedAt, e.EndedAt, e.TokensIn = "e-000000000002", model.ErrandDone, t0.Add(2*time.Minute), t0.Add(3*time.Minute), 9000
	if err := f.RecordErrand(e, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	page, before, err := f.Errands("", time.Time{}, 1)
	if err != nil || len(page) != 1 || page[0].ID != "e-000000000002" || page[0].Title != "title a" || before != "e-000000000002" {
		t.Fatalf("the first page: %+v, before %q, %v", page, before, err)
	}
	if page, before, err := f.Errands(before, time.Time{}, 1); err != nil || len(page) != 1 || page[0].ID != "e-000000000001" || before != "" {
		t.Errorf("the second page: %+v, before %q, %v", page, before, err)
	}
	if _, _, err := f.Errands("e-00000000000f", time.Time{}, 1); err == nil {
		t.Error("a page before an errand attn doesn't keep")
	}
	if day, err := f.ErrandsSince(t0); err != nil || day.Count != 2 || day.TokensIn != 9000 {
		t.Errorf("since t0: %+v, %v", day, err)
	}
}

// A card an errand writes names the errand and how many secrets the scrubber
// removed, in its event. Stuck lists agents judged stuck, newest first,
// leaving out those off the board or judged otherwise.
func TestErrandCardAndStuck(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, ""), run("c", model.ActivityRunning, "")), t0)
	write := func(key string, h model.HealthLine, at time.Time) {
		t.Helper()
		if _, err := f.WriteErrandCard(AgentID("local", key), 0, model.CardPatch{Health: &h}, "e-0000000000"+key+key, 2, at); err != nil {
			t.Fatal(err)
		}
	}
	write("a", model.HealthLine{Verdict: model.VerdictStuck, Why: "looping on TestSync"}, t0)
	write("b", model.HealthLine{Verdict: model.VerdictStuck, Why: "the build fails the same way"}, t0.Add(time.Minute))
	write("c", model.HealthLine{Verdict: model.VerdictFine, Why: "slow build"}, t0)
	events := f.rec.eventsOf(AgentID("local", "a"), store.EventCard)
	var p cardPayload
	if len(events) != 1 || json.Unmarshal(events[0].Payload, &p) != nil || p.Errand != "e-0000000000aa" || p.Scrubbed != 2 {
		t.Errorf("its card event: %+v (%+v)", events, p)
	}
	stuck, err := f.Stuck()
	if err != nil || len(stuck) != 2 || stuck[0].Agent != AgentID("local", "b") || stuck[1].Why != "looping on TestSync" || stuck[1].Title != "title a" {
		t.Errorf("stuck: %+v, %v", stuck, err)
	}
	f.act("b", model.ActionDrop, model.ActionRequest{}, t0.Add(2*time.Minute))
	if stuck, err := f.Stuck(); err != nil || len(stuck) != 1 || stuck[0].Agent != AgentID("local", "a") {
		t.Errorf("stuck once b was dropped: %+v, %v", stuck, err)
	}
}
