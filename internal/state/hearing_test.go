package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// heard is a fixture whose desk waits at its prompt and whose chief gave tasks,
// as the node shows them: look has the state take that in.
type heard struct {
	*fixture
	desk    node.Run
	agents  map[string]node.Run
	prompts []node.Prompt
	// took are the prompts each agent took, by title.
	took map[string][]node.Prompt
}

// hearingOf is a heard whose chief gave a task called each of titles, each
// agent of theirs working since t0.
func hearingOf(t *testing.T, titles ...string) *heard {
	t.Helper()
	f, desk := chiefFixture(t)
	h := &heard{fixture: f, desk: desk, agents: map[string]node.Run{}, took: map[string][]node.Prompt{}}
	for _, title := range titles {
		f.give(aTask(title), t0)
	}
	for _, r := range f.begins(t0, desk) {
		if r.RunID != deskRun {
			r.Activity, r.Because = model.ActivityRunning, ""
			h.agents[strings.TrimPrefix(r.Key, "task:")] = r
		}
	}
	h.look(t0)
	return h
}

// look has the state take in what h shows, at now, and see what news there is.
func (h *heard) look(now time.Time) {
	h.t.Helper()
	runs := make([]node.Run, 0, 1+len(h.agents))
	runs = append(runs, h.desk)
	for _, title := range sortedKeys(h.agents) {
		runs = append(runs, h.agents[title])
	}
	snap := withReplyHooks(snapshot(runs...))
	snap.Prompts = map[string][]node.Prompt{h.desk.Key: h.prompts}
	for title, prompts := range h.took {
		snap.Prompts[h.agents[title].Key] = prompts
	}
	h.Apply(snap, now)
	h.JudgeHosting(node.Hosting{Server: server1, Runs: runIDs(runs)}, now)
	h.WakeStep(now) // as the daemon does after each poll
}

// at has title's agent do a, for b, since now.
func (h *heard) at(title string, a model.Activity, b model.Because, now time.Time) {
	h.t.Helper()
	r := h.agents[title]
	r.Activity, r.Because, r.ChangedAt = a, b, now
	h.agents[title] = r
	h.look(now)
}

// deskAt has the desk do a, for b, since now.
func (h *heard) deskAt(a model.Activity, b model.Because, now time.Time) {
	h.t.Helper()
	h.desk.Activity, h.desk.Because, h.desk.ChangedAt = a, b, now
	h.look(now)
}

// typed has attn type the wake that is due at now, and returns its text; "" for
// none.
func (h *heard) typed(now time.Time) string {
	h.t.Helper()
	step := h.WakeStep(now)
	if step.Run == "" {
		return ""
	}
	b, ok := h.BeginWake(step.Run, now)
	if !ok {
		return ""
	}
	if op, err := h.ReplyTyped(b.Op.ID, nil, now); err != nil || op.State != model.OperationSent {
		h.t.Fatalf("typed a wake: %+v, %v", op, err)
	}
	return b.Text
}

// takes has the desk take text as its prompt at now, and go to work on it.
func (h *heard) takes(text string, now time.Time) {
	h.t.Helper()
	h.prompts = append(h.prompts, node.Prompt{Hash: model.PromptHash(text), At: now})
	h.deskAt(model.ActivityRunning, "", now)
}

// told has the desk told what is due at now, and end the turn it began a second
// after; it returns the line.
func (h *heard) told(now time.Time) string {
	h.t.Helper()
	line := h.typed(now)
	if line != "" {
		h.takes(line, now.Add(100*time.Millisecond))
		h.deskAt(model.ActivityNeedsYou, model.BecauseTurnDone, now.Add(time.Second))
	}
	return line
}

func (*heard) task(title string) string { return TaskID(title) }

// name is how a wake names title's task, whose agent has it.
func (*heard) name(title string) string {
	return fmt.Sprintf("%s %q (agent %s)", TaskID(title), title, AgentID("local", "task:"+title))
}

func (h *heard) unread() bool {
	h.t.Helper()
	d, err := h.Chief()
	if err != nil || d.Desk == nil {
		h.t.Fatalf("the desk: %+v, %v", d, err)
	}
	return d.Desk.Unread
}

const (
	soon   = NewsGathers
	needsN = model.ActivityNeedsYou
)

// Each thing that becomes of a task is told once, in attn's words; the agent's
// own state is told only while it is still so.
func TestNews(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(h *heard)
		want string
	}{
		{"its turn ended", func(h *heard) { h.at("fix", needsN, model.BecauseTurnDone, t0) }, "ended its turn"},
		{"an approval", func(h *heard) { h.at("fix", needsN, model.BecauseApproval, t0) }, "needs an approval, which is the person's to give"},
		{"a question", func(h *heard) { h.at("fix", needsN, model.BecauseQuestion, t0) }, "asks a question in its own session, which is the person's to answer there"},
		{"a dialog", func(h *heard) { h.at("fix", needsN, model.BecauseDialog, t0) }, "has a dialog open, which is the person's to answer"},
		{"an error", func(h *heard) { h.at("fix", needsN, model.BecauseError, t0) }, "stopped on an error"},
		{"its process ended", func(h *heard) {
			delete(h.agents, "fix")
			h.look(t0)
		}, "exited, and is neither done nor dropped"},
		{"you marked it done", func(h *heard) {
			h.at("fix", needsN, model.BecauseTurnDone, t0)
			h.act("task:fix", model.ActionDone, model.ActionRequest{}, t0)
		}, "is done: the person marked it so"},
		{"you dropped it", func(h *heard) {
			h.act("task:fix", model.ActionDrop, model.ActionRequest{Process: model.ProcessEnd}, t0)
		}, "was dropped by the person"},
		{"it works", func(*heard) {}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := hearingOf(t, "fix")
			tt.do(h)
			h.look(t0)
			want := ""
			if tt.want != "" {
				want = "attn: " + h.name("fix") + " " + tt.want
			}
			if got := h.told(t0.Add(soon - time.Second)); got != "" {
				t.Errorf("told before it had gathered: %q", got)
			}
			if got := h.told(t0.Add(soon)); got != want {
				t.Errorf("told %q\nwant %q", got, want)
			}
			if got := h.told(t0.Add(10 * time.Minute)); got != "" {
				t.Errorf("told again: %q", got)
			}
		})
	}
}

