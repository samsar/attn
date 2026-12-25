package state

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// allOfMeridian is what a node that does for Meridian all it does for Claude
// says it can.
var allOfMeridian = []string{"hooks", model.CapTranscripts, model.CapRestart, model.CapMove, model.CapReply}

// meridianFixture returns a fixture whose node runs Meridian alone, able to do
// capabilities with its agents.
func meridianFixture(t *testing.T, capabilities ...string) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: modeltest.Meridian, Name: modeltest.MeridianName, Capabilities: capabilities},
	}}
	f.restart()
	return f
}

// meridians returns snap, whose runs and health the helpers here make Claude's,
// as Meridian's.
func meridians(snap node.Snapshot) node.Snapshot {
	snap.Runs, snap.Health.Harnesses = slices.Clone(snap.Runs), slices.Clone(snap.Health.Harnesses)
	for i := range snap.Runs {
		snap.Runs[i].Harness = modeltest.Meridian
	}
	for i := range snap.Health.Harnesses {
		snap.Health.Harnesses[i].Harness = modeltest.Meridian
	}
	return snap
}

// ofMeridian returns the words of agent id's events, oldest first, once neither
// they nor anything else attn shows or logs of it is in another harness's.
func (f *fixture) ofMeridian(id string) []string {
	f.t.Helper()
	detail, err := f.Agent(id)
	if err != nil {
		f.t.Fatal(err)
	}
	events, err := f.Events(id, 0, 100)
	if err != nil {
		f.t.Fatal(err)
	}
	shown := events
	shown.Events = slices.Clone(events.Events)
	for i := range shown.Events {
		shown.Events[i].Payload = nil // attn.db's own, whose "claude" is a field's name
	}
	conversations, err := f.Conversations(id)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, v := range []any{detail, shown, conversations, f.Board("")} {
		text, err := json.Marshal(v)
		if err != nil {
			f.t.Fatal(err)
		}
		modeltest.NoClaude(f.t, string(text))
	}
	modeltest.NoClaude(f.t, strings.Split(f.logs.String(), "\n")...)
	var words []string
	for _, e := range slices.Backward(events.Events) {
		words = append(words, e.Summary)
	}
	return words
}

// refusedWith fails the test unless err refuses for kind, saying want.
func refusedWith(t *testing.T, what string, err, kind error, want string) {
	t.Helper()
	if !errors.Is(err, kind) || err.Error() != want {
		t.Errorf("%s: %v\nwant %q", what, err, want)
	}
	if err != nil {
		modeltest.NoClaude(t, err.Error())
	}
}

// contains fails the test for each of want that got lacks.
func contains(t *testing.T, got []string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("no %q in\n %s", w, strings.Join(got, "\n "))
		}
	}
}

// Moved into attn's tmux, an agent of a harness that isn't Claude's is ended,
// resumed and refused in its harness's words.
func TestMovedInItsOwnWords(t *testing.T) {
	f := meridianFixture(t, allOfMeridian...)
	job := yours(model.ActivityRunning, "")
	job.Kind = model.KindBackground
	unread := yours(model.ActivityNeedsYou, model.BecauseTurnDone)
	unread.ArgsRead = false
	id := AgentID("local", yoursRun)
	for _, tt := range []struct {
		run node.Run
		why string
	}{
		{job, "it runs as a background job of Meridian's, in no terminal of yours"},
		{withSession(yours(model.ActivityNeedsYou, model.BecauseTurnDone), ""), "Meridian hasn't given it a conversation to resume yet"},
		{unread, "attn couldn't read the arguments its Meridian was started with, so moving it would lose them"},
	} {
		g := meridianFixture(t, allOfMeridian...)
		g.Apply(meridians(snapshot(tt.run)), t0)
		_, _, err := g.BeginMove(id, nextKey(), t0.Add(time.Second))
		refusedWith(t, "move", err, ErrCantMove, tt.why)
	}
	cant := meridianFixture(t)
	cant.Apply(meridians(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone))), t0)
	_, _, err := cant.BeginMove(id, nextKey(), t0.Add(time.Second))
	refusedWith(t, "move", err, ErrCantMove, "attn doesn't move Meridian CLI agents into its tmux yet")

	f.Apply(meridians(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone))), t0)
	op := f.beginMove(t0.Add(time.Second))
	f.moveStep()
	if _, ok := f.BeginEnd(op.ID, t0.Add(2*time.Second)); !ok {
		t.Fatal("BeginEnd refused")
	}
	f.MoveEnded(op.ID, node.ErrNotExited, t0.Add(3*time.Second))
	if a := f.agent(yoursRun); a.Detail != "the Meridian attn ended to move it hasn't exited (pid 4242)" {
		t.Errorf("its card as it outlives the move: %q", a.Detail)
	}
	const outlives = "into attn: the Meridian attn ended in your tab hasn't exited, so attn starts nothing"
	if mv := f.agent(yoursRun).Move; mv == nil || mv.Words(modeltest.Meridian) != outlives {
		t.Errorf("not exited: %+v, want %q", mv, outlives)
	}
	f.Apply(meridians(ended()), t0.Add(4*time.Second))
	if got, _ := f.Operation(op.ID); got.State != model.OperationFailed ||
		!strings.HasPrefix(got.Detail, "the Meridian attn ended to move it took longer to exit than attn waits for it") {
		t.Errorf("outlived: %+v", got)
	}
	f.ofMeridian(id)

	g := meridianFixture(t, allOfMeridian...)
	g.Apply(meridians(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone))), t0)
	op = g.beginMove(t0.Add(time.Second))
	g.moveStep()
	g.BeginEnd(op.ID, t0.Add(2*time.Second))
	g.Apply(meridians(ended()), t0.Add(3*time.Second))
	if res, ok := g.MoveEnded(op.ID, nil, t0.Add(4*time.Second)); !ok || res.Harness != modeltest.Meridian {
		t.Fatalf("MoveEnded = %+v, %v; want its resume, on Meridian", res, ok)
	}
	g.ResumeStarted(op.ID, t0.Add(5*time.Second))
	g.Apply(meridians(snapshot(moved(op.Run))), t0.Add(6*time.Second))
	contains(t, g.ofMeridian(id), "attn moved it into its tmux: its Meridian ended in your tab, its conversation resumed there")
}

