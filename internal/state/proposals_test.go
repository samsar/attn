package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// desk is where the tests' proposals come from: no turn running, so only the
// day's caps count.
var desk = FromDesk{Ref: "session-desk#prompt"}

// proposeFixture is a fixture with agent a needing you, its where-it-stands
// yours, and b running.
func proposeFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, "")), t0)
	id := AgentID("local", "a")
	if _, err := f.WriteCard(id, model.AuthorYou, 0, model.CardPatch{Stands: new("tests pass")}, t0); err != nil {
		t.Fatal(err)
	}
	return f, id
}

// stands is a proposal of where a stands.
func stands(id, value string) model.ProposeRequest {
	return model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldStands, Value: &value, Why: "the tests broke since"}
}

// status is a proposal of a's status.
func status(id string, st model.StatusChange) model.ProposeRequest {
	return model.ProposeRequest{Agent: id, Kind: model.ProposalStatus, Status: &st, Why: "its PR merged"}
}

func (f *fixture) propose(req model.ProposeRequest, at time.Time) model.Proposed {
	f.t.Helper()
	p, err := f.Propose(req, desk, at)
	if err != nil {
		f.t.Fatalf("propose %+v: %v", req, err)
	}
	return p
}

// stored is proposal id as attn.db keeps it.
func (f *fixture) stored(id string) store.Proposal {
	f.t.Helper()
	p, err := f.rec.Proposal(f.t.Context(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// A field proposal shows both texts, scrubbed and cleaned; the same one again
// is kept once, and a different one supersedes it. Every proposal event is
// the chief's, holds no value or why, and is no news.
func TestProposeField(t *testing.T) {
	f, id := proposeFixture(t)
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
	before := f.agent("a")
	evidence := f.rec.eventsOf(id, store.EventCard)[0].Seq
	req := stands(id, "  tests fail\nafter sk-secret  ")
	req.Events = []int64{evidence}
	got := f.propose(req, t0.Add(time.Minute))
	p := got.Proposal
	want := &model.FieldChange{Name: model.FieldStands, To: model.FieldValue{Text: "tests fail after [removed]"},
		Now: model.FieldValue{Text: "tests pass"}, NowBy: model.AuthorYou}
	if got.Repeat || got.Superseded != "" || p.State != model.ProposalOpen || p.Kind != model.ProposalField || p.Target != model.FieldStands ||
		p.Title != "title a" || p.Does != "a new line on where it stands" || p.Why != "the tests broke since" || p.By != model.AuthorChief ||
		!p.ExpiresAt.Equal(t0.Add(time.Minute+24*time.Hour)) || fmt.Sprint(p.Field) != fmt.Sprint(want) ||
		len(p.Evidence) != 1 || p.Evidence[0].Seq != evidence || !strings.Contains(p.Evidence[0].Words, "you wrote on its card") {
		t.Fatalf("the proposal: %+v (field %+v)", p, p.Field)
	}
	if row := f.stored(p.ID); row.Scrubbed != 1 || row.Ref != desk.Ref || row.Against != "field:stands@1" || row.CardVersion != 1 {
		t.Errorf("its row: %+v", row)
	}
	if n := f.ProposalsNow(t0.Add(time.Minute)).Open; n != 1 {
		t.Errorf("%d open, want 1", n)
	}

	again := f.propose(req, t0.Add(2*time.Minute))
	if !again.Repeat || again.Proposal.ID != p.ID {
		t.Errorf("the same again: %+v, want answered as kept", again)
	}
	other := f.propose(stands(id, "tests fail on CI"), t0.Add(3*time.Minute))
	if other.Repeat || other.Superseded != p.ID || other.Proposal.ID == p.ID {
		t.Errorf("a different one: %+v, want it to supersede %s", other, p.ID)
	}
	if old := f.stored(p.ID); old.State != model.ProposalSuperseded || old.SupersededBy != other.Proposal.ID {
		t.Errorf("the superseded one: %+v", old)
	}

	events := f.rec.eventsOf(id, store.EventProposalMade, store.EventProposalSuperseded)
	if len(events) != 3 {
		t.Fatalf("proposal events %+v, want made, superseded, made", events)
	}
	for _, e := range events {
		if e.Source != store.SourceChief || strings.Contains(string(e.Payload), "tests") || strings.Contains(string(e.Payload), "broke") {
			t.Errorf("event %s: source %s, payload %s", e.Type, e.Source, e.Payload)
		}
	}
	if a := f.agent("a"); a.Unread || a.Since != before.Since {
		t.Errorf("after proposals: unread %v, since %v; want as before", a.Unread, a.Since)
	}
	if words := summary(events[0], model.HarnessClaude); words != "the chief proposed a new line on where it stands" {
		t.Errorf("words %q", words)
	}
}

// A title and a done-when are proposed whoever wrote them, decisions as
// items, and a status checked as its action checks it.
func TestProposeKinds(t *testing.T) {
	f, id := proposeFixture(t)
	title := "fix the race"
	p := f.propose(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldTitle, Value: &title, Why: "clearer"}, t0)
	if p.Proposal.Field.Now.Text != "title a" || p.Proposal.Field.NowBy != model.AuthorClaude || p.Proposal.Does != "a new title" {
		t.Errorf("a title over Claude's: %+v", p.Proposal.Field)
	}
	if _, err := f.WriteCard(id, model.AuthorYou, 1, model.CardPatch{Decisions: &[]string{"a mutex"}}, t0); err != nil {
		t.Fatal(err)
	}
	p = f.propose(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldDecisions, Items: []string{" a queue ", ""}, Why: "changed"}, t0)
	if d := p.Proposal.Field; !slices.Equal(d.To.Items, []string{"a queue"}) || !slices.Equal(d.Now.Items, []string{"a mutex"}) {
		t.Errorf("decisions: %+v", d)
	}
	if _, err := f.Propose(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldDecisions, Why: "moot"}, desk, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("decisions with no items: %v", err)
	}
	p = f.propose(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldDecisions, Items: []string{}, Why: "moot"}, t0)
	if d := p.Proposal.Field; len(d.To.Items) != 0 || !slices.Equal(d.Now.Items, []string{"a mutex"}) {
		t.Errorf("decisions cleared: %+v", d)
	}
	until := t0.Add(2 * time.Hour)
	for _, tt := range []struct {
		st   model.StatusChange
		does string
	}{
		{model.StatusChange{Action: model.ActionDone}, "mark it done"},
		{model.StatusChange{Action: model.ActionWait, On: model.WaitingOnCI}, "waiting on CI"},
		{model.StatusChange{Action: model.ActionWait, On: model.WaitingOnOther, Note: " the design review\n"}, "waiting on the design review"},
		{model.StatusChange{Action: model.ActionWait, On: model.WaitingOnTime, Until: until}, "waiting until " + until.Format("Jan 2 15:04")},
		{model.StatusChange{Action: model.ActionDrop}, "drop it"},
	} {
		p := f.propose(status(id, tt.st), t0)
		if p.Proposal.Does != tt.does || p.Proposal.Status == nil || p.Proposal.Status.Action != tt.st.Action {
			t.Errorf("%+v: %+v", tt.st, p.Proposal)
		}
		if tt.st.On == model.WaitingOnTime && !p.Proposal.ExpiresAt.Equal(until) {
			t.Errorf("a wait until %v expires %v, want then", until, p.Proposal.ExpiresAt)
		}
	}
	if n := f.ProposalsNow(t0).Open; n != 3 {
		t.Errorf("%d open; want 3, one per target", n)
	}
}

