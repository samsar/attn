package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// overviewText is a's Overview at w×h as plain text, no space at its lines' ends.
func overviewText(m Model, a model.Agent, w, h int) string {
	lines := m.overviewShown(a, w, h)
	for i, l := range lines {
		lines[i] = strings.TrimRight(ansi.Strip(l), " ")
	}
	return strings.Join(lines, "\n")
}

// cellsText is cells of the runtime box as plain text, one to a line.
func cellsText(cells []cell) string {
	lines := make([]string, len(cells))
	for i, c := range cells {
		lines[i] = c.label + " " + ansi.Strip(c.value)
	}
	return strings.Join(lines, "\n")
}

// finishedFacts is a conversation of several prompts whose last answer is long, in
// markdown, and ends in a question, with a recap since.
func finishedFacts() model.Facts {
	at := func(ago time.Duration) time.Time { return testNow.Add(-ago) }
	return model.Facts{
		First:  &model.Fact{Text: "accept a trailing comma\neverywhere a list can end", At: at(5 * time.Hour), From: model.FromTranscript},
		Prompt: &model.Fact{Text: "run everything, fuzz it for a bit,\nand tell me what is left", At: at(48 * time.Minute), From: model.FromTranscript},
		Recap:  &model.Fact{Text: "The parser accepts a trailing comma and all tests pass. Next: open the pull request, or fix the printer first.", At: at(4 * time.Minute), From: model.FromRecap},
		Words: &model.Fact{At: at(9 * time.Minute), From: model.FromTranscript, Text: `## Done

The parser now keeps the trailing comma, and **still refuses two in a row**. Here is what changed:

- parse.go: a list may end in one comma. The check moved from the lexer to the list rule, so maps and calls get it too.
- errors.go: "unexpected comma" now points at the ` + "`second`" + ` comma, not at the bracket after it.

What I ran:

1. ` + "`go test ./...`" + `, all green
2. the fuzzer, for ten minutes

` + "```" + `
elapsed: 10m0s, execs: 48211334
` + "```" + `

Two things are left, neither of which blocks this:

- The printer drops the comma again.
- The docs still say it is an error.

Want me to do either of these next, or open the pull request as it is?`},
	}
}

// finishedModel is the board on an agent whose turn is done, on its Overview, of
// which facts are what was said.
func finishedModel(t *testing.T, w, h int, facts model.Facts) (Model, model.Agent) {
	t.Helper()
	return finishedOn(t, cardFixture(t), w, h, facts)
}

// finishedOn is finishedModel on the board f.
func finishedOn(t *testing.T, f fixture, w, h int, facts model.Facts) (Model, model.Agent) {
	t.Helper()
	a := &f.Board.Columns[0].Rows[1]
	a.Because, a.Detail, a.Goal = model.BecauseTurnDone, "turn done", ""
	a.Display = model.DisplayFor(a.State, a.Because)
	m, _ := openModelWith(t, f, w, h, 0, 1, func(api *fakeAPI) {
		api.facts[a.ID] = facts
		api.work = map[string]model.Work{a.ID: {Items: []model.WorkItem{
			{ID: "1", Kind: model.WorkShell, Label: "go test -fuzz FuzzList ./parse", Status: model.WorkRunning, StartedAt: testNow.Add(-6 * time.Minute)},
			{ID: "2", Kind: model.WorkShell, Label: "go build ./...", Status: model.WorkFinished, StartedAt: testNow.Add(-9 * time.Minute)},
			{ID: "3", Kind: model.WorkWorkflow, Label: "review", Status: model.WorkRunning, StartedAt: testNow.Add(-2 * time.Minute)},
			{ID: "4", Parent: "3", Kind: model.WorkWorkflowAgent, Label: "one of its agents", Status: model.WorkRunning, StartedAt: testNow.Add(-2 * time.Minute)},
		}}}
	})
	return m, *a
}

