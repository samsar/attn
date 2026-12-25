package state

import (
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

const (
	// restartRun is the hosted run a restart ends, on an older Claude;
	// restartedRun is the process it starts in its place, in the same run.
	restartRun   = "pid:42:1"
	restartedRun = "pid:43:2"
	restartRunID = "r-0123456789ab"
	older        = "2.1.300"
	installed    = "2.1.301"
)

// restartHealth returns the node's health with attn's hooks installed and the
// installed Claude's version known.
func restartHealth() node.Health {
	h := withClaude(healthy, func(c *node.HarnessHealth) { c.Version, c.Hooks.Installed = installed, true })
	return h
}

// behind returns the hosted run on an older Claude, with activity a and reason
// b.
func behind(a model.Activity, b model.Because) node.Run {
	r := hosted(run(restartRun, a, b), restartRunID)
	r.Version = older
	return r
}

// restarted returns the process a restart started in the run, on the installed
// Claude, carrying the conversation on.
func restarted() node.Run {
	r := withSession(hosted(run(restartedRun, model.ActivityNeedsYou, model.BecauseTurnDone), restartRunID), "session-"+restartRun)
	r.Version = installed
	return r
}

// restartSnap returns runs as a node with attn's hooks sees them, with the
// given submitted prompts.
func restartSnap(prompts []node.Prompt, runs ...node.Run) node.Snapshot {
	s := snapshot(runs...)
	s.Health = restartHealth()
	if len(prompts) > 0 {
		s.Prompts = map[string][]node.Prompt{restartRun: prompts}
	}
	return s
}

// restartFixture follows the hosted run at its prompt, its turn done, on an
// older Claude, as of t0, with its record kept as attn new keeps it.
func restartFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	if err := f.BeginHosted(node.RunSpec{ID: restartRunID, Harness: "claude", Dir: "/Users/test/projects/" + restartRun, Args: []string{"--model", "opus", "fix it"}}, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	return f
}

// beginRestart restarts the hosted agent, saving first or not, under a fresh
// key, failing the test if refused.
func (f *fixture) beginRestart(save bool, now time.Time) model.Operation {
	f.t.Helper()
	op, taken, err := f.BeginRestart(AgentID("local", restartRun), model.RestartRequest{NoSave: !save}, nextKey(), now)
	if err != nil || !taken {
		f.t.Fatalf("BeginRestart = %+v, %v, %v", op, taken, err)
	}
	return op
}

// step returns the one due restart step, failing the test otherwise.
func (f *fixture) step() RestartStep {
	f.t.Helper()
	steps := f.RestartSteps()
	if len(steps) != 1 {
		f.t.Fatalf("%d steps due, want one: %+v", len(steps), steps)
	}
	return steps[0]
}

// noStep fails the test if a restart step is due.
func (f *fixture) noStep(why string) {
	f.t.Helper()
	if steps := f.RestartSteps(); len(steps) != 0 {
		f.t.Fatalf("%s: steps due %+v, want none", why, steps)
	}
}

// restartEventsOf returns the hosted agent's restart events, its save prompt's
// and its runs' ends, as the Events tab words them, oldest first.
func (f *fixture) restartEventsOf() []string {
	events := f.rec.eventsOf(AgentID("local", restartRun), store.EventRestartAsked, store.EventRestarted, store.EventRestartFailed,
		store.EventRestartSkipped, store.EventReplySent, store.EventReplyDelivered, store.EventReplyUnconfirmed, store.EventReplyFailed,
		store.EventRunEnded)
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, summary(e, model.HarnessClaude))
	}
	return out
}

