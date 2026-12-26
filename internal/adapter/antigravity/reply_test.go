package antigravity

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// atRest is agent 100 at its prompt on conversation A, a turn done, and its run as the
// last look has it.
func atRest(t *testing.T, w *world) (*proc, node.Run) {
	t.Helper()
	p := onTurn(w, at(w.now.Add(55*time.Second), 1, stepReply, statusDone))
	w.summary(convA, row{title: "Fix the tests"})
	runs := w.look().Runs
	if len(runs) != 1 || said(runs[0]) != saysDone {
		t.Fatalf("the last look has %+v", runs)
	}
	return p, runs[0]
}

// A reply may be typed at an agy whose turn is over, and nothing else: whatever it asks
// or could begin to ask since the last look, there or in a subagent, is seen, and so is
// what can't be read.
func TestAtPrompt(t *testing.T) {
	turn := func(w *world) []written {
		return []written{at(w.now.Add(-11*time.Second), 0, stepPrompt, statusDone), at(w.now.Add(-5*time.Second), 1, stepReply, statusDone)}
	}
	child := func(w *world, last written) {
		w.steps(convB, at(w.now, 0, stepPrompt, statusDone), last)
		w.summary(convB, row{parent: convA, status: summaryRunning, busy: true})
	}
	for _, tt := range []struct {
		name string
		does func(w *world, p *proc, r *node.Run)
		want string // of the error, "" for none
	}{
		{"nothing since", nil, ""},
		{"a subagent that is done", func(w *world, _ *proc, _ *node.Run) {
			w.steps(convB, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
			w.summary(convB, row{parent: convA})
		}, ""},
		{"it asks for your approval", func(w *world, _ *proc, _ *node.Run) {
			w.steps(convA, append(turn(w), at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepTool, statusWaiting).calls("run_command"))...)
		}, "don't show it at its prompt"},
		{"it asks, marked by another agy", func(w *world, _ *proc, _ *node.Run) {
			w.steps(convA, append(turn(w), at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepTool, statusCanceled, 1, 2, 9).calls("run_command"))...)
		}, "don't show it at its prompt"},
		{"it asks, and doesn't say since when", func(w *world, _ *proc, _ *node.Run) {
			w.steps(convA, append(turn(w), at(time.Time{}, 3, stepTool, statusWaiting).calls("run_command"))...)
		}, "don't show it at its prompt"},
		{"it works", func(w *world, _ *proc, _ *node.Run) {
			w.steps(convA, append(turn(w), at(w.now, 2, stepPrompt, statusDone))...)
			w.summary(convA, row{status: summaryRunning, busy: true})
		}, "don't show it at its prompt"},
		{"a command of its still runs", func(w *world, _ *proc, _ *node.Run) { w.summary(convA, row{busy: true}) }, "still runs"},
		{"a subagent asks", func(w *world, _ *proc, _ *node.Run) {
			child(w, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
		}, "isn't done"},
		{"a subagent works", func(w *world, _ *proc, _ *node.Run) {
			child(w, at(w.now, 1, stepTool, statusRunning).calls("run_command"))
		}, "isn't done"},
		{"it went to another conversation", func(_ *world, p *proc, _ *node.Run) { p.closes(convA); p.holds(convB) }, "another conversation"},
		{"it holds no conversation", func(_ *world, p *proc, _ *node.Run) { p.closes(convA) }, "another conversation"},
		{"it ended", func(w *world, p *proc, _ *node.Run) { w.end(p.PID) }, "files it holds open"},
		{"its files can't be listed", func(_ *world, p *proc, _ *node.Run) { p.openErr = errors.New("no") }, "files it holds open"},
		{"its list of conversations is gone", func(w *world, _ *proc, _ *node.Run) { w.dropDB(summaries) }, "list of conversations"},
		{"its steps are gone", func(w *world, _ *proc, _ *node.Run) { w.dropDB(convA) }, "don't show it at its prompt"},
		{"it has no conversation yet", func(_ *world, _ *proc, r *node.Run) { r.Conversation.SessionID = "" }, "no conversation yet"},
		{"the last look wasn't sure", func(_ *world, _ *proc, r *node.Run) { r.Unsure = true }, "last look"},
		{"the last look saw it work", func(_ *world, _ *proc, r *node.Run) { r.Activity = model.ActivityRunning }, "last look"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p, r := atRest(t, w)
				w.transcript(convA, "0123456789\n")
				w.pass(time.Second)
				if tt.does != nil {
					tt.does(w, p, &r)
				}
				got, err := w.a.AtPrompt(t.Context(), r)
				if tt.want == "" {
					if want := (harness.Spot{Step: 1, Size: 11}); err != nil || got != want {
						t.Errorf("AtPrompt = %+v, %v; want %+v", got, err, want)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("AtPrompt = %+v, %v; want an error with %q", got, err, tt.want)
				}
			})
		})
	}
}

// What agy recorded as your prompts since a reply was typed, by hash: not what came
// before it, nor what isn't yours.
func TestPromptsSince(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		_, r := atRest(t, w)
		since := func(from harness.Spot) string {
			t.Helper()
			got, err := w.a.PromptsSince(t.Context(), r, from)
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprint(got)
		}
		if got := since(harness.Spot{Step: -1}); got != "[]" {
			t.Errorf("with no transcript: %s", got)
		}
		w.transcript(convA, stepLine(0, linePrompt, "DONE", typedBegins+"earlier"+typedEnds)+stepLine(1, lineReply, "DONE", "so"))
		from, err := w.a.AtPrompt(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		if got := since(from); got != "[]" {
			t.Errorf("before it: %s", got)
		}
		w.transcript(convA, stepLine(2, linePrompt, "DONE", typedBegins+"\ngo on\n\nand push\n"+typedEnds+"\nmore of agy's own")+stepLine(3, lineReply, "DONE", "done"))
		if got, want := since(from), fmt.Sprint([]string{model.PromptHash("go on\n\nand push")}); got != want {
			t.Errorf("after it: %s, want %s", got, want)
		}
	})
}