// What attn won't keep is refused, in words the chief reads.
func TestProposeRefusals(t *testing.T) {
	f, id := proposeFixture(t)
	other := AgentID("local", "b")
	otherEvent := f.rec.eventsOf(other)[0].Seq
	value := func(s string) *string { return &s }
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, ""),
		run("c", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.act("c", model.ActionDone, model.ActionRequest{}, t0)
	for _, tt := range []struct {
		name string
		req  model.ProposeRequest
		kind error
	}{
		{"an agent attn doesn't know", stands("a-000000000000", "x"), ErrNotFound},
		{"an agent off the board", stands(AgentID("local", "c"), "x"), ErrInvalid},
		{"a field the chief writes", model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldNextStep, Value: value("x"), Why: "y"}, ErrNotYours},
		{"the health line", model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldHealth, Value: value("x"), Why: "y"}, ErrInvalid},
		{"links", model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldLinks, Value: value("x"), Why: "y"}, ErrInvalid},
		{"no such field", model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: "mood", Value: value("x"), Why: "y"}, ErrInvalid},
		{"a value it holds", stands(id, " tests pass\n"), ErrInvalid},
		{"no value", model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldStands, Why: "y"}, ErrInvalid},
		{"no why", model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldStands, Value: value("x"), Why: " \n"}, ErrInvalid},
		{"a wait on nothing known", status(id, model.StatusChange{Action: model.ActionWait, On: "luck"}), ErrInvalid},
		{"a wait until the past", status(id, model.StatusChange{Action: model.ActionWait, On: model.WaitingOnTime, Until: t0.Add(-time.Hour)}), ErrInvalid},
		{"done with a note", status(id, model.StatusChange{Action: model.ActionDone, Note: "x"}), ErrInvalid},
		{"park", status(id, model.StatusChange{Action: model.ActionPark}), ErrInvalid},
		{"a message", model.ProposeRequest{Agent: id, Kind: "message", Why: "y"}, ErrInvalid},
		{"too many events", func() model.ProposeRequest { r := stands(id, "x"); r.Events = []int64{1, 2, 3, 4, 5, 6}; return r }(), ErrInvalid},
		{"another agent's event", func() model.ProposeRequest { r := stands(id, "x"); r.Events = []int64{otherEvent}; return r }(), ErrInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := f.Propose(tt.req, desk, t0)
			var refusal *Refusal
			if !errors.Is(err, tt.kind) || !errors.As(err, &refusal) || refusal.Reason == "" {
				t.Errorf("Propose = %v; want %v in words", err, tt.kind)
			}
		})
	}
	if n := f.ProposalsNow(t0).Open; n != 0 {
		t.Errorf("%d open after refusals", n)
	}
}