// A task held or called off, one that didn't start, and one whose Claude never
// lists itself are news, though they have no agent.
func TestNewsWithoutAnAgent(t *testing.T) {
	h := hearingOf(t, "fix")
	held := h.give(after(aTask("then"), h.task("fix")), t0)
	h.act("task:fix", model.ActionDrop, model.ActionRequest{Process: model.ProcessEnd}, t0)
	h.look(t0)
	want := "attn: " + h.name("fix") + " was dropped by the person; " +
		held + ` "then" won't start by itself: the task before it ended without being done`
	if got := h.told(t0.Add(soon)); got != want {
		t.Errorf("held: %q\nwant %q", got, want)
	}
	if err := h.CancelTask(held, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.WakeStep(t0.Add(2 * time.Minute))
	if got, want := h.told(t0.Add(3*time.Minute)), "attn: "+held+` "then" was called off by the person`; got != want {
		t.Errorf("called off: %q, want %q", got, want)
	}

	stuck := h.give(aTask("stuck"), t0.Add(4*time.Minute))
	due := h.TasksDue(t0.Add(4 * time.Minute))
	h.record(due[0], t0.Add(4*time.Minute))
	h.StartedOn(due[0].Run, server1, t0.Add(4*time.Minute))
	h.WakeStep(t0.Add(4*time.Minute + 30*time.Second))
	h.WakeStep(t0.Add(5 * time.Minute))
	if got := h.told(t0.Add(6 * time.Minute)); !strings.HasPrefix(got, "attn: "+stuck+` "stuck" hasn't opened`) {
		t.Errorf("never listed: %q", got)
	}
	h.TaskFailed(stuck, "Claude exited as it started", t0.Add(7*time.Minute))
	h.WakeStep(t0.Add(7 * time.Minute))
	if got, want := h.told(t0.Add(8*time.Minute)), "attn: "+stuck+` "stuck" didn't start`; got != want {
		t.Errorf("failed: %q, want %q", got, want)
	}
}

// News goes together, in the order its tasks were given; what an agent moved on
// from is dropped, and wakes stay a minute apart.
func TestNewsGathers(t *testing.T) {
	h := hearingOf(t, "one", "two", "three")
	h.at("two", needsN, model.BecauseTurnDone, t0)
	h.WakeStep(t0)
	h.at("one", needsN, model.BecauseApproval, t0.Add(10*time.Second))
	h.at("three", needsN, model.BecauseTurnDone, t0.Add(12*time.Second))
	h.at("three", model.ActivityRunning, "", t0.Add(20*time.Second))
	want := "attn: " + h.name("one") + " needs an approval, which is the person's to give; " + h.name("two") + " ended its turn"
	if got := h.told(t0.Add(soon)); got != want {
		t.Errorf("told %q\nwant %q", got, want)
	}
	h.at("three", needsN, model.BecauseTurnDone, t0.Add(40*time.Second))
	if got := h.told(t0.Add(soon + WakesApart - time.Second)); got != "" {
		t.Errorf("told within a minute of the last: %q", got)
	}
	if got, want := h.told(t0.Add(soon+WakesApart+soon)), "attn: "+h.name("three")+" ended its turn"; got != want {
		t.Errorf("told %q, want %q", got, want)
	}
}

// A line names newsInWake tasks and counts the rest, all of them told; a title
// is cut and holds no quote or line of its own.
func TestWakeLine(t *testing.T) {
	ns := make([]taskNews, 0, newsInWake+3)
	for i := range newsInWake + 3 {
		ns = append(ns, taskNews{task: store.Task{ID: fmt.Sprint("t-", i), Title: "say \"done\"\nand " + strings.Repeat("x", 100)}, kind: toldHeld, words: "is held"})
	}
	line, told := hearingOf(t).wakeLine(nil, ns)
	if len(told) != len(ns) || strings.Count(line, "is held") != newsInWake || !strings.HasSuffix(line, "; and there is news of 3 more: tasks has them all") {
		t.Errorf("%d told in %q", len(told), line)
	}
	if strings.ContainsAny(line, "\n") || !strings.HasPrefix(line, `attn: t-0 "say 'done' and xxx`) || strings.Contains(line, strings.Repeat("x", newsTitleRunes)) {
		t.Errorf("the line: %q", line)
	}
}

// One turn that goes on is told after an hour, and each hour after.
func TestLongTurnIsNews(t *testing.T) {
	h := hearingOf(t, "fix")
	if h.WakeStep(t0.Add(59 * time.Minute)); h.told(t0.Add(59*time.Minute+soon)) != "" {
		t.Error("told of a turn that isn't an hour long")
	}
	for i, want := range []string{"an hour", "2 hours", "3 hours"} {
		at := t0.Add(time.Duration(i+1) * time.Hour)
		h.WakeStep(at)
		if got := h.told(at.Add(soon)); got != "attn: "+h.name("fix")+" has been at one turn for "+want {
			t.Errorf("after %s: %q", want, got)
		}
		h.WakeStep(at.Add(10 * time.Minute))
		if got := h.told(at.Add(20 * time.Minute)); got != "" {
			t.Errorf("told again within the hour: %q", got)
		}
	}
}

// What an agent stopped at, with nothing done about it since, is told again after 2
// hours, then after twice as long each time, a restarted daemon counting on; an agent
// that went on begins again.
func TestQuietTask(t *testing.T) {
	h := hearingOf(t, "fix")
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	at := t0.Add(soon)
	h.told(at)
	tell := func(after time.Duration, want string) {
		t.Helper()
		if got := h.told(at.Add(after - time.Second)); got != "" {
			t.Errorf("told %q before %s", got, after)
		}
		h.look(at.Add(after))
		at = at.Add(after + soon)
		if got := h.told(at); got != "attn: "+h.name("fix")+" "+want {
			t.Errorf("after %s: %q, want %q", after, got, want)
		}
	}
	tell(2*time.Hour, "hasn't moved in 2 hours: it ended its turn")
	h.restart()
	tell(4*time.Hour, "hasn't moved in 6 hours: it ended its turn")
	tell(8*time.Hour, "hasn't moved in 14 hours: it ended its turn")

	h.at("fix", model.ActivityRunning, "", at.Add(time.Minute))
	at = at.Add(2 * time.Minute)
	h.at("fix", needsN, model.BecauseError, at)
	at = at.Add(soon)
	if got := h.told(at); !strings.HasSuffix(got, "stopped on an error") {
		t.Errorf("once it went on and stopped: %q", got)
	}
	tell(2*time.Hour, "hasn't moved in 2 hours: it stopped on an error")
}

// A wake that says a task is quiet, and whose turn fails, is told again as that, its
// count going on; not where you paused the agent meanwhile.
func TestQuietTaskWhoseTurnFails(t *testing.T) {
	for _, pause := range []bool{false, true} {
		h := hearingOf(t, "fix")
		h.at("fix", needsN, model.BecauseTurnDone, t0.Add(time.Second))
		at := t0.Add(time.Second + soon)
		h.told(at)
		for _, wait := range []time.Duration{2 * time.Hour, 4 * time.Hour} {
			h.look(at.Add(wait))
			at = at.Add(wait + soon)
			line := h.typed(at)
			if !strings.Contains(line, "hasn't moved in ") {
				t.Fatalf("after %s: %q", wait, line)
			}
			h.takes(line, at.Add(time.Second))
			because := model.BecauseTurnDone
			if wait == 4*time.Hour {
				because = model.BecauseError
			}
			h.deskAt(needsN, because, at.Add(2*time.Second))
		}
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(3*time.Second))
		if pause {
			h.act("task:fix", model.ActionPark, model.ActionRequest{}, at.Add(4*time.Second))
		}
		h.look(at.Add(2 * time.Minute))
		got := h.told(at.Add(4 * time.Minute))
		if pause {
			if got != "" {
				t.Errorf("told %q of one you paused", got)
			}
			continue
		}
		if !strings.HasSuffix(got, "hasn't moved in 6 hours: it ended its turn") {
			t.Errorf("told again %q", got)
		}
		if told := h.tasks[h.task("fix")].Told; told != "turn+2" {
			t.Errorf("kept as %q", told)
		}
	}
}