// Restarted, saving first, an agent of a harness that isn't Claude's is asked,
// waited for and brought back in its harness's words.
func TestRestartedInItsOwnWords(t *testing.T) {
	f := meridianFixture(t, allOfMeridian...)
	id := AgentID("local", restartRun)
	if err := f.BeginHosted(node.RunSpec{ID: restartRunID, Harness: modeltest.Meridian, Dir: "/Users/test/projects/" + restartRun}, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	begin := func() error {
		_, _, err := f.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(time.Second))
		return err
	}
	current, unknown := behind(model.ActivityNeedsYou, model.BecauseTurnDone), behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	current.Version, unknown.Version = installed, ""
	f.Apply(meridians(restartSnap(nil, current)), t0)
	refusedWith(t, "on the one installed", begin(), ErrCantRestart, "it runs Meridian "+installed+", the one installed")
	_, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(time.Second))
	refusedWith(t, "all of them", err, ErrCantRestart, "no agent attn started runs an older Meridian than the "+installed+" installed, with no restart open")
	f.Apply(meridians(restartSnap(nil, unknown)), t0)
	refusedWith(t, "its version unread", begin(), ErrCantRestart, "attn can't tell which Meridian it runs: Meridian's session file doesn't say")
	unversioned := restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))
	unversioned.Health = withClaude(unversioned.Health, func(c *node.HarnessHealth) { c.Version = "" })
	f.Apply(meridians(unversioned), t0)
	refusedWith(t, "the one installed unread", begin(), ErrCantRestart,
		"attn can't tell which Meridian is installed: the mer it starts agents with isn't one whose install names its version")
	unhooked := restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))
	unhooked.Health = withClaude(unhooked.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = false })
	f.Apply(meridians(unhooked), t0)
	refusedWith(t, "no hooks", begin(), ErrCantRestart,
		"attn's hooks aren't installed, and they are how Meridian says it took the save prompt: run attn install hooks, or restart it without saving")

	f.Apply(meridians(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))), t0)
	op := f.beginRestart(true, t0.Add(time.Second))
	save := f.step()
	if save.Save == nil || !strings.HasPrefix(save.Save.Text, "attn will restart this session on a newer Meridian CLI in a moment: it ends this Meridian and ") {
		t.Fatalf("the save prompt: %+v", save.Save)
	}
	modeltest.NoClaude(t, save.Save.Text)
	if r := f.agent(restartRun).Restart; r == nil || r.Waits != "Meridian to take the save prompt" ||
		r.Words(modeltest.Meridian) != "on Meridian "+installed+": saving first, waits for Meridian to take the save prompt" {
		t.Errorf("as it saves: %+v", r)
	}
	f.SaveTyped(op.ID, nil, t0.Add(2*time.Second))
	took := []node.Prompt{{Hash: model.PromptHash(save.Save.Text), At: t0.Add(2500 * time.Millisecond)}}
	f.Apply(meridians(restartSnap(took, behind(model.ActivityRunning, ""))), t0.Add(3*time.Second))
	f.Apply(meridians(restartSnap(took, behind(model.ActivityNeedsYou, model.BecauseTurnDone))), t0.Add(time.Minute))
	f.step()
	if res, _, ok := f.BeginStart(op.ID, t0.Add(61*time.Second)); !ok || res.Harness != modeltest.Meridian {
		t.Fatalf("BeginStart = %+v, %v; want it on Meridian", res, ok)
	}
	f.Apply(meridians(restartSnap(nil)), t0.Add(62*time.Second))
	if a := f.agent(restartRun); a.Detail != "restarting it on Meridian "+installed {
		t.Errorf("between its processes: %q", a.Detail)
	}
	f.Apply(meridians(restartSnap(nil, restarted())), t0.Add(64*time.Second))
	contains(t, f.ofMeridian(id),
		"you asked attn to restart it on Meridian 2.1.301 once it can, saving first",
		"attn asked it to save what it would keep before the restart, and waits for Meridian to take that",
		"Meridian took the save prompt",
		"attn restarted it on Meridian 2.1.301: its conversation resumed in the same run")
}