// The desk itself takes no proposals.
func TestProposeRefusesTheDesk(t *testing.T) {
	f, _ := chiefFixture(t)
	desk := AgentID("local", "pid:42:1")
	if _, err := f.Propose(status(desk, model.StatusChange{Action: model.ActionDone}), FromDesk{}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a proposal for the desk: %v", err)
	}
}

// One you declined isn't proposed again for 7 days: 6 days on it is
// refused, saying when; 8 days on it is kept.
func TestDeclinedNotProposedAgain(t *testing.T) {
	f, id := proposeFixture(t)
	p := f.propose(stands(id, "tests fail"), t0)
	if _, err := f.DeclineProposal(p.Proposal.ID, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	_, err := f.Propose(stands(id, "tests fail"), desk, t0.Add(6*24*time.Hour))
	if !errors.Is(err, ErrDeclined) || !strings.Contains(err.Error(), "declined this on "+t0.Add(time.Minute).Format("Jan 2 15:04")) {
		t.Errorf("6 days on: %v", err)
	}
	// write_card proposing it again is refused whole, naming the line.
	_, err = f.WriteChiefCard(id, 1, model.CardPatch{Stands: new("tests fail"), NextStep: new("fix it"), Why: "the tests broke"}, desk, t0.Add(time.Hour))
	if !errors.Is(err, ErrDeclined) || !strings.HasPrefix(err.Error(), "its where it stands, a line the person wrote: the person declined this") ||
		!strings.HasSuffix(err.Error(), "leave it out to write the rest") {
		t.Errorf("write_card proposing it again: %v", err)
	}
	if c, _ := f.Card(id, nil); c.Version != 1 || c.NextStep.Value != "" {
		t.Errorf("after a refused write_card: version %d, next step %q", c.Version, c.NextStep.Value)
	}
	if _, err := f.Propose(stands(id, "tests fail on CI"), desk, t0.Add(6*24*time.Hour)); err != nil {
		t.Errorf("a different one 6 days on: %v", err)
	}
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, "")), t0.Add(8*24*time.Hour))
	if _, err := f.Propose(stands(id, "tests fail"), desk, t0.Add(8*24*time.Hour)); err != nil {
		t.Errorf("8 days on: %v", err)
	}
}

