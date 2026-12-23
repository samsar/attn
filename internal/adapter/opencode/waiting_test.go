package opencode

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

const waitingFolder = "/private/tmp/proj-w"

// tuiWaits has the TUI key report, from its home screen, that it waits to
// begin session in folder.
func tuiWaits(a *Adapter, key, session, folder string, at time.Time) {
	a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: at, Version: "2.5.1",
		Waiting: &model.HookWaiting{SessionID: session, Folder: folder}}, key))
}

// A TUI waiting on its home screen to begin a session the database doesn't
// hold yet shows it as a run: in the TUI, on its screen, turn done since it
// began to wait, untitled, in its folder. Once the first prompt writes the
// session's row and the TUI shows it, it is the same run, read from the
// database; then it ends with its TUI as any run does.
func TestAWaitingRun(t *testing.T) {
	path, db := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	began := time.UnixMilli(1_792_600_000_000)
	tuiWaits(a, tuiKey, minted, waitingFolder, began)
	r := byKey(observe(t, a).Runs)["opencode:"+minted]
	want := node.Run{
		Key: "opencode:" + minted, Harness: ID, Kind: model.KindInteractive, StartedAt: began, Cwd: waitingFolder,
		TTY: "/dev/ttys001", Terminal: model.TerminalITerm2,
		Pane:         node.Pane{Key: tuiKey, PID: 901, StartedAt: tuiStart, Screen: true},
		Conversation: node.Conversation{SessionID: minted},
		Activity:     model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done", ChangedAt: began, By: node.ByPoll, Version: "2.5.1",
	}
	spent := r.Conversation.Spent
	r.Conversation.Spent = nil
	if fmt.Sprintf("%+v", r) != fmt.Sprintf("%+v", want) || spent == nil || *spent != (model.Spent{}) {
		t.Fatalf("the run waiting to begin:\n got %+v\nwant %+v", r, want)
	}
	if !a.Shows(minted) {
		t.Error("its events wouldn't be linked")
	}

	if _, err := db.Exec(`INSERT INTO session_v2 (id, project_id, slug, directory, title, version, agent, model, cost, tokens_input, tokens_output, time_created, time_updated, time_suspended)
		VALUES (?, 'prj_fakew', 'fake-slug-w', ?, 'proj-w task', '2.5.1', 'build', '{"id":"fake-model-1","providerID":"opencode"}', 0, 0, 0, 1792600010000, 1792600010000, 1792600010000)`,
		minted, waitingFolder); err != nil {
		t.Fatal(err)
	}
	// The row is written a moment before the TUI's next report says so.
	r = byKey(observe(t, a).Runs)["opencode:"+minted]
	if r.Conversation.Title != "proj-w task" || r.Activity != model.ActivityRunning || !r.Pane.Screen {
		t.Errorf("its first prompt's row, the TUI still waiting: %+v", r)
	}
	tuiShows(a, tuiKey, minted)
	obs := observe(t, a)
	if r := byKey(obs.Runs)["opencode:"+minted]; r.Conversation.Title != "proj-w task" || r.Pane.Key != tuiKey || !r.Pane.Screen || len(obs.Exits) != 0 {
		t.Errorf("its first prompt shown: %+v, exits %v", r, obs.Exits)
	}

	// A second waiting TUI closes before any prompt: its run ends on purpose.
	tuiWaits(a, otherTUIKey, "ses_fffe5d2c3a1bZZZZZZZZZZZZZZ", waitingFolder, began)
	if _, ok := byKey(observe(t, a).Runs)["opencode:ses_fffe5d2c3a1bZZZZZZZZZZZZZZ"]; !ok {
		t.Fatal("the second TUI's run")
	}
	tuiCloses(a, otherTUIKey)
	p.end(902)
	if obs := observe(t, a); obs.Exits["opencode:ses_fffe5d2c3a1bZZZZZZZZZZZZZZ"] != model.ExitOnPurpose {
		t.Errorf("closed before a prompt: exits %v", obs.Exits)
	}
}

