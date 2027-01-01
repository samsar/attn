package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// lessonFor is a lesson the chief suggests from task, in your words where yours.
func lessonFor(task string, yours bool) model.Proposal {
	return model.Proposal{ID: "p-0000000000a1", Kind: model.ProposalLesson, Title: "find the importer's leak", Does: "a lesson to keep",
		Lesson: &model.Lesson{Text: "Always rebase before you push.", Folder: "/Users/test/projects/importer", Task: task, Yours: yours},
		Why:    "You told its agent so twice, and another last week.", MadeAt: testNow.Add(-5 * time.Minute), ExpiresAt: testNow.Add(7 * 24 * time.Hour), State: model.ProposalOpen}
}

// changeFor is a change the chief proposes to its instructions.
func changeFor() model.Proposal {
	return model.Proposal{ID: "p-0000000000a2", Kind: model.ProposalInstructions, Target: "instructions", Does: "a change to its instructions",
		Instructions: &model.InstructionsChange{Out: "- Ask about anything you aren't sure of.", In: "- Decide small things yourself: names, file places, the order of work.\n- Ask about what can't be undone."},
		Why:          "You answered “you decide” to 4 of my last 6 questions.", MadeAt: testNow.Add(-5 * time.Minute), ExpiresAt: testNow.Add(7 * 24 * time.Hour), State: model.ProposalOpen}
}

// draftFor is a workflow the chief drafted for your library.
func draftFor() model.Proposal {
	return model.Proposal{ID: "p-0000000000a4", Kind: model.ProposalLibrary, Target: "workflows/fresh-review", Does: "add a workflow to your library",
		Library: &model.LibraryDraft{Kind: model.LibraryWorkflow, Name: "fresh-review", Text: "# Fresh review\n\nFor any change of more than one file, before its PR.\n\n1. Give the diff to a fresh agent, with nothing of your own opinion.\n" +
			"2. It looks for bugs, regressions and missing tests, not for nice-to-haves.\n3. You decide what to fix, and say what you left.\n4. Once, unless something big changed."},
		Why: "You typed this in 6 conversations since Nov 12, in parser and importer.", MadeAt: testNow.Add(-5 * time.Minute), ExpiresAt: testNow.Add(7 * 24 * time.Hour), State: model.ProposalOpen}
}

// ownModel is the chief's view with p alone on its deck's top.
func ownModel(t *testing.T, w, h int, p model.Proposal) (Model, *fakeAPI) {
	t.Helper()
	desk := deskAgent(true)
	m, api, _ := chiefModel(t, chiefOf(&desk, true), w, h)
	withProposals(api, []model.Proposal{p})
	return chiefRead(t, m), api
}

func TestLessonsGolden(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}, {40, 20}} {
		for name, p := range map[string]model.Proposal{"lesson": lessonFor("", true), "lesson_its": lessonFor("", false), "instructions": changeFor(), "library": draftFor()} {
			t.Run(name+"_"+sizeName(size), func(t *testing.T) {
				m, _ := ownModel(t, size[0], size[1], p)
				golden(t, "chief_"+name+"_"+sizeName(size), m)
			})
		}
	}
	t.Run("words", func(t *testing.T) {
		m, _ := ownModel(t, 120, 32, lessonFor("", false))
		golden(t, "chief_lesson_words_120x32", press(t, m, "r"))
	})
}

// y keeps a lesson as it stands; r has you change its words, which Enter keeps; x
// declines it.
func TestLessonKeys(t *testing.T) {
	for _, tt := range []struct {
		name string
		keys []string
		want string
	}{
		{"keep", []string{"y"}, "accept p-0000000000a1"},
		{"words", []string{"r", "backspace", "!", "enter"}, "accept p-0000000000a1 Always rebase before you push!"},
		{"don't", []string{"x"}, "decline p-0000000000a1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := ownModel(t, 120, 32, lessonFor("", true))
			for _, k := range tt.keys {
				next, cmd := pressCmd(t, m, k)
				m = settle(t, next, cmd)
			}
			if got := api.answered(); !slices.Equal(got, []string{tt.want}) {
				t.Errorf("asked %q, want %q", got, tt.want)
			}
		})
	}
}

// A draft for your library is read to its end before y keeps it, and says where it went.
func TestLibraryDraft(t *testing.T) {
	m, api := ownModel(t, 120, 32, draftFor())
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept p-0000000000a4"}) || !hasToast(m, "kept in your library: workflows/fresh-review.md") {
		t.Errorf("y asked %q, toasts %+v", got, m.toasts)
	}
	m, api = ownModel(t, 40, 20, draftFor())
	m, cmd = pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := api.answered(); len(got) != 0 {
		t.Errorf("y before its end asked %q", got)
	}
	m, cmd = pressCmd(t, m, "x")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"decline p-0000000000a4"}) || !hasToast(m, "not kept, nor suggested again") {
		t.Errorf("x asked %q, toasts %+v", got, m.toasts)
	}
}