// A restart that saves first types the save prompt at the safe point, waits for
// that turn, then ends Claude and resumes in the same run; the old exit isn't
// counted as yours.
func TestRestartSavesFirst(t *testing.T) {
	f := restartFixture(t)
	id := AgentID("local", restartRun)
	op := f.beginRestart(true, t0.Add(time.Second))
	if op.Kind != model.OperationRestart || op.State != model.OperationSaving || !op.Save || op.Version != installed || op.Run != restartRunID {
		t.Fatalf("taken at its safe point: %+v; want it saving first, onto the Claude installed", op)
	}
	save := f.step()
	if save.Save == nil || save.Start != nil || save.Save.Text != claudesPrompt || save.Save.Op.Run != restartRunID || save.Save.Op.State != model.OperationTyping {
		t.Fatalf("the step: %+v; want the save prompt to type", save)
	}
	f.noStep("handed already")
	if a := f.agent(restartRun); a.Restart == nil || a.Restart.State != model.OperationSaving || a.Restart.Waits != claudes(waitsSave) ||
		a.Detail != "needs_you · saving before a restart" {
		t.Errorf("its view as it types: restart %+v, detail %q", a.Restart, a.Detail)
	}

	// Typed; Claude takes it, works the save, then is back at its prompt.
	f.SaveTyped(op.ID, nil, t0.Add(2*time.Second))
	f.noStep("Claude hasn't taken it")
	took := node.Prompt{Hash: model.PromptHash(claudesPrompt), At: t0.Add(2500 * time.Millisecond)}
	f.Apply(restartSnap([]node.Prompt{took}, behind(model.ActivityRunning, "")), t0.Add(3*time.Second))
	f.noStep("it saves")
	if a := f.agent(restartRun); a.Restart == nil || a.Restart.Waits != waitsSaved {
		t.Errorf("as it saves: %+v", a.Restart)
	}
	f.Apply(restartSnap([]node.Prompt{took}, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	start := f.step()
	if start.Start == nil || start.Start.Session != "session-"+restartRun || start.Start.Dir != "/Users/test/projects/"+restartRun ||
		!slices.Equal(start.Start.Args, []string{"--model", "opus", "fix it"}) {
		t.Fatalf("the step once saved: %+v; want its start, as its run was started", start)
	}
	res, replace, ok := f.BeginStart(op.ID, t0.Add(61*time.Second))
	if !ok || replace != restartRun || res.Op.State != model.OperationStarting {
		t.Fatalf("BeginStart = %+v, %q, %v; want it starting, ending the old process", res, replace, ok)
	}
	if a := f.agent(restartRun); a.Detail != "needs_you · restarting on "+installed || a.Restart.State != model.OperationStarting {
		t.Errorf("as attn ends it: detail %q, restart %+v", a.Detail, a.Restart)
	}

	// The old process ends, its hooks saying its terminal closed, as a hangup's
	// SessionEnd does: nothing of yours, and it stays on the board.
	gone := restartSnap(nil)
	gone.Exits = map[string]model.Exit{restartRun: model.ExitClosed}
	f.Apply(gone, t0.Add(62*time.Second))
	a := f.agent(restartRun)
	if a.State != model.StateNeedsYou || a.Intent != model.IntentActive || a.Detail != "restarting it on Claude "+installed {
		t.Errorf("between its processes: %s (%s), %q; want it on the board, needing you, restarting", a.State, a.Intent, a.Detail)
	}
	if !slices.Contains(f.column(model.ColumnNeedsYou), id) {
		t.Errorf("between its processes, off the board: %v", f.column(model.ColumnNeedsYou))
	}

	// The new process, on the installed Claude, in the same run.
	f.Apply(restartSnap(nil, restarted()), t0.Add(64*time.Second))
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarted || got.Version != installed {
		t.Errorf("once Claude listed it: %+v, %v", got, err)
	}
	a = f.agent(restartRun)
	if a.ID != id || a.Restart != nil || a.Version != installed || a.Detail != "restarted on Claude "+installed {
		t.Errorf("back: %s, restart %+v, version %q, detail %q", a.ID, a.Restart, a.Version, a.Detail)
	}
	want := []string{
		"you asked attn to restart it on Claude 2.1.301 once it can, saving first",
		"attn asked it to save what it would keep before the restart, and waits for Claude to take that",
		"Claude took the save prompt",
		"its process ended: attn ended it to restart it",
		"attn restarted it on Claude 2.1.301: its conversation resumed in the same run",
	}
	if got := f.restartEventsOf(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("events\n %q\nwant\n %q", got, want)
	}
	if strings.Contains(f.logs.String(), "save to your memory") {
		t.Errorf("the log holds the save prompt: %s", f.logs.String())
	}
}

// Claude taking the save prompt isn't the save's end: the restart waits for
// that turn to end. The old Claude's exit hooks, /exit included, aren't counted
// as yours.
func TestRestartWaitsForTheSaveTurn(t *testing.T) {
	f := restartFixture(t)
	op := f.beginRestart(true, t0.Add(time.Second))
	f.step()
	f.SaveTyped(op.ID, nil, t0.Add(2*time.Second))
	took := node.Prompt{Hash: model.PromptHash(claudesPrompt), At: t0.Add(2500 * time.Millisecond)}
	f.Apply(restartSnap([]node.Prompt{took}, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(3*time.Second))
	if got, _ := f.Operation(saveID(op.ID)); got.State != model.OperationDelivered {
		t.Fatalf("the save prompt: %+v", got)
	}
	f.noStep("taken, its turn not seen")
	f.Apply(restartSnap([]node.Prompt{took}, withHint(behind(model.ActivityNeedsYou, model.BecauseError), t0.Add(time.Minute))), t0.Add(time.Minute))
	f.step()
	if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Minute)); !ok {
		t.Fatal("BeginStart refused")
	}
	gone := restartSnap(nil)
	gone.Exits = map[string]model.Exit{restartRun: model.ExitOnPurpose}
	f.Apply(gone, t0.Add(61*time.Second))
	if a := f.agent(restartRun); a.Intent != model.IntentActive || a.State != model.StateNeedsYou {
		t.Errorf("its old Claude ended on purpose, as attn restarts it: %s, %s; want it active, on the board", a.Intent, a.State)
	}
}

// Without saving, a restart at its agent's safe point has its start due at
// once.
func TestRestartWithoutSaving(t *testing.T) {
	f := restartFixture(t)
	op := f.beginRestart(false, t0.Add(time.Second))
	if op.State != model.OperationWaiting || op.Save {
		t.Fatalf("taken: %+v", op)
	}
	if step := f.step(); step.Start == nil || step.Save != nil {
		t.Fatalf("the step: %+v; want its start", step)
	}
	if _, _, ok := f.BeginStart(op.ID, t0.Add(2*time.Second)); !ok {
		t.Fatal("BeginStart refused at the safe point")
	}
	if got := f.StartTaken(op.ID, nil, t0.Add(3*time.Second)); got.State != model.OperationStarting {
		t.Errorf("started, the new process not seen yet: %+v; want it starting still", got)
	}
	f.Apply(restartSnap(nil, restarted()), t0.Add(4*time.Second))
	if got, _ := f.Operation(op.ID); got.State != model.OperationStarted {
		t.Errorf("once seen: %+v", got)
	}
	if sent := f.rec.eventsOf(AgentID("local", restartRun), store.EventReplySent); len(sent) != 0 {
		t.Errorf("typed %d save prompts, want none", len(sent))
	}
}

// A restart waits for its agent's safe point, saying what it waits for, and to
// type the save prompt also for no terminal showing it and hooks to confirm.
// Once there, its step is due.
func TestRestartWaitsForItsSafePoint(t *testing.T) {
	jobs := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	jobs.Work = model.WorkCounts{Jobs: 1}
	for _, tt := range []struct {
		name  string
		run   node.Run
		save  bool
		hooks bool
		waits string
	}{
		{"its turn", behind(model.ActivityRunning, ""), true, true, waitsTurn},
		{"background work", withBackground(behind(model.ActivityRunning, "")), false, true, waitsWork},
		{"a shell it left", withShellLeft(behind(model.ActivityNeedsYou, model.BecauseTurnDone)), true, true, waitsWork},
		{"an approval", behind(model.ActivityNeedsYou, model.BecauseApproval), false, true, waitsYou},
		{"a question", behind(model.ActivityNeedsYou, model.BecauseQuestion), true, true, waitsYou},
		{"a dialog", behind(model.ActivityNeedsYou, model.BecauseDialog), true, true, waitsYou},
		{"unknown", behind(model.ActivityUnknown, ""), true, true, waitsUnknown},
		{"a terminal shows it, saving", withAttached(behind(model.ActivityNeedsYou, model.BecauseTurnDone)), true, true, waitsTerminal},
		{"a terminal shows it, not saving", withAttached(behind(model.ActivityNeedsYou, model.BecauseTurnDone)), false, true, ""},
		{"the jobs it started", jobs, true, true, ""},
		{"its turn in an error", behind(model.ActivityNeedsYou, model.BecauseError), true, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := restartFixture(t)
			f.Apply(restartSnap(nil, tt.run), t0.Add(time.Second))
			op := f.beginRestart(tt.save, t0.Add(2*time.Second))
			if tt.waits == "" {
				if f.step().Op.ID != op.ID {
					t.Error("the step is another restart's")
				}
				return
			}
			f.noStep("waiting")
			if a := f.agent(restartRun); a.Restart == nil || a.Restart.Waits != tt.waits || !strings.HasSuffix(a.Detail, " · will restart on "+installed) {
				t.Errorf("its view: restart %+v, detail %q; want it waiting for %q", a.Restart, a.Detail, tt.waits)
			}
			f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
			if f.step().Op.ID != op.ID {
				t.Error("the step is another restart's")
			}
		})
	}

	// attn's hooks removed after a restart saving first was asked for.
	unhooked := restartFixture(t)
	unhooked.Apply(restartSnap(nil, behind(model.ActivityRunning, "")), t0.Add(time.Second))
	unhooked.beginRestart(true, t0.Add(2*time.Second))
	snap := restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))
	snap.Health = withClaude(snap.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = false })
	unhooked.Apply(snap, t0.Add(time.Minute))
	unhooked.noStep("no hooks to confirm the save")
	if a := unhooked.agent(restartRun); a.Restart.Waits != claudes(waitsHooks) {
		t.Errorf("its hooks gone: %+v", a.Restart)
	}

	// A reply of yours on its way.
	f := restartFixture(t)
	a := f.agent(restartRun)
	if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "go on", Turn: a.Turn}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.beginRestart(true, t0.Add(2*time.Second))
	f.noStep("a reply on its way")
	if a := f.agent(restartRun); a.Restart.Waits != claudes(waitsReply) {
		t.Errorf("with a reply on its way: %+v", a.Restart)
	}
}

