package state

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Changes after an event or since a time gives each agent with events since:
// the agent now, the count, its card writes and its newest in words, ordered
// by newest event first. Through is the newest event read; more says the
// answer didn't hold them all.
func TestChanges(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, "")), t0)
	a, b := AgentID("local", "a"), AgentID("local", "b")
	start, err := f.Changes(0, t0, MaxChanges)
	if err != nil || len(start.Agents) != 2 || start.More || start.Through == 0 {
		t.Fatalf("since the start: %+v, %v", start, err)
	}

	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, "")), t0.Add(time.Minute))
	if _, err := f.WriteCard(b, model.AuthorYou, 0, model.CardPatch{Goal: new("ship it"), NextStep: new("open the PR")}, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	c, err := f.Changes(start.Through, time.Time{}, MaxChanges)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Agents) != 2 || c.Agents[0].Agent != b || c.Agents[1].Agent != a || c.More || c.After != start.Through {
		t.Fatalf("after the start: %+v; want b, whose card was written last, then a", c)
	}
	wrote := c.Agents[0]
	if wrote.Events != 1 || len(wrote.Card) != 1 || wrote.Card[0].Version != 1 || wrote.Card[0].By != model.AuthorYou ||
		!slices.Equal(wrote.Card[0].Fields, []string{model.FieldGoal, model.FieldNextStep}) || !wrote.Card[0].At.Equal(t0.Add(2*time.Minute)) ||
		len(wrote.Latest) != 1 || wrote.Latest[0].Summary != "you wrote on its card: goal, next step · version 1" || wrote.Title != "title b" {
		t.Errorf("b's changes: %+v", wrote)
	}
	if turned := c.Agents[1]; turned.Events != 1 || turned.State != model.StateNeedsYou || len(turned.Card) != 0 || turned.Latest[0].Summary != "needs you · turn done" {
		t.Errorf("a's changes: %+v", turned)
	}

	page, err := f.Changes(start.Through, time.Time{}, 1)
	if err != nil || !page.More || len(page.Agents) != 1 || page.Agents[0].Agent != a || page.Through != start.Through+1 {
		t.Errorf("a page of one: %+v, %v", page, err)
	}
	none, err := f.Changes(c.Through, time.Time{}, MaxChanges)
	if err != nil || len(none.Agents) != 0 || none.Through != c.Through || none.More {
		t.Errorf("after the last: %+v, %v", none, err)
	}
	if late, err := f.Changes(0, t0.Add(time.Hour), MaxChanges); err != nil || len(late.Agents) != 0 || late.Through != c.Through {
		t.Errorf("since a time after them all: %+v, %v; want none, through where the log ends", late, err)
	}
}

// An agent's newest events come newest first, as many as are shown.
func TestChangesLatest(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	id := AgentID("local", "a")
	for i := range latestShown + 2 {
		if _, err := f.WriteCard(id, model.AuthorYou, int64(i), model.CardPatch{Stands: new("step " + string(rune('a'+i)))}, t0.Add(time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	c, err := f.Changes(0, time.Time{}, MaxChanges)
	if err != nil || len(c.Agents) != 1 {
		t.Fatalf("%+v, %v", c, err)
	}
	got := c.Agents[0]
	if got.Events != latestShown+3 || len(got.Card) != latestShown+2 || len(got.Latest) != latestShown ||
		got.Latest[0].Seq != c.Through || got.Latest[0].Seq <= got.Latest[1].Seq {
		t.Errorf("the agent's changes: %+v", got)
	}
}

// The facts are read from the agent's current conversation, since you
// last marked it read; one without a conversation has none.
func TestFactsQuery(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	id := AgentID("local", "a")
	want := node.FactsQuery{Harness: HarnessClaude, SessionID: "session-a", Cwd: "/Users/test/projects/a"}
	if q, err := f.Facts(id); err != nil || q != want {
		t.Errorf("before you looked: %+v, %v; want %+v", q, err, want)
	}
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0.Add(time.Minute))
	want.Since = t0.Add(time.Minute)
	if q, err := f.Facts(id); err != nil || q != want {
		t.Errorf("after you looked: %+v, %v; want %+v", q, err, want)
	}
	noSession := run("b", model.ActivityRunning, "")
	noSession.Conversation.SessionID = ""
	f.Apply(snapshot(noSession), t0.Add(2*time.Minute))
	if _, err := f.Facts(AgentID("local", "b")); !errors.Is(err, ErrNotFound) {
		t.Errorf("an agent without a conversation: %v", err)
	}
	if _, err := f.Facts("a-ffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown agent: %v", err)
	}
}