// A task that waits for you isn't quiet: an approval, one the chief has a card about,
// one it leaves alone, an agent you paused. It counts from when that is over.
func TestQuietTaskWaitsForYou(t *testing.T) {
	const paused = "paused"
	for _, tt := range []struct {
		name    string
		because model.Because
		do      func(h *heard, at time.Time)
		over    func(h *heard, at time.Time)
	}{
		{"an approval", model.BecauseApproval, nil, nil},
		{"left alone", model.BecauseTurnDone, func(h *heard, at time.Time) {
			if err := h.LeaveTask(h.task("fix"), true, at); err != nil {
				h.t.Fatal(err)
			}
		}, nil},
		{"a card of the chief's", model.BecauseTurnDone, func(h *heard, at time.Time) {
			h.say(model.TellPerson{Text: "Merge it?", Task: h.task("fix")}, at)
		}, func(h *heard, at time.Time) { h.WentToDesk(at) }},
		{"a card you answered", model.BecauseTurnDone, func(h *heard, at time.Time) {
			h.say(model.TellPerson{Text: "Merge it?", Task: h.task("fix"), Choices: []string{"Yes", "No"}}, at)
		}, func(h *heard, at time.Time) {
			if err := h.AnswerSay(h.ChiefSays()[0].ID, "Yes", at); err != nil {
				h.t.Fatal(err)
			}
			if got := h.told(at.Add(time.Second)); !strings.Contains(got, "the person answered") || strings.Contains(got, "hasn't moved") {
				h.t.Errorf("told %q", got)
			}
		}},
		{paused, model.BecauseTurnDone, func(h *heard, at time.Time) {
			h.act("task:fix", model.ActionPark, model.ActionRequest{}, at)
		}, func(h *heard, at time.Time) { h.act("task:fix", model.ActionResume, model.ActionRequest{}, at) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := hearingOf(t, "fix")
			h.at("fix", needsN, tt.because, t0)
			at := t0.Add(soon)
			h.told(at)
			if tt.do != nil {
				tt.do(h, at.Add(time.Minute))
			}
			at = at.Add(30 * time.Hour)
			h.look(at)
			if got := h.told(at.Add(soon)); got != "" {
				t.Errorf("told %q while it waits for the person", got)
			}
			if tt.over == nil {
				return
			}
			at = at.Add(time.Minute)
			tt.over(h, at)
			h.look(at.Add(time.Hour))
			if got := h.told(at.Add(time.Hour + soon)); got != "" {
				t.Errorf("told %q within the hour", got)
			}
			h.look(at.Add(quietAfter + time.Minute))
			if got := h.told(at.Add(quietAfter + time.Minute + soon)); !strings.Contains(got, "hasn't moved in ") {
				t.Errorf("once it was quiet again: %q", got)
			}
		})
	}
}

// Nothing is typed while the desk works, asks something, has a prompt on its way
// or is about to be reloaded or replaced; the news waits, and is told after.
func TestWakeWaitsForTheDesk(t *testing.T) {
	due := t0.Add(soon)
	for _, tt := range []struct {
		name, waits string
		busy, free  func(h *heard)
	}{
		{"it works", "", func(h *heard) { h.deskAt(model.ActivityRunning, "", t0) }, nil},
		{"it asks something", "", func(h *heard) { h.deskAt(needsN, model.BecauseQuestion, t0) }, nil},
		{"an approval", "", func(h *heard) { h.deskAt(needsN, model.BecauseApproval, t0) }, nil},
		{"attn can't tell", waitsUnknown, func(h *heard) { h.deskAt(model.ActivityUnknown, "", t0) }, nil},
		{"a command it left", waitsWork, func(h *heard) {
			h.desk.ShellLeft = true
			h.look(t0)
		}, func(h *heard) {
			h.desk.ShellLeft = false
			h.look(due)
		}},
		{"a reload", "attn to restart the desk first", func(h *heard) {
			h.desk.Attached = true
			h.look(t0)
			h.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0)
		}, func(h *heard) {
			h.ReloadDesk(nil, "v2", due)
		}},
		{"a new desk", "the new desk you asked for to begin", func(h *heard) {
			h.AskNewDesk("k", "", t0)
		}, func(h *heard) {
			h.NewDeskEnded("k", "it couldn't start", due)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := hearingOf(t, "fix")
			h.at("fix", needsN, model.BecauseTurnDone, t0)
			tt.busy(h)
			if got := h.typed(due); got != "" {
				t.Fatalf("typed %q", got)
			}
			if news := h.ChiefNews(due); news == nil || news.Tasks != 1 || news.Waits != tt.waits {
				t.Errorf("the news that waits: %+v, want for %q", news, tt.waits)
			}
			if tt.free == nil {
				h.deskAt(needsN, model.BecauseTurnDone, due.Add(time.Second))
			} else {
				tt.free(h)
			}
			if tt.name == "a reload" {
				return // it goes on, and the desk after it is told
			}
			if got := h.told(due.Add(2 * time.Second)); got == "" {
				t.Error("not told once the desk could be")
			}
			if news := h.ChiefNews(due.Add(time.Minute)); news != nil {
				t.Errorf("news once told: %+v", news)
			}
		})
	}
}

// With no desk running there is one to start, unless there is nothing to tell; one
// that doesn't start, or ends before it was told, is left alone for longer each
// time, until a desk takes a wake.
func TestWakeStartsTheDesk(t *testing.T) {
	h := hearingOf(t, "fix")
	// gone has the state see that no desk runs, at now.
	gone := func(now time.Time) {
		h.Apply(snapshot(h.agents["fix"]), now)
		h.JudgeHosting(node.Hosting{Server: server1, Runs: runIDs([]node.Run{h.agents["fix"]})}, now)
		h.WakeStep(now)
	}
	gone(t0)
	if step := h.WakeStep(t0.Add(time.Minute)); step.Start || step.Run != "" || h.StartsDesk(t0.Add(time.Minute)) {
		t.Fatalf("nothing to tell: %+v", step)
	}
	r := h.agents["fix"]
	r.Activity, r.Because = needsN, model.BecauseTurnDone
	h.agents["fix"] = r
	gone(t0.Add(time.Minute))
	at := t0.Add(2 * time.Minute)
	for _, wait := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		wait *= time.Minute
		if step := h.WakeStep(at); !step.Start || !h.StartsDesk(at) {
			t.Fatalf("at %v: %+v, want a start", at.Sub(t0), step)
		}
		if early := at.Add(wait - time.Second); h.StartsDesk(early) || !h.WakeStep(early).Next.Equal(at.Add(wait)) {
			t.Errorf("%v after a start: %+v", wait-time.Second, h.WakeStep(early))
		}
		if news := h.ChiefNews(at.Add(time.Second)); news == nil || !strings.HasPrefix(news.Waits, "the desk, which ended before it was told") {
			t.Errorf("the news that waits: %+v", news)
		}
		at = at.Add(wait)
	}
	h.DeskStarted("the desk, which attn couldn't start: no tmux", at)
	if news := h.ChiefNews(at); news == nil || news.Waits != "the desk, which attn couldn't start: no tmux" {
		t.Errorf("the news that waits: %+v", news)
	}
}

// However often attn started the desk in vain, one that runs, whoever started it, is
// told at once, and the count begins anew.
func TestWakeAfterStarts(t *testing.T) {
	h := hearingOf(t, "fix")
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	h.hears.starts, h.hears.startAgain = 6, t0.Add(time.Hour)
	if got := h.told(t0.Add(soon)); got == "" || h.hears.starts != 0 || !h.hears.startAgain.IsZero() {
		t.Errorf("told %q, then %d starts until %v", got, h.hears.starts, h.hears.startAgain)
	}
}

// What a wake told whose turn stopped on an error is told again, later each time,
// until a turn of the desk's ends as turns do; not where you prompted it since.
func TestWakeWhoseTurnFails(t *testing.T) {
	h := hearingOf(t, "fix", "two")
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	h.at("two", needsN, model.BecauseTurnDone, t0)
	at := t0.Add(soon)
	line := h.typed(at)
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		h.takes(line, at.Add(100*time.Millisecond))
		failed := at.Add(time.Second)
		h.deskAt(needsN, model.BecauseError, failed)
		if !h.unread() {
			t.Error("a turn that failed doesn't light")
		}
		if got := h.typed(failed.Add(wait - time.Second)); got != "" {
			t.Fatalf("%v after it failed: %q", wait-time.Second, got)
		}
		at = failed.Add(wait)
		if got := h.typed(at); got != line {
			t.Fatalf("%v after it failed: %q, want %q again", wait, got, line)
		}
	}
	h.takes(line, at.Add(100*time.Millisecond))
	h.at("two", model.ActivityRunning, "", at.Add(200*time.Millisecond))
	h.takes("what is it?", at.Add(300*time.Millisecond))
	h.deskAt(needsN, model.BecauseError, at.Add(time.Second))
	if got := h.typed(at.Add(24 * time.Hour)); strings.Contains(got, h.name("fix")) || h.hears.failed != 0 {
		t.Errorf("after a turn of yours failed: %q, %d in vain", got, h.hears.failed)
	}
}