func withBackground(r node.Run) node.Run { r.Background = true; return r }
func withShellLeft(r node.Run) node.Run  { r.ShellLeft = true; return r }
func withAttached(r node.Run) node.Run   { r.Attached, r.AttachedIn = true, model.PlaceSplit; return r }

// A restart is refused, recording nothing, for each case cantRestart names; a
// retry under its key returns its operation, and the key reused for another
// request is refused.
func TestRestartRefused(t *testing.T) {
	yours := run("pid:50:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	yours.Version, yours.Terminal = older, model.TerminalITerm2
	current := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	current.Version = installed
	newer := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	newer.Version = "2.1.302"
	untold := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	untold.Version = ""
	for _, tt := range []struct {
		name    string
		key     string
		run     node.Run
		health  func(*node.HarnessHealth)
		save    bool
		refused string
	}{
		{"yours", "pid:50:1", yours, nil, true, "attn restarts only the agents it started (attn new): “title pid:50:1” runs in iTerm2"},
		{"on the one installed", restartRun, current, nil, true, "it runs Claude 2.1.301, the one installed"},
		{"newer", restartRun, newer, nil, true, "it runs Claude 2.1.302, newer than the 2.1.301 installed"},
		{"its version untold", restartRun, untold, nil, true, "attn can't tell which Claude it runs: Claude's session registry doesn't say"},
		{"the one installed untold", restartRun, current, func(h *node.HarnessHealth) { h.Version = "" }, true, whyNoInstalled(model.HarnessWordsOf(model.HarnessClaude))},
		{"no hooks, saving", restartRun, behind(model.ActivityNeedsYou, model.BecauseTurnDone), func(h *node.HarnessHealth) { h.Hooks.Installed = false },
			true, "attn's hooks aren't installed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			snap := restartSnap(nil, tt.run)
			if tt.health != nil {
				snap.Health = withClaude(snap.Health, tt.health)
			}
			f.Apply(snap, t0)
			_, _, err := f.BeginRestart(AgentID("local", tt.key), model.RestartRequest{NoSave: !tt.save}, nextKey(), t0.Add(time.Second))
			if !errors.Is(err, ErrCantRestart) || !strings.HasPrefix(err.Error(), tt.refused) {
				t.Errorf("BeginRestart = %v, want %q", err, tt.refused)
			}
			if events := f.rec.eventsOf(AgentID("local", tt.key), store.EventRestartAsked); len(events) != 0 {
				t.Errorf("refused, it recorded %d", len(events))
			}
		})
	}

	// Without hooks, a restart without saving is taken; a second while one is
	// open isn't, nor is one for no such agent.
	f := newFixture(t)
	snap := restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))
	snap.Health = withClaude(snap.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = false })
	f.Apply(snap, t0)
	if op := f.beginRestart(false, t0.Add(time.Second)); op.Save {
		t.Errorf("without saving: %+v", op)
	}
	id := AgentID("local", restartRun)
	if _, _, err := f.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantRestart) ||
		err.Error() != "attn is restarting it already" {
		t.Errorf("a second restart: %v", err)
	}
	if _, _, err := f.BeginRestart("a-ffffffffffff", model.RestartRequest{}, nextKey(), t0.Add(3*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such agent: %v", err)
	}

	// A retry returns its operation, taken once; the key reused for another
	// request is refused.
	g := restartFixture(t)
	key := nextKey()
	first, _, err := g.BeginRestart(id, model.RestartRequest{}, key, t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if again, taken, err := g.BeginRestart(id, model.RestartRequest{}, key, t0.Add(2*time.Second)); err != nil || taken || again.ID != first.ID {
		t.Errorf("a retry: %+v, taken %v, %v; want the same operation", again, taken, err)
	}
	if _, _, err := g.BeginRestart(id, model.RestartRequest{NoSave: true}, key, t0.Add(3*time.Second)); !errors.Is(err, ErrKeyReused) {
		t.Errorf("the key for another request: %v", err)
	}

	// Its process ended; archived.
	ended := restartFixture(t)
	ended.Apply(restartSnap(nil), t0.Add(time.Second))
	if _, _, err := ended.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantRestart) {
		t.Errorf("its process ended: %v", err)
	}
	done := restartFixture(t)
	done.act(restartRun, model.ActionDone, model.ActionRequest{Process: model.ProcessKeep}, t0.Add(time.Second))
	if _, _, err := done.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantRestart) ||
		!strings.HasPrefix(err.Error(), "you archived it") {
		t.Errorf("archived: %v", err)
	}
}