// A finished turn: what it asks you first, then the recap, your prompt, the answer
// in the rows left, and what still runs, with what you asked first for want of a
// goal; the answer cut, then the blank rows, then the recap, then more, as the window
// shrinks, the runtime always in view.
func TestOverviewOfAFinishedTurn(t *testing.T) {
	for _, size := range [][2]int{{200, 50}, {160, 40}, {120, 32}, {80, 24}, {60, 24}} {
		name := fmt.Sprintf("agent_finished_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) {
			m, _ := finishedModel(t, size[0], size[1], finishedFacts())
			golden(t, name, m)
			fitsTheWindow(t, m)
			s := stripped(m)
			for _, want := range []string{"began as   accept a trailing comma", "asks you ▌ Want me to do either", "run everything", "claude   ▌", "running  ▌", "Runtime", "╰──"} {
				if !strings.Contains(s, want) {
					t.Errorf("it lacks %q:\n%s", want, s)
				}
			}
			for _, not := range []string{"go build", "one of its agents", "##", "**", "```", "\n turn done:"} {
				if strings.Contains(s, not) {
					t.Errorf("it shows %q:\n%s", not, s)
				}
			}
		})
	}
}

// What an answer asks you is its last paragraph where that ends in a question,
// wherever the answer was cut, or a short answer that is all question.
func TestWhatAnAnswerAsks(t *testing.T) {
	for _, tt := range []struct {
		name      string
		words     model.Fact
		body, ask string
	}{
		{"its last paragraph", model.Fact{Text: "Done.\n\nShall I push it?"}, "Done.", "Shall I push it?"},
		{"in bold", model.Fact{Text: "Done.\n\n**Shall I push `main`?**"}, "Done.", "Shall I push main?"},
		{"nothing", model.Fact{Text: "Is it done? Yes.\n\nIt is pushed."}, "Is it done? Yes.\n\nIt is pushed.", ""},
		{"all question", model.Fact{Text: "Which one?"}, "", "Which one?"},
		{"one long paragraph", model.Fact{Text: strings.Repeat("so ", 100) + "why?"}, strings.Repeat("so ", 100) + "why?", ""},
		{"cut before it", model.Fact{Text: "What I did…", Cut: true, End: "Shall I push it?"}, "What I did…", "Shall I push it?"},
		{"cut, from an older daemon", model.Fact{Text: "What I did?…"}, "What I did?…", ""},
		{"cut, its end no question", model.Fact{Text: "What I did…", Cut: true, End: "Pushed."}, "What I did…", ""},
	} {
		if body, ask := askedIn(tt.words); body != tt.body || ask != tt.ask {
			t.Errorf("%s: %q, %q; want %q, %q", tt.name, body, ask, tt.body, tt.ask)
		}
	}
	// Only a turn that is done asks with its answer: a running one goes on.
	m, a := finishedModel(t, 120, 32, finishedFacts())
	a.State, a.Because = model.StateRunning, ""
	if got := overviewText(m, a, 118, 26); strings.Contains(got, "asks you") {
		t.Errorf("while it runs:\n%s", got)
	}
}

// What it is for is its goal, else what you asked first, unless that is all you
// asked.
func TestWhatAnAgentIsFor(t *testing.T) {
	m, a := finishedModel(t, 120, 32, finishedFacts())
	if label, text := m.goalOf(a); label != "began as" || text != "accept a trailing comma everywhere a list can end" {
		t.Errorf("without a goal: %q %q", label, text)
	}
	m.open.card.Goal.Value = "trailing commas"
	if label, text := m.goalOf(a); label != "goal" || text != "trailing commas" {
		t.Errorf("with one: %q %q", label, text)
	}
	m.open.card.Goal.Value = ""
	m.open.facts.Prompt = m.open.facts.First
	if label, text := m.goalOf(a); label != "" || text != "" {
		t.Errorf("of one prompt: %q %q", label, text)
	}
	m.open.facts.First = nil // an older daemon's
	if label, _ := m.goalOf(a); label != "" {
		t.Errorf("without its first prompt: %q", label)
	}
}