// A desk that can't be typed into is looked at every few seconds, and after minutes
// of it twice a minute, or as soon as it took a prompt or you came or went.
func TestWakeWaits(t *testing.T) {
	h := hearingOf(t, "fix")
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	at := t0.Add(soon)
	for _, tt := range []struct{ on, again time.Duration }{
		{0, looksAgain}, {looksAgain, looksAgain}, {waitsLong - looksAgain, looksAgain}, {waitsLong, looksLess}, {time.Hour, looksLess},
	} {
		now := at.Add(tt.on)
		if step := h.WakeStep(now); step.Run != deskRun {
			t.Fatalf("%v on: %+v, want to look", tt.on, step)
		}
		if again := h.WakeWaits(WaitsSent, now); !again.Equal(now.Add(tt.again)) {
			t.Errorf("%v on: again after %v, want %v", tt.on, again.Sub(now), tt.again)
		}
		if step := h.WakeStep(now.Add(tt.again - time.Second)); step.Run != "" || !step.Next.Equal(now.Add(tt.again)) {
			t.Errorf("%v on, before that: %+v", tt.on, step)
		}
	}
	if news := h.ChiefNews(at.Add(time.Hour)); news == nil || news.Waits != WaitsSent || news.TypedSince == nil || !news.TypedSince.Equal(at) {
		t.Errorf("the news: %+v, want it to wait since %v", news, at)
	}
	now := at.Add(time.Hour + time.Second)
	h.desk.Attached = true
	h.look(now)
	if step := h.WakeStep(now); step.Run != deskRun {
		t.Errorf("as you came: %+v, want to look", step)
	}
	h.WakeWaits("you to leave the desk", now)
	if news := h.ChiefNews(now); news.TypedSince != nil {
		t.Errorf("waiting for something else: %+v", news)
	}
	h.takes("sent", now.Add(time.Second))
	h.deskAt(needsN, model.BecauseTurnDone, now.Add(2*time.Second))
	if step := h.WakeStep(now.Add(2 * time.Second)); step.Run != deskRun {
		t.Errorf("as it took a prompt: %+v, want to look", step)
	}
	h.WakeWaits(WaitsSent, now.Add(2*time.Second))
	h.WakeHeld(now.Add(3 * time.Second))
	if news := h.ChiefNews(now.Add(3 * time.Second)); news.Waits != "" || news.TypedSince != nil {
		t.Errorf("held: %+v", news)
	}
}

// A wake is told once the desk took it, by its hook, or took anything since it
// was typed; one it never took is typed again, later.
func TestWakeTaken(t *testing.T) {
	h := hearingOf(t, "fix")
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	line := h.typed(t0.Add(soon))
	h.Expire(t0.Add(soon + ReplyWait))
	if got := h.typed(t0.Add(soon + ReplyWait)); got != "" {
		t.Errorf("typed again at once: %q", got)
	}
	again := t0.Add(soon + ReplyWait + WakesApart)
	if got := h.typed(again); got != line {
		t.Fatalf("a wake the desk didn't take: %q, want %q again", got, line)
	}
	h.takes("half a sentence"+line, again.Add(time.Second)) // your words were at its prompt
	if got := h.typed(again.Add(time.Hour)); got != "" {
		t.Errorf("told again after it went in with your words: %q", got)
	}
	h.deskAt(needsN, model.BecauseTurnDone, again.Add(time.Minute))
	if !h.unread() {
		t.Error("the turn your own words began ended, and doesn't light")
	}
}

// A daemon started again as it told the desk neither repeats nor loses the wake,
// whether the desk had taken it, takes it now, or never does.
func TestWakeAcrossADaemonRestart(t *testing.T) {
	begin := func(t *testing.T) (*heard, string, time.Time) {
		h := hearingOf(t, "fix", "ended")
		h.at("fix", needsN, model.BecauseTurnDone, t0)
		h.at("ended", needsN, model.BecauseTurnDone, t0)
		h.act(h.desk.Key, model.ActionSeen, model.ActionRequest{}, t0)
		h.act("task:ended", model.ActionDone, model.ActionRequest{}, t0)
		at := t0.Add(soon)
		step := h.WakeStep(at)
		b, ok := h.BeginWake(step.Run, at)
		if !ok {
			t.Fatalf("no wake: %+v", step)
		}
		return h, b.Text, at
	}
	t.Run("taken as it stopped", func(t *testing.T) {
		h, line, at := begin(t)
		h.restartAt(at.Add(time.Second))
		h.takes(line, at.Add(100*time.Millisecond))
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(5*time.Second))
		if got := h.typed(at.Add(10 * time.Minute)); got != "" {
			t.Errorf("told again: %q", got)
		}
		if h.unread() {
			t.Error("the wake's turn lights")
		}
	})
	t.Run("never taken", func(t *testing.T) {
		h, line, at := begin(t)
		h.restartAt(at.Add(time.Second))
		h.look(at.Add(time.Second))
		h.Expire(at.Add(time.Minute))
		h.look(at.Add(time.Minute))
		if got := h.told(at.Add(3 * time.Minute)); got != line {
			t.Errorf("told %q, want %q", got, line)
		}
	})
	t.Run("told, then restarted", func(t *testing.T) {
		h, line, at := begin(t)
		h.takes(line, at.Add(100*time.Millisecond))
		h.restartAt(at.Add(time.Second))
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(2*time.Second))
		if got := h.typed(at.Add(10 * time.Minute)); got != "" || h.unread() {
			t.Errorf("told again: %q; lit: %v", got, h.unread())
		}
	})
	// undated has the node say no more since when the agents do what they do.
	undated := func(h *heard) {
		for title, r := range h.agents {
			r.ChangedAt = time.Time{}
			h.agents[title] = r
		}
	}
	t.Run("told, then found undated", func(t *testing.T) {
		h, line, at := begin(t)
		h.takes(line, at.Add(100*time.Millisecond))
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(time.Second))
		h.restartAt(at.Add(time.Minute))
		undated(h)
		h.prompts = nil
		h.look(at.Add(time.Minute))
		if step := h.WakeStep(at.Add(10 * time.Minute)); step != (WakeStep{}) {
			t.Errorf("told again: %+v", step)
		}
		r := h.agents["fix"]
		r.Activity, r.Because = model.ActivityRunning, ""
		h.agents["fix"] = r
		h.look(at.Add(11 * time.Minute))
		h.at("fix", needsN, model.BecauseTurnDone, at.Add(12*time.Minute))
		if step := h.WakeStep(at.Add(13 * time.Minute)); step.Run != deskRun || !step.Prompted.Equal(at.Add(100*time.Millisecond)) {
			t.Errorf("its next turn: %+v, want the desk's last prompt known", step)
		}
	})
	t.Run("went on, then found undated", func(t *testing.T) {
		h, line, at := begin(t)
		h.takes(line, at.Add(100*time.Millisecond))
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(time.Second))
		h.at("fix", model.ActivityRunning, "", at.Add(2*time.Second))
		h.at("fix", needsN, model.BecauseTurnDone, at.Add(3*time.Second))
		h.restartAt(at.Add(time.Minute))
		undated(h)
		h.look(at.Add(time.Minute))
		if got, want := h.told(at.Add(2*time.Minute)), "attn: "+h.name("fix")+" ended its turn"; got != want {
			t.Errorf("told %q, want %q", got, want)
		}
	})
	t.Run("not told yet", func(t *testing.T) {
		h := hearingOf(t, "fix")
		h.act("task:fix", model.ActionDrop, model.ActionRequest{Process: model.ProcessEnd}, t0)
		h.restart()
		h.look(t0.Add(time.Second))
		h.WakeStep(t0.Add(time.Second))
		if got := h.told(t0.Add(time.Minute)); !strings.HasSuffix(got, "was dropped by the person") {
			t.Errorf("told %q", got)
		}
	})
}

