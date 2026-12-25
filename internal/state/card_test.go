package state

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// An edit writes the card fields it sets as yours, so the agent doesn't turn
// unread. Your title replaces Claude's on the board; clearing it, or giving
// Claude's own, follows Claude's again.
func TestEditCard(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0)

	res := f.act("a", model.ActionEdit, model.ActionRequest{
		Title: new("  fix the\nrace "), Goal: new("refresh tokens safely"), DoneWhen: new("CI green"),
	}, t0.Add(time.Minute))
	a := res.Agent
	want := model.Agent{Title: "fix the race", TitleSource: model.TitleFromYou, SessionTitle: "title a", SessionTitleSource: model.TitleFromAITitle,
		Goal: "refresh tokens safely", DoneWhen: "CI green"}
	if a.Title != want.Title || a.TitleSource != want.TitleSource || a.SessionTitle != want.SessionTitle ||
		a.SessionTitleSource != want.SessionTitleSource || a.Goal != want.Goal || a.DoneWhen != want.DoneWhen {
		t.Errorf("after the edit: %+v", a)
	}
	if res.Change == 0 || a.Unread {
		t.Errorf("change %d, unread %v: an edit is yours, and news to no one", res.Change, a.Unread)
	}
	if events := f.rec.eventsOf(a.ID, store.EventCard); len(events) != 1 || events[0].Source != store.SourceYou ||
		string(events[0].Payload) != `{"version":1,"fields":["title","goal","done_when"]}` {
		t.Errorf("card events %+v", events)
	}
	if b := f.Board(""); b.Columns[0].Rows[0].Title != "fix the race" {
		t.Errorf("the board calls it %q", b.Columns[0].Rows[0].Title)
	}

	// A field left out stays as it is; Claude's title doesn't count as yours.
	a = f.act("a", model.ActionEdit, model.ActionRequest{Title: new("title a")}, t0.Add(2*time.Minute)).Agent
	if a.Title != "title a" || a.TitleSource != model.TitleFromAITitle || a.SessionTitle != "" || a.Goal != "refresh tokens safely" {
		t.Errorf("after giving Claude's title: %+v", a)
	}
	f.act("a", model.ActionEdit, model.ActionRequest{Title: new("mine")}, t0.Add(3*time.Minute))
	a = f.act("a", model.ActionEdit, model.ActionRequest{Title: new(""), Goal: new(" ")}, t0.Add(4*time.Minute)).Agent
	if a.Title != "title a" || a.TitleSource != model.TitleFromAITitle || a.Goal != "" || a.DoneWhen != "CI green" {
		t.Errorf("after clearing: %+v", a)
	}
	if res := f.act("a", model.ActionEdit, model.ActionRequest{DoneWhen: new("CI green")}, t0.Add(5*time.Minute)); res.Change != 0 {
		t.Errorf("an edit that changes nothing: change %d", res.Change)
	}
}

// What you wrote outlives the daemon, and Claude retitling the session
// doesn't touch your title.
func TestCardSurvivesARestart(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	f.act("a", model.ActionEdit, model.ActionRequest{Title: new("mine"), Goal: new("ship it")}, t0)
	f.restart()
	f.Apply(snapshot(withTitle(run("a", model.ActivityRunning, ""), "Claude's new title")), t0.Add(time.Minute))
	if a := f.agent("a"); a.Title != "mine" || a.SessionTitle != "Claude's new title" || a.Goal != "ship it" {
		t.Errorf("after a restart: %+v", a)
	}
}

func TestEditValidation(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	id := AgentID("local", "a")
	tests := []struct {
		name   string
		action string
		req    model.ActionRequest
		reason string
	}{
		{"an edit of nothing", model.ActionEdit, model.ActionRequest{}, "edit takes a title, a goal or a done_when"},
		{"an edit with a note", model.ActionEdit, model.ActionRequest{Goal: new("x"), Note: "y"}, "edit takes title, goal and done_when only"},
		{"a park with a title", model.ActionPark, model.ActionRequest{Title: new("x")}, "park takes no params"},
		{"a wait on a time with a goal", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour), Goal: new("x")}, "wait takes no title, goal or done_when"},
		{"a wait with a goal", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI, Goal: new("x")}, "wait takes no title, goal or done_when"},
	}
	for _, tt := range tests {
		_, err := f.Act(id, tt.action, tt.req, nextKey(), t0)
		var r *Refusal
		if !errors.Is(err, ErrInvalid) || !errors.As(err, &r) || r.Reason != tt.reason {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.reason)
		}
	}
	if _, err := f.Act(id, "explode", model.ActionRequest{Goal: new("x")}, nextKey(), t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown action with a goal: %v, want not found", err)
	}
}