// A new conversation says how to begin, and one that can't be read why.
func TestOverviewWithNothingSaid(t *testing.T) {
	m, a := finishedModel(t, 120, 32, model.Facts{Missing: true})
	golden(t, "agent_new_120x32", m)
	if got := overviewText(m, a, 118, 26); !strings.Contains(got, " you      ▌ nothing yet · ⏎ opens it, for its first prompt") || strings.Contains(got, "claude   ▌") {
		t.Errorf("nothing said yet:\n%s", got)
	}
	m.open.facts, m.open.factsErr = nil, "the disk is gone"
	if got := overviewText(m, a, 118, 26); !strings.Contains(got, " claude   ▌ can't read its transcript: the disk is gone") {
		t.Errorf("a failed read:\n%s", got)
	}
	m.open.factsErr = ""
	if got := overviewText(m, a, 118, 26); !strings.Contains(got, " claude   ▌ reading its transcript…") {
		t.Errorf("before a read:\n%s", got)
	}
}

// No line is wider than the page and the runtime ends on its last row, whatever the
// size, or the page scrolls to its end.
func TestOverviewFits(t *testing.T) {
	m, a := finishedModel(t, 120, 32, finishedFacts())
	a.Cwd = "/Users/test/projects/" + strings.Repeat("deep/", 40) + "atlas"
	for w := 38; w < 210; w += 7 {
		for h := 1; h < 60; h += 3 {
			page, pinned := m.overviewLines(a, w, h)
			for _, l := range append(page, pinned...) {
				if got := lipgloss.Width(l); got > w {
					t.Fatalf("%d×%d: a line of %d cells: %q", w, h, got, ansi.Strip(l))
				}
			}
			shown := m.overviewShown(a, w, h)
			if len(pinned) > 0 && (len(shown) != h || !strings.HasPrefix(ansi.Strip(shown[h-1]), "╰")) {
				t.Fatalf("%d×%d: %d rows, the last %q", w, h, len(shown), ansi.Strip(shown[len(shown)-1]))
			}
			if h >= 14 && len(pinned) == 0 {
				t.Errorf("%d×%d: the runtime scrolls away", w, h)
			}
			if len(pinned) > 0 && w >= 60 && !strings.Contains(ansi.Strip(strings.Join(pinned, "\n")), "atlas ") {
				t.Errorf("%d×%d: the folder lost its name:\n%s", w, h, ansi.Strip(strings.Join(pinned, "\n")))
			}
		}
	}
}

// An answer's markdown is drawn, wrapped at any width without losing a letter.
func TestProse(t *testing.T) {
	m := boardModel(t, cardFixture(t), 120, 32)
	plain := func(w int, s string) string { return ansi.Strip(strings.Join(m.prose(s, w), "\n")) }
	for _, tt := range []struct {
		w       int
		s, want string
	}{
		{40, "# Done\n\n\n\nIt **works** with `go test`.", "Done\n\nIt works with go test."},
		{20, "- parse.go: a list may end in one comma", "• parse.go: a list\n  may end in one\n  comma"},
		{40, "1. one\n10) ten\n  - under", "1. one\n10) ten\n  • under"},
		{40, "```go\nx := 1 // **not bold**\n```\nafter", "x := 1 // **not bold**\nafter"},
		{60, "see [the docs](https://example.test/a), a[0](x y)", "see the docs, a[0](x y)"},
		{40, "| file | why |\n|---|:-:|\n| `a.go` | **new** |", "file · why\na.go · new"},
		{40, "2 ** 3 and a ` alone", "2 ** 3 and a ` alone"},
		{12, "a **bold run that wraps** on", "a bold run\nthat wraps\non"},
		{6, "日本語の文です", "日本語\nの文で\nす"},
	} {
		if got := plain(tt.w, tt.s); got != tt.want {
			t.Errorf("%q in %d: %q, want %q", tt.s, tt.w, got, tt.want)
		}
	}
}