// A session a TUI waits on that the database holds already is the
// ordinary run; one that another TUI shows is no run of the waiting TUI's;
// and only the database's absence where a TUI waits on a session alone is
// no failure, since the session has no row yet.
func TestWaitingOnAKnownSession(t *testing.T) {
	path, _ := openCodeDB(t)
	a, _ := testAdapter(t, path, nil)
	tuiWaits(a, tuiKey, "ses_fakedone0002", "/Users/test/projects/proj-2", time.Now())
	if r := byKey(observe(t, a).Runs)["opencode:ses_fakedone0002"]; r.Conversation.Title != "proj-2 task" || r.Cwd != "/Users/test/projects/proj-2" || !r.Pane.Screen {
		t.Errorf("a session the database holds: %+v", r)
	}

	b, _ := testAdapter(t, path, nil)
	tuiShows(b, otherTUIKey, "ses_fakeroot0001", minted)
	tuiWaits(b, tuiKey, minted, waitingFolder, time.Now())
	if r, ok := byKey(observe(t, b).Runs)["opencode:"+minted]; ok {
		t.Errorf("a session another TUI shows, the database without it: %+v", r)
	}

	c, _ := testAdapter(t, filepath.Join(t.TempDir(), "opencode.db"), nil)
	tuiWaits(c, tuiKey, minted, waitingFolder, time.Now())
	obs, err := c.Observe(t.Context())
	if err != nil || len(obs.Runs) != 1 {
		t.Errorf("no database yet: %v, %v", runStrings(obs.Runs), err)
	}
}

// A TUI's waiting report holds an id of OpenCode's shape and a clean
// absolute folder, or it says nothing of what it waits on; a closing TUI
// waits on nothing.
func TestReadWaiting(t *testing.T) {
	for _, tt := range []struct {
		json string
		want *model.HookWaiting
	}{
		{`{"tabs":[],"waiting":{"session":"` + minted + `","folder":"/private/tmp/x"}}`, &model.HookWaiting{SessionID: minted, Folder: "/private/tmp/x"}},
		{`{"tabs":[],"waiting":{"session":"00000000-0000-4000-8000-0000000000a1","folder":"/private/tmp/x"}}`, nil},
		{`{"tabs":[],"waiting":{"session":"` + minted + `","folder":"tmp/x"}}`, nil},
		{`{"tabs":[],"waiting":{"session":"` + minted + `","folder":"/private/tmp/../x"}}`, nil},
		{`{"tabs":[],"waiting":{"session":"` + minted + `","folder":"/private/tmp/x\u001b[31m"}}`, nil},
		{`{"tabs":[],"closing":true,"waiting":{"session":"` + minted + `","folder":"/private/tmp/x"}}`, nil},
		{`{"tabs":[]}`, nil},
	} {
		e, ok := ReadTabs([]byte(tt.json), time.Now())
		if !ok || (e.Waiting == nil) != (tt.want == nil) || (e.Waiting != nil && *e.Waiting != *tt.want) {
			t.Errorf("%s: %+v, %v", tt.json, e.Waiting, ok)
		}
	}
}

// The run on a pane's screen is marked so; another of its tabs isn't.
func TestPaneScreen(t *testing.T) {
	path, _ := openCodeDB(t)
	a, _ := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakedone0002", "ses_fakefail0004")
	runs := byKey(observe(t, a).Runs)
	if !runs["opencode:ses_fakedone0002"].Pane.Screen || runs["opencode:ses_fakefail0004"].Pane.Screen {
		t.Errorf("tabs on: %+v, %+v", runs["opencode:ses_fakedone0002"].Pane, runs["opencode:ses_fakefail0004"].Pane)
	}
	// With tabs off, a TUI's one tab is its screen.
	b, _ := testAdapter(t, path, nil)
	tuiShows(b, tuiKey, "ses_fakefail0004")
	if r := byKey(observe(t, b).Runs)["opencode:ses_fakefail0004"]; !r.Pane.Screen || r.Tab != nil {
		t.Errorf("tabs off: %+v, tab %v", r.Pane, r.Tab)
	}
}