// Proposals stop at 40 a desk turn, 100 a day and 50 open, each refusal in
// words, logged once a day by counts and noted for the chief's view.
func TestProposalCaps(t *testing.T) {
	t.Run("a turn", func(t *testing.T) {
		f, id := proposeFixture(t)
		turn := FromDesk{Turn: t0}
		for i := range proposalsATurn {
			if _, err := f.Propose(stands(id, fmt.Sprintf("try %d", i)), turn, t0.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.Propose(stands(id, "one more"), turn, t0.Add(time.Second)); !errors.Is(err, ErrCapped) || !strings.Contains(err.Error(), "this turn") {
			t.Errorf("past the turn's cap: %v", err)
		}
		if _, err := f.Propose(stands(id, "the next turn"), FromDesk{Turn: t0.Add(time.Minute)}, t0.Add(time.Minute)); err != nil {
			t.Errorf("the next turn: %v", err)
		}
		if c := f.ProposalsNow(t0.Add(time.Minute)).Capped; c == nil || !strings.Contains(c.Why, "this turn") {
			t.Errorf("capped %+v", c)
		}
	})
	t.Run("a day", func(t *testing.T) {
		f, id := proposeFixture(t)
		for i := range proposalsADay {
			if _, err := f.Propose(stands(id, fmt.Sprintf("try %d", i)), desk, t0.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if _, err := f.Propose(stands(id, "one more"), desk, t0.Add(time.Second)); !errors.Is(err, ErrCapped) || !strings.Contains(err.Error(), "today") {
				t.Errorf("past the day's cap: %v", err)
			}
		}
		if n := strings.Count(f.logs.String(), "refused the chief past a cap"); n != 1 {
			t.Errorf("logged %d times; want once a day:\n%s", n, f.logs.String())
		}
		if strings.Contains(f.logs.String(), "one more") {
			t.Error("the log holds a proposal's words")
		}
	})
	t.Run("open at once", func(t *testing.T) {
		f := newFixture(t)
		runs := make([]string, 0, 17)
		for i := range 17 {
			runs = append(runs, fmt.Sprintf("r%d", i))
		}
		f.Apply(snapshot(runsOf(runs)...), t0)
		n := 0
		var err error
		for _, key := range runs {
			id := AgentID("local", key)
			title, done := "t "+key, "d "+key
			for _, req := range []model.ProposeRequest{
				{Agent: id, Kind: model.ProposalField, Field: model.FieldTitle, Value: &title, Why: "y"},
				{Agent: id, Kind: model.ProposalField, Field: model.FieldDoneWhen, Value: &done, Why: "y"},
				status(id, model.StatusChange{Action: model.ActionDone}),
			} {
				if _, err = f.Propose(req, desk, t0); err != nil {
					break
				}
				n++
			}
		}
		if n != proposalsAtOnce || !errors.Is(err, ErrCapped) || !strings.Contains(err.Error(), "open at once") {
			t.Errorf("%d kept, then %v; want %d, then the open cap", n, err, proposalsAtOnce)
		}
		// One that supersedes an open one still fits.
		title := "another"
		if _, err := f.Propose(model.ProposeRequest{Agent: AgentID("local", "r0"), Kind: model.ProposalField, Field: model.FieldTitle, Value: &title, Why: "y"}, desk, t0); err != nil {
			t.Errorf("superseding at the cap: %v", err)
		}
	})
}

// runsOf is a run needing you for each key.
func runsOf(keys []string) []node.Run {
	out := make([]node.Run, 0, len(keys))
	for _, k := range keys {
		out = append(out, run(k, model.ActivityNeedsYou, model.BecauseTurnDone))
	}
	return out
}

// A field proposal expires as that field is written: by you, an edit, a
// clear, or an earlier proposal's acceptance; an errand writing another field
// leaves it.
func TestFieldProposalExpires(t *testing.T) {
	for _, tt := range []struct {
		name  string
		write func(f *fixture, id string, version int64) error
		words string
	}{
		{"your write", func(f *fixture, id string, v int64) error {
			_, err := f.WriteCard(id, model.AuthorYou, v, model.CardPatch{Stands: new("tests pass again")}, t0.Add(time.Hour))
			return err
		}, "you wrote its where it stands since"},
		{"a clear", func(f *fixture, id string, v int64) error {
			_, err := f.WriteCard(id, model.AuthorYou, v, model.CardPatch{Stands: new("")}, t0.Add(time.Hour))
			return err
		}, "you cleared its where it stands"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, id := proposeFixture(t)
			p := f.propose(stands(id, "tests fail"), t0)
			if _, err := f.WriteErrandCard(id, 1, model.CardPatch{NextStep: new("fix it")}, "e-1", 0, t0.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if got := f.stored(p.Proposal.ID); got.State != model.ProposalOpen {
				t.Fatalf("after an errand wrote another field: %s", got.State)
			}
			if err := tt.write(f, id, 2); err != nil {
				t.Fatal(err)
			}
			got := f.stored(p.Proposal.ID)
			if got.State != model.ProposalExpired || got.Detail != tt.words || f.ProposalsNow(t0).Open != 0 {
				t.Errorf("after %s: %s, %q", tt.name, got.State, got.Detail)
			}
			e := f.rec.eventsOf(id, store.EventProposalExpired)
			if len(e) != 1 || e[0].Source != store.SourceAttn || summary(e[0], model.HarnessClaude) != "the chief's proposal expired: "+tt.words {
				t.Errorf("expired events %+v", e)
			}
		})
	}
	t.Run("an edit", func(t *testing.T) {
		f, id := proposeFixture(t)
		title := "fix the race"
		p := f.propose(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldTitle, Value: &title, Why: "y"}, t0)
		f.act("a", model.ActionEdit, model.ActionRequest{Title: new("mine")}, t0.Add(time.Minute))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired {
			t.Errorf("after an edit: %s", got.State)
		}
	})
}

// A status proposal expires as the agent's status is set, its time comes or
// it begins a turn of its own; a restart expires none; leaving the board
// expires every one of its proposals.
func TestStatusProposalExpires(t *testing.T) {
	done := model.StatusChange{Action: model.ActionDone}
	t.Run("a status you set", func(t *testing.T) {
		f, id := proposeFixture(t)
		p := f.propose(status(id, done), t0)
		f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(time.Minute))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired || got.Detail != "its status changed since" {
			t.Errorf("after a park: %+v", got)
		}
	})
	t.Run("its time came", func(t *testing.T) {
		f, id := proposeFixture(t)
		f.act("a", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour)}, t0)
		p := f.propose(status(id, done), t0.Add(time.Minute))
		f.Expire(t0.Add(time.Hour))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired {
			t.Errorf("after its wait ended: %+v", got)
		}
	})
	t.Run("a turn of its own", func(t *testing.T) {
		f, id := proposeFixture(t)
		p := f.propose(status(id, done), t0.Add(time.Minute))
		f.restart()
		idle := snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, ""))
		f.Apply(idle, t0.Add(2*time.Minute))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalOpen || f.ProposalsNow(t0).Open != 1 {
			t.Fatalf("after a restart: %s", got.State)
		}
		f.Apply(snapshot(withHint(run("a", model.ActivityRunning, ""), t0.Add(3*time.Minute)), run("b", model.ActivityRunning, "")), t0.Add(3*time.Minute))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired || got.Detail != "it began a turn of its own since" {
			t.Errorf("after a turn: %+v", got)
		}
	})
	t.Run("off the board", func(t *testing.T) {
		f, id := proposeFixture(t)
		s := f.propose(status(id, done), t0)
		p := f.propose(stands(id, "tests fail"), t0)
		f.act("a", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
		for _, x := range []model.Proposed{s, p} {
			if got := f.stored(x.Proposal.ID); got.State != model.ProposalExpired || got.Detail != "it was marked done" {
				t.Errorf("%s after done: %+v", x.Proposal.Kind, got)
			}
		}
	})
	t.Run("its process ended", func(t *testing.T) {
		f, id := proposeFixture(t)
		p := f.propose(stands(id, "tests fail"), t0)
		f.Apply(snapshot(run("b", model.ActivityRunning, "")), t0.Add(time.Minute))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired || got.Detail != "it left the board" {
			t.Errorf("after its run ended: %+v", got)
		}
	})
	t.Run("another conversation", func(t *testing.T) {
		f, id := proposeFixture(t)
		p := f.propose(status(id, done), t0)
		b := run("b", model.ActivityRunning, "")
		unnamed := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
		unnamed.Conversation.SessionID = ""
		f.Apply(snapshot(unnamed, b), t0.Add(time.Minute))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalOpen {
			t.Fatalf("after a poll naming no conversation: %+v", got)
		}
		cleared := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
		cleared.Conversation.SessionID = "session-a2"
		f.Apply(snapshot(cleared, b), t0.Add(2*time.Minute))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired || got.Detail != "it began another conversation since" {
			t.Errorf("after another conversation: %+v", got)
		}
	})
	t.Run("made while no conversation is named", func(t *testing.T) {
		f, id := proposeFixture(t)
		b := run("b", model.ActivityRunning, "")
		unnamed := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
		unnamed.Conversation.SessionID = ""
		f.Apply(snapshot(unnamed, b), t0.Add(time.Minute))
		p := f.propose(status(id, done), t0.Add(time.Minute))
		f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), b), t0.Add(2*time.Minute))
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalOpen {
			t.Fatalf("once its conversation is named again: %+v", got)
		}
		if _, err := f.AcceptProposal(p.Proposal.ID, "", t0.Add(3*time.Minute)); err != nil {
			t.Errorf("accepting it: %v", err)
		}
	})
}

