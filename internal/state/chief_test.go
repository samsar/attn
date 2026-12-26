package state

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// The desk's run and the recipe it was started with, for tests.
const deskRun = "r-00000000c41e"

var deskArgs = []string{"--restricted", "--name", "chief"}

// chiefFixture returns a fixture whose node starts runs, with the chief's
// home in a test folder and the desk running there waiting on you, beside an
// ordinary running agent; it returns the desk's run.
func chiefFixture(t *testing.T) (*fixture, node.Run) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "chief")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, chiefHome: home}
	f.restart()
	if err := f.BeginChief(node.RunSpec{ID: deskRun, Harness: "claude", Args: deskArgs}, nil, t0); err != nil {
		t.Fatal(err)
	}
	desk := deskOf(home, model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(snapshot(desk, run("pid:43:1", model.ActivityRunning, "")), t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{deskRun}}, t0)
	return f, desk
}

// deskOf returns the desk's run in home, with activity a and reason b.
func deskOf(home string, a model.Activity, b model.Because) node.Run {
	r := hosted(run("pid:42:1", a, b), deskRun)
	r.Cwd, r.Version = home, "2.1.200"
	return r
}

// The desk is beside the board: on no column, count or Archived list, and
// not among the agents, the changes or the agents behind the installed
// Claude. The state says where it is, running or not, including after a
// daemon restart.
func TestChiefIsBesideTheBoard(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(node.Snapshot{Runs: []node.Run{desk, run("pid:43:1", model.ActivityRunning, "")},
		Health: withClaude(healthy, func(c *node.HarnessHealth) { c.Version = "2.1.304" })}, t0.Add(time.Second))
	id, other := AgentID("local", "pid:42:1"), AgentID("local", "pid:43:1")
	b := f.Board("")
	if b.Counts.NeedsYou != 0 || b.Counts.Running != 1 || b.Behind != 0 {
		t.Errorf("counts %+v, behind %d: want the ordinary agent alone", b.Counts, b.Behind)
	}
	for _, c := range b.Columns {
		for _, a := range c.Rows {
			if a.ID == id {
				t.Errorf("the desk is in column %s", c.ID)
			}
		}
	}
	if agents := f.Agents().Agents; len(agents) != 1 || agents[0].ID != other {
		t.Errorf("agents %v, want the ordinary agent alone", agents)
	}
	if c, err := f.Changes(0, time.Time{}, MaxChanges); err != nil || len(c.Agents) != 1 || c.Agents[0].Agent != other {
		t.Errorf("changes %+v, %v: want the ordinary agent's alone", c, err)
	}
	d, err := f.Chief()
	if err != nil || d.Run == nil || d.Run.ID != deskRun || d.Desk == nil || d.Desk.ID != id || d.Desk.State != model.StateNeedsYou {
		t.Fatalf("the desk running: %+v, %v", d, err)
	}
	if detail, err := f.Agent(id); err != nil || detail.Agent.ID != id {
		t.Errorf("the desk's own view: %+v, %v", detail, err)
	}

	// Its Claude exits: ended, it still stays off Archived.
	f.Apply(snapshot(run("pid:43:1", model.ActivityRunning, "")), t0.Add(time.Minute))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Minute))
	if v, err := f.Archived("", nil); err != nil || v.Total != 0 {
		t.Errorf("archived %+v, %v: want none", v, err)
	}
	d, err = f.Chief()
	if err != nil || d.Run != nil || d.Desk == nil || d.Desk.ID != id || d.Desk.Activity != model.ActivityEnded {
		t.Errorf("the desk ended: %+v, %v", d, err)
	}

	f.restart()
	f.Apply(snapshot(run("pid:43:1", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	if d, err := f.Chief(); err != nil || d.Desk == nil || d.Desk.ID != id {
		t.Errorf("after a restart: %+v, %v", d, err)
	}
	if v, err := f.Archived("", nil); err != nil || v.Total != 0 {
		t.Errorf("archived after a restart %+v, %v: want none", v, err)
	}
}

// Before any desk has run there is none, and a starting one Claude hasn't
// listed yet is only its run.
func TestChiefBeforeItRuns(t *testing.T) {
	home := filepath.Join(t.TempDir(), "chief")
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, chiefHome: home}
	f.restart()
	if d, err := f.Chief(); err != nil || d.Run != nil || d.Desk != nil {
		t.Errorf("before any: %+v, %v", d, err)
	}
	if err := f.BeginChief(node.RunSpec{ID: deskRun, Harness: "claude", Args: deskArgs}, nil, t0); err != nil {
		t.Fatal(err)
	}
	if d, err := f.Chief(); err != nil || d.Run == nil || d.Run.ID != deskRun || d.Run.Dir != home || d.Desk != nil {
		t.Errorf("starting: %+v, %v", d, err)
	}
}

// The chief's home, whether by its path, a link to it, or its path in other
// case on a case-insensitive volume, is attn chief's alone: attn new is
// refused there.
func TestChiefsHomeRefusedToAttnNew(t *testing.T) {
	f, _ := chiefFixture(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(f.chiefHome, link); err != nil {
		t.Fatal(err)
	}
	dirs := []string{f.chiefHome, f.chiefHome + "/", link}
	if upper := filepath.Join(filepath.Dir(f.chiefHome), "CHIEF"); f.ChiefFolder(upper) {
		dirs = append(dirs, upper)
	} else if _, err := os.Stat(upper); err == nil {
		t.Errorf("%s, the home in other case, isn't the chief's folder", upper)
	}
	for _, dir := range dirs {
		err := f.BeginHosted(node.RunSpec{ID: "r-000000000077", Harness: "claude", Dir: dir}, t0)
		if !errors.Is(err, ErrChiefHome) || !strings.Contains(err.Error(), "attn chief starts the chief") {
			t.Errorf("attn new in %s: %v, want ErrChiefHome", dir, err)
		}
	}
	if err := f.BeginHosted(node.RunSpec{ID: "r-000000000078", Harness: "claude", Dir: "/Users/test/projects/other"}, t0); err != nil {
		t.Errorf("attn new elsewhere: %v", err)
	}
}

// A claude you start in the chief's home yourself is an ordinary agent on the
// board, but attn neither moves nor resumes it, since its folder is the
// chief's home.
func TestYourClaudeInTheChiefsHome(t *testing.T) {
	f, desk := chiefFixture(t)
	yours := run("pid:50:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	yours.Cwd = f.chiefHome
	f.Apply(snapshot(desk, yours), t0.Add(time.Second))
	id := AgentID("local", "pid:50:1")
	if !slices.Contains(f.column(model.ColumnNeedsYou), id) {
		t.Fatalf("yours isn't on the board: %v", f.column(model.ColumnNeedsYou))
	}
	if _, _, err := f.BeginMove(id, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantMove) || err.Error() != WhyInChiefHome {
		t.Errorf("a move: %v, want %q", err, WhyInChiefHome)
	}
	f.act("pid:50:1", model.ActionDone, model.ActionRequest{}, t0.Add(3*time.Second))
	f.Apply(snapshot(desk), t0.Add(time.Minute))
	if _, _, err := f.BeginResume(id, nextKey(), t0.Add(2*time.Minute)); !errors.Is(err, ErrCantResume) || err.Error() != WhyInChiefHome {
		t.Errorf("a resume: %v, want %q", err, WhyInChiefHome)
	}
	if a := f.archivedAgent(id); a.ID != id {
		t.Errorf("yours, ended, isn't in Archived")
	}
}

// The desk's own resume belongs to attn chief: resume refuses it, and
// resuming the chief resumes its conversation in its home, refusing an agent
// that isn't the desk.
func TestChiefResume(t *testing.T) {
	f, _ := chiefFixture(t)
	id, other := AgentID("local", "pid:42:1"), AgentID("local", "pid:43:1")
	f.Apply(snapshot(run("pid:43:1", model.ActivityRunning, "")), t0.Add(time.Minute))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Minute))
	if _, _, err := f.BeginResume(id, nextKey(), t0.Add(2*time.Minute)); !errors.Is(err, ErrCantResume) || err.Error() != whyChiefsDesk {
		t.Errorf("resume of the desk: %v, want %q", err, whyChiefsDesk)
	}
	if _, _, err := f.BeginChiefResume(other, nextKey(), t0.Add(2*time.Minute)); !errors.Is(err, ErrCantResume) || err.Error() != whyNotChief {
		t.Errorf("resume of another as the chief: %v, want %q", err, whyNotChief)
	}
	res, ok, err := f.BeginChiefResume(id, "k-chief", t0.Add(2*time.Minute))
	if err != nil || !ok || !res.New || res.Dir != f.chiefHome || res.Session != "session-pid:42:1" || !slices.Equal(res.Args, deskArgs) {
		t.Fatalf("the chief's resume: %+v, %v, %v", res, ok, err)
	}
	if d, err := f.Chief(); err != nil || d.Run == nil || d.Run.ID != RunID("k-chief") || d.Desk == nil || d.Desk.ID != id {
		t.Errorf("the desk resuming: %+v, %v", d, err)
	}
}

// The desk's Claude exits while attn's tmux still lists its pane open: its
// run's record waits for a judging, but the desk doesn't run, its agent has
// ended, and attn chief resumes it.
func TestChiefEndedAsItsPaneCloses(t *testing.T) {
	f, _ := chiefFixture(t)
	id := AgentID("local", "pid:42:1")
	f.Apply(snapshot(run("pid:43:1", model.ActivityRunning, "")), t0.Add(time.Minute))
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{deskRun}}, t0.Add(time.Minute))
	if live := f.liveHosted(); len(live) != 1 || live[0].RunID != deskRun {
		t.Fatalf("live %+v, want the desk's run, its pane open", live)
	}
	d, err := f.Chief()
	if err != nil || d.Run != nil || d.Desk == nil || d.Desk.ID != id || d.Desk.Activity != model.ActivityEnded {
		t.Errorf("the desk ended, its pane closing: %+v, %v; want it not running", d, err)
	}
	res, ok, err := f.BeginChiefResume(id, "k-chief", t0.Add(2*time.Minute))
	if err != nil || !ok || !res.New {
		t.Fatalf("the chief's resume: %+v, %v, %v", res, ok, err)
	}
	if d, err := f.Chief(); err != nil || d.Run == nil || d.Run.ID != RunID("k-chief") || d.Desk == nil || d.Desk.ID != id {
		t.Errorf("the desk resuming: %+v, %v", d, err)
	}
}