// behindMeridian follows a hosted Meridian agent at its prompt, its turn done,
// on an older Meridian.
func behindMeridian(t *testing.T) *fixture {
	t.Helper()
	f := meridianFixture(t, allOfMeridian...)
	if err := f.BeginHosted(node.RunSpec{ID: restartRunID, Harness: modeltest.Meridian, Dir: "/Users/test/projects/" + restartRun}, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.Apply(meridians(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))), t0)
	return f
}

// What a restart waits for, and why it fails, names the agent's harness.
func TestARestartHeldUpInItsOwnWords(t *testing.T) {
	id := AgentID("local", restartRun)
	atPrompt := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	unhooked := meridians(restartSnap(nil, atPrompt))
	unhooked.Health = noHooks(unhooked.Health)
	waits := func(f *fixture, what, want string) {
		t.Helper()
		if r := f.agent(restartRun).Restart; r == nil || r.Waits != want {
			t.Errorf("%s: %+v, want it waiting for %q", what, r, want)
		}
		f.ofMeridian(id)
	}
	failed := func(f *fixture, what, op, want string) {
		t.Helper()
		if got, _ := f.Operation(op); got.State != model.OperationFailed || got.Detail != want {
			t.Errorf("%s: %+v, want it failed: %q", what, got, want)
		}
		f.ofMeridian(id)
	}

	f := behindMeridian(t)
	f.Apply(meridians(restartSnap(nil, behind(model.ActivityRunning, ""))), t0.Add(time.Second))
	f.beginRestart(true, t0.Add(2*time.Second))
	f.Apply(unhooked, t0.Add(time.Minute))
	waits(f, "its hooks gone", "attn's hooks, which say when Meridian took the save prompt")

	f = behindMeridian(t)
	if _, err := f.BeginReply(id, model.ReplyRequest{Text: "go on", Turn: f.agent(restartRun).Turn}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.beginRestart(true, t0.Add(2*time.Second))
	waits(f, "a reply on its way", "Meridian to take your reply")

	f = behindMeridian(t)
	op := f.beginRestart(true, t0.Add(time.Second))
	f.step()
	f.SaveTyped(op.ID, nil, t0.Add(2*time.Second))
	other := []node.Prompt{{Hash: model.PromptHash("something left at its prompt"), At: t0.Add(2500 * time.Millisecond)}}
	f.Apply(meridians(restartSnap(other, behind(model.ActivityRunning, ""))), t0.Add(3*time.Second))
	failed(f, "another prompt", op.ID, "Meridian didn't say it took the save prompt (Meridian took a prompt other than this reply "+
		"(was something left typed at its prompt?): look in its session), so attn didn't restart it")

	f = behindMeridian(t)
	op = f.beginRestart(false, t0.Add(time.Second))
	f.step()
	f.BeginStart(op.ID, t0.Add(2*time.Second))
	f.restart()
	f.Apply(meridians(restartSnap(nil, atPrompt)), t0.Add(time.Minute))
	failed(f, "the daemon stopped", op.ID, "the daemon stopped before it ended its Meridian: nothing changed, so restart it again")

	f = behindMeridian(t)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{restartRunID}}, t0)
	op = f.beginRestart(false, t0.Add(time.Second))
	f.step()
	f.BeginStart(op.ID, t0.Add(time.Second))
	f.Apply(meridians(restartSnap(nil, atPrompt)), t0.Add(2*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(76*time.Second))
	if a := f.agent(restartRun); a.Detail != "the Meridian attn hung up to restart it hasn't exited (pid 100)" {
		t.Errorf("its card as the old one runs on: %q", a.Detail)
	}
	f.JudgeHosting(node.Hosting{}, t0.Add(80*time.Second))
	f.Apply(meridians(restartSnap(nil)), t0.Add(90*time.Second))
	f.JudgeHosting(node.Hosting{}, t0.Add(90*time.Second))
	failed(f, "outlived", op.ID, "the Meridian attn hung up took longer to exit than attn waits for it, so attn didn't start it again: resume brings it back")
}