// An agent's own view gives the agent and which of its conversations it is
// in, also once its run has ended and the board no longer shows it.
func TestAgentDetail(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	id := AgentID("local", "a")
	d, err := f.Agent(id)
	if err != nil || d.Agent.ID != id || d.Conversations != 1 || d.Conversation != 1 {
		t.Fatalf("one conversation: %+v, %v", d, err)
	}
	f.Apply(snapshot(withSession(run("a", model.ActivityRunning, ""), "session-a2")), t0.Add(time.Minute)) // a /clear
	if d, err := f.Agent(id); err != nil || d.Conversations != 2 || d.Conversation != 2 || d.Agent.SessionID != "session-a2" {
		t.Errorf("after a /clear: %+v, %v", d, err)
	}
	if key, err := f.RunOf(id); err != nil || key != "a" {
		t.Errorf("RunOf = %q, %v", key, err)
	}

	f.act("a", model.ActionDone, model.ActionRequest{}, t0.Add(2*time.Minute))
	f.Apply(snapshot(), t0.Add(3*time.Minute))
	if d, err := f.Agent(id); err != nil || d.Agent.State != model.StateDone || d.Agent.Activity != model.ActivityEnded || d.Conversations != 2 {
		t.Errorf("once done and ended: %+v, %v", d, err)
	}
	if _, err := f.RunOf(id); !errors.Is(err, ErrNotFound) || err.Error() != id+" has no live process" {
		t.Errorf("RunOf an ended agent: %v", err)
	}
	if _, err := f.Agent("a-ffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown agent: %v", err)
	}
}

// A new agent began when its process started, perhaps days before attn saw
// it; a run that can't say began when attn saw it.
func TestAgentAge(t *testing.T) {
	f := newFixture(t)
	r := run("a", model.ActivityRunning, "")
	r.StartedAt = t0.Add(-50 * time.Hour)
	f.Apply(snapshot(r, run("b", model.ActivityRunning, "")), t0)
	if got := f.agent("a").CreatedAt; !got.Equal(t0.Add(-50 * time.Hour)) {
		t.Errorf("created %s, want when its process started", got)
	}
	if got := f.agent("b").CreatedAt; !got.Equal(t0) {
		t.Errorf("created %s, want when attn saw it", got)
	}
	f.restart()
	f.Apply(snapshot(r), t0.Add(time.Minute))
	if got := f.agent("a").CreatedAt; !got.Equal(t0.Add(-50 * time.Hour)) {
		t.Errorf("after a restart, created %s", got)
	}
}

// If re-reading the card after a write fails, the answer is the card as
// written, since the write is saved and a retry would be refused as stale.
func TestWriteCardAnswersWhatItWrote(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	id := AgentID("local", "a")
	var locked []bool
	f.rec.onVersionsRead(func() error {
		free := f.mu.TryLock()
		if free {
			f.mu.Unlock()
		}
		locked = append(locked, !free)
		return errors.New("database is locked")
	})
	at := t0.Add(time.Minute)
	c, err := f.WriteCard(id, model.AuthorYou, 0, model.CardPatch{Goal: new("ship it"), Decisions: &[]string{"a mutex"}}, at)
	if err != nil || c.Version != 1 || c.Goal.Value != "ship it" || c.Goal.By != model.AuthorYou || !slices.Equal(c.Decisions.Value, []string{"a mutex"}) ||
		c.Title.By != model.AuthorClaude || len(c.Versions) != 1 || c.Versions[0].Version != 1 {
		t.Fatalf("a write whose card couldn't be read again: %+v, %v; want it as written", c, err)
	}
	if !slices.Equal(locked, []bool{false}) {
		t.Errorf("the card read again with the lock held: %v", locked)
	}
	if !strings.Contains(f.logs.String(), "couldn't read the card just written") {
		t.Errorf("logs: %s", f.logs.String())
	}
	f.rec.onVersionsRead(nil)
	read, err := f.Card(id, nil)
	if err != nil || !reflect.DeepEqual(read, c) {
		t.Errorf("read back:\n%+v, %v\nwant what the write answered:\n%+v", read, err, c)
	}

	// Read again as it is, with the previous version among its versions.
	c, err = f.WriteCard(id, model.AuthorYou, 1, model.CardPatch{Stands: new("half done")}, at.Add(time.Minute))
	if err != nil || c.Version != 2 || c.Stands.Value != "half done" || c.Goal.Value != "ship it" || len(c.Versions) != 2 {
		t.Errorf("a write whose card was read again: %+v, %v", c, err)
	}
}