// You can call a restart off while it waits or saves, leaving its Claude as it
// is, but not once attn is ending its Claude, nor one that isn't open.
func TestCancelRestart(t *testing.T) {
	f := restartFixture(t)
	f.Apply(restartSnap(nil, behind(model.ActivityRunning, "")), t0.Add(time.Second))
	id := AgentID("local", restartRun)
	op := f.beginRestart(true, t0.Add(2*time.Second))
	skipped, err := f.CancelRestart(id, t0.Add(3*time.Second))
	if err != nil || skipped.ID != op.ID || skipped.State != model.OperationSkipped || skipped.Detail != whyCalledOff {
		t.Errorf("called off while waiting: %+v, %v", skipped, err)
	}
	if a := f.agent(restartRun); a.Restart != nil || strings.Contains(a.Detail, "restart") {
		t.Errorf("its view after: %+v, %q", a.Restart, a.Detail)
	}
	if _, err := f.CancelRestart(id, t0.Add(4*time.Second)); !errors.Is(err, ErrCantRestart) {
		t.Errorf("none open: %v", err)
	}
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	f.noStep("called off")

	// Saving: the typed save prompt stays its own turn.
	saving := f.beginRestart(true, t0.Add(2*time.Minute))
	f.step()
	f.SaveTyped(saving.ID, nil, t0.Add(2*time.Minute+time.Second))
	if op, err := f.CancelRestart(id, t0.Add(2*time.Minute+2*time.Second)); err != nil || op.State != model.OperationSkipped {
		t.Errorf("called off while saving: %+v, %v", op, err)
	}

	// Starting is too late: the save prompt was typed, Claude took it, and the
	// agent is back at its prompt with nothing of yours on its way.
	took := node.Prompt{Hash: model.PromptHash(claudesPrompt), At: t0.Add(2*time.Minute + 1500*time.Millisecond)}
	f.Apply(restartSnap([]node.Prompt{took}, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Minute+3*time.Second))
	plain := f.beginRestart(false, t0.Add(3*time.Minute))
	f.step()
	if _, _, ok := f.BeginStart(plain.ID, t0.Add(3*time.Minute)); !ok {
		t.Fatal("BeginStart refused")
	}
	if _, err := f.CancelRestart(id, t0.Add(3*time.Minute+time.Second)); !errors.Is(err, ErrCantRestart) ||
		err.Error() != "attn is restarting it now: it can't be called off" {
		t.Errorf("called off as attn ends its Claude: %v", err)
	}
	want := []string{"the restart was called off: you called it off", "the restart was called off: you called it off"}
	ended := f.rec.eventsOf(id, store.EventRestartSkipped)
	got := make([]string, 0, len(ended))
	for _, e := range ended {
		got = append(got, summary(e, model.HarnessClaude))
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("events %q", got)
	}
}

// A restart that saves fails, leaving its Claude running, when Claude doesn't
// take the save prompt, when attn can't type it, or when the save runs past
// SaveWait with the agent working on or back with work behind it.
func TestRestartSaveFails(t *testing.T) {
	for _, tt := range []struct {
		name    string
		typed   error
		prompt  string
		after   node.Run
		expire  bool
		failure string
	}{
		{name: "another prompt", prompt: "something left at its prompt", after: behind(model.ActivityRunning, ""),
			failure: "Claude didn't say it took the save prompt (" + claudes(whyAnother) + "), so attn didn't restart it"},
		{name: "not typed", typed: node.ErrAttached, failure: "attn couldn't type the save prompt (" + whyAttached + "), so it didn't restart it"},
		{name: "a save past its time", prompt: claudesPrompt, after: behind(model.ActivityRunning, ""), expire: true, failure: whySaveTooLong},
		{name: "work left behind it", prompt: claudesPrompt, after: withBackground(behind(model.ActivityRunning, "")), expire: true, failure: whySaveTooLong},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := restartFixture(t)
			op := f.beginRestart(true, t0.Add(time.Second))
			f.step()
			f.SaveTyped(op.ID, tt.typed, t0.Add(2*time.Second))
			if tt.prompt != "" {
				p := node.Prompt{Hash: model.PromptHash(tt.prompt), At: t0.Add(2500 * time.Millisecond)}
				f.Apply(restartSnap([]node.Prompt{p}, tt.after), t0.Add(3*time.Second))
			}
			if tt.expire {
				if next := f.NextTimer(); !next.Equal(t0.Add(time.Second + SaveWait)) {
					t.Errorf("NextTimer = %v, want the save's end %v", next, t0.Add(time.Second+SaveWait))
				}
				if f.Expire(t0.Add(time.Second + SaveWait - time.Millisecond)) {
					t.Error("expired before its time")
				}
				if !f.Expire(t0.Add(time.Second + SaveWait)) {
					t.Error("expiring it changed nothing a client shows")
				}
			}
			got, err := f.Operation(op.ID)
			if err != nil || got.State != model.OperationFailed || got.Detail != tt.failure {
				t.Errorf("Operation = %+v, %v; want it failed: %q", got, err, tt.failure)
			}
			if out := f.logs.String(); !strings.Contains(out, `"cause":"not_saved"`) {
				t.Errorf("the log doesn't say what ended it:\n%s", out)
			}
			f.noStep("failed")
			if a := f.agent(restartRun); a.Restart != nil || a.Version != older {
				t.Errorf("after: restart %+v, version %q; want its Claude as it was", a.Restart, a.Version)
			}
		})
	}
}