// noHooks returns h with attn's hooks in none of its harnesses.
func noHooks(h node.Health) node.Health {
	h.Harnesses = slices.Clone(h.Harnesses)
	for i := range h.Harnesses {
		h.Harnesses[i].Hooks.Installed = false
	}
	return h
}

// Restarting every agent, saving first, refuses for the hooks of the harness
// whose agents lack them, beside another's that has them and none behind.
func TestRestartAllNamesTheHarnessWithoutHooks(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: model.HarnessClaude, Name: "Claude Code", Capabilities: allOfMeridian},
		{ID: modeltest.Meridian, Name: modeltest.MeridianName, Capabilities: allOfMeridian},
	}}
	f.restart()
	if err := f.BeginHosted(node.RunSpec{ID: restartRunID, Harness: modeltest.Meridian, Dir: "/Users/test/projects/" + restartRun}, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	r := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Harness = modeltest.Meridian
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
		{Harness: model.HarnessClaude, LastAttempt: t0, LastSuccess: t0, Version: "2.1.304", Hooks: model.Hooks{Installed: true}},
		{Harness: modeltest.Meridian, LastAttempt: t0, LastSuccess: t0, Version: installed},
	}}}, t0)
	_, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(time.Second))
	refusedWith(t, "saving first", err, ErrCantRestart,
		"attn's hooks aren't installed, and they are how Meridian says it took the save prompt: run attn install hooks, or restart it without saving")
	if ops, err := f.RestartAll(model.RestartRequest{NoSave: true}, nextKey(), t0.Add(2*time.Second)); err != nil || len(ops) != 1 {
		t.Errorf("without saving: %+v, %v; want it taken", ops, err)
	}
}

// Restarting every agent, with none to restart, names the harnesses attn
// restarts and their versions alone, whatever else it runs, and takes one that
// is behind whatever it can't tell of another.
func TestRestartAllNamesOnlyWhatItRestarts(t *testing.T) {
	const (
		claudeCurrent = "no agent attn started runs an older Claude than the 2.1.301 installed, with no restart open"
		claudeUnread  = "attn can't tell which Claude is installed: the claude it starts agents with isn't one whose install names its version"
	)
	with := func(id string, capabilities ...string) node.HarnessInfo {
		return node.HarnessInfo{ID: id, Name: id, Capabilities: append([]string{"hooks"}, capabilities...)}
	}
	for _, tt := range []struct {
		name        string
		other       []node.HarnessInfo
		claude, its string // the versions installed, "" for one attn can't read
		want        string
		taken       bool // that a Claude agent behind is restarted; else it is refused as with none
	}{
		{name: "Claude alone", claude: installed, want: claudeCurrent, taken: true},
		{name: "Claude alone, unread", want: claudeUnread},
		{name: "beside OpenCode", other: []node.HarnessInfo{with(model.HarnessOpenCode)}, claude: installed, its: "2.5.1", want: claudeCurrent, taken: true},
		{name: "unread, beside OpenCode", other: []node.HarnessInfo{with(model.HarnessOpenCode)}, its: "2.5.1", want: claudeUnread},
		{name: "beside one attn doesn't restart", other: []node.HarnessInfo{with(modeltest.Meridian)}, claude: installed, its: "0.9.0", want: claudeCurrent, taken: true},
		{name: "beside one it does", other: []node.HarnessInfo{with(modeltest.Meridian, model.CapRestart)}, claude: installed, its: "0.9.0",
			want: "no agent attn started runs an older Claude or Meridian than the 2.1.301 or 0.9.0 installed, with no restart open", taken: true},
		{name: "beside one it does, unread", other: []node.HarnessInfo{with(modeltest.Meridian, model.CapRestart)}, claude: installed, want: claudeCurrent, taken: true},
		{name: "unread, beside one it does", other: []node.HarnessInfo{with(modeltest.Meridian, model.CapRestart)}, its: "0.9.0",
			want: "no agent attn started runs an older Meridian than the 0.9.0 installed, with no restart open"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: append([]node.HarnessInfo{with(model.HarnessClaude, model.CapRestart)}, tt.other...)}
			f.restart()
			hooks := model.Hooks{Installed: true}
			health := node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
				{Harness: model.HarnessClaude, LastAttempt: t0, LastSuccess: t0, Version: tt.claude, Hooks: hooks}}}
			for _, o := range tt.other {
				health.Harnesses = append(health.Harnesses, node.HarnessHealth{Harness: o.ID, LastAttempt: t0, LastSuccess: t0, Version: tt.its, Hooks: hooks})
			}
			f.Apply(node.Snapshot{Health: health}, t0)
			if _, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantRestart) || err.Error() != tt.want {
				t.Errorf("none to restart: %v\nwant %s", err, tt.want)
			}

			f.Apply(node.Snapshot{Runs: []node.Run{behind(model.ActivityNeedsYou, model.BecauseTurnDone)}, Health: health}, t0.Add(2*time.Second))
			ops, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(3*time.Second))
			switch {
			case tt.taken && (err != nil || len(ops) != 1):
				t.Errorf("one behind: %+v, %v; want it restarted", ops, err)
			case !tt.taken && (!errors.Is(err, ErrCantRestart) || err.Error() != tt.want):
				t.Errorf("one behind: %+v, %v\nwant %s", ops, err, tt.want)
			}
		})
	}
}