// A card write writes the fields it changes, as yours, at the next version with
// one event; the card names each field's author, time and version.
func TestWriteCard(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	id := AgentID("local", "a")
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
	c, err := f.Card(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := model.Card{
		Agent: id, SeenAt: t0, Title: model.Field[string]{Value: "title a", Written: model.Written{By: model.AuthorClaude}},
		Decisions: model.Field[[]string]{Value: []string{}}, Links: model.Field[[]model.Link]{Value: []model.Link{}},
		Versions: []model.CardVersion{},
	}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("a card nothing was written on:\n%+v\nwant %+v", c, want)
	}

	at := t0.Add(time.Minute)
	c, err = f.WriteCard(id, model.AuthorYou, 0, model.CardPatch{
		Goal: new("refresh tokens safely"), Stands: new(" tests\npass "), Decisions: &[]string{" a mutex, not a queue ", "", "keep the old token 30s"},
		Links: &[]model.Link{{URL: " https://github.com/o/r/pull/12 ", Label: "the PR"}, {}},
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	mine := model.Written{By: model.AuthorYou, At: at, Version: 1}
	want.Version = 1
	want.Goal = model.Field[string]{Value: "refresh tokens safely", Written: mine}
	want.Stands = model.Field[string]{Value: "tests pass", Written: mine}
	want.Decisions = model.Field[[]string]{Value: []string{"a mutex, not a queue", "keep the old token 30s"}, Written: mine}
	want.Links = model.Field[[]model.Link]{Value: []model.Link{{URL: "https://github.com/o/r/pull/12", Label: "the PR"}}, Written: mine}
	want.Versions = []model.CardVersion{{Version: 1, By: model.AuthorYou, At: at, Fields: []string{model.FieldGoal, model.FieldStands, model.FieldDecisions, model.FieldLinks}}}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("after the write:\n%+v\nwant %+v", c, want)
	}
	if a := f.agent("a"); a.Goal != "refresh tokens safely" || a.Unread {
		t.Errorf("the board's card %+v: the goal written, and nothing unread for a write of yours", a)
	}
	if events := f.rec.eventsOf(id, store.EventCard); len(events) != 1 || events[0].Source != store.SourceYou ||
		string(events[0].Payload) != `{"version":1,"fields":["goal","stands","decisions","links"]}` {
		t.Errorf("card events %+v", events)
	}

	// The next write names version 1; setting a field to what it holds is no
	// write, and writing nothing changes no version.
	later := at.Add(time.Minute)
	c, err = f.WriteCard(id, model.AuthorYou, 1, model.CardPatch{Goal: new("refresh tokens safely"), Title: new("fix the race"), Stands: new("")}, later)
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != 2 || c.Goal.Version != 1 || c.Title.Value != "fix the race" || c.Title.Version != 2 || c.Title.By != model.AuthorYou ||
		c.Stands.Value != "" || c.Stands.By != model.AuthorYou || !c.Stands.At.Equal(later) || len(c.Versions) != 2 ||
		!slices.Equal(c.Versions[0].Fields, []string{model.FieldTitle, model.FieldStands}) {
		t.Errorf("after the second write: %+v", c)
	}
	if c, err := f.WriteCard(id, model.AuthorYou, 2, model.CardPatch{Goal: new("refresh tokens safely")}, later); err != nil || c.Version != 2 {
		t.Errorf("a write that changes nothing: version %d, %v", c.Version, err)
	}
	if n := len(f.rec.eventsOf(id, store.EventCard)); n != 2 {
		t.Errorf("%d card events; want 2, none for a write that changes nothing", n)
	}

	f.restart()
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), later.Add(time.Minute))
	if c, err := f.Card(id, nil); err != nil || c.Version != 2 || c.Goal.Value != "refresh tokens safely" || len(c.Decisions.Value) != 2 {
		t.Errorf("after a restart: %+v, %v", c, err)
	}
}