// The turn a wake began lights nothing as it ends; a question in it does, a reply
// that waited for you before it stays, and so does a turn you began in it.
func TestWakesTurnDoesntLight(t *testing.T) {
	at := t0.Add(soon)
	begin := func(t *testing.T, seen bool) *heard {
		h := hearingOf(t, "fix")
		h.deskAt(model.ActivityRunning, "", t0)
		h.deskAt(needsN, model.BecauseTurnDone, t0.Add(time.Second))
		if !h.unread() {
			t.Fatal("a turn you began doesn't light")
		}
		if seen {
			h.act(h.desk.Key, model.ActionSeen, model.ActionRequest{}, t0.Add(2*time.Second))
		}
		h.at("fix", needsN, model.BecauseTurnDone, t0)
		h.takes(h.typed(at), at.Add(100*time.Millisecond))
		return h
	}
	t.Run("it ends", func(t *testing.T) {
		h := begin(t, true)
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(time.Minute))
		if h.unread() {
			t.Error("the wake's turn lights")
		}
		h.takes("what now?", at.Add(2*time.Minute))
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(3*time.Minute))
		if !h.unread() {
			t.Error("your next turn doesn't light")
		}
	})
	t.Run("it asks", func(t *testing.T) {
		h := begin(t, true)
		h.deskAt(needsN, model.BecauseQuestion, at.Add(time.Minute))
		if !h.unread() {
			t.Error("a question doesn't light")
		}
	})
	t.Run("your reply waited", func(t *testing.T) {
		h := begin(t, false)
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(time.Minute))
		if !h.unread() {
			t.Error("the reply that waited for you doesn't light any more")
		}
	})
	t.Run("you prompt it meanwhile", func(t *testing.T) {
		h := begin(t, true)
		h.takes("and this", at.Add(30*time.Second))
		h.deskAt(needsN, model.BecauseTurnDone, at.Add(time.Minute))
		if !h.unread() {
			t.Error("a turn you spoke in doesn't light")
		}
	})
}