// A background job its harness no longer lists is said to be so by its own
// harness.
func TestAJobItsHarnessNoLongerLists(t *testing.T) {
	f := meridianFixture(t, allOfMeridian...)
	f.Apply(meridians(snapshot(run("p", model.ActivityRunning, ""))), t0)
	w := f.SettleWork(AgentID("local", "p"), model.Work{Items: []model.WorkItem{{ID: "eeeeeeee", Kind: model.WorkJob, Status: model.WorkRunning}}}, true)
	if it := w.Items[0]; it.Status != model.WorkUnknown || it.Detail != "Meridian doesn't list it" {
		t.Errorf("%+v", it)
	}
}

// A restart whose new process exits at once says how to see why with its
// harness's command, which isn't its id.
func TestRestartExitedInItsOwnWords(t *testing.T) {
	f := meridianFixture(t, allOfMeridian...)
	if err := f.BeginHosted(node.RunSpec{ID: restartRunID, Harness: modeltest.Meridian, Dir: "/Users/test/projects/x"}, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.Apply(meridians(restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))), t0)
	op := f.beginRestart(false, t0.Add(time.Second))
	f.step()
	if _, _, ok := f.BeginStart(op.ID, t0.Add(2*time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	f.StartTaken(op.ID, nil, t0.Add(3*time.Second))
	f.Apply(meridians(restartSnap(nil)), t0.Add(4*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(5*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Hour))
	const why = "Meridian exited as attn restarted it; to see why, run this in a terminal: cd /Users/test/projects/x && mer resume session-" + restartRun
	if got, _ := f.Operation(op.ID); got.State != model.OperationFailed || got.Detail != why {
		t.Errorf("%+v\nwant failed: %q", got, why)
	}
	f.ofMeridian(AgentID("local", restartRun))
}

// Replied to, an agent of a harness that isn't Claude's is said to have taken
// it, or not, in its harness's words; one attn doesn't reply to is refused for
// the reason its harness gives.
func TestRepliedInItsOwnWords(t *testing.T) {
	id := AgentID("local", replyRun)
	atPrompt := func(prompts ...node.Prompt) node.Snapshot {
		return meridians(withReplyHooks(snapshot(atPromptRun()), prompts...))
	}
	for _, tt := range []struct {
		name, text string
		took       *node.Prompt
		state      model.OperationState
		says       string
		event      string
	}{
		{"taken", "yes", &node.Prompt{Hash: model.PromptHash("yes")}, model.OperationDelivered, "", "Meridian took your reply"},
		{"another", "yes", &node.Prompt{Hash: model.PromptHash("no")}, model.OperationUnconfirmed,
			"Meridian took a prompt other than this reply (was something left typed at its prompt?): look in its session", ""},
		{"an older hook", "yes", &node.Prompt{}, model.OperationUnconfirmed,
			"Meridian took a prompt, but the attn its hooks run is older than the daemon and didn't say which: look in its session", ""},
		{"unreadable", "yes", &node.Prompt{Hash: model.PromptUnreadable}, model.OperationUnconfirmed,
			"Meridian took a prompt, but attn's hook couldn't read which from what Meridian gave it: look in its session", ""},
		{"not in time", "yes", nil, model.OperationUnconfirmed, "Meridian didn't say it took it within 15s: look in its session before you send it again", ""},
		{"a command", "/compact", nil, model.OperationUnconfirmed, "Meridian doesn't say when it takes a command: look in its session", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := meridianFixture(t, allOfMeridian...)
			f.Apply(atPrompt(), t0)
			b, err := f.BeginReply(id, model.ReplyRequest{Text: tt.text, Turn: f.agent(replyRun).Turn, Command: model.IsCommand(tt.text)}, "k-1", t0.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.BeginReply(id, model.ReplyRequest{Text: "again", Turn: f.agent(replyRun).Turn}, "k-2", t0.Add(time.Second))
			refusedWith(t, "a second", err, ErrCantReply, "a reply to it is on its way already: wait for Meridian to take it")
			sent := f.typedAt(b, t0.Add(2*time.Second))
			if tt.took != nil {
				took := *tt.took
				took.At = t0.Add(2500 * time.Millisecond)
				f.Apply(atPrompt(took), t0.Add(3*time.Second))
			} else {
				f.Expire(sent.Deadline)
			}
			if op, _ := f.Operation(b.Op.ID); op.State != tt.state || op.Detail != tt.says {
				t.Errorf("%+v\nwant %s, %q", op, tt.state, tt.says)
			}
			words := f.ofMeridian(id)
			if tt.event != "" {
				contains(t, words, tt.event)
			}
		})
	}

	f := meridianFixture(t, allOfMeridian...)
	f.Apply(atPrompt(), t0)
	reply := func(text string) error {
		_, err := f.BeginReply(id, model.ReplyRequest{Text: text}, nextKey(), t0.Add(time.Second))
		return err
	}
	refusedWith(t, "a command unasked", reply("!ls"), ErrInvalid, "it begins with ! or /, which Meridian runs as one of its own: send it as a command to mean it")
	if err := reply("a\x1bb"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "Meridian") {
		t.Errorf("a control character: %v", err)
	}
	f.Apply(meridians(snapshot(atPromptRun())), t0)
	refusedWith(t, "no hooks", reply("yes"), ErrCantReply, "attn's hooks aren't installed, and they are how Meridian says it took a reply: run attn install hooks")

	modeltest.NoReplies(t)
	f = meridianFixture(t)
	f.Apply(atPrompt(), t0)
	refusedWith(t, "a harness that can't", reply("yes"), ErrCantReply,
		"attn doesn't reply to Meridian CLI agents yet: Meridian takes a prompt only from its own window; reply in its own window")
	refusedWith(t, "a command to it", reply("/new"), ErrInvalid,
		"attn doesn't reply to Meridian agents yet: Meridian takes a prompt only from its own window; reply in its own window")
}

// Ended, resumed and lost, an agent of a harness that isn't Claude's is spoken
// of in its harness's words, and picked up with its command.
func TestEndedInItsOwnWords(t *testing.T) {
	const run1 = "r-000000000001"
	id := AgentID("local", "pid:42:1")
	hosting := func(t *testing.T, hosts bool) (*fixture, node.Run) {
		t.Helper()
		f := meridianFixture(t, allOfMeridian...)
		f.hosts = hosts
		f.restart()
		if hosts {
			if err := f.BeginHosted(node.RunSpec{ID: run1, Harness: modeltest.Meridian, Dir: "/Users/test/projects/pid:42:1"}, t0); err != nil {
				t.Fatal(err)
			}
		}
		r := run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone)
		if hosts {
			r = hosted(r, run1)
		}
		f.Apply(meridians(snapshot(r)), t0)
		return f, r
	}

	f, r := hosting(t, true)
	working := r
	working.Activity, working.Because = model.ActivityRunning, ""
	f.Apply(meridians(snapshot(working)), t0.Add(time.Second))
	_, err := f.Act(id, model.ActionDone, model.ActionRequest{}, nextKey(), t0.Add(time.Second))
	var refusal *Refusal
	if !errors.As(err, &refusal) || !errors.Is(err, ErrWorking) || refusal.Harness != modeltest.Meridian {
		t.Errorf("done as it works: %+v; want ErrWorking of Meridian", refusal)
	}
	f.Apply(meridians(snapshot(r)), t0.Add(time.Second))
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(2*time.Second))
	_, err = f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessKeep}, nextKey(), t0.Add(2*time.Second))
	refusedWith(t, "kept as attn ends it", err, ErrEnding, "attn is ending its Meridian already, as you archived it: it can't be left running")
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(3*time.Second))
	resume := func(at time.Time) error {
		_, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), at)
		return err
	}
	if err := resume(t0.Add(4 * time.Second)); err == nil || !strings.Contains(err.Error(), "Meridian") {
		t.Errorf("resumed as it exits: %v", err)
	} else {
		modeltest.NoClaude(t, err.Error())
	}
	f.judgeThrough("local", node.Hosting{Server: server1}, t0.Add(3*time.Second), t0.Add(3*time.Second+exitWait))
	if err := resume(t0.Add(3*time.Second + exitWait)); err == nil || !strings.Contains(err.Error(), "Meridian") {
		t.Errorf("resumed once it should have exited: %v", err)
	}
	f.Apply(meridians(snapshot()), t0.Add(time.Hour))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Hour))
	for _, want := range []string{"the Meridian attn ended as you archived its agent hasn't exited", "the Meridian attn ended that hadn't exited has"} {
		if !strings.Contains(f.logs.String(), want) {
			t.Errorf("the log lacks %q", want)
		}
	}
	f.ofMeridian(id)
	res, ok, err := f.BeginResume(id, nextKey(), t0.Add(time.Hour))
	if err != nil || !ok || res.Harness != modeltest.Meridian {
		t.Fatalf("BeginResume = %+v, %v, %v", res, ok, err)
	}
	const why = "Meridian exited as it resumed it; to see why, run this in a terminal: cd /Users/test/projects/pid:42:1 && mer resume session-pid:42:1"
	if got := f.WhyExited(res.Harness, res.Dir, res.Session, false); got != why {
		t.Errorf("WhyExited = %q\nwant %q", got, why)
	}
	f.ResumeFailed(res.Op.ID, Reason{Cause: CauseExited, Text: why}, t0.Add(time.Hour+time.Second))
	contains(t, f.ofMeridian(id), "attn couldn't resume its conversation: "+why)

	yoursAlone, _ := hosting(t, false)
	_, err = yoursAlone.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second))
	refusedWith(t, "ended, yours", err, ErrCantEnd, "attn never ends a Meridian it didn't start: “title pid:42:1” runs in a terminal of yours")
	yoursAlone.act("pid:42:1", model.ActionPark, model.ActionRequest{}, t0.Add(time.Second))
	yoursAlone.Apply(meridians(snapshot()), t0.Add(2*time.Second))
	_, err = yoursAlone.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(3*time.Second))
	refusedWith(t, "resumed where attn starts none", err, ErrEnded, "its process has ended, and attn can't start Meridian here; to pick it up, run this in a terminal: "+
		"cd /Users/test/projects/pid:42:1 && mer resume session-pid:42:1")
}