// A write at a version the card is no longer at is refused and writes
// nothing, as is one by anyone but you to a field you wrote, until you clear
// it. The chief may write fields you haven't, which you can then make yours.
func TestYoursWin(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	id := AgentID("local", "a")
	if _, err := f.WriteCard(id, model.AuthorYou, 0, model.CardPatch{Goal: new("mine")}, t0); err != nil {
		t.Fatal(err)
	}
	refused := func(name string, err error, kind error, reason string) {
		t.Helper()
		var r *Refusal
		if !errors.Is(err, kind) || !errors.As(err, &r) || !strings.Contains(r.Reason, reason) {
			t.Errorf("%s: %v, want %v saying %q", name, err, kind, reason)
		}
	}
	_, err := f.WriteCard(id, model.AuthorYou, 0, model.CardPatch{Goal: new("again")}, t0)
	refused("a write at version 0", err, ErrStale, "its card is at version 1, not 0")
	_, err = f.WriteCard(id, model.AuthorChief, 1, model.CardPatch{Goal: new("the chief's"), NextStep: new("ship")}, t0)
	refused("the chief writing your goal", err, ErrYours, "you wrote its goal")
	if c, err := f.Card(id, nil); err != nil || c.Version != 1 || c.Goal.Value != "mine" || c.NextStep.Value != "" {
		t.Errorf("after the refusals: %+v, %v; want nothing written", c, err)
	}

	// The chief writes a field you haven't; its event is the chief's, leaving
	// the agent read. It can't write your title either.
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
	c, err := f.WriteCard(id, model.AuthorChief, 1, model.CardPatch{NextStep: new("ship it")}, t0.Add(time.Minute))
	if err != nil || c.Version != 2 || c.NextStep.By != model.AuthorChief || !c.NextStep.Changed || c.Goal.Changed {
		t.Errorf("the chief's write: %+v, %v", c, err)
	}
	if events := f.rec.eventsOf(id, store.EventCard); len(events) != 2 || events[1].Source != store.SourceChief {
		t.Errorf("card events %+v", events)
	}
	if f.agent("a").Unread {
		t.Error("a write of the chief's made the agent unread")
	}
	if c, err = f.WriteCard(id, model.AuthorChief, 2, model.CardPatch{NextStep: new("ship it today")}, t0.Add(2*time.Minute)); err != nil || c.NextStep.Value != "ship it today" {
		t.Errorf("the chief rewriting its own field: %+v, %v", c, err)
	}

	// Editing it makes it yours; clearing your goal gives it back.
	if _, err := f.WriteCard(id, model.AuthorYou, 3, model.CardPatch{NextStep: new("ship it tomorrow"), Goal: new("")}, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteCard(id, model.AuthorChief, 4, model.CardPatch{NextStep: new("ship it now")}, t0.Add(4*time.Minute))
	refused("the chief writing a next step you rewrote", err, ErrYours, "you wrote its next step")
	if c, err := f.WriteCard(id, model.AuthorChief, 4, model.CardPatch{Goal: new("the chief's goal")}, t0.Add(4*time.Minute)); err != nil || c.Goal.By != model.AuthorChief {
		t.Errorf("the chief writing the goal you cleared: %+v, %v", c, err)
	}
}

// A card the chief writes moves no agent and marks none unread: its event is
// recorded and the agent's view marks what it wrote changed, but the board's
// order and Needs you reflect the agents alone.
func TestChiefWritesAreNotNews(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), t0),
		withHint(run("b", model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(time.Second))), t0)
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0.Add(time.Minute))
	order := func() []string {
		var ids []string
		for _, c := range f.Board("").Columns {
			for _, a := range c.Rows {
				ids = append(ids, a.ID)
			}
		}
		return ids
	}
	before, unread := order(), f.agent("b").Unread
	for _, key := range []string{"a", "b"} {
		if _, err := f.WriteCard(AgentID("local", key), model.AuthorChief, 0, model.CardPatch{Stands: new("waiting on review")}, t0.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if got := order(); !slices.Equal(got, before) {
		t.Errorf("the board after the chief wrote: %v, want %v as before", got, before)
	}
	if f.agent("a").Unread || f.agent("b").Unread != unread {
		t.Errorf("unread after the chief wrote: a %v, b %v; want false and %v as before", f.agent("a").Unread, f.agent("b").Unread, unread)
	}
	if c, err := f.Card(AgentID("local", "a"), nil); err != nil || !slices.Equal(c.Changed(), []string{model.FieldStands}) {
		t.Errorf("the card: changed %v, %v; want where it stands", c.Changed(), err)
	}
	if events := f.rec.eventsOf(AgentID("local", "a"), store.EventCard); len(events) != 1 || events[0].Source != store.SourceChief {
		t.Errorf("its card events: %+v, want the chief's", events)
	}
}

// What the chief says an agent needs from you is cleared, as the chief, once
// the agent stops needing you, raising no attention of its own; what you
// wrote stays, as does the chief's while the agent still needs you.
func TestChiefsNeedsClearedAsItGoesOn(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityNeedsYou, model.BecauseTurnDone),
		run("c", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	write := func(key string, by model.Author, needs string) {
		t.Helper()
		if _, err := f.WriteCard(AgentID("local", key), by, 0, model.CardPatch{Needs: &needs}, t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	write("a", model.AuthorChief, "an answer on the API shape")
	write("b", model.AuthorYou, "my note to myself")
	write("c", model.AuthorChief, "a review of #482")
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, ""),
		run("c", model.ActivityNeedsYou, model.BecauseApproval)), t0.Add(2*time.Minute))

	id := AgentID("local", "a")
	if c, err := f.Card(id, nil); err != nil || c.Needs.Value != "" || c.Needs.By != model.AuthorChief || c.Needs.Version != 2 {
		t.Errorf("a's needs once it went on: %+v, %v; want them cleared by the chief", c.Needs, err)
	}
	events := f.rec.eventsOf(id, store.EventActivity, store.EventCard)
	last := events[len(events)-1]
	rec, err := f.rec.Agent(t.Context(), id)
	if err != nil || last.Type != store.EventCard || last.Source != store.SourceChief || rec.AttentionSeq != events[len(events)-2].Seq {
		t.Errorf("a's events %+v, its attention at %d (%v): want the chief's clear after its activity, which alone raised it", events, rec.AttentionSeq, err)
	}
	if c, err := f.Card(AgentID("local", "b"), nil); err != nil || c.Needs.Value != "my note to myself" {
		t.Errorf("b's needs, yours: %+v, %v; want them kept", c.Needs, err)
	}
	if c, err := f.Card(AgentID("local", "c"), nil); err != nil || c.Needs.Value != "a review of #482" {
		t.Errorf("c's needs while it still needs you: %+v, %v; want them kept", c.Needs, err)
	}
}

