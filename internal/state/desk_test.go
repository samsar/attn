package state

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// The desk's processes in tests: the one chiefFixture started on an older
// Claude, and the one a reload starts in its run.
const (
	deskKey       = "pid:42:1"
	reloadedKey   = "pid:44:2"
	deskInstalled = "2.1.304"
)

var deskID = AgentID("local", deskKey)

// deskSnap returns desk beside the ordinary agent, as a node with attn's hooks
// sees them, with installed as the installed Claude.
func deskSnap(desk node.Run, installed string) node.Snapshot {
	s := snapshot(desk, run("pid:43:1", model.ActivityRunning, ""))
	s.Health = withClaude(healthy, func(c *node.HarnessHealth) { c.Version, c.Hooks.Installed = installed, true })
	return s
}

// reloadedDesk returns the desk process a reload started in its run, on the
// installed Claude, its conversation resumed.
func reloadedDesk(home string) node.Run {
	r := withSession(hosted(run(reloadedKey, model.ActivityNeedsYou, model.BecauseTurnDone), deskRun), "session-"+deskKey)
	r.Cwd, r.Version = home, deskInstalled
	return r
}

// deskDoing returns the desk in f's home, with activity a and reason b, on the
// Claude it ran.
func (f *fixture) deskDoing(a model.Activity, b model.Because) node.Run {
	return deskOf(f.chiefHome, a, b)
}

// reloadStep returns the one due restart step, the desk's reload, failing the
// test otherwise.
func (f *fixture) reloadStep() RestartStep {
	f.t.Helper()
	step := f.step()
	if step.Desk == nil || step.Start == nil || step.Op.Agent != deskID {
		f.t.Fatalf("the step due: %+v, want the desk's reload's start", step)
	}
	return step
}

// deskEventsOf returns the desk's restart events as its Events tab words them.
func (f *fixture) deskEventsOf() []string {
	events := f.rec.eventsOf(deskID, store.EventRestartAsked, store.EventRestarted, store.EventRestartFailed, store.EventRestartSkipped)
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, summary(e, model.HarnessClaude))
	}
	return out
}

// Each cause reloads the desk at its safe point; the step carries the causes,
// build and Claude. Once the new process shows in the same run the reload has
// started, the chief's view shows it, and the next waits ReloadPause.
func TestDeskReloadsForEachCause(t *testing.T) {
	for _, tt := range []struct {
		name      string
		causes    []model.ReloadCause
		installed string
		want      []model.ReloadCause
		words     string
	}{
		{"attn's build", []model.ReloadCause{model.ReloadBuild}, "2.1.200", []model.ReloadCause{model.ReloadBuild}, "attn's build changed"},
		{"its prompt", []model.ReloadCause{model.ReloadPrompt}, "2.1.200", []model.ReloadCause{model.ReloadPrompt}, "its prompt changed"},
		{"its recipe", []model.ReloadCause{model.ReloadRecipe}, "2.1.200", []model.ReloadCause{model.ReloadRecipe}, "its recipe changed"},
		{"a newer Claude", nil, deskInstalled, []model.ReloadCause{model.ReloadClaude}, "a newer Claude is installed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, desk := chiefFixture(t)
			f.Apply(deskSnap(desk, tt.installed), t0.Add(time.Second))
			f.ReloadDesk(tt.causes, "v2", t0.Add(2*time.Second))
			step := f.reloadStep()
			if !slices.Equal(step.Desk.Causes, tt.want) || step.Op.Kind != model.OperationRestart || step.Op.Save {
				t.Fatalf("the step: %+v, desk %+v; want a restart without saving, causes %v", step.Op, step.Desk, tt.want)
			}
			if slices.Contains(tt.want, model.ReloadBuild) && step.Desk.Build != "v2" {
				t.Errorf("onto build %q, want v2", step.Desk.Build)
			}
			if step.Desk.Claude != tt.installed {
				t.Errorf("onto Claude %q, want the one installed, %s", step.Desk.Claude, tt.installed)
			}
			if _, _, ok := f.BeginStart(step.Op.ID, t0.Add(3*time.Second)); !ok {
				t.Fatal("BeginStart: the desk is at its safe point, and isn't to end its Claude")
			}
			f.Apply(deskSnap(reloadedDesk(f.chiefHome), tt.installed), t0.Add(4*time.Second))
			op := f.StartTaken(step.Op.ID, nil, t0.Add(4*time.Second))
			if op.State != model.OperationStarted {
				t.Fatalf("the reload: %+v, want started", op)
			}
			d, err := f.Chief()
			if err != nil || d.Desk == nil || d.Desk.ID != deskID || d.Run == nil || d.Run.ID != deskRun {
				t.Errorf("the desk after: %+v, %v; want the same agent in the same run", d, err)
			}
			l := f.DeskLifecycle(t0.Add(5 * time.Second))
			if l == nil || l.Reload.Waiting != nil || l.Reload.Last == nil || l.Reload.Last.State != model.OperationStarted ||
				!slices.Equal(l.Reload.Last.Causes, tt.want) {
				t.Errorf("the lifecycle after: %+v", l)
			}
			want := []string{"attn asked to reload the desk once it can: " + tt.words,
				"attn reloaded the desk (" + tt.words + "): its conversation resumed in the same run"}
			if got := f.deskEventsOf(); !slices.Equal(got, want) {
				t.Errorf("its events %q\nwant %q", got, want)
			}

			// The next waits ReloadPause unless you ask.
			f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v3", t0.Add(time.Minute))
			f.noStep("a reload a minute after the last")
			if l := f.DeskLifecycle(t0.Add(time.Minute)); l.Reload.Waiting != nil {
				t.Errorf("a reload waiting a minute after the last: %+v", l.Reload.Waiting)
			}
			f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v3", t0.Add(5*time.Second+ReloadPause))
			if step := f.reloadStep(); !slices.Equal(step.Desk.Causes, []model.ReloadCause{model.ReloadBuild}) {
				t.Errorf("the next reload, past the pause: %+v", step.Desk)
			}
		})
	}
}