// Resumed in the moment after the process attn ended is gone and before its run
// is judged ended, an agent is refused in its own harness's words, though the
// board no longer has it.
func TestResumedBeforeItsRunIsJudgedEnded(t *testing.T) {
	const run1 = "r-000000000001"
	for _, tt := range []struct {
		name   string
		start  func(t *testing.T) (*fixture, node.Run)
		health node.Health
	}{
		{"Codex", func(t *testing.T) (*fixture, node.Run) {
			f := codexFixture(t)
			return f, hostedCodex(t, f, run1, model.ActivityNeedsYou)
		}, codexObserved},
		{"OpenCode", func(t *testing.T) (*fixture, node.Run) {
			f := openCodeFixture(t)
			return f, hostedOpenCode(t, f, run1, "ses_a", model.ActivityNeedsYou)
		}, openCodeObserved},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, r := tt.start(t)
			r.Because = model.BecauseTurnDone
			f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: tt.health}, t0)
			f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{run1}}, t0)
			f.act(r.Key, model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
			f.Apply(node.Snapshot{Health: tt.health}, t0.Add(2*time.Second))
			id := AgentID("local", r.Key)
			if _, on := f.agents[id]; on || !f.Stopping(run1) {
				t.Fatalf("followed %t, stopping %t; want it gone, its run still to be judged", on, f.Stopping(run1))
			}
			want := "attn is ending its " + tt.name + ", as you archived it: try again in a moment"
			if _, _, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Second)); !errors.Is(err, ErrCantResume) || err.Error() != want {
				t.Errorf("resume: %v\nwant %q", err, want)
			}
		})
	}
}