// An errand writes an agent's needs only if it still needs you when the write
// lands; otherwise the rest of the write lands and the errand is told.
func TestErrandNeedsOnlyWhileItNeedsYou(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityNeedsYou, model.BecauseTurnDone),
		run("c", model.ActivityNeedsYou, model.BecauseTurnDone), run("d", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	if _, err := f.WriteCard(AgentID("local", "b"), model.AuthorYou, 0, model.CardPatch{Needs: new("my note to myself")}, t0); err != nil {
		t.Fatal(err)
	}
	// The errands read a and c at version 0 and b at 1; then a and b move on.
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, ""),
		run("c", model.ActivityNeedsYou, model.BecauseTurnDone), run("d", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	for _, tt := range []struct {
		key       string
		version   int64
		wrote     []string
		needs     string
		needsBy   model.Author
		needsSeen int64
	}{
		{key: "a", wrote: []string{model.FieldStands}},
		{key: "b", version: 1, wrote: []string{model.FieldStands}, needs: "my note to myself", needsBy: model.AuthorYou, needsSeen: 1},
		{key: "c", wrote: []string{model.FieldStands, model.FieldNeeds}, needs: "a review of #482", needsBy: model.AuthorChief, needsSeen: 1},
	} {
		id := AgentID("local", tt.key)
		p := model.CardPatch{Stands: new("tests pass"), Needs: new("a review of #482")}
		wrote, err := f.WriteErrandCard(id, tt.version, p, "e-00000000000"+tt.key, 0, t0.Add(2*time.Minute))
		if err != nil || !slices.Equal(wrote, tt.wrote) {
			t.Errorf("%s: wrote %v, %v; want %v", tt.key, wrote, err, tt.wrote)
		}
		c, err := f.Card(id, nil)
		if err != nil || c.Stands.Value != "tests pass" || c.Needs.Value != tt.needs || c.Needs.By != tt.needsBy || c.Needs.Version != tt.needsSeen {
			t.Errorf("%s's card: stands %+v, needs %+v, %v; want needs %q by %q at %d", tt.key, c.Stands, c.Needs, err, tt.needs, tt.needsBy, tt.needsSeen)
		}
	}
	// A write of needs alone writes nothing once the agent has moved on.
	id := AgentID("local", "a")
	if wrote, err := f.WriteErrandCard(id, 1, model.CardPatch{Needs: new("a review")}, "e-000000000009", 0, t0.Add(3*time.Minute)); err != nil || len(wrote) != 0 {
		t.Errorf("a's needs alone: wrote %v, %v; want nothing", wrote, err)
	}
	if c, err := f.Card(id, nil); err != nil || c.Version != 1 {
		t.Errorf("a's card after its needs alone: version %d, %v; want 1", c.Version, err)
	}
	f.Apply(staleSnapshot(run("a", "", ""), run("b", "", ""), run("c", "", ""), run("d", "", "")), t0.Add(4*time.Minute))
	if wrote, err := f.WriteErrandCard(AgentID("local", "d"), 0, model.CardPatch{Needs: new("a review")}, "e-00000000000d", 0, t0.Add(5*time.Minute)); err != nil ||
		!slices.Equal(wrote, []string{model.FieldNeeds}) {
		t.Errorf("d's needs while a poll can't tell what it does: wrote %v, %v; want them written", wrote, err)
	}
}