// A restart whose save has ended, but which attn couldn't look at again before
// SaveWait was over, says so, and not that the save took too long: also once its
// harness's view is stale. One seen since, at work again, was held by that.
func TestRestartSavedButNotSeen(t *testing.T) {
	for _, tt := range []struct {
		name  string
		since func(f *fixture, took node.Prompt)
		why   string
	}{
		{"no look since", func(*fixture, node.Prompt) {}, whyNoLook},
		{"its harness's view stale", func(f *fixture, took node.Prompt) {
			quiet := behind(model.ActivityUnknown, "")
			f.Apply(seenAt(restartSnap([]node.Prompt{took}, quiet), t0), t0.Add(5*time.Minute))
		}, whyNoLook},
		{"seen since, at work", func(f *fixture, took node.Prompt) {
			f.Apply(seenAt(restartSnap([]node.Prompt{took}, behind(model.ActivityRunning, "")), t0.Add(5*time.Minute)), t0.Add(5*time.Minute))
		}, whySaveTooLong},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := restartFixture(t)
			f.Apply(seenAt(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0), t0)
			op := f.beginRestart(true, t0.Add(time.Second))
			f.step()
			f.SaveTyped(op.ID, nil, t0.Add(2*time.Second))
			took := node.Prompt{Hash: model.PromptHash(claudesPrompt), At: t0.Add(2500 * time.Millisecond)}
			saved := withHint(behind(model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(20*time.Second))
			f.Apply(seenAt(restartSnap([]node.Prompt{took}, saved), t0), t0.Add(21*time.Second))
			if step := f.step(); step.Start == nil {
				t.Fatalf("saved: %+v; want its start", step)
			}
			f.PutOff(op.ID, t0.Add(22*time.Second))
			tt.since(f, took)
			f.noStep("no look, or at work")
			f.Expire(t0.Add(time.Second + SaveWait - time.Millisecond))
			if got, err := f.Operation(op.ID); err != nil || got.State == model.OperationFailed {
				t.Errorf("before its time: %+v, %v", got, err)
			}
			f.Expire(t0.Add(time.Second + SaveWait))
			if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationFailed || got.Detail != tt.why {
				t.Errorf("Operation = %+v, %v; want it failed: %q", got, err, tt.why)
			}
		})
	}
}

// BeginStart checks again just before the caller ends Claude: an agent that
// left its safe point since the step was handed isn't ended and the step is due
// again at the next safe point; nor is one called off.
func TestBeginStartLooksAgain(t *testing.T) {
	f := restartFixture(t)
	op := f.beginRestart(false, t0.Add(time.Second))
	f.step()
	f.Apply(restartSnap(nil, behind(model.ActivityRunning, "")), t0.Add(2*time.Second))
	if _, _, ok := f.BeginStart(op.ID, t0.Add(3*time.Second)); ok {
		t.Fatal("BeginStart took an agent at work")
	}
	if got, _ := f.Operation(op.ID); got.State != model.OperationWaiting {
		t.Errorf("after: %+v; want it waiting still", got)
	}
	f.noStep("at work")
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	f.step()
	if _, err := f.CancelRestart(AgentID("local", restartRun), t0.Add(61*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := f.BeginStart(op.ID, t0.Add(62*time.Second)); ok {
		t.Error("BeginStart took one called off")
	}
}

// A restart survives a daemon restart in each state: waiting, saving (moving to
// its start), and starting (started once the new process shows, failed if the
// old process is still the run's).
func TestRestartAcrossADaemonRestart(t *testing.T) {
	f := restartFixture(t)
	f.Apply(restartSnap(nil, behind(model.ActivityRunning, "")), t0.Add(time.Second))
	waiting := f.beginRestart(true, t0.Add(2*time.Second))
	f.restart()
	f.Apply(restartSnap(nil, behind(model.ActivityRunning, "")), t0.Add(time.Minute))
	f.noStep("at work, after a restart")
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Minute))
	save := f.step()
	if save.Op.ID != waiting.ID || save.Save == nil {
		t.Fatalf("after a restart, at its safe point: %+v", save)
	}
	f.SaveTyped(waiting.ID, nil, t0.Add(2*time.Minute+time.Second))
	took := node.Prompt{Hash: model.PromptHash(claudesPrompt), At: t0.Add(2*time.Minute + 1500*time.Millisecond)}
	f.Apply(restartSnap([]node.Prompt{took}, behind(model.ActivityRunning, "")), t0.Add(2*time.Minute+2*time.Second))

	// Saved, back at its prompt as the daemon restarts.
	f.restart()
	f.Apply(restartSnap(nil, withHint(behind(model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(3*time.Minute))), t0.Add(4*time.Minute))
	start := f.step()
	if start.Start == nil || start.Op.ID != waiting.ID {
		t.Fatalf("saved, after a restart: %+v; want its start", start)
	}
	if _, _, ok := f.BeginStart(waiting.ID, t0.Add(4*time.Minute)); !ok {
		t.Fatal("BeginStart refused")
	}

	// Left starting with the old process still the run's: it never ended.
	f.restart()
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(5*time.Minute))
	if got, _ := f.Operation(waiting.ID); got.State != model.OperationFailed || got.Detail != claudes(whyLeft) || !strings.Contains(f.logs.String(), `"cause":"daemon_stopped"`) {
		t.Errorf("left before it ended Claude: %+v; the log:\n%s", got, f.logs.String())
	}

	// Left starting, with the new process seen after.
	plain := f.beginRestart(false, t0.Add(6*time.Minute))
	f.step()
	if _, _, ok := f.BeginStart(plain.ID, t0.Add(6*time.Minute)); !ok {
		t.Fatal("BeginStart refused")
	}
	f.restart()
	f.Apply(restartSnap(nil), t0.Add(7*time.Minute))
	if a := f.agent(restartRun); a.State != model.StateNeedsYou || a.Detail != "restarting it on Claude "+installed {
		t.Errorf("between its processes, after a restart: %s, %q", a.State, a.Detail)
	}
	f.Apply(restartSnap(nil, restarted()), t0.Add(8*time.Minute))
	if got, _ := f.Operation(plain.ID); got.State != model.OperationStarted {
		t.Errorf("left starting, then seen: %+v", got)
	}
}