// An agent lost with attn's tmux whose harness gave it no conversation says so
// of its own harness.
func TestLostWithNoConversationInItsOwnWords(t *testing.T) {
	const run1 = "r-000000000001"
	f := meridianFixture(t, allOfMeridian...)
	if err := f.BeginHosted(node.RunSpec{ID: run1, Harness: modeltest.Meridian, Dir: "/Users/test/projects/x"}, t0); err != nil {
		t.Fatal(err)
	}
	f.Apply(meridians(snapshot(hosted(withSession(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone), ""), run1))), t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{run1}}, t0)
	f.Apply(meridians(snapshot()), t0.Add(time.Minute))
	f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute))
	if a := f.agent("pid:42:1"); a.Detail != "couldn't resume: Meridian never gave it a conversation to resume" {
		t.Errorf("its card: %q", a.Detail)
	}
	f.ofMeridian(AgentID("local", "pid:42:1"))
}

// An ended agent of a harness attn doesn't know the command of is told the way
// to its folder, never that a cd picks it up.
func TestPickingUpAHarnessAttnDoesntKnow(t *testing.T) {
	v := model.Agent{Harness: pi, SessionID: "s-1", Cwd: "/Users/test/projects/x", Host: "box"}
	const want = "; to go to its folder, run this in a terminal"
	if got := endedRefusal(v); got != "its process has ended, and attn can't start pi on box"+want+" there: cd /Users/test/projects/x" {
		t.Errorf("where a host can't start it: %q", got)
	}
	if got := remoteResume(agent{rec: store.Agent{Host: "box"}}, v); got != "it ran on box, which isn't answering now"+want+" on box: cd /Users/test/projects/x" {
		t.Errorf("on a host: %q", got)
	}
	v.Host = model.HostLocal
	if got := endedRefusal(v); got != "its process has ended, and attn can't start pi here"+want+": cd /Users/test/projects/x" {
		t.Errorf("here: %q", got)
	}
}