// Causes arriving while a reload waits join it: one reload takes them all, with
// the build the last one reported.
func TestDeskReloadJoinsCauses(t *testing.T) {
	f, _ := chiefFixture(t)
	working := f.deskDoing(model.ActivityRunning, "")
	f.Apply(deskSnap(working, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", t0.Add(2*time.Second))
	f.noStep("a reload while its turn runs")
	f.Apply(deskSnap(working, deskInstalled), t0.Add(3*time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v3", t0.Add(3*time.Second))
	l := f.DeskLifecycle(t0.Add(3 * time.Second))
	want := []model.ReloadCause{model.ReloadBuild, model.ReloadClaude, model.ReloadPrompt}
	if l.Reload.Waiting == nil || !slices.Equal(l.Reload.Waiting.Causes, want) || l.Reload.Waiting.Build != "v3" ||
		l.Reload.Waiting.Claude != deskInstalled || l.Reload.Waiting.Waits != waitsTurn {
		t.Fatalf("the reload waiting: %+v", l.Reload.Waiting)
	}
	f.Apply(deskSnap(f.deskDoing(model.ActivityNeedsYou, model.BecauseTurnDone), deskInstalled), t0.Add(4*time.Second))
	f.ReloadDesk(nil, "v3", t0.Add(4*time.Second))
	if step := f.reloadStep(); !slices.Equal(step.Desk.Causes, want) || step.Desk.Build != "v3" {
		t.Errorf("the one reload: %+v", step.Desk)
	}
	if asked := f.rec.eventsOf(deskID, store.EventRestartAsked); len(asked) != 1 {
		t.Errorf("%d reloads asked, want one", len(asked))
	}
}

// The desk's safe point is a restart's, a never-prompted desk counting as at
// its prompt: it waits out a running turn, an open question and a reply on its
// way, and goes once there is none.
func TestDeskReloadSafePoint(t *testing.T) {
	for _, tt := range []struct {
		name  string
		doing func(home string) node.Run
		waits string
	}{
		{"never prompted", func(home string) node.Run { return deskOf(home, model.ActivityNeedsYou, "") }, ""},
		{"its turn done", func(home string) node.Run { return deskOf(home, model.ActivityNeedsYou, model.BecauseTurnDone) }, ""},
		{"a turn running", func(home string) node.Run { return deskOf(home, model.ActivityRunning, "") }, waitsTurn},
		{"a question open", func(home string) node.Run { return deskOf(home, model.ActivityNeedsYou, model.BecauseQuestion) }, waitsYou},
		{"an approval open", func(home string) node.Run { return deskOf(home, model.ActivityNeedsYou, model.BecauseApproval) }, waitsYou},
		{"attn unable to tell", func(home string) node.Run { return deskOf(home, model.ActivityUnknown, "") }, waitsUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := chiefFixture(t)
			f.Apply(deskSnap(tt.doing(f.chiefHome), "2.1.200"), t0.Add(time.Second))
			f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
			l := f.DeskLifecycle(t0.Add(2 * time.Second))
			if l == nil || l.Reload.Waiting == nil || l.Reload.Waiting.Waits != tt.waits {
				t.Fatalf("the reload waiting: %+v, want it to wait for %q", l, tt.waits)
			}
			if tt.waits != "" {
				f.noStep("a reload not at its safe point")
				return
			}
			f.reloadStep()
		})
	}
}

// A reply of yours on its way to the desk holds its reload until Claude takes
// it, as for a restart.
func TestDeskReloadWaitsForAReply(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(deskSnap(desk, "2.1.200"), t0.Add(time.Second))
	d, err := f.Agent(deskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.BeginReply(deskID, model.ReplyRequest{Text: "hello chief", Turn: d.Agent.Turn}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
	if l := f.DeskLifecycle(t0.Add(2 * time.Second)); l.Reload.Waiting == nil || l.Reload.Waiting.Waits != claudes(waitsReply) {
		t.Fatalf("a reload with a reply on its way: %+v", l.Reload.Waiting)
	}
	f.noStep("a reload with a reply on its way")
}

// While a terminal shows the desk, a reload waits until it is left or keys go
// quiet for KeysQuiet. An unreadable key counts as a key now, and a read from
// an earlier look says nothing, so neither the poll nor BeginStart acts on it.
func TestDeskReloadWaitsWhileAttached(t *testing.T) {
	f, _ := chiefFixture(t)
	attached := withAttached(f.deskDoing(model.ActivityNeedsYou, model.BecauseTurnDone))
	attached.AttachedIn = model.PlaceBoard
	f.Apply(deskSnap(attached, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
	if l := f.DeskLifecycle(t0.Add(2 * time.Second)); l.Reload.Waiting == nil || l.Reload.Waiting.Waits != WaitsLeave {
		t.Fatalf("attached: %+v, want it to wait for you to leave it", l.Reload.Waiting)
	}
	f.noStep("a reload while a terminal shows the desk")
	if run, ok := f.DeskKeys(); !ok || run != deskRun {
		t.Fatalf("DeskKeys = %q, %v; want the desk's run", run, ok)
	}
	key := t0.Add(3 * time.Second)
	f.DeskKeyAt(key, key.Add(KeysQuiet-time.Second))
	f.noStep("a key within KeysQuiet")
	quiet := key.Add(KeysQuiet)
	f.DeskKeyAt(key, quiet)
	step := f.reloadStep()
	if _, _, ok := f.BeginStart(step.Op.ID, quiet); !ok {
		t.Fatal("BeginStart: the keys read just now have been quiet for KeysQuiet, and Claude isn't to end")
	}
	f.Apply(deskSnap(withAttached(reloadedDesk(f.chiefHome)), "2.1.200"), quiet.Add(2*time.Second))
	if op := f.StartTaken(step.Op.ID, nil, quiet.Add(2*time.Second)); op.State != model.OperationStarted {
		t.Fatalf("the reload, attached and quiet: %+v, want started", op)
	}

	// You type as its start comes: read again just before, the key holds
	// Claude. Quiet again by the poll's next look but read at an earlier look,
	// the keys say nothing about now: due only once read again, and not ended
	// on once another look has come since.
	f1, _ := chiefFixture(t)
	f1.Apply(deskSnap(attached, "2.1.200"), t0.Add(time.Second))
	f1.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
	f1.DeskKeyAt(key, quiet)
	step = f1.reloadStep()
	f1.DeskKeyAt(quiet, quiet)
	if _, _, ok := f1.BeginStart(step.Op.ID, quiet); ok {
		t.Fatal("BeginStart ended Claude with a key just now")
	}
	later := quiet.Add(KeysQuiet)
	f1.Apply(deskSnap(attached, "2.1.200"), later)
	f1.noStep("keys quiet by now, as read a look before")
	f1.DeskKeyAt(quiet, later)
	step = f1.reloadStep()
	f1.Apply(deskSnap(attached, "2.1.200"), later.Add(2*time.Second))
	if _, _, ok := f1.BeginStart(step.Op.ID, later.Add(2*time.Second)); ok {
		t.Fatal("BeginStart ended Claude on keys read a look before")
	}

	// Left before the keys go quiet: it goes at once.
	f2, _ := chiefFixture(t)
	f2.Apply(deskSnap(attached, "2.1.200"), t0.Add(time.Second))
	f2.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
	f2.DeskKeyAt(t0.Add(2*time.Second), t0.Add(2*time.Second))
	f2.noStep("a key just now")
	f2.Apply(deskSnap(f2.deskDoing(model.ActivityNeedsYou, model.BecauseTurnDone), "2.1.200"), t0.Add(3*time.Second))
	if _, ok := f2.DeskKeys(); ok {
		t.Error("DeskKeys asked of a desk no terminal shows")
	}
	f2.reloadStep()
}

// A failed reload isn't retried for the same causes until another comes or you
// ask; the desk runs on and the chief's view says why.
func TestDeskReloadNotTriedAgain(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(deskSnap(desk, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", t0.Add(2*time.Second))
	step := f.reloadStep()
	f.RestartFailed(step.Op.ID, Reason{Cause: "chief_refused", Text: "the chief needs Claude Code 2.1.304 or later"}, t0.Add(3*time.Second))
	l := f.DeskLifecycle(t0.Add(3 * time.Second))
	if l.Reload.Last == nil || l.Reload.Last.State != model.OperationFailed || l.Reload.Last.Why != "the chief needs Claude Code 2.1.304 or later" {
		t.Fatalf("the last reload: %+v", l.Reload.Last)
	}
	later := t0.Add(3*time.Second + ReloadPause)
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", later)
	f.noStep("the same causes again")
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt, model.ReloadBuild}, "v2", later)
	if step := f.reloadStep(); !slices.Equal(step.Desk.Causes, []model.ReloadCause{model.ReloadBuild, model.ReloadPrompt}) {
		t.Errorf("another cause come: %+v", step.Desk)
	}

	// Asking takes the same causes again and lifts the pause.
	f2, desk2 := chiefFixture(t)
	f2.Apply(deskSnap(desk2, "2.1.200"), t0.Add(time.Second))
	f2.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", t0.Add(2*time.Second))
	f2.RestartFailed(f2.reloadStep().Op.ID, Reason{Text: "no"}, t0.Add(3*time.Second))
	f2.AskDesk(t0.Add(3 * time.Second))
	f2.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", t0.Add(4*time.Second))
	f2.reloadStep()
}

// A reload whose new Claude isn't listed within DeskComesBack of the old one
// going fails, and the desk needs you, saying why.
func TestDeskReloadNotBack(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(deskSnap(desk, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
	step := f.reloadStep()
	if _, _, ok := f.BeginStart(step.Op.ID, t0.Add(3*time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	gone := deskSnap(desk, "2.1.200")
	gone.Runs = gone.Runs[1:]
	f.Apply(gone, t0.Add(4*time.Second))
	f.Apply(gone, t0.Add(4*time.Second+DeskComesBack-time.Second))
	if l := f.DeskLifecycle(t0.Add(time.Minute)); l != nil {
		t.Fatalf("the desk's Claude gone: lifecycle %+v, want none while it doesn't run", l)
	}
	if op, err := f.rec.Operation(t.Context(), step.Op.ID); err != nil || op.State != model.OperationStarting {
		t.Fatalf("before DeskComesBack: %+v, %v; want it starting still", op, err)
	}
	f.Apply(gone, t0.Add(4*time.Second+DeskComesBack))
	op, err := f.rec.Operation(t.Context(), step.Op.ID)
	if err != nil || op.State != model.OperationFailed || op.Detail != whyNotBack {
		t.Fatalf("past DeskComesBack: %+v, %v", op, err)
	}
	d, err := f.Chief()
	if err != nil || d.Desk == nil || d.Desk.Detail == "" || !strings.Contains(d.Desk.Detail, "wasn't listed again") {
		t.Errorf("the desk after: %+v, %v; want it needing you, saying why", d.Desk, err)
	}
}

// A new desk asked for while one runs waits for the running desk's safe point,
// never for the terminal showing it, since you asked; a waiting reload is
// called off for it, and none begins meanwhile.
func TestNewDeskWhileOneRuns(t *testing.T) {
	f, _ := chiefFixture(t)
	working := withAttached(f.deskDoing(model.ActivityRunning, ""))
	f.Apply(deskSnap(working, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
	waits, running := f.AskNewDesk("k-new", "", t0.Add(3*time.Second))
	if !running || waits != waitsTurn {
		t.Fatalf("AskNewDesk = %q, %v; want it waiting for its turn to end", waits, running)
	}
	if _, due := f.NewDeskDue(t0.Add(3 * time.Second)); due {
		t.Error("a new desk due while the desk works")
	}
	l := f.DeskLifecycle(t0.Add(3 * time.Second))
	if l.Reload.Waiting != nil || l.NewDesk == nil || l.NewDesk.Waits != waitsTurn || !l.NewDesk.AskedAt.Equal(t0.Add(3*time.Second)) {
		t.Errorf("the lifecycle: reload %+v, new desk %+v", l.Reload.Waiting, l.NewDesk)
	}
	if got := f.deskEventsOf(); len(got) != 2 || got[1] != "the reload was called off: "+whyNewDesk {
		t.Errorf("its events %q, want the reload called off for the new desk", got)
	}
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(4*time.Second))
	f.noStep("a reload while a new desk waits")

	// Its turn ends with a terminal still showing it: the new desk is due.
	f.Apply(deskSnap(withAttached(f.deskDoing(model.ActivityNeedsYou, model.BecauseTurnDone)), "2.1.200"), t0.Add(5*time.Second))
	change, due := f.NewDeskDue(t0.Add(5 * time.Second))
	key, desk := change.Key, change.Desk
	if !due || key != "k-new" || desk != deskID {
		t.Fatalf("NewDeskDue = %q, %q, %v", key, desk, due)
	}
	f.NewDeskEnded("k-new", "", t0.Add(6*time.Second))
	if _, due := f.NewDeskDue(t0.Add(6 * time.Second)); due {
		t.Error("a new desk still due once it began")
	}

	// One that didn't begin says why until you ask again.
	f.AskNewDesk("k-again", "", t0.Add(7*time.Second))
	f.NewDeskEnded("k-again", "the chief's Claude exited as it started", t0.Add(8*time.Second))
	if l := f.DeskLifecycle(t0.Add(8 * time.Second)); l.NewDesk == nil || l.NewDesk.Failed != "the chief's Claude exited as it started" || l.NewDesk.Waits != "" {
		t.Errorf("a new desk that didn't begin: %+v", l.NewDesk)
	}
	if _, due := f.NewDeskDue(t0.Add(8 * time.Second)); due {
		t.Error("a new desk that failed is due again")
	}
}

// Only the desk is reloaded: a hosted agent on an older Claude stays as it is,
// and restart all never includes the desk.
func TestOnlyTheDeskReloads(t *testing.T) {
	f, desk := chiefFixture(t)
	const otherKey, otherRun = "pid:45:1", "r-0000000000b1"
	if err := f.BeginHosted(node.RunSpec{ID: otherRun, Harness: "claude", Dir: "/Users/test/projects/" + otherKey}, t0); err != nil {
		t.Fatal(err)
	}
	other := hosted(run(otherKey, model.ActivityNeedsYou, model.BecauseTurnDone), otherRun)
	other.Version = older
	snap := deskSnap(desk, installed)
	snap.Runs = append(snap.Runs, other)
	f.Apply(snap, t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
	step := f.reloadStep()
	if step.Op.Agent != deskID {
		t.Errorf("the reload is of %s, want the desk", step.Op.Agent)
	}
	if a := f.agent(otherKey); a.Restart != nil {
		t.Errorf("the other agent has a restart: %+v", a.Restart)
	}
}

// A reload open when the daemon stops is taken up by the next as a desk's, its
// causes returning with the next poll's; the last ended reload is read back
// from the desk's events.
func TestDeskReloadAcrossADaemonRestart(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(deskSnap(desk, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadRecipe}, "v2", t0.Add(2*time.Second))
	f.RestartFailed(f.reloadStep().Op.ID, Reason{Text: "no"}, t0.Add(3*time.Second))
	f.AskDesk(t0.Add(3 * time.Second))
	working := f.deskDoing(model.ActivityRunning, "")
	f.Apply(deskSnap(working, "2.1.200"), t0.Add(4*time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(4*time.Second))

	f.restart()
	f.Apply(deskSnap(working, "2.1.200"), t0.Add(5*time.Second))
	l := f.DeskLifecycle(t0.Add(5 * time.Second))
	if l == nil || l.Reload.Last == nil || l.Reload.Last.State != model.OperationFailed || !slices.Equal(l.Reload.Last.Causes, []model.ReloadCause{model.ReloadRecipe}) {
		t.Fatalf("the last reload, read back: %+v", l)
	}
	if l.Reload.Waiting == nil || l.Reload.Waiting.State != model.OperationWaiting {
		t.Fatalf("the reload taken up: %+v", l.Reload.Waiting)
	}
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v3", t0.Add(6*time.Second))
	f.Apply(deskSnap(f.deskDoing(model.ActivityNeedsYou, model.BecauseTurnDone), "2.1.200"), t0.Add(7*time.Second))
	if step := f.reloadStep(); !slices.Equal(step.Desk.Causes, []model.ReloadCause{model.ReloadBuild}) || step.Desk.Build != "v3" {
		t.Errorf("the reload taken up, at its safe point: %+v", step.Desk)
	}
	if asked := f.rec.eventsOf(deskID, store.EventRestartAsked); len(asked) != 2 {
		t.Errorf("%d reloads asked, want two: the one taken up never asked again", len(asked))
	}
}

// The lifecycle is the running desk's: its Claude and the installed one, and
// its context; none while no desk runs.
func TestDeskLifecycle(t *testing.T) {
	f, desk := chiefFixture(t)
	desk.Conversation.Context = node.Context{Tokens: 50_000, Window: 200_000}
	f.Apply(deskSnap(desk, deskInstalled), t0.Add(time.Second))
	l := f.DeskLifecycle(t0.Add(time.Second))
	if l == nil || l.Claude != "2.1.200" || l.Installed != deskInstalled || l.Context == nil || l.Context.UsedPercent != 25 {
		t.Fatalf("the lifecycle: %+v", l)
	}
	f.Apply(snapshot(run("pid:43:1", model.ActivityRunning, "")), t0.Add(2*time.Second))
	if l := f.DeskLifecycle(t0.Add(2 * time.Second)); l != nil {
		t.Errorf("no desk running: %+v", l)
	}
}

// The log records that a reload was asked with its causes, that it finished
// with its duration, and that one failed with its cause and where to see why;
// never a prompt, a path, a title or a conversation.
func TestDeskReloadLogged(t *testing.T) {
	f, desk := chiefFixture(t)
	working := f.deskDoing(model.ActivityRunning, "")
	f.Apply(deskSnap(working, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild, model.ReloadPrompt}, "v2", t0.Add(2*time.Second))
	f.Apply(deskSnap(working, "2.1.200"), t0.Add(3*time.Second))
	f.Apply(deskSnap(desk, "2.1.200"), t0.Add(4*time.Second))
	step := f.reloadStep()
	if _, _, ok := f.BeginStart(step.Op.ID, t0.Add(5*time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	f.Apply(deskSnap(reloadedDesk(f.chiefHome), "2.1.200"), t0.Add(7*time.Second))
	f.AskDesk(t0.Add(7 * time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadRecipe}, "v2", t0.Add(8*time.Second))
	f.RestartFailed(f.reloadStep().Op.ID, Reason{Cause: "exited", Text: "the chief's Claude exited; run this: cd " + f.chiefHome + " && claude --resume session-pid:42:1"}, t0.Add(9*time.Second))
	logs := f.logs.String()
	for _, want := range []string{
		`"msg":"reloading the chief's desk once it can","operation":"` + step.Op.ID + `","causes":"build,prompt"`,
		`"msg":"reloaded the chief's desk","operation":"` + step.Op.ID + `","causes":"build,prompt","took":"2s"`,
		`"msg":"couldn't reload the chief's desk"`, `"cause":"exited","shows_why":"attn chief"`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log lacks %s:\n%s", want, logs)
		}
	}
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, "reload") && (strings.Contains(line, "session-") || strings.Contains(line, f.chiefHome) || strings.Contains(line, "title ")) {
			t.Errorf("a line names a conversation, a path or a title: %s", line)
		}
	}
}

// A key read while a terminal showed the desk at its safe point says nothing
// once the desk has worked since: back at its prompt, the reload waits for a
// fresh read, never one 2 minutes old from before its turn.
func TestDeskReloadReadsKeysAfresh(t *testing.T) {
	f, _ := chiefFixture(t)
	atPrompt := withAttached(f.deskDoing(model.ActivityNeedsYou, model.BecauseTurnDone))
	working := withAttached(f.deskDoing(model.ActivityRunning, ""))
	f.Apply(deskSnap(atPrompt, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
	f.DeskKeyAt(t0.Add(2*time.Second), t0.Add(2*time.Second))
	f.noStep("a key just now")
	f.Apply(deskSnap(working, "2.1.200"), t0.Add(3*time.Second))
	if _, ok := f.DeskKeys(); ok {
		t.Error("DeskKeys asked while the desk works")
	}
	later := t0.Add(2*time.Second + KeysQuiet + time.Minute)
	f.Apply(deskSnap(atPrompt, "2.1.200"), later)
	f.noStep("back at its prompt, the key before its turn forgotten")
	if run, ok := f.DeskKeys(); !ok || run != deskRun {
		t.Fatalf("DeskKeys = %q, %v; want a key read afresh", run, ok)
	}
	f.DeskKeyAt(later.Add(-KeysQuiet), later)
	f.reloadStep()
}

// Asking for the desk counts for AskCounts: a reload asked within it waits out
// no pause and retries the last failed reload's causes; past it, it is as if
// you hadn't asked.
func TestDeskAskCounts(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(deskSnap(desk, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", t0.Add(2*time.Second))
	f.RestartFailed(f.reloadStep().Op.ID, Reason{Text: "no"}, t0.Add(3*time.Second))
	asked := t0.Add(4 * time.Second)
	f.AskDesk(asked)
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", asked.Add(AskCounts))
	f.noStep("the same causes, asked AskCounts ago")
	f.AskDesk(asked.Add(AskCounts))
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", asked.Add(AskCounts+time.Second))
	f.reloadStep()
}

// A new desk starts its own reload state, and an unbegun request is forgotten
// once the desk runs elsewhere. While both run, the new desk counts once seen;
// before that, and after its process ends, the previous one does.
func TestNewDeskBeginsItsOwnLife(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(deskSnap(desk, "2.1.200"), t0.Add(time.Second))
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", t0.Add(2*time.Second))
	f.RestartFailed(f.reloadStep().Op.ID, Reason{Text: "no"}, t0.Add(3*time.Second))
	f.AskNewDesk("k-new", "", t0.Add(4*time.Second))
	f.NewDeskEnded("k-new", "the chief's Claude exited as it started", t0.Add(5*time.Second))
	if l := f.DeskLifecycle(t0.Add(5 * time.Second)); l.Reload.Last == nil || l.NewDesk == nil || l.NewDesk.Failed == "" {
		t.Fatalf("the desk before: %+v", l)
	}

	const newKey, newRun = "pid:46:1", "r-00000000c41f"
	if err := f.BeginChief(node.RunSpec{ID: newRun, Harness: "claude", Args: deskArgs}, nil, t0.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}
	if l := f.DeskLifecycle(t0.Add(6 * time.Second)); l == nil || l.Claude != "2.1.200" {
		t.Fatalf("the new desk not seen yet: %+v, want the one before's", l)
	}
	fresh := withSession(hosted(run(newKey, model.ActivityNeedsYou, ""), newRun), "session-"+newKey)
	fresh.Cwd, fresh.Version = f.chiefHome, deskInstalled
	both := deskSnap(desk, "2.1.200")
	both.Runs = append(both.Runs, fresh)
	f.Apply(both, t0.Add(7*time.Second))
	l := f.DeskLifecycle(t0.Add(7 * time.Second))
	if l == nil || l.Claude != deskInstalled || l.Reload.Last != nil || l.NewDesk != nil {
		t.Fatalf("the new desk's lifecycle: %+v", l)
	}
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", t0.Add(8*time.Second))
	if step := f.step(); step.Desk == nil || step.Op.Agent != AgentID("local", newKey) {
		t.Errorf("the step: %+v, want the new desk's reload, the one before's pause and failed causes not its own", step)
	}

	// The new desk's process ended but its run isn't judged yet: the desk is
	// the previous one, which still runs.
	f.Apply(deskSnap(desk, "2.1.200"), t0.Add(9*time.Second))
	if l := f.DeskLifecycle(t0.Add(9 * time.Second)); l == nil || l.Claude != "2.1.200" {
		t.Errorf("the new desk's process ended: %+v, want the one before's", l)
	}
}