// A merge moves the merged agent's open proposals to the agent it merges
// into, where they are answered; the merged agent's row stays dropped, and
// nothing more is told of it.
func TestProposalsMoveWithAMerge(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(session(), paneless(parkedJob())), t0)
	dup, into := AgentID("local", jobKey), AgentID("local", paneKey)
	title := "fix the parser"
	field := f.propose(model.ProposeRequest{Agent: dup, Kind: model.ProposalField, Field: model.FieldTitle, Value: &title, Why: "clearer"}, t0.Add(time.Second))
	st := f.propose(status(dup, model.StatusChange{Action: model.ActionWait, On: model.WaitingOnCI}), t0.Add(time.Second))
	told := len(f.rec.eventsOf(dup))

	f.Apply(snapshot(parkedJob()), t0.Add(2*time.Second))
	if _, err := f.rec.Agent(t.Context(), dup); !isNotFound(err) {
		t.Errorf("the merged agent's row: %v; want it gone", err)
	}
	if n := len(f.rec.eventsOf(dup)); n != told {
		t.Errorf("%d events of the merged agent after the merge, want %d", n, told)
	}
	for _, p := range []model.Proposed{field, st} {
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalOpen || got.AgentID != into {
			t.Errorf("%s after the merge: %s on %s; want open on %s", p.Proposal.Kind, got.State, got.AgentID, into)
		}
	}
	list, err := f.Proposals(model.ProposalsQuery{State: model.ProposalsOpen, Agent: into, Limit: 10})
	if err != nil || len(list.Proposals) != 2 {
		t.Fatalf("its agent's open proposals: %+v, %v", list, err)
	}
	if _, err := f.AcceptProposal(field.Proposal.ID, "", t0.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if c, err := f.Card(into, nil); err != nil || c.Title.Value != title {
		t.Errorf("its agent's title %q, %v", c.Title.Value, err)
	}
}

// A proposal whose agent attn.db no longer has expires by age with the rest,
// telling no agent, and holds up none.
func TestProposalOfALostAgentAges(t *testing.T) {
	f, id := proposeFixture(t)
	lost := f.propose(stands(id, "tests fail"), t0)
	title := "fix the race"
	other := f.propose(model.ProposeRequest{Agent: AgentID("local", "b"), Kind: model.ProposalField, Field: model.FieldTitle, Value: &title, Why: "y"}, t0)
	// As if its row went without its proposals moving.
	f.rec.lose(id)
	f.mu.Lock()
	delete(f.agents, id)
	f.mu.Unlock()
	told := len(f.rec.eventsOf(id))

	if !f.Expire(t0.Add(24 * time.Hour)) {
		t.Fatal("nothing expired")
	}
	for _, p := range []model.Proposed{lost, other} {
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired || got.Detail != "a day passed unanswered" {
			t.Errorf("%s: %s, %q", p.Proposal.ID, got.State, got.Detail)
		}
	}
	if n := len(f.rec.eventsOf(id)); n != told {
		t.Errorf("%d events of the lost agent, want %d", n, told)
	}
	if n := strings.Count(f.logs.String(), "expired a proposal of an agent attn no longer has"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, f.logs.String())
	}
	if f.NextTimer().Equal(t0.Add(24 * time.Hour)) {
		t.Error("the timer still waits on a proposal")
	}
}