// So after a daemon's start too, of an agent you parked: what the chief said it
// needs goes with the next such write once its run has ended, stays while attn
// can't tell what the agent does, and at work it has gone with the look that saw it.
func TestErrandNeedsAfterAStart(t *testing.T) {
	r := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
	for _, tt := range []struct {
		name  string
		looks []node.Snapshot // the next daemon's
		ended bool            // before it started
		// before and after are what the card says it needs around the write.
		before, after string
	}{
		{name: "it has ended", looks: []node.Snapshot{snapshot()}, ended: true, before: "an answer"},
		{name: "it has ended, before a look", ended: true, before: "an answer"},
		{name: "attn can't tell", looks: []node.Snapshot{snapshot(cantTell(r))}, before: "an answer", after: "an answer"},
		{name: "before a look", before: "an answer", after: "an answer"},
		{name: "at work", looks: []node.Snapshot{snapshot(run("a", model.ActivityRunning, ""))}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			id := AgentID("local", "a")
			f.Apply(snapshot(r), t0)
			if _, err := f.WriteErrandCard(id, 0, model.CardPatch{Needs: new("an answer")}, "e-000000000001", 0, t0); err != nil {
				t.Fatal(err)
			}
			f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(time.Minute))
			if tt.ended {
				f.Apply(snapshot(), t0.Add(2*time.Minute))
			}
			f.restartAt(t0.Add(3 * time.Minute))
			for _, look := range tt.looks {
				f.Apply(look, t0.Add(4*time.Minute))
			}
			was, err := f.Card(id, nil)
			if err != nil || was.Needs.Value != tt.before {
				t.Fatalf("before the write: needs %q, %v; want %q", was.Needs.Value, err, tt.before)
			}
			if _, err := f.WriteErrandCard(id, was.Version, model.CardPatch{Needs: new("a review")}, "e-000000000002", 0, t0.Add(5*time.Minute)); err != nil {
				t.Fatal(err)
			}
			if c, err := f.Card(id, nil); err != nil || c.Needs.Value != tt.after {
				t.Errorf("needs %q, %v; want %q", c.Needs.Value, err, tt.after)
			}
		})
	}
}

// What the chief may write of an agent's needs, by what the agent was last
// known doing: written while it needs you; once it doesn't, dropped, with the
// chief's own cleared instead and yours left; dropped, the card's left as it is,
// where attn hasn't seen what the agent does.
func TestWhileItNeedsYou(t *testing.T) {
	chiefs := map[string]store.CardField{model.FieldNeeds: {Name: model.FieldNeeds, Value: "an answer", By: model.AuthorChief}}
	yours := map[string]store.CardField{model.FieldNeeds: {Name: model.FieldNeeds, Value: "my note", By: model.AuthorYou}}
	for _, tt := range []struct {
		name  string
		now   model.Activity
		known model.Activity
		was   map[string]store.CardField
		needs *string
		want  *string
	}{
		{name: "needing you", known: model.ActivityNeedsYou, was: chiefs, needs: new("a review"), want: new("a review")},
		{name: "running, the card holding none", known: model.ActivityRunning, needs: new("a review")},
		{name: "running, the chief's cleared", known: model.ActivityRunning, was: chiefs, needs: new("a review"), want: new("")},
		{name: "running, yours left", known: model.ActivityRunning, was: yours, needs: new("a review")},
		{name: "ended, the chief's cleared", known: model.ActivityEnded, was: chiefs, needs: new("a review"), want: new("")},
		{name: "never seen, the chief's left", now: model.ActivityUnknown, was: chiefs, needs: new("a review")},
		{name: "ended before attn saw it, the chief's cleared", now: model.ActivityEnded, was: chiefs, needs: new("a review"), want: new("")},
		{name: "a clear stands", known: model.ActivityRunning, was: chiefs, needs: new(""), want: new("")},
		{name: "no needs written", known: model.ActivityRunning, was: chiefs},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := model.CardPatch{Stands: new("tests pass"), Needs: tt.needs}
			got := whileItNeedsYou(p, agent{activity: tt.now, known: doing{activity: tt.known}}, tt.was)
			if !reflect.DeepEqual(got.Needs, tt.want) || got.Stands == nil || *got.Stands != "tests pass" {
				t.Errorf("needs %v, stands %v; want needs %v, stands kept", deref(got.Needs), deref(got.Stands), deref(tt.want))
			}
		})
	}
}