// A restart whose run ends before Claude lists its new process fails, its agent
// needing you with why and the command that shows it, as after a failed resume;
// one whose run is lost with attn's tmux fails and recovery resumes its agent.
func TestRestartRunEnds(t *testing.T) {
	for _, lost := range []bool{false, true} {
		f := restartFixture(t)
		f.hosts = true
		f.restart()
		f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
		f.JudgeHosting(node.Hosting{Server: "7@1", Runs: []string{restartRunID}}, t0)
		op := f.beginRestart(false, t0.Add(time.Second))
		f.step()
		if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Second)); !ok {
			t.Fatal("BeginStart refused")
		}
		f.Apply(restartSnap(nil), t0.Add(2*time.Second))
		h := node.Hosting{Server: "7@1"}
		if lost {
			h.Server = ""
		}
		judged := f.JudgeHosting(h, t0.Add(3*time.Second))
		got, _ := f.Operation(op.ID)
		a := f.agent(restartRun)
		switch {
		case lost && (got.State != model.OperationFailed || got.Detail != whyRestartLost || len(judged.Resumes) != 1):
			t.Errorf("lost: %+v, %d resumes; want it failed, the agent resumed", got, len(judged.Resumes))
		case !lost && (got.State != model.OperationFailed || !strings.HasPrefix(got.Detail, claudes(whyRestartExited)+"; to see why, run this in a terminal: cd ")):
			t.Errorf("ended: %+v", got)
		case !lost && (a.State != model.StateNeedsYou || a.Detail != "couldn't resume: "+got.Detail):
			t.Errorf("ended: its card %s, %q", a.State, a.Detail)
		}
	}
}

// Resume refuses an agent attn is restarting, its old Claude ended and the new
// one not yet listed: a second Claude would put two processes on its
// conversation.
func TestResumeWhileRestarting(t *testing.T) {
	f := restartFixture(t)
	f.hosts = true
	f.restart()
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	op := f.beginRestart(false, t0.Add(time.Second))
	f.step()
	if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	f.Apply(restartSnap(nil), t0.Add(2*time.Second))
	if _, ok, err := f.BeginResume(AgentID("local", restartRun), nextKey(), t0.Add(3*time.Second)); ok || !errors.Is(err, ErrCantResume) ||
		err.Error() != "attn is restarting it: it's on the board as it starts" {
		t.Errorf("BeginResume = %v, %v", ok, err)
	}
}

// Restart all takes one restart for each hosted agent on an older Claude with
// none open, oldest first, skipping yours and those on the installed Claude;
// again under its key, the same; with none left, refused.
func TestRestartAll(t *testing.T) {
	f := restartFixture(t)
	second := hosted(run("pid:44:1", model.ActivityRunning, ""), "r-000000000044")
	second.Version = "2.1.299"
	mine := run("pid:45:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	mine.Version = older
	current := hosted(run("pid:46:1", model.ActivityNeedsYou, model.BecauseTurnDone), "r-000000000046")
	current.Version = installed
	snap := restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone), second, mine, current)
	f.Apply(snap, t0)
	if b := f.Board(""); b.Installed != installed || b.Behind != 3 {
		t.Errorf("the board: installed %q, %d behind; want 3, yours among them", b.Installed, b.Behind)
	}
	key := nextKey()
	ops, err := f.RestartAll(model.RestartRequest{}, key, t0.Add(time.Second))
	if err != nil || len(ops) != 2 || ops[0].Agent != AgentID("local", restartRun) || ops[1].Agent != AgentID("local", "pid:44:1") {
		t.Fatalf("RestartAll = %+v, %v; want the two attn hosts that are behind, the oldest first", ops, err)
	}
	again, err := f.RestartAll(model.RestartRequest{}, key, t0.Add(2*time.Second))
	if err != nil || len(again) != 2 || again[0].ID != ops[0].ID || again[1].ID != ops[1].ID {
		t.Errorf("again under its key: %+v, %v", again, err)
	}
	if _, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(3*time.Second)); !errors.Is(err, ErrCantRestart) {
		t.Errorf("none left: %v", err)
	}
	if mine := f.agent("pid:45:1"); mine.Restart != nil || mine.Version != older {
		t.Errorf("yours: %+v", mine)
	}

	// Without attn's hooks, saving first is refused, and without saving taken.
	g := newFixture(t)
	snap = restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))
	snap.Health = withClaude(snap.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = false })
	g.Apply(snap, t0)
	if _, err := g.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantRestart) || err.Error() != claudes(whyNoHooks) {
		t.Errorf("saving first without hooks: %v", err)
	}
	if ops, err := g.RestartAll(model.RestartRequest{NoSave: true}, nextKey(), t0.Add(2*time.Second)); err != nil || len(ops) != 1 || ops[0].Save {
		t.Errorf("without saving, without hooks: %+v, %v", ops, err)
	}
}