// The desk's page says how the chief's instructions stand, and u there takes back a
// change the chief proposed, and nothing else.
func TestDeskInstructions(t *testing.T) {
	changed := func(by model.Author, why string) func(*fakeAPI) {
		return func(api *fakeAPI) {
			api.chief.Instructions = &model.ChiefInstructions{
				Now:    model.InstructionsVersion{Version: 2, At: testNow.Add(-5 * 24 * time.Hour), By: by, Why: why, Tasks: 6, Needed: 1},
				Before: &model.InstructionsVersion{Version: 1, By: model.AuthorYou, Tasks: 14, Needed: 9, Dropped: 2},
			}
		}
	}
	m, api := deskModel(t, 120, 40, changed(model.AuthorChief, "You answered “you decide” to 4 of my last 6 questions."))
	m = deskOpen(t, m)
	golden(t, "chief_desk_instructions_120x40", m)
	m, cmd := pressCmd(t, m, "u")
	m = settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"take back 2"}) {
		t.Errorf("u asked %q", got)
	}
	if !hasToast(m, "the chief's instructions are as they were before that change") {
		t.Error("u toasted nothing")
	}

	m, api = deskModel(t, 120, 40, changed(model.AuthorYou, "took back version 2"))
	m = deskOpen(t, m)
	golden(t, "chief_desk_instructions_back_120x40", m)
	if m, cmd = pressCmd(t, m, "u"); cmd != nil {
		settle(t, m, cmd)
	}
	if got := api.answered(); len(got) != 0 {
		t.Errorf("u on a version you took back to asked %q", got)
	}

	m, api = deskModel(t, 120, 40, changed(model.AuthorYou, ""))
	m = deskOpen(t, m)
	golden(t, "chief_desk_instructions_file_120x40", m)
	m, cmd = pressCmd(t, m, "u")
	settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"take back 2"}) {
		t.Errorf("u on a change in the file asked %q", got)
	}
}

// A change its card has no room for is accepted once you read on to its end.
func TestLongChange(t *testing.T) {
	p := changeFor()
	p.Instructions.Out = strings.Repeat("- Ask about anything you aren't sure of.\n", 12) + "- The last one out."
	p.Instructions.In = strings.Repeat("- Decide small things yourself.\n", 12) + "- The last one in."
	m, api := ownModel(t, 80, 24, p)
	golden(t, "chief_instructions_long_80x24", m)
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := api.answered(); len(got) != 0 || !hasToast(m, "there is more of it than fits here: ⏎ reads on") {
		t.Errorf("y before its end: asked %q, toasts %+v", got, m.toasts)
	}
	var seen strings.Builder
	seen.WriteString(ansi.Strip(m.View().Content))
	for range 10 {
		if !m.changeUnread(p) {
			break
		}
		m = press(t, m, "enter")
		seen.WriteString(ansi.Strip(m.View().Content))
	}
	if !strings.Contains(seen.String(), "The last one out.") || !strings.Contains(ansi.Strip(m.View().Content), "The last one in.") {
		t.Errorf("read to its end:\n%s", seen.String())
	}
	m, cmd = pressCmd(t, m, "y")
	settle(t, m, cmd)
	if got := api.answered(); !slices.Equal(got, []string{"accept p-0000000000a2"}) {
		t.Errorf("y at its end asked %q", got)
	}
}

// A lesson that leaves while you type in its box takes nothing with it: what took its
// place is pointed out before a key answers it, and one you go on to after a yes isn't.
func TestLessonLeavesItsBox(t *testing.T) {
	first, second := lessonFor("", true), lessonFor("", false)
	second.ID, second.Lesson = "p-0000000000a3", &model.Lesson{Text: "Be brief."}
	m, api := ownModel(t, 120, 32, first)
	m = press(t, m, "r")
	withProposals(api, []model.Proposal{second})
	m = settle(t, m, m.fetchCmd())
	m = press(t, m, "esc")
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := api.answered(); len(got) != 0 {
		t.Fatalf("y on what took its place asked %q", got)
	}
	if m = press(t, m, "r"); m.deck.reply == nil {
		t.Error("r, once it was pointed out, opens no box")
	}
	m = press(t, m, "esc")

	withProposals(api, nil)
	m = press(t, m, "r")
	m = press(t, settle(t, m, m.fetchCmd()), "esc") // none left

	withProposals(api, []model.Proposal{first, second})
	m = press(t, chiefRead(t, m), "r")
	m, cmd = pressCmd(t, m, "enter")
	withProposals(api, []model.Proposal{second})
	m = settle(t, m, cmd)
	if m = press(t, m, "r"); m.deck.reply == nil || m.deck.reply.card.proposal.ID != second.ID {
		t.Error("r on the next lesson opens no box")
	}
}
