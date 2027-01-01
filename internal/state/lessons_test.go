package state

import (
	"errors"
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

func lesson(l model.Lesson) model.ProposeRequest {
	return model.ProposeRequest{Kind: model.ProposalLesson, Lesson: &l, Why: "it came up twice"}
}

// notesIn are the notes attn.db keeps in scope, newest first.
func (f *fixture) notesIn(scope memory.Scope) []store.MemoryNote {
	f.t.Helper()
	n, err := f.rec.Store.(store.Memory).Notes(f.t.Context(), scope, 0, 50)
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

// A lesson is about no agent, so nothing an agent does ends it, nor a restart; your yes
// puts its words in memory, as yours or the chief's, and out of the proposal; and one
// you answered isn't taken again, however it is cased.
func TestLesson(t *testing.T) {
	f := hostingTasks(t)
	id := f.give(aTask("keys"), t0)
	mine := f.propose(lesson(model.Lesson{Text: "Rebase first.", Task: id, Yours: true}), t0)
	its := f.propose(lesson(model.Lesson{Text: "Ask for the folder", Folder: "/p/app"}), t0)
	if p := mine.Proposal; p.Title != "keys" || p.Agent != "" || p.Lesson == nil || !p.Lesson.Yours || p.Lesson.Text != "Rebase first." ||
		!p.ExpiresAt.Equal(t0.Add(7*24*time.Hour)) {
		t.Errorf("as it is shown: %+v", p)
	}
	if again := f.propose(lesson(model.Lesson{Text: "rebase  FIRST"}), t0); !again.Repeat || again.Proposal.ID != mine.Proposal.ID {
		t.Errorf("the same again: %+v", again)
	}
	f.Apply(snapshot(), t0.Add(time.Hour))
	f.restart()
	if got := f.ProposalsNow(t0.Add(time.Hour)).Open; got != 2 {
		t.Fatalf("%d open after a restart, want 2", got)
	}

	at := t0.Add(2 * time.Hour)
	for range 2 { // the second is answered as the first was
		if a, err := f.KeepLesson(mine.Proposal.ID, "", at); err != nil || a.Proposal.State != model.ProposalAccepted {
			t.Fatalf("keep: %+v, %v", a, err)
		}
	}
	if n := f.notesIn(memory.You); len(n) != 1 || n[0].Text != "Rebase first." || n[0].Source != memory.SourceYou || n[0].Ref != desk.Ref {
		t.Errorf("your notes: %+v", n)
	}
	if p := f.stored(mine.Proposal.ID); p.Payload != "{}" || p.Why != "" {
		t.Errorf("its words stayed in the proposal: %+v", p)
	}
	if _, err := f.KeepLesson(its.Proposal.ID, "", at); err != nil {
		t.Fatal(err)
	}
	if n := f.notesIn(memory.Project("/p/app")); len(n) != 1 || n[0].Source != memory.SourceChief {
		t.Errorf("the project's notes: %+v", n)
	}
	no := f.propose(lesson(model.Lesson{Text: "Never ask"}), at)
	if _, err := f.DeclineProposal(no.Proposal.ID, at); err != nil {
		t.Fatal(err)
	}
	year := at.Add(365 * 24 * time.Hour)
	for _, text := range []string{"never ask", "Rebase first."} {
		if _, err := f.Propose(lesson(model.Lesson{Text: text}), desk, year); !errors.Is(err, ErrDeclined) {
			t.Errorf("%q a year after your answer: %v", text, err)
		}
	}

	// What the chief noted itself is yours once you keep it in your words.
	if _, _, err := f.rec.Store.(store.Memory).AddNote(t.Context(), store.NewNote{Scope: memory.You, Text: "Rebase daily", Source: memory.SourceChief, At: at}); err != nil {
		t.Fatal(err)
	}
	daily := f.propose(lesson(model.Lesson{Text: "Rebase daily", Yours: true}), at)
	if _, err := f.KeepLesson(daily.Proposal.ID, "", at); err != nil {
		t.Fatal(err)
	}
	if n := f.notesIn(memory.You); len(n) != 2 || n[0].Text != "Rebase daily" || n[0].Source != memory.SourceYou {
		t.Errorf("your words, which the chief had noted: %+v", n)
	}

	// In your own words, it is yours.
	worded := f.propose(lesson(model.Lesson{Text: "Be brief"}), at)
	if a, err := f.KeepLesson(worded.Proposal.ID, "Two lines at most", at); err != nil || a.Proposal.Lesson.Text != "Two lines at most" {
		t.Errorf("kept in your words: %+v, %v", a, err)
	}
	if n := f.notesIn(memory.You); n[0].Text != "Two lines at most" || n[0].Source != memory.SourceYou {
		t.Errorf("your words: %+v", n[0])
	}
}

// 3 lessons wait at most; one unanswered for a week expires, and may be suggested
// again; and no agent's proposal is mixed up with one of none.
func TestLessonBounds(t *testing.T) {
	f, agent := proposeFixture(t)
	for _, text := range []string{"one", "two", "three"} {
		f.propose(lesson(model.Lesson{Text: text}), t0)
	}
	if _, err := f.Propose(lesson(model.Lesson{Text: "four"}), desk, t0); !errors.Is(err, ErrCapped) {
		t.Errorf("a fourth: %v", err)
	}
	f.Expire(t0.Add(7*24*time.Hour - time.Second))
	if got := f.ProposalsNow(t0).Open; got != 3 {
		t.Errorf("%d open within the week", got)
	}
	week := t0.Add(7 * 24 * time.Hour)
	f.Expire(week)
	if got := f.ProposalsNow(t0).Open; got != 0 {
		t.Errorf("%d open after the week", got)
	}
	f.propose(lesson(model.Lesson{Text: "one"}), week)
	for _, req := range []model.ProposeRequest{
		{Kind: model.ProposalLesson, Why: "x"},
		{Kind: model.ProposalLesson, Agent: agent, Lesson: &model.Lesson{Text: "x"}, Why: "x"},
		{Kind: model.ProposalLesson, Lesson: &model.Lesson{Text: "x"}},
		{Kind: model.ProposalInstructions, Lesson: &model.Lesson{Text: "x"}, Why: "x"},
	} {
		if _, err := f.Propose(req, desk, week); !errors.Is(err, ErrInvalid) {
			t.Errorf("took %+v: %v", req, err)
		}
	}
}

// One change to the chief's instructions is open at a time; taking it records the
// versions with it.
func TestInstructionsProposal(t *testing.T) {
	f := newFixture(t)
	change := func(in string) model.ProposeRequest {
		return model.ProposeRequest{Kind: model.ProposalInstructions, Instructions: &model.InstructionsChange{In: in}, Why: "asked too often"}
	}
	first := f.propose(change("- ask once"), t0)
	second := f.propose(change("- ask twice"), t0)
	if second.Superseded != first.Proposal.ID || f.ProposalsNow(t0).Open != 1 {
		t.Errorf("another change: %+v", second)
	}
	v := []store.InstructionsVersion{{Version: 1, At: t0, By: model.AuthorYou}, {Version: 2, At: t0, Text: "- ask twice\n", By: model.AuthorChief, Why: "asked too often"}}
	if a, err := f.TakeInstructions(second.Proposal.ID, v, t0); err != nil || a.Proposal.State != model.ProposalAccepted {
		t.Fatalf("take it: %+v, %v", a, err)
	}
	if kept, err := f.rec.NewestInstructions(t.Context(), 2); err != nil || len(kept) != 2 || kept[0].Text != "- ask twice\n" || kept[0].By != model.AuthorChief {
		t.Errorf("kept %+v, %v", kept, err)
	}
	stale := f.propose(change("- x"), t0)
	if err := f.StaleInstructions(stale.Proposal.ID, t0); !errors.Is(err, ErrProposalStale) || f.ProposalsNow(t0).Open != 0 {
		t.Errorf("one moved on: %v", err)
	}
}