// Archiving an agent calls its restart off, after the change you made. If a
// restart had already ended its Claude, the run's new Claude is ended as for
// any agent you archive.
func TestArchiveCallsTheRestartOff(t *testing.T) {
	f := restartFixture(t)
	f.Apply(restartSnap(nil, behind(model.ActivityRunning, "")), t0.Add(time.Second))
	op := f.beginRestart(true, t0.Add(2*time.Second))
	done := f.act(restartRun, model.ActionDone, model.ActionRequest{Process: model.ProcessKeep}, t0.Add(3*time.Second))
	if got, _ := f.Operation(op.ID); got.State != model.OperationSkipped || got.Detail != whyArchived {
		t.Errorf("archived as it waited: %+v", got)
	}
	events := f.rec.eventsOf(AgentID("local", restartRun), store.EventIntent, store.EventRestartSkipped)
	if n := len(events); n != 2 || events[0].Type != store.EventIntent || summary(events[1], model.HarnessClaude) != "the restart was called off: "+whyArchived {
		t.Fatalf("its events: %+v; want the intent's change, then the restart called off", events)
	}
	if done.Change != events[0].Seq {
		t.Errorf("done's change %d; want its intent's event, %d", done.Change, events[0].Seq)
	}

	f = restartFixture(t)
	plain := f.beginRestart(false, t0.Add(time.Second))
	f.step()
	if _, _, ok := f.BeginStart(plain.ID, t0.Add(time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	f.Apply(restartSnap(nil), t0.Add(2*time.Second))
	res := f.act(restartRun, model.ActionDone, model.ActionRequest{}, t0.Add(3*time.Second))
	if res.Ending != restartRunID || !f.Stopping(restartRunID) {
		t.Errorf("done as it restarts: ending %q, stopping %v; want its run's Claude ended", res.Ending, f.Stopping(restartRunID))
	}
	if got, _ := f.Operation(plain.ID); got.State != model.OperationSkipped {
		t.Errorf("archived as it started: %+v", got)
	}
	f.Apply(restartSnap(nil, restarted()), t0.Add(4*time.Second))
	if a := f.agent(restartRun); a.Intent != model.IntentDone {
		t.Errorf("its new process seen after: %s; want it done still", a.Intent)
	}
}

// A restart whose run ends while the hung-up Claude runs on fails once that
// Claude ends, and the agent needs you; it is never resumed as a lost run.
func TestRestartOutlivedItsRun(t *testing.T) {
	for _, byNode := range []bool{false, true} {
		f := restartFixture(t)
		f.hosts = true
		f.restart()
		f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
		f.JudgeHosting(node.Hosting{Server: "7@1", Runs: []string{restartRunID}}, t0)
		op := f.beginRestart(false, t0.Add(time.Second))
		f.step()
		if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Second)); !ok {
			t.Fatal("BeginStart refused")
		}
		select {
		case <-f.Hosting():
		default:
		}
		f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Second))
		select {
		case <-f.Hosting():
		default:
			t.Error("a poll as a restart starts didn't have the runs judged")
		}
		if byNode {
			f.StartTaken(op.ID, fmt.Errorf("%w: pid 100", node.ErrNotExited), t0.Add(20*time.Second))
		}
		seq := f.Seq()
		if judged := f.JudgeHosting(node.Hosting{Server: "7@1"}, t0.Add(76*time.Second)); !judged.Idle {
			t.Errorf("by node %v, its run ended: attn's tmux not idle", byNode)
		}
		if !byNode && f.Seq() == seq {
			t.Error("its card changed, the board's seq didn't")
		}
		if got, _ := f.Operation(op.ID); got.State != model.OperationStarting {
			t.Errorf("by node %v, its run ended, the old Claude running on: %+v; want it starting still", byNode, got)
		}
		if a := f.agent(restartRun); a.Detail != "the Claude attn hung up to restart it hasn't exited (pid 100)" {
			t.Errorf("by node %v, its card as the old Claude runs on: %q", byNode, a.Detail)
		}

		f.JudgeHosting(node.Hosting{}, t0.Add(80*time.Second))
		gone := restartSnap(nil)
		gone.Exits = map[string]model.Exit{restartRun: model.ExitClosed}
		f.Apply(gone, t0.Add(90*time.Second))
		if judged := f.JudgeHosting(node.Hosting{}, t0.Add(90*time.Second)); len(judged.Resumes) != 0 {
			t.Errorf("by node %v, once it ended: %d resumes; want none, its run ended, not lost", byNode, len(judged.Resumes))
		}
		if got, _ := f.Operation(op.ID); got.State != model.OperationFailed || got.Detail != claudes(whyRestartOutlived) {
			t.Errorf("by node %v, once it ended: %+v", byNode, got)
		}
		a := f.agent(restartRun)
		if a.State != model.StateNeedsYou || a.Intent != model.IntentActive || a.Detail != "couldn't resume: "+claudes(whyRestartOutlived) {
			t.Errorf("by node %v, after: %s (%s), %q; want it needing you, saying why", byNode, a.State, a.Intent, a.Detail)
		}
		if logs := f.logs.String(); !strings.Contains(logs, `"cause":"not_exited"`) || strings.Count(logs, "hasn't exited, and its run has ended") != 1 {
			t.Errorf("by node %v, the log:\n%s", byNode, logs)
		}
	}
}