// A proposal a day old expires by the timer, which waits for it.
func TestProposalAges(t *testing.T) {
	f, id := proposeFixture(t)
	p := f.propose(stands(id, "tests fail"), t0)
	if next := f.NextTimer(); !next.Equal(t0.Add(24 * time.Hour)) {
		t.Errorf("next timer %v", next)
	}
	if f.Expire(t0.Add(24*time.Hour - time.Second)) {
		t.Error("expired early")
	}
	seq := f.Seq()
	if !f.Expire(t0.Add(24 * time.Hour)) {
		t.Error("nothing expired at a day")
	}
	if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired || got.Detail != "a day passed unanswered" || f.Seq() == seq {
		t.Errorf("a day on: %+v, seq %d", got, f.Seq())
	}
	if _, err := f.AcceptProposal(p.Proposal.ID, "", t0.Add(25*time.Hour)); !errors.Is(err, ErrProposalEnded) {
		t.Errorf("accepting it: %v", err)
	}
}

// Accepting a field writes the proposal's words as yours with its acceptance,
// in one write, once: a failed write leaves neither, a second accept answers
// the first, and the card's event names the proposal.
func TestAcceptField(t *testing.T) {
	f, id := proposeFixture(t)
	p := f.propose(stands(id, "tests fail"), t0)
	f.rec.failProposals(errors.New("disk full"))
	if _, err := f.AcceptProposal(p.Proposal.ID, "", t0.Add(time.Minute)); err == nil {
		t.Fatal("accepted while its write failed")
	}
	f.rec.failProposals(nil)
	if c, err := f.Card(id, nil); err != nil || c.Stands.Value != "tests pass" || f.stored(p.Proposal.ID).State != model.ProposalOpen {
		t.Fatalf("after a failed accept: %q, %v, %s", c.Stands.Value, err, f.stored(p.Proposal.ID).State)
	}
	looks := f.Looks()
	got, err := f.AcceptProposal(p.Proposal.ID, "", t0.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if got.Proposal.State != model.ProposalAccepted || got.Card == nil || got.Card.Stands.Value != "tests fail" ||
		got.Card.Stands.By != model.AuthorYou || got.Action != nil {
		t.Errorf("accepted: %+v", got)
	}
	cards := f.rec.eventsOf(id, store.EventCard)
	if last := cards[len(cards)-1]; last.Source != store.SourceYou || !strings.Contains(string(last.Payload), `"proposal":"`+p.Proposal.ID+`"`) {
		t.Errorf("its card event %s %s", last.Source, last.Payload)
	}
	if e := f.rec.eventsOf(id, store.EventProposalAccepted); len(e) != 1 || e[0].Source != store.SourceYou ||
		summary(e[0], model.HarnessClaude) != "you accepted the chief's proposal: a new line on where it stands" {
		t.Errorf("accepted events %+v", e)
	}
	if !f.Looks().At.After(looks.At) {
		t.Error("accepting wasn't a look of yours")
	}
	n := len(f.rec.eventsOf(id))
	again, err := f.AcceptProposal(p.Proposal.ID, "", t0.Add(3*time.Minute))
	if err != nil || again.Proposal.State != model.ProposalAccepted || len(f.rec.eventsOf(id)) != n {
		t.Errorf("a second accept: %+v, %v, %d events, want %d", again, err, len(f.rec.eventsOf(id)), n)
	}
	if _, err := f.DeclineProposal(p.Proposal.ID, t0.Add(3*time.Minute)); !errors.Is(err, ErrProposalEnded) {
		t.Errorf("declining it then: %v", err)
	}
}

// One whose field moved on while no write expired it (as by an older attn)
// is expired as it is accepted, and refused.
func TestAcceptStale(t *testing.T) {
	f, id := proposeFixture(t)
	p := f.propose(stands(id, "tests fail"), t0)
	written := store.CardField{Name: model.FieldStands, Value: "tests pass again", By: model.AuthorYou, At: t0, Version: 2}
	if err := f.rec.Write(t.Context(), func(tx store.Tx) error { return tx.PutCardField(id, written) }); err != nil {
		t.Fatal(err)
	}
	f.restart()
	_, err := f.AcceptProposal(p.Proposal.ID, "", t0.Add(time.Minute))
	if !errors.Is(err, ErrProposalStale) || err.Error() != "you wrote its where it stands since" {
		t.Errorf("accepting a stale one: %v", err)
	}
	if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired {
		t.Errorf("after: %s", got.State)
	}
	if c, _ := f.Card(id, nil); c.Stands.Value != "tests pass again" {
		t.Errorf("the card changed: %q", c.Stands.Value)
	}
}

// Accepting a status goes through its action as you, under the key
// proposal:<id>: done on a working hosted Claude is refused, leaving it open,
// until you say what becomes of it.
func TestAcceptStatus(t *testing.T) {
	for _, process := range []model.ProcessChoice{model.ProcessKeep, model.ProcessEnd} {
		t.Run(string(process), func(t *testing.T) {
			f, r := hostingFixture(t)
			id := AgentID("local", "pid:42:1")
			p := f.propose(status(id, model.StatusChange{Action: model.ActionDone}), t0.Add(time.Second))
			r.Activity, r.Because = model.ActivityRunning, ""
			f.Apply(snapshot(withHint(r, t0.Add(2*time.Second))), t0.Add(2*time.Second))
			// Working is a turn of its own, which moves a status proposal on.
			if got := f.stored(p.Proposal.ID); got.State != model.ProposalExpired {
				t.Fatalf("after its turn began: %s", got.State)
			}
			p = f.propose(status(id, model.StatusChange{Action: model.ActionDone}), t0.Add(4*time.Second))
			if _, err := f.AcceptProposal(p.Proposal.ID, "", t0.Add(5*time.Second)); !errors.Is(err, ErrWorking) {
				t.Fatalf("done on a working Claude: %v", err)
			}
			if got := f.stored(p.Proposal.ID); got.State != model.ProposalOpen {
				t.Fatalf("refused, yet %s", got.State)
			}
			got, err := f.AcceptProposal(p.Proposal.ID, process, t0.Add(6*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if got.Action == nil || got.Action.Agent.Intent != model.IntentDone || got.Proposal.State != model.ProposalAccepted ||
				(got.Action.Ending != "") != (process == model.ProcessEnd) {
				t.Errorf("accepted with %s: %+v", process, got.Action)
			}
			intents := f.rec.eventsOf(id, store.EventIntent)
			if last := intents[len(intents)-1]; last.Source != store.SourceYou || !strings.Contains(string(last.Payload), p.Proposal.ID) {
				t.Errorf("its intent event %s %s", last.Source, last.Payload)
			}
			if r, err := f.rec.Request(t.Context(), "proposal:"+p.Proposal.ID); err != nil || r.Action != model.ActionDone {
				t.Errorf("its request %+v, %v", r, err)
			}
			if again, err := f.AcceptProposal(p.Proposal.ID, process, t0.Add(7*time.Second)); err != nil || again.Action != nil {
				t.Errorf("a second accept: %+v, %v", again, err)
			}
		})
	}
}

// Declining changes nothing on the agent and answers again as it is.
func TestDecline(t *testing.T) {
	f, id := proposeFixture(t)
	before, _ := f.Card(id, nil)
	p := f.propose(status(id, model.StatusChange{Action: model.ActionDrop}), t0)
	got, err := f.DeclineProposal(p.Proposal.ID, t0.Add(time.Minute))
	if err != nil || got.Proposal.State != model.ProposalDeclined {
		t.Fatalf("declined: %+v, %v", got, err)
	}
	if a := f.agent("a"); a.Intent != model.IntentActive {
		t.Errorf("its status %s", a.Intent)
	}
	if c, _ := f.Card(id, nil); c.Version != before.Version {
		t.Errorf("its card at %d, was %d", c.Version, before.Version)
	}
	if e := f.rec.eventsOf(id, store.EventProposalDeclined); len(e) != 1 || e[0].Source != store.SourceYou || summary(e[0], model.HarnessClaude) != "you declined the chief's proposal: drop it" {
		t.Errorf("declined events %+v", e)
	}
	if again, err := f.DeclineProposal(p.Proposal.ID, t0.Add(2*time.Minute)); err != nil || again.Proposal.State != model.ProposalDeclined {
		t.Errorf("declined again: %+v, %v", again, err)
	}
	if _, err := f.AcceptProposal(p.Proposal.ID, "", t0.Add(2*time.Minute)); !errors.Is(err, ErrProposalEnded) {
		t.Errorf("accepted after declining: %v", err)
	}
	if _, err := f.DeclineProposal("p-000000000000", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown one: %v", err)
	}
}

// Proposals' events raise no attention and mark nothing unread; the board's
// order is as it was.
func TestProposalsAreNotNews(t *testing.T) {
	f, id := proposeFixture(t)
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
	f.act("b", model.ActionSeen, model.ActionRequest{}, t0)
	order := f.column(model.ColumnNeedsYou)
	rec, _ := f.rec.Agent(t.Context(), id)
	p := f.propose(stands(id, "tests fail"), t0.Add(time.Minute))
	f.propose(status(id, model.StatusChange{Action: model.ActionWait, On: model.WaitingOnCI}), t0.Add(time.Minute))
	if _, err := f.DeclineProposal(p.Proposal.ID, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.Expire(t0.Add(48 * time.Hour))
	after, _ := f.rec.Agent(t.Context(), id)
	if after.AttentionSeq != rec.AttentionSeq || f.agent("a").Unread || !slices.Equal(f.column(model.ColumnNeedsYou), order) {
		t.Errorf("attention %d (was %d), unread %v, order %v (was %v)", after.AttentionSeq, rec.AttentionSeq, f.agent("a").Unread,
			f.column(model.ColumnNeedsYou), order)
	}
}

// Open proposals outlive a restart, and list newest first with their words.
func TestProposalsList(t *testing.T) {
	f, id := proposeFixture(t)
	a := f.propose(stands(id, "tests fail"), t0)
	b := f.propose(status(id, model.StatusChange{Action: model.ActionDone}), t0.Add(time.Second))
	f.restart()
	if n := f.ProposalsNow(t0).Open; n != 2 {
		t.Fatalf("%d open after a restart", n)
	}
	list, err := f.Proposals(model.ProposalsQuery{State: model.ProposalsOpen, Agent: id, Limit: 1})
	if err != nil || len(list.Proposals) != 1 || list.Proposals[0].ID != b.Proposal.ID || list.Before != b.Proposal.ID {
		t.Fatalf("the first page: %+v, %v", list, err)
	}
	list, err = f.Proposals(model.ProposalsQuery{State: model.ProposalsOpen, Agent: id, Before: list.Before, Limit: 1})
	if err != nil || len(list.Proposals) != 1 || list.Proposals[0].ID != a.Proposal.ID || list.Before != "" ||
		list.Proposals[0].Field.Now.Text != "tests pass" {
		t.Errorf("the next: %+v, %v", list, err)
	}
}

// write_card writes the chief's own fields as the chief, marked the desk's,
// and proposes each you wrote, in one write; a stale version, a title or a
// done-when is refused, and needs only while it needs you.
func TestWriteChiefCard(t *testing.T) {
	f, id := proposeFixture(t)
	c, err := f.WriteChiefCard(id, 1, model.CardPatch{
		Stands: new("tests fail"), NextStep: new("fix sk-secret"), Needs: new("a review"), Why: "the tests broke",
	}, desk, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != 2 || c.Stands.Value != "tests pass" || c.NextStep.Value != "fix [removed]" || c.NextStep.By != model.AuthorChief ||
		c.Needs.Value != "a review" || len(c.Proposals) != 1 || c.Proposals[0].Proposal.Target != model.FieldStands ||
		c.Proposals[0].Proposal.Field.To.Text != "tests fail" {
		t.Fatalf("the write: %+v", c)
	}
	cards := f.rec.eventsOf(id, store.EventCard)
	var p cardPayload
	if err := json.Unmarshal(cards[len(cards)-1].Payload, &p); err != nil || !p.Desk || p.Scrubbed != 1 || cards[len(cards)-1].Source != store.SourceChief {
		t.Errorf("its card event %+v, %v", p, err)
	}
	if n, err := f.rec.DeskCardWrites(t.Context(), t0); err != nil || n != 1 {
		t.Errorf("the desk's writes %d, %v", n, err)
	}

	if _, err := f.WriteChiefCard(id, 1, model.CardPatch{NextStep: new("x")}, desk, t0.Add(2*time.Minute)); !errors.Is(err, ErrStale) {
		t.Errorf("at an old version: %v", err)
	}
	for _, p := range []model.CardPatch{{Title: new("x")}, {DoneWhen: new("x")}, {Links: &[]model.Link{}}, {Health: &model.HealthLine{}}, {}} {
		if _, err := f.WriteChiefCard(id, 2, p, desk, t0.Add(2*time.Minute)); !errors.Is(err, ErrInvalid) {
			t.Errorf("write_card %+v: %v", p, err)
		}
	}
	if _, err := f.WriteChiefCard(id, 2, model.CardPatch{Stands: new("x")}, desk, t0.Add(2*time.Minute)); !errors.Is(err, ErrInvalid) {
		t.Errorf("a field of yours with no why: %v", err)
	}
	b := AgentID("local", "b")
	c, err = f.WriteChiefCard(b, 0, model.CardPatch{Needs: new("a review"), Goal: new("ship it")}, desk, t0.Add(2*time.Minute))
	if err != nil || c.Needs.Value != "" || c.Goal.Value != "ship it" {
		t.Errorf("needs of a running agent: %+v, %v", c, err)
	}
}

// The desk's card writes stop at 40 a turn.
func TestWriteChiefCardCap(t *testing.T) {
	f, id := proposeFixture(t)
	turn := FromDesk{Turn: t0}
	version := int64(1)
	for i := range deskWritesATurn {
		c, err := f.WriteChiefCard(id, version, model.CardPatch{NextStep: new(fmt.Sprintf("step %d", i))}, turn, t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		version = c.Version
	}
	if _, err := f.WriteChiefCard(id, version, model.CardPatch{NextStep: new("one more")}, turn, t0.Add(time.Second)); !errors.Is(err, ErrCapped) {
		t.Errorf("past the turn's cap: %v", err)
	}
}