// What the chief ends isn't told to it, keeps its outcome, and is its own act on
// the board; brought back, it is told, with no outcome.
func TestEndTask(t *testing.T) {
	h := hearingOf(t, "fix", "move")
	fix, move := h.task("fix"), h.task("move")
	now := t0.Add(time.Minute)
	if err := h.EndTask(fix, model.EndTask{How: model.TaskDone, Outcome: ""}, "", "k-1", now); !errors.Is(err, ErrTaskBegun) || !strings.Contains(err.Error(), "it is working") {
		t.Errorf("done as it works: %v", err)
	}
	h.at("fix", needsN, model.BecauseApproval, now)
	if err := h.EndTask(fix, model.EndTask{How: model.TaskDone, Outcome: ""}, "", "k-1", now); !errors.Is(err, ErrTaskBegun) {
		t.Errorf("done as it asks: %v", err)
	}
	h.at("fix", needsN, model.BecauseTurnDone, now)
	r := h.agents["fix"]
	r.Attached = true
	h.agents["fix"] = r
	h.look(now)
	if err := h.EndTask(fix, model.EndTask{How: model.TaskDone, Outcome: ""}, "", "k-1", now); !errors.Is(err, ErrTaskBegun) || !strings.Contains(err.Error(), "terminal open") {
		t.Errorf("under your terminal: %v", err)
	}
	r.Attached = false
	h.agents["fix"] = r
	h.look(now)
	for range 2 {
		if err := h.EndTask(fix, model.EndTask{How: model.TaskDone, Outcome: "PR 7 is up"}, "", "k-1", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.EndTask(move, model.EndTask{How: model.TaskDropped, Outcome: "not needed"}, "", "k-2", now); err != nil {
		t.Fatalf("drop one that works: %v", err)
	}
	if got := h.taskNow(fix); got.Ended != model.TaskDone || got.Outcome != "PR 7 is up" || got.Agent.State != model.StateDone {
		t.Errorf("ended: %+v", got)
	}
	if got := h.taskNow(move); got.Ended != model.TaskDropped || got.Outcome != "not needed" {
		t.Errorf("dropped: %+v", got)
	}
	agent := AgentID("local", "task:fix")
	left, err := h.Archived("fix", nil)
	if err != nil || len(left.Agents) != 1 || left.Agents[0].Left.How != model.LeftChiefDone {
		t.Errorf("how it left the board: %+v, %v", left.Agents, err)
	}
	if events := h.rec.eventsOf(agent, store.EventIntent); len(events) != 1 || events[0].Source != store.SourceChief ||
		summary(events[0], model.HarnessClaude) != "active → done · by the chief of staff · attn ended its Claude" {
		t.Errorf("its events: %+v", events)
	}
	h.agents = map[string]node.Run{}
	h.look(now.Add(time.Second))
	h.WakeStep(now.Add(time.Second))
	if got := h.told(now.Add(5 * time.Minute)); got != "" {
		t.Errorf("told of what it did itself: %q", got)
	}
	if err := h.EndTask(fix, model.EndTask{How: model.TaskDone, Outcome: "PR 7 merged"}, "", "k-3", now.Add(5*time.Minute)); err != nil || h.taskNow(fix).Outcome != "PR 7 merged" {
		t.Errorf("another outcome: %q, %v", h.taskNow(fix).Outcome, err)
	}

	back := now.Add(10 * time.Minute)
	h.agents["fix"] = h.bringBack("fix", back, h.desk)
	if got := h.taskNow(fix); got.Phase != model.TaskStarted || got.Outcome != "" {
		t.Errorf("brought back: %+v", got)
	}
	h.WakeStep(back)
	if got := h.told(back.Add(soon)); !strings.HasSuffix(got, "is back on the board, and isn't done any more") {
		t.Errorf("told %q", got)
	}
	h.WakeStep(back.Add(time.Minute))
	if got := h.told(back.Add(10 * time.Minute)); got != "" {
		t.Errorf("told again: %q", got)
	}
}

// One that waits is called off, and one starting can't be ended.
func TestEndTaskWithoutAnAgent(t *testing.T) {
	h := hearingOf(t, "fix")
	queued := h.give(after(aTask("then"), h.task("fix")), t0)
	if err := h.EndTask(queued, model.EndTask{How: model.TaskDropped, Outcome: "no need"}, "", "k-1", t0); err != nil {
		t.Fatal(err)
	}
	if got := h.taskNow(queued); got.Ended != model.TaskCanceled || got.Outcome != "no need" {
		t.Errorf("called off: %+v", got)
	}
	h.WakeStep(t0)
	if got := h.told(t0.Add(time.Minute)); got != "" {
		t.Errorf("told of it: %q", got)
	}
	starting := h.give(aTask("new"), t0)
	if err := h.EndTask(starting, model.EndTask{How: model.TaskDropped, Outcome: ""}, "", "k-2", t0); !errors.Is(err, ErrTaskBegun) {
		t.Errorf("one starting: %v", err)
	}
	if err := h.EndTask("t-none", model.EndTask{How: model.TaskDone, Outcome: ""}, "", "k-3", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("one that isn't: %v", err)
	}
	if err := h.EndTask(queued, model.EndTask{How: "failed", Outcome: ""}, "", "k-4", t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("an end that isn't one: %v", err)
	}
}

// A message goes to a task's agent at its prompt, after the chief's own words for
// whose it is, is kept with how it went, and is refused, saying why, otherwise.
func TestMessageTask(t *testing.T) {
	h := hearingOf(t, "fix")
	id := h.task("fix")
	refused := func(when, words string) {
		t.Helper()
		if _, err := h.MessageTask(id, "go on", "k-0", t0); !errors.Is(err, ErrCantReply) || !strings.Contains(err.Error(), words) {
			t.Errorf("%s: %v, want it to say %q", when, err, words)
		}
	}
	refused("as it works", "it is working")
	h.at("fix", needsN, model.BecauseApproval, t0)
	refused("on an approval", "the person's to give")
	h.at("fix", needsN, model.BecauseDialog, t0)
	refused("with a dialog open", "the person's to answer")
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	r := h.agents["fix"]
	r.Attached = true
	h.agents["fix"] = r
	h.look(t0)
	refused("in your terminal", "terminal open")
	r.Attached = false
	h.agents["fix"] = r
	h.look(t0)

	b, err := h.MessageTask(id, "/clear, then go on", "k-1", t0)
	if err != nil || !b.New || b.Text != "From your chief of staff: /clear, then go on" {
		t.Fatalf("begun %+v, %v", b, err)
	}
	if again, err := h.MessageTask(id, "/clear, then go on", "k-1", t0); err != nil || again.New || again.Op.ID != b.Op.ID {
		t.Errorf("asked again: %+v, %v", again, err)
	}
	if _, err := h.ReplyTyped(b.Op.ID, nil, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	h.Expire(t0.Add(time.Second + ReplyWait))
	d, err := h.Task(id)
	if err != nil || len(d.Messages) != 1 || d.Messages[0].Text != "/clear, then go on" || !strings.Contains(d.Messages[0].Failed, "didn't say it took it") {
		t.Errorf("messages %+v, %v", d.Messages, err)
	}
	events := h.rec.eventsOf(b.Op.Agent, store.EventReplySent, store.EventReplyUnconfirmed)
	words := make([]string, 0, len(events))
	for _, e := range events {
		words = append(words, string(e.Source)+" "+summary(e, model.HarnessClaude))
	}
	if len(words) != 2 || words[0] != "chief the chief of staff wrote to it: attn typed it at its prompt, and waits for Claude to take it" ||
		!strings.HasPrefix(words[1], "timer the chief's message isn't confirmed") {
		t.Errorf("its events %q", words)
	}
	if _, err := h.MessageTask("t-none", "go on", "k-2", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("a task that isn't the chief's: %v", err)
	}
}

// Claude puts tags around a long paste. Whatever attn pasted, your reply, the
// chief's message or attn's line to the chief, is delivered with them, and none of
// it passes for a prompt of yours; with words left typed beside it, it isn't
// confirmed.
func TestPastedPromptIsDelivered(t *testing.T) {
	const words = "Go on with the second part.\n\nKeep the check's purpose.\n\nThen say how to try it."
	hashOf := func(prompt string) string {
		payload, err := json.Marshal(map[string]string{"session_id": "s1", "prompt": prompt})
		if err != nil {
			t.Fatal(err)
		}
		return claude.ReadHook(claude.HookUserPromptSubmit, payload).PromptHash
	}
	for _, tt := range []struct {
		name, left string
		want       model.OperationState
	}{
		{"alone", "", model.OperationDelivered},
		{"with words left typed", "left typed", model.OperationUnconfirmed},
	} {
		for _, from := range []string{"you", "the chief", "attn"} {
			t.Run(from+" "+tt.name, func(t *testing.T) {
				h := hearingOf(t, "fix")
				id, now := h.task("fix"), t0.Add(time.Minute)
				h.at("fix", needsN, model.BecauseTurnDone, now)
				now = now.Add(time.Minute)
				var b Begun
				var err error
				switch from {
				case "you":
					a := h.agent(h.agents["fix"].Key)
					b, err = h.BeginReply(a.ID, model.ReplyRequest{Text: words, Turn: a.Turn}, "k-1", now)
				case "the chief":
					b, err = h.MessageTask(id, words, "k-1", now)
				case "attn":
					b, _ = h.BeginWake(deskRun, now)
				}
				if err != nil || !b.New {
					t.Fatalf("began %+v, %v", b, err)
				}
				if _, err := h.ReplyTyped(b.Op.ID, nil, now); err != nil {
					t.Fatal(err)
				}
				hash := hashOf(tt.left + "\n\n<pasted_content id=\"4713\">\n" + b.Text + "\n</pasted_content id=\"4713\">\n")
				took := node.Prompt{Hash: hash, At: now.Add(time.Second)}
				if from == "attn" {
					h.prompts = append(h.prompts, took)
				} else {
					h.took["fix"] = append(h.took["fix"], took)
				}
				h.look(now.Add(2 * time.Second))
				if op, err := h.Operation(b.Op.ID); err != nil || op.State != tt.want {
					t.Errorf("%+v, %v; want it %s", op, err, tt.want)
				}
				if yours, want := h.youTyped(hash), from == "you" || tt.left != ""; yours != want {
					t.Errorf("taken for a prompt of yours: %v, want %v", yours, want)
				}
			})
		}
	}
}

// The chief writes to an agent of its ten times at most with no word of yours to the
// desk or that agent since, whatever attn and the chief typed meanwhile, and a
// daemon started again counts on.
func TestMessagesAlone(t *testing.T) {
	h := hearingOf(t, "fix", "two")
	id, now := h.task("fix"), t0
	next := func() time.Time { now = now.Add(2 * time.Minute); return now }
	// said has title's agent take text as its prompt, and work on it.
	said := func(title, hash string) {
		h.took[title] = append(h.took[title], node.Prompt{Hash: hash, At: now})
		h.at(title, model.ActivityRunning, "", now)
	}
	// message has the chief hear that the agent ended its turn, and answer it.
	message := func(text string) error {
		h.at("fix", needsN, model.BecauseTurnDone, next())
		h.told(next())
		b, err := h.MessageTask(id, text, text+now.String(), next())
		if err != nil {
			return err
		}
		if _, err := h.ReplyTyped(b.Op.ID, nil, now); err != nil {
			t.Fatal(err)
		}
		said("fix", model.PromptHash(b.Text))
		return nil
	}
	// ten has the chief send ten more, then be refused.
	ten := func(when string) {
		t.Helper()
		for i := range messagesAlone {
			if err := message(fmt.Sprint("go on ", i)); err != nil {
				t.Fatalf("%s, message %d: %v", when, i+1, err)
			}
		}
		if err := message("go on"); !errors.Is(err, ErrCantReply) || !strings.Contains(err.Error(), "10 times since the person last wrote") || !strings.Contains(err.Error(), "tell_person") {
			t.Fatalf("%s, one more: %v", when, err)
		}
	}
	ten("with nobody there")
	said("fix", model.PromptNotTyped)
	h.restartAt(next())
	if err := message("go on"); !errors.Is(err, ErrCantReply) {
		t.Fatalf("a daemon started again: %v", err)
	}
	said("two", model.PromptHash("yours, to another"))
	if err := message("go on"); !errors.Is(err, ErrCantReply) {
		t.Fatalf("a word of yours to another agent: %v", err)
	}
	next()
	h.takes("carry on", now)
	h.deskAt(needsN, model.BecauseTurnDone, next())
	h.restartAt(now)
	h.took, h.prompts = map[string][]node.Prompt{}, nil // the node forgot them
	ten("once you wrote to the desk")
	next()
	said("fix", model.PromptHash("try the other one"))
	ten("once you wrote to the agent")
}

// attn tells the chief nothing of a task it leaves alone, and what it is at once
// it no longer does.
func TestLeaveTask(t *testing.T) {
	h := hearingOf(t, "fix")
	id := h.task("fix")
	if err := h.LeaveTask(id, true, t0); err != nil {
		t.Fatal(err)
	}
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	h.restart()
	h.look(t0)
	h.WakeStep(t0)
	if got := h.told(t0.Add(time.Minute)); got != "" || !h.taskNow(id).Quiet {
		t.Errorf("told %q of one it leaves alone", got)
	}
	if err := h.LeaveTask(id, false, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.WakeStep(t0.Add(time.Minute))
	if got := h.told(t0.Add(2 * time.Minute)); !strings.HasSuffix(got, "ended its turn") {
		t.Errorf("told %q", got)
	}
}

// say has the chief say line at now.
func (h *heard) say(line model.TellPerson, now time.Time) model.ChiefSays {
	h.t.Helper()
	said, err := h.Say(line, now)
	if err != nil {
		h.t.Fatal(err)
	}
	return said
}

// says is the words of the lines the chief has for you.
func (h *heard) says() []string {
	lines := h.ChiefSays()
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Text
	}
	return out
}

// The chief's line of no task stays until you go to its desk, the newest alone, so
// many a day.
func TestSay(t *testing.T) {
	h := hearingOf(t)
	say := func(text string) { h.say(model.TellPerson{Text: text}, t0) }
	say("one")
	say("two")
	h.restart()
	h.look(t0)
	if got := h.ChiefSays(); len(got) != 1 || got[0].Text != "two" || !got[0].At.Equal(t0) {
		t.Errorf("says %+v", got)
	}
	h.desk.Attached = true
	h.look(t0.Add(time.Second))
	if got := h.says(); len(got) != 0 {
		t.Errorf("once you went to the desk: %q", got)
	}
	say("while you are there")
	h.desk.Attached = false
	h.look(t0.Add(2 * time.Second))
	if got := h.says(); len(got) != 0 {
		t.Errorf("once you left it: %q", got)
	}
	say("four")
	h.WentToDesk(t0.Add(time.Minute))
	if got := h.says(); len(got) != 0 {
		t.Errorf("once you asked for it: %q", got)
	}
	for range saysADay - 4 {
		say("more")
	}
	if _, err := h.Say(model.TellPerson{Text: "one too many"}, t0); !errors.Is(err, ErrSaysToday) {
		t.Errorf("past the day's: %v", err)
	}
	h.say(model.TellPerson{Text: "tomorrow"}, t0.Add(24*time.Hour))
}

// A line that offers answers stays as you go to the desk, one for each task beside one
// of none, until its task is settled: you answer what its agent asks, or write to it,
// the chief tells it, or it ends. An agent that goes on by itself settles nothing.
func TestLinesClose(t *testing.T) {
	ask := func(h *heard, title string, now time.Time) {
		line := model.TellPerson{Text: "which for " + title + "?", Choices: []string{"This", "That"}, Suggest: 2}
		if title != "" {
			line.Task = h.task(title)
		}
		h.say(line, now)
	}
	h := hearingOf(t, "fix", "move")
	ask(h, "fix", t0)
	ask(h, "", t0)
	ask(h, "move", t0)
	ask(h, "fix", t0.Add(time.Second))
	if got, want := h.says(), []string{"which for ?", "which for move?", "which for fix?"}; !slices.Equal(got, want) {
		t.Fatalf("says %q, want %q", got, want)
	}
	h.WentToDesk(t0.Add(2 * time.Second))
	h.restart()
	h.look(t0.Add(2 * time.Second))
	if got := h.says(); len(got) != 3 {
		t.Errorf("once you went to the desk: %q", got)
	}
	h.takes("the first one, please", t0.Add(3*time.Second))
	if got, want := h.says(), []string{"which for move?", "which for fix?"}; !slices.Equal(got, want) {
		t.Errorf("once you wrote there: %q, want %q", got, want)
	}
	for _, line := range []model.TellPerson{{Text: "x", Task: "t-none"}} {
		if _, err := h.Say(line, t0); !errors.Is(err, ErrNotFound) {
			t.Errorf("a line about no task of the chief's: %v", err)
		}
	}

	for name, tt := range map[string]struct {
		settle func(h *heard, now time.Time)
		closes bool
	}{
		"it goes on by itself": {func(h *heard, now time.Time) { h.at("fix", model.ActivityRunning, "", now) }, false},
		"you write to it": {func(h *heard, now time.Time) {
			h.took["fix"] = append(h.took["fix"], node.Prompt{Hash: model.PromptHash("that"), At: now})
			h.at("fix", model.ActivityRunning, "", now)
		}, true},
		"the chief tells it": {func(h *heard, now time.Time) {
			if _, err := h.MessageTask(h.task("fix"), "that", "k-1", now); err != nil {
				t.Fatal(err)
			}
		}, true},
		"it ends": {func(h *heard, now time.Time) {
			if err := h.EndTask(h.task("fix"), model.EndTask{How: model.TaskDone, Outcome: "x"}, "", "k-1", now); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		h := hearingOf(t, "fix")
		h.at("fix", needsN, model.BecauseTurnDone, t0)
		if h.told(t0.Add(soon)) == "" {
			t.Fatalf("%s: the desk wasn't told of its turn", name)
		}
		ask(h, "fix", t0.Add(time.Minute))
		tt.settle(h, t0.Add(2*time.Minute))
		if got := h.says(); (len(got) == 0) != tt.closes {
			t.Errorf("%s: it says %q", name, got)
		}
	}

	// An approval settles what was asked since the desk was told of it alone, and what
	// you write to the agent settles it before the desk was told of anything.
	yes := func(h *heard, now time.Time) { h.at("fix", model.ActivityRunning, "", now) }
	for name, tt := range map[string]struct {
		do     func(h *heard)
		closes bool
	}{
		"asked before the approval": {func(h *heard) {
			ask(h, "fix", t0)
			h.at("fix", needsN, model.BecauseApproval, t0.Add(time.Second))
			h.told(t0.Add(2 * soon))
			yes(h, t0.Add(3*soon))
		}, false},
		"asked of the approval": {func(h *heard) {
			h.at("fix", needsN, model.BecauseApproval, t0)
			h.told(t0.Add(soon))
			ask(h, "fix", t0.Add(2*soon))
			yes(h, t0.Add(3*soon))
		}, true},
		"written to before the desk was told": {func(h *heard) {
			ask(h, "fix", t0)
			h.at("fix", needsN, model.BecauseTurnDone, t0.Add(time.Second))
			h.took["fix"] = append(h.took["fix"], node.Prompt{Hash: model.PromptHash("that"), At: t0.Add(2 * time.Second)})
			yes(h, t0.Add(2*time.Second))
		}, true},
	} {
		h := hearingOf(t, "fix")
		tt.do(h)
		if got := h.says(); (len(got) == 0) != tt.closes {
			t.Errorf("%s: it says %q", name, got)
		}
	}
}

// What you answer is told to the desk at once, in your words, before any news, and
// once: again only where the turn it was told in failed. It counts as your word to the
// task.
func TestAnswerSay(t *testing.T) {
	h := hearingOf(t, "fix")
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	h.told(t0.Add(soon))
	now := t0.Add(soon + 5*time.Second)
	line := h.say(model.TellPerson{Text: `Is "this" the one?`, Task: h.task("fix"), Choices: []string{"This", "That"}}, now)
	for _, text := range []string{`"That" \ one`, `"That" \ one`} { // the same twice is one
		if err := h.AnswerSay(line.ID, text, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.AnswerSay(line.ID, "This", now); !errors.Is(err, ErrTaskBegun) {
		t.Errorf("another answer: %v", err)
	}
	if err := h.AnswerSay(99, "This", now); !errors.Is(err, ErrTaskBegun) {
		t.Errorf("a line that isn't: %v", err)
	}
	if got := h.tasks[h.task("fix")].YoursAt; !got.Equal(now) || len(h.says()) != 0 {
		t.Errorf("answered: yours at %v, it says %q", got, h.says())
	}
	h.restart()
	h.look(now)
	if n := h.ChiefNews(now); n == nil || n.Answers != 1 || n.Tasks != 0 {
		t.Errorf("the news: %+v", n)
	}
	want := `attn: the person answered "Is 'this' the one?" about ` + h.name("fix") + `: "'That' / one"`
	text := h.typed(now.Add(time.Second))
	if text != want {
		t.Fatalf("told %q, want %q", text, want)
	}
	h.takes(text, now.Add(2*time.Second))
	h.deskAt(needsN, model.BecauseError, now.Add(3*time.Second))
	if n := h.ChiefNews(now.Add(3 * time.Second)); n == nil || n.Answers != 1 {
		t.Errorf("once its turn failed: %+v", n)
	}
	h.deskAt(needsN, model.BecauseTurnDone, now.Add(4*time.Second))
	later := now.Add(2 * time.Hour)
	if text = h.told(later); text != want {
		t.Errorf("told again %q, want %q", text, want)
	}
	if n := h.ChiefNews(later.Add(time.Minute)); n != nil {
		t.Errorf("once told: %+v", n)
	}
}

// A wake has the answers that fit it, and the next one the rest.
func TestAnswersFitAWake(t *testing.T) {
	titles := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	h := hearingOf(t, titles[:5]...)
	long := strings.Repeat("x", 1900)
	for _, title := range titles[:5] {
		line := h.say(model.TellPerson{Text: "which?", Task: h.task(title)}, t0)
		if err := h.AnswerSay(line.ID, long, t0); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []int{3, 2, 0} {
		if got := strings.Count(h.told(t0.Add(time.Duration(i+1)*time.Hour)), "the person answered"); got != want {
			t.Errorf("wake %d has %d answers, want %d", i+1, got, want)
		}
	}
}

// An agent keeps its task's steps on its card, cleaned and scrubbed, and all of them
// each time.
func TestTaskSteps(t *testing.T) {
	h := hearingOf(t, "fix")
	id := h.task("fix")
	write := func(steps ...model.TaskStep) error {
		_, _, err := h.WriteOwnCard(id, model.OwnCardPatch{Steps: &steps}, t0.Add(time.Minute))
		return err
	}
	if err := write(model.TaskStep{Text: "find\nit with sk-secret", State: model.StepDone}, model.TaskStep{Text: "fix it", State: model.StepDoing}); err != nil {
		t.Fatal(err)
	}
	h.restart()
	h.look(t0)
	d, err := h.Task(id)
	if want := []model.TaskStep{{Text: "find it with [removed]", State: model.StepDone}, {Text: "fix it", State: model.StepDoing}}; err != nil || !slices.Equal(d.Task.Steps, want) ||
		!d.Task.WroteAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("its steps %+v at %v, %v; want %+v", d.Task.Steps, d.Task.WroteAt, err, want)
	}
	for name, steps := range map[string][]model.TaskStep{
		"eleven": make([]model.TaskStep, 11), "no words": {{State: model.StepTodo}}, "a long one": {{Text: strings.Repeat("x", 81), State: model.StepTodo}}, "no state": {{Text: "x"}},
	} {
		if err := write(steps...); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An agent writes four lines of its own card, as itself; yours stay, and are
// named. What it needs goes as it goes on.
func TestWriteOwnCard(t *testing.T) {
	h := hearingOf(t, "fix")
	id, agent := h.task("fix"), AgentID("local", "task:fix")
	card, err := h.Card(agent, nil)
	if err != nil {
		t.Fatal(err)
	}
	mine := "mine"
	if _, err := h.WriteCard(agent, model.AuthorYou, card.Version, model.CardPatch{NextStep: &mine}, t0); err != nil {
		t.Fatal(err)
	}
	stands, next, needs := "half way with sk-secret", "the rest", "which port?"
	c, yours, err := h.WriteOwnCard(id, model.OwnCardPatch{Stands: &stands, NextStep: &next, Needs: &needs, Decisions: &[]string{"keep it small"}}, t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(yours, []string{model.FieldNextStep}) || c.NextStep.Value != "mine" || c.Stands.Value != "half way with [removed]" ||
		c.Stands.By != model.AuthorAgent || c.Needs.Value != "which port?" || c.Decisions.By != model.AuthorAgent || c.Title.By != model.AuthorChief {
		t.Errorf("written %+v, yours %v", c, yours)
	}
	if e := h.rec.eventsOf(agent, store.EventCard); e[len(e)-1].Source != store.SourceAgent ||
		summary(e[len(e)-1], model.HarnessClaude) != "it wrote on its card: where it stands, needs from you, decisions · version 3" {
		t.Errorf("its event %+v", e[len(e)-1])
	}
	title := "another"
	for name, p := range map[string]model.CardPatch{"a title": {Title: &title}, "a goal": {Goal: &title}, "a done-when": {DoneWhen: &title}, "nothing": {}} {
		if _, _, err := h.WriteOwnCard(id, model.OwnCardPatch{CardPatch: p}, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := h.WriteOwnCard("t-none", model.OwnCardPatch{Stands: &stands}, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("a task that isn't: %v", err)
	}
	h.at("fix", needsN, model.BecauseTurnDone, t0.Add(time.Minute))
	if got := h.taskNow(id); got.Needs != "which port?" {
		t.Errorf("as it waits on you it needs %q", got.Needs)
	}
	h.at("fix", model.ActivityRunning, "", t0.Add(2*time.Minute))
	if got := h.taskNow(id); got.Needs != "" || got.Stands != "half way with [removed]" {
		t.Errorf("as it goes on it needs %q and stands %q", got.Needs, got.Stands)
	}
}

// What the desk does in a wake's turn goes with the request of the task the wake
// was first about.
func TestWokenBy(t *testing.T) {
	h := hearingOf(t, "fix")
	h.at("fix", needsN, model.BecauseTurnDone, t0)
	line := h.told(t0.Add(soon))
	r, ok := h.WokenBy(line)
	if !ok || r.Text != "do it all" {
		t.Fatalf("woken by %q: %+v, %v", line, r, ok)
	}
	n := aTask("next")
	n.From, n.Asked, n.Request = FromDesk{Ref: "session-desk#p2", Turn: t0.Add(time.Hour)}, r.Text, r.ID
	h.give(n, t0.Add(time.Minute))
	tasks, err := h.Tasks(t0.Add(time.Minute))
	if err != nil || len(tasks.Requests) != 1 || len(tasks.Requests[0].Tasks) != 2 {
		t.Errorf("requests %+v, %v", tasks.Requests, err)
	}
	said := h.say(model.TellPerson{Text: "Bump the protos too?"}, t0.Add(time.Hour))
	if err := h.AnswerSay(said.ID, "Yes, bump them", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.at("fix", needsN, model.BecauseTurnDone, t0.Add(time.Hour))
	line = h.told(t0.Add(time.Hour + time.Second))
	if r, ok := h.WokenBy(line); !ok || r.ID != "" || r.Text != "Yes, bump them (the chief asked: “Bump the protos too?”)" {
		t.Errorf("woken by %q: %+v, %v", line, r, ok)
	}
	for _, words := range []string{"attn: something you typed", "do it"} {
		if _, ok := h.WokenBy(words); ok {
			t.Errorf("%q is a wake", words)
		}
	}
}