// What became of a reply, a move or a restart names the agent's harness as it
// names Claude.
func TestSummariesNameTheHarness(t *testing.T) {
	for _, typ := range []string{
		store.EventReplySent, store.EventReplyDelivered, store.EventReplyUnconfirmed, store.EventReplyFailed,
		store.EventMoveAsked, store.EventMoved, store.EventMoveFailed, store.EventMoveSkipped,
		store.EventRestartAsked, store.EventRestarted, store.EventRestartFailed, store.EventRestartSkipped,
		store.EventRunEnded, store.EventResumed, store.EventResumeFailed,
	} {
		for _, payload := range []string{`{}`, `{"save":true,"version":"2","detail":"x"}`, `{"command":true}`, `{"prompt":"save"}`} {
			e := store.Event{Type: typ, Payload: []byte(payload)}
			modeltest.NoClaude(t, summary(e, modeltest.Meridian))
			if got, want := summary(e, modeltest.Meridian), strings.ReplaceAll(summary(e, model.HarnessClaude), "Claude", "Meridian"); got != want {
				t.Errorf("%s %s: %q, want %q", typ, payload, got, want)
			}
		}
	}
}

// Claude's words, which the tests here otherwise take from the reasons
// themselves. The save prompt's matter most: a reply's hash confirms it was
// taken, across an upgrade of attn too.
func TestClaudesWords(t *testing.T) {
	claude := model.HarnessWordsOf(model.HarnessClaude)
	for got, want := range map[string]string{
		claudes(whyTimedOut):   "Claude didn't say it took it within 15s: look in its session before you send it again",
		claudes(whyCommand):    "Claude doesn't say when it takes a command: look in its session",
		claudes(whyAnother):    "Claude took a prompt other than this reply (was something left typed at its prompt?): look in its session",
		claudes(whyOldHook):    "Claude took a prompt, but the attn its hooks run is older than the daemon and didn't say which: look in its session",
		claudes(whyUnreadable): "Claude took a prompt, but attn's hook couldn't read which from what Claude gave it: look in its session",
		claudes(whyEnded):      "its process ended before Claude took it",

		claudes(waitsReply):       "Claude to take your reply",
		claudes(waitsHooks):       "attn's hooks, which say when Claude took the save prompt",
		claudes(waitsSave):        "Claude to take the save prompt",
		claudes(whyHarnessEnded):  "its Claude ended before attn restarted it",
		claudes(whyLeft):          "the daemon stopped before it ended its Claude: nothing changed, so restart it again",
		claudes(whyRestartExited): "Claude exited as attn restarted it",
		claudes(whyRestartOutlived): "the Claude attn hung up took longer to exit than attn waits for it, so attn didn't start it again: " +
			"resume brings it back",
		claudes(whyNoHooks):    "attn's hooks aren't installed, and they are how Claude says it took the save prompt: run attn install hooks, or restart it without saving",
		whyNoInstalled(claude): "attn can't tell which Claude is installed: the claude it starts agents with isn't one whose install names its version",

		claudes(whyMoveEnded): "its Claude ended before attn moved it",
		claudes(whyMoveOutlived): "the Claude attn ended to move it took longer to exit than attn waits for it, so attn didn't start it again: " +
			"resume brings it back",
		claudes(moveNotExited): "the Claude attn ended in your tab hasn't exited, so attn starts nothing",

		claudes(whyNoConversation): "Claude never gave it a conversation to resume",
		claudesPrompt: "attn will restart this session on a newer Claude Code in a moment: it ends this Claude and " +
			"resumes this conversation, which is kept, in a new one. Before that, save to your memory or notes anything " +
			"you'd want after the restart that isn't written down yet, such as where you are and what's next. " +
			"Don't start any other work. Once it's saved, stop.",
	} {
		if got != want {
			t.Errorf("%q\nwant %q", got, want)
		}
	}
}