// The same across a daemon restart: the new daemon fails the restart once the
// hung-up Claude is seen to end, with the card saying it hasn't exited until
// then, and u brings the agent back.
func TestRestartOutlivedAcrossADaemonRestart(t *testing.T) {
	f := restartFixture(t)
	f.hosts = true
	f.restart()
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.JudgeHosting(node.Hosting{Server: "7@1", Runs: []string{restartRunID}}, t0)
	op := f.beginRestart(false, t0.Add(time.Second))
	f.step()
	if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Second))
	f.JudgeHosting(node.Hosting{Server: "7@1"}, t0.Add(76*time.Second))

	f.restart()
	if a := f.agent(restartRun); strings.Contains(a.Detail, "pid") {
		t.Errorf("before the first poll: %q; want no pid, none known yet", a.Detail)
	}
	unplaced := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	unplaced.RunID = ""
	f.Apply(restartSnap(nil, unplaced), t0.Add(80*time.Second))
	select {
	case <-f.Hosting():
	default:
		t.Error("a poll as the restart starts still didn't have the runs judged")
	}
	f.JudgeHosting(node.Hosting{}, t0.Add(80*time.Second))
	if got, _ := f.Operation(op.ID); got.State != model.OperationStarting {
		t.Errorf("after a daemon restart, the old Claude running on: %+v; want it starting still", got)
	}
	if a := f.agent(restartRun); a.Detail != "the Claude attn hung up to restart it hasn't exited (pid 100)" {
		t.Errorf("after a daemon restart, its card as the old Claude runs on: %q", a.Detail)
	}

	gone := restartSnap(nil)
	gone.Exits = map[string]model.Exit{restartRun: model.ExitClosed}
	f.Apply(gone, t0.Add(90*time.Second))
	if judged := f.JudgeHosting(node.Hosting{}, t0.Add(90*time.Second)); len(judged.Resumes) != 0 {
		t.Errorf("once it ended: %d resumes; want none", len(judged.Resumes))
	}
	if got, _ := f.Operation(op.ID); got.State != model.OperationFailed || got.Detail != claudes(whyRestartOutlived) {
		t.Fatalf("once it ended: %+v; want it failed, outlived", got)
	}
	a := f.agent(restartRun)
	if a.State != model.StateNeedsYou || a.Intent != model.IntentActive || a.Detail != "couldn't resume: "+claudes(whyRestartOutlived) {
		t.Errorf("after: %s (%s), %q; want it needing you, saying why", a.State, a.Intent, a.Detail)
	}
	if logs := f.logs.String(); !strings.Contains(logs, `"cause":"not_exited"`) || strings.Count(logs, "hasn't exited, and its run has ended") != 1 {
		t.Errorf("the log:\n%s", logs)
	}
	select {
	case <-f.Hosting():
	default:
	}
	f.Apply(restartSnap(nil), t0.Add(92*time.Second))
	select {
	case <-f.Hosting():
		t.Error("failed, a poll still had the runs judged")
	default:
	}
	if _, ok, err := f.BeginResume(AgentID("local", restartRun), nextKey(), t0.Add(95*time.Second)); !ok || err != nil {
		t.Errorf("BeginResume = %v, %v; want it resumed", ok, err)
	}
}

// Claude taking the save prompt and ending that turn between two observations
// counts as the save's end when the node dates its activity after the prompt
// was typed, even though the activity looks unchanged.
func TestRestartSaveTurnBetweenObservations(t *testing.T) {
	f := restartFixture(t)
	op := f.beginRestart(true, t0.Add(time.Second))
	f.step()
	f.SaveTyped(op.ID, nil, t0.Add(2*time.Second))
	took := node.Prompt{Hash: model.PromptHash(claudesPrompt), At: t0.Add(2500 * time.Millisecond)}
	saved := withHint(behind(model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(20*time.Second))
	f.Apply(restartSnap([]node.Prompt{took}, saved), t0.Add(21*time.Second))
	if step := f.step(); step.Start == nil || step.Op.ID != op.ID {
		t.Fatalf("saved between two looks: %+v; want its start", step)
	}
}

// A restart step that came due while its run was unplaced is due again,
// signalled, once it is placed, not dropped.
func TestRestartStepDueAgain(t *testing.T) {
	f := restartFixture(t)
	op := f.beginRestart(false, t0.Add(time.Second))
	unplaced := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	unplaced.RunID = ""
	f.Apply(restartSnap(nil, unplaced), t0.Add(2*time.Second))
	f.noStep("its run unplaced")
	select {
	case <-f.Restarts():
	default:
	}
	f.Apply(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(3*time.Second))
	select {
	case <-f.Restarts():
	default:
		t.Fatal("placed again, no step signalled")
	}
	if step := f.step(); step.Start == nil || step.Op.ID != op.ID {
		t.Fatalf("placed again: %+v; want its start", step)
	}
}

// A restart that started keeps the Claude it got even if another landed since
// it was asked; its card says so while that version is installed, not once a
// newer one lands or another restart opens.
func TestRestartKeepsTheVersionItGot(t *testing.T) {
	f := restartFixture(t)
	op := f.beginRestart(false, t0.Add(time.Second))
	f.step()
	if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	newer := withClaude(restartHealth(), func(c *node.HarnessHealth) { c.Version = "2.1.302" })
	back := restarted()
	back.Version = "2.1.302"
	snap := restartSnap(nil, back)
	snap.Health = newer
	f.Apply(snap, t0.Add(2*time.Second))
	f.restart()
	f.Apply(snap, t0.Add(3*time.Second))
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarted || got.Version != "2.1.302" {
		t.Errorf("as attn.db keeps it: %+v, %v; want it started on 2.1.302", got, err)
	}
	f = restartFixture(t)
	op = f.beginRestart(false, t0.Add(time.Second))
	f.step()
	if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	f.Apply(restartSnap(nil, restarted()), t0.Add(2*time.Second))
	if a := f.agent(restartRun); a.Detail != "restarted on Claude "+installed {
		t.Fatalf("restarted: %q", a.Detail)
	}
	snap = restartSnap(nil, restarted())
	snap.Health = newer
	f.Apply(snap, t0.Add(3*time.Second))
	if a := f.agent(restartRun); strings.Contains(a.Detail, "restarted") {
		t.Errorf("2.1.302 landed: %q; want the note gone", a.Detail)
	}
}