// deref returns what s points to, or "<nil>".
func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// A daemon that starts after an agent stopped needing you sees it running
// first, with nothing to judge a move from; the chief's needs are cleared
// anyway, and kept on one that still needs you.
func TestChiefsNeedsClearedAfterARestart(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	for _, key := range []string{"a", "b"} {
		if _, err := f.WriteCard(AgentID("local", key), model.AuthorChief, 0, model.CardPatch{Needs: new("a review of #482")}, t0); err != nil {
			t.Fatal(err)
		}
	}
	f.restart()
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	if c, err := f.Card(AgentID("local", "a"), nil); err != nil || c.Needs.Value != "" || c.Needs.By != model.AuthorChief || c.Needs.Version != 2 {
		t.Errorf("a's needs, running as the daemon first saw it: %+v, %v; want them cleared by the chief", c.Needs, err)
	}
	if c, err := f.Card(AgentID("local", "b"), nil); err != nil || c.Needs.Value != "a review of #482" {
		t.Errorf("b's needs, still needing you: %+v, %v; want them kept", c.Needs, err)
	}
}

// The health line is the chief's alone: it writes the line, you can clear but
// not write it, and it is cleared when its agent leaves the board, archived or
// its run ended.
func TestHealthLine(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, "")), t0)
	stuck := model.HealthLine{Verdict: model.VerdictStuck, Why: "TestSync failed 4 times the same way\x1b[31m"}
	for _, key := range []string{"a", "b"} {
		c, err := f.WriteCard(AgentID("local", key), model.AuthorChief, 0, model.CardPatch{Health: &stuck}, t0)
		if err != nil || c.Health.Value != (model.HealthLine{Verdict: model.VerdictStuck, Why: "TestSync failed 4 times the same way[31m"}) ||
			c.Health.By != model.AuthorChief || !c.Health.Changed {
			t.Fatalf("the chief's health line on %s: %+v, %v", key, c.Health, err)
		}
	}
	id := AgentID("local", "a")
	_, err := f.WriteCard(id, model.AuthorYou, 1, model.CardPatch{Health: &model.HealthLine{Verdict: model.VerdictFine}}, t0)
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("you writing it: %v, want ErrInvalid", err)
	}
	_, err = f.WriteCard(id, model.AuthorChief, 1, model.CardPatch{Health: &model.HealthLine{Verdict: "great"}}, t0)
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("a verdict of no kind: %v, want ErrInvalid", err)
	}
	if c, err := f.WriteCard(id, model.AuthorYou, 1, model.CardPatch{Health: &model.HealthLine{}}, t0.Add(time.Minute)); err != nil || !c.Health.Value.Empty() || c.Health.By != model.AuthorYou {
		t.Errorf("you clearing it: %+v, %v", c.Health, err)
	}
	if c, err := f.WriteCard(id, model.AuthorChief, 2, model.CardPatch{Health: &stuck}, t0.Add(2*time.Minute)); err != nil || c.Health.Value.Verdict != model.VerdictStuck {
		t.Errorf("the chief writing it again once you cleared it: %+v, %v", c.Health, err)
	}

	f.act("a", model.ActionDone, model.ActionRequest{}, t0.Add(3*time.Minute))
	if c, err := f.Card(id, nil); err != nil || !c.Health.Value.Empty() || c.Health.By != model.AuthorChief {
		t.Errorf("a's health line once done: %+v, %v; want it cleared", c.Health, err)
	}
	f.Apply(snapshot(), t0.Add(4*time.Minute))
	if c, err := f.Card(AgentID("local", "b"), nil); err != nil || !c.Health.Value.Empty() {
		t.Errorf("b's health line once its run ended: %+v, %v; want it cleared", c.Health, err)
	}
}

