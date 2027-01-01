package state

import (
	"errors"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// The desk is told once that a week of what you typed is there, by itself and after
// what its agents need; then not for a week, a restart between or not; and that is
// no request of yours.
func TestReview(t *testing.T) {
	h := hearingOf(t, "keys")
	if !h.ReviewDue(t0) {
		t.Fatal("not due, though it never was")
	}
	h.OfferReview(true)
	if h.ReviewDue(t0) {
		t.Error("due though it is about to be told")
	}
	at := t0.Add(5 * time.Minute)
	h.at("keys", model.ActivityNeedsYou, model.BecauseTurnDone, at)
	at = at.Add(soon)
	first := h.typed(at)
	if first == "" || first == reviewLine {
		t.Fatalf("its agent's news: %q", first)
	}
	h.takes(first, at.Add(time.Second))
	h.deskAt(model.ActivityNeedsYou, model.BecauseTurnDone, at.Add(time.Minute))
	at = at.Add(5 * time.Minute)
	h.look(at)
	text := h.typed(at)
	if text != reviewLine {
		t.Fatalf("typed %q", text)
	}
	h.takes(text, at.Add(time.Second))
	h.deskAt(model.ActivityNeedsYou, model.BecauseTurnDone, at.Add(time.Minute))
	if r, ok := h.WokenBy(text); ok {
		t.Errorf("a request of yours: %+v", r)
	}
	h.restart()
	h.look(at.Add(time.Hour))
	if h.ReviewDue(at.Add(6*24*time.Hour)) || !h.ReviewDue(at.Add(7*24*time.Hour+time.Minute)) {
		t.Error("the week isn't counted from when it was told")
	}
	if err := h.Reviewed(at.Add(5 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if h.ReviewDue(at.Add(8 * 24 * time.Hour)) {
		t.Error("the week isn't counted from when it went through them, as you asked")
	}
}

// A review whose turn stopped on an error is due again.
func TestReviewFailed(t *testing.T) {
	h := hearingOf(t, "keys")
	h.OfferReview(true)
	h.look(t0)
	at := t0.Add(5 * time.Minute)
	text := h.typed(at)
	if text != reviewLine {
		t.Fatalf("typed %q", text)
	}
	h.takes(text, at.Add(time.Second))
	if h.ReviewDue(at.Add(time.Minute)) {
		t.Error("due in its own turn")
	}
	if err := h.Reviewed(at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.deskAt(model.ActivityNeedsYou, model.BecauseError, at.Add(2*time.Minute))
	h.restart()
	h.look(at.Add(time.Hour))
	if !h.ReviewDue(at.Add(time.Hour)) {
		t.Error("lost its week")
	}
}

func draft(name, text string) model.ProposeRequest {
	return model.ProposeRequest{Kind: model.ProposalLibrary, Library: &model.LibraryDraft{Kind: model.LibraryWorkflow, Name: name, Text: text}, Why: "typed in 6 conversations"}
}

// A draft for your library is about no agent; another of the same item takes its place;
// two wait at most; one you answered isn't taken again; and kept, its text is the
// library's alone.
func TestLibraryDraft(t *testing.T) {
	f := newFixture(t)
	first := f.propose(draft("review", "# Review\n"), t0)
	if p := first.Proposal; p.Target != "workflows/review" || p.Library == nil || p.Library.Text != "# Review\n" || p.Does != "add a workflow to your library" {
		t.Errorf("as it is shown: %+v", p)
	}
	second := f.propose(draft("review", "# Review it\n"), t0)
	if second.Superseded != first.Proposal.ID {
		t.Errorf("another of it: %+v", second)
	}
	other := f.propose(draft("deploy", "# Deploy\n"), t0)
	if _, err := f.Propose(draft("third", "# Third\n"), desk, t0); !errors.Is(err, ErrCapped) {
		t.Errorf("a third: %v", err)
	}
	f.restart()
	for range 2 { // the second is answered as the first was
		if a, err := f.KeepDraft(second.Proposal.ID, t0); err != nil || a.Proposal.State != model.ProposalAccepted {
			t.Fatalf("keep: %+v, %v", a, err)
		}
	}
	if p := f.stored(second.Proposal.ID); p.Payload != "{}" || p.Why != "" {
		t.Errorf("its text stayed in the proposal: %+v", p)
	}
	if _, err := f.DeclineProposal(other.Proposal.ID, t0); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"# review  IT", "# Deploy\n"} {
		if _, err := f.Propose(draft("again", text), desk, t0.Add(365*24*time.Hour)); !errors.Is(err, ErrDeclined) {
			t.Errorf("%q a year after your answer: %v", text, err)
		}
	}
	if _, err := f.Propose(model.ProposeRequest{Kind: model.ProposalLibrary, Why: "x"}, desk, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("with no draft: %v", err)
	}
}