// After a reboot, with attn's tmux gone, the desk's conversation is resumed
// in its home like any lost run; the API supplies the desk's recipe.
func TestLostChiefResumed(t *testing.T) {
	f, _ := chiefFixture(t)
	f.Apply(snapshot(run("pid:43:1", model.ActivityRunning, "")), t0.Add(time.Minute))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute))
	if len(j.Resumes) != 1 || j.Resumes[0].Dir != f.chiefHome || j.Resumes[0].Session != "session-pid:42:1" || !slices.Equal(j.Resumes[0].Args, deskArgs) {
		t.Fatalf("judged %+v, want the desk resumed in its home", j)
	}
}

// For an exited resume, the reason names the command that shows why, except
// for the desk, which gets the chief's words alone: plain claude in its home
// would be an ordinary agent with all your configuration on the desk's
// conversation, and the API, which has the recipe, adds the right command.
func TestWhyExited(t *testing.T) {
	f, _ := chiefFixture(t)
	for _, tt := range []struct {
		harness, dir string
		fresh        bool
		want         string
	}{
		{"claude", f.chiefHome, false, "the chief's Claude exited as it resumed its conversation"},
		{"claude", f.chiefHome + "/", true, "the chief's Claude exited as it began its conversation again"},
		{"claude", "/Users/test/projects/x", false, "Claude exited as it resumed it; to see why, run this in a terminal: cd /Users/test/projects/x && claude --resume s-1"},
		{"", "/Users/test/projects/x", true, "Claude exited as it started it again; to see why, run this in a terminal: cd /Users/test/projects/x && claude --session-id s-1"},
		{"opencode", "/Users/test/projects/x", false, "OpenCode exited as it resumed it; to see why, run this in a terminal: cd /Users/test/projects/x && opencode --session s-1"},
		{"opencode", "/Users/test/projects/x", true, "OpenCode exited as it resumed it; to see why, run this in a terminal: cd /Users/test/projects/x && opencode --session s-1"},
	} {
		if got := f.WhyExited(tt.harness, tt.dir, "s-1", tt.fresh); got != tt.want {
			t.Errorf("WhyExited(%s, fresh %v) = %q, want %q", tt.dir, tt.fresh, got, tt.want)
		}
	}
}

// attn doesn't restart the desk onto a new version, nor count it among the
// hosted agents behind.
func TestChiefNotRestarted(t *testing.T) {
	f, desk := chiefFixture(t)
	f.Apply(node.Snapshot{Runs: []node.Run{desk, run("pid:43:1", model.ActivityRunning, "")},
		Health: withClaude(healthy, func(c *node.HarnessHealth) { c.Version = "2.1.304" })}, t0.Add(time.Second))
	_, _, err := f.BeginRestart(AgentID("local", "pid:42:1"), model.RestartRequest{NoSave: true}, nextKey(), t0.Add(2*time.Second))
	if !errors.Is(err, ErrCantRestart) || !strings.Contains(err.Error(), "the chief of staff's desk") {
		t.Errorf("a restart of the desk: %v", err)
	}
	if _, err := f.RestartAll(model.RestartRequest{NoSave: true}, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantRestart) {
		t.Errorf("restart all, the desk the only one behind: %v, want refused", err)
	}
}