// Writes by others since you last looked are changed, judged against the
// version when you marked the agent read, or against the version a reader asks
// with.
func TestCardChanged(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	id := AgentID("local", "a")
	if _, err := f.WriteCard(id, model.AuthorYou, 0, model.CardPatch{Goal: new("mine")}, t0); err != nil {
		t.Fatal(err)
	}
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0.Add(time.Minute))
	if c, err := f.Card(id, nil); err != nil || c.Seen != 1 || !c.SeenAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("after you looked: seen %d at %v, %v", c.Seen, c.SeenAt, err)
	}
	if _, err := f.WriteCard(id, model.AuthorChief, 1, model.CardPatch{Stands: new("half done")}, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteCard(id, model.AuthorYou, 2, model.CardPatch{NextStep: new("ship")}, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	c, err := f.Card(id, nil)
	if err != nil || !slices.Equal(c.Changed(), []string{model.FieldStands}) {
		t.Errorf("changed since you looked: %v, %v; want the chief's write alone", c.Changed(), err)
	}
	if c, err := f.Card(id, new(int64(2))); err != nil || len(c.Changed()) != 0 {
		t.Errorf("changed since version 2: %v, %v; want none", c.Changed(), err)
	}
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0.Add(4*time.Minute))
	if c, err := f.Card(id, nil); err != nil || c.Seen != 3 || len(c.Changed()) != 0 {
		t.Errorf("after you looked again: seen %d, changed %v, %v", c.Seen, c.Changed(), err)
	}

	// Looking at an already-read agent still counts as a look: where you were
	// moves to it, with no event, so nothing on the board changes.
	if _, err := f.WriteCard(id, model.AuthorYou, 3, model.CardPatch{Needs: new("a review")}, t0.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	seens := len(f.rec.eventsOf(id, store.EventSeen))
	all := len(f.rec.eventsOf(id))
	if res := f.act("a", model.ActionSeen, model.ActionRequest{}, t0.Add(6*time.Minute)); res.Change != 0 || res.Agent.Unread {
		t.Errorf("a look at it while it was read: change %d, unread %v; want none, read", res.Change, res.Agent.Unread)
	}
	if c, err := f.Card(id, nil); err != nil || c.Seen != 4 || !c.SeenAt.Equal(t0.Add(6*time.Minute)) {
		t.Errorf("after a look at it while it was read: seen %d at %v, %v; want version 4 then", c.Seen, c.SeenAt, err)
	}
	if q, err := f.Facts(id); err != nil || !q.Since.Equal(t0.Add(6*time.Minute)) {
		t.Errorf("the facts after that look: since %v, %v", q.Since, err)
	}
	if got := f.rec.eventsOf(id); len(got) != all || len(f.rec.eventsOf(id, store.EventSeen)) != seens {
		t.Errorf("a look at it while it was read wrote events: %d, want %d", len(got), all)
	}
	f.restart()
	if c, err := f.Card(id, nil); err != nil || c.Seen != 4 || !c.SeenAt.Equal(t0.Add(6*time.Minute)) {
		t.Errorf("that look after a restart: seen %d at %v, %v; want it kept", c.Seen, c.SeenAt, err)
	}
	if a := f.agent("a"); a.Unread {
		t.Error("read after a restart, unread")
	}
	if _, err := f.Card("a-ffffffffffff", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown agent's card: %v", err)
	}
}

// A write must name a field, and lists and links are checked: a card holds
// 20 of each, and a link is an absolute http or https URL.
func TestWriteCardValidation(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	id := AgentID("local", "a")
	many := make([]string, maxCardItems+1)
	for i := range many {
		many[i] = "decision"
	}
	for _, tt := range []struct {
		name   string
		patch  model.CardPatch
		reason string
	}{
		{"nothing", model.CardPatch{}, "names a field to write"},
		{"too many decisions", model.CardPatch{Decisions: &many}, "a card holds 20 decisions at most, not 21"},
		{"a relative link", model.CardPatch{Links: &[]model.Link{{URL: "/pull/12"}}}, "an http or https URL"},
		{"a file link", model.CardPatch{Links: &[]model.Link{{URL: "file:///etc/passwd"}}}, "an http or https URL"},
		{"a script link", model.CardPatch{Links: &[]model.Link{{URL: "javascript:alert(1)"}}}, "an http or https URL"},
		{"a link with an escape", model.CardPatch{Links: &[]model.Link{{URL: "https://x.test/\x1b]8;;"}}}, "an http or https URL"},
		{"a label without a link", model.CardPatch{Links: &[]model.Link{{Label: "the PR"}}}, "an http or https URL"},
		{"a long link", model.CardPatch{Links: &[]model.Link{{URL: "https://x.test/" + strings.Repeat("a", maxURLBytes)}}}, "2000 bytes at most"},
	} {
		_, err := f.WriteCard(id, model.AuthorYou, 0, tt.patch, t0)
		var r *Refusal
		if !errors.Is(err, ErrInvalid) || !errors.As(err, &r) || !strings.Contains(r.Reason, tt.reason) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.reason)
		}
	}
	if _, err := f.WriteCard("a-ffffffffffff", model.AuthorYou, 0, model.CardPatch{Goal: new("x")}, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown agent: %v", err)
	}
	if c, err := f.Card(id, nil); err != nil || c.Version != 0 {
		t.Errorf("after the refusals: version %d, %v", c.Version, err)
	}
}
