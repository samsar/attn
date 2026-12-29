package opencode

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/state/statetest"
	"github.com/samsar/attn/internal/terminal/locate"
)

// The OpenCode processes the tests' plugins report from: a TUI in iTerm2,
// one in Ghostty, and a server.
var (
	tuiStart    = time.UnixMicro(1_792_400_000_000_000)
	tuiKey      = node.ProcessKey(901, tuiStart)
	otherTUIKey = node.ProcessKey(902, tuiStart)
	rexTUIKey   = node.ProcessKey(903, tuiStart)
	serverKey   = node.ProcessKey(950, tuiStart)
)

const itermSession = "00000000-0000-4000-8000-0000000000a1"

// procs is the tests' process table: each pid's start time; a pid is
// alive while listed.
type procs struct {
	mu    sync.Mutex
	start map[int]time.Time
	argv  map[int][]string
	dead  map[int]bool // ended, their parents yet to collect them
}

func (p *procs) info(pid int) (platform.Proc, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	start, ok := p.start[pid]
	if !ok {
		return platform.Proc{}, platform.ErrNoProcess
	}
	return platform.Proc{PID: pid, Start: start, Dead: p.dead[pid]}, nil
}

func (p *procs) args(pid int) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	argv, ok := p.argv[pid]
	if !ok {
		return nil, platform.ErrNoProcess
	}
	return argv, nil
}

// begin has pid be a process begun at start, whichever had it before gone.
func (p *procs) begin(pid int, start time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.start[pid] = start
}

// end makes pid's process exit.
func (p *procs) end(pid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.start, pid)
}

// die has pid's process exit without its parent collecting it.
func (p *procs) die(pid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dead = map[int]bool{pid: true}
}

// testAdapter returns an adapter over the database at path, with attn's
// plugin installed and the warmup over, and the process table it uses. If
// statements is set, it is told each statement a read runs.
func testAdapter(t *testing.T, path string, statements func(string)) (*Adapter, *procs) {
	t.Helper()
	config := t.TempDir()
	files, err := PluginFiles("/opt/test/attn")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallPlugin(config, files); err != nil {
		t.Fatal(err)
	}
	p := &procs{
		start: map[int]time.Time{901: tuiStart, 902: tuiStart, 903: tuiStart, 950: tuiStart},
		argv:  map[int][]string{950: {"/opt/homebrew/Cellar/opencode/2.1.0/bin/opencode", "serve", "--service"}},
	}
	places := map[int]locate.Place{
		901: {TTY: "/dev/ttys001", App: model.TerminalITerm2}, 902: {TTY: "/dev/ttys002", App: model.TerminalGhostty}, 903: {TTY: "/dev/ttys003", App: model.TerminalRex},
	}
	a := New(Config{
		Database:   path,
		ConfigDir:  config,
		LookPath:   func(string) (string, error) { return "/opt/homebrew/bin/opencode", nil },
		ProcInfo:   p.info,
		ProcArgs:   p.args,
		Locate:     func(pid int) (locate.Place, error) { return places[pid], nil },
		Statements: statements,
	})
	a.Take(withReporter(ServerReport(time.Now()), serverKey))
	return a, p
}

// withReporter returns e as if the process key ran its hook.
func withReporter(e model.HookEvent, key string) model.HookEvent {
	e.Ancestry = []string{key, node.ProcessKey(1, tuiStart)}
	return e
}

// tuiShows has the TUI key report sessions as its tabs, the first in front
// and on screen.
func tuiShows(a *Adapter, key string, sessions ...string) {
	e := model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Version: "2.1.0", TerminalID: itermSession}
	for i, s := range sessions {
		e.Tabs = append(e.Tabs, model.HookTab{SessionID: s, Active: i == 0})
	}
	if len(sessions) > 0 {
		e.Screen = sessions[0]
	}
	a.Take(withReporter(e, key))
}

// tuiCloses has the TUI key report that it is closing.
func tuiCloses(a *Adapter, key string) {
	a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Kind: kindClosing}, key))
}

func runStrings(runs []node.Run) []string {
	out := make([]string, len(runs))
	for i, r := range runs {
		out[i] = fmt.Sprintf("%+v", r)
	}
	return out
}

// byKey indexes runs by key.
func byKey(runs []node.Run) map[string]node.Run {
	out := map[string]node.Run{}
	for _, r := range runs {
		out[r.Key] = r
	}
	return out
}

func observe(t *testing.T, a *Adapter) harness.Observation {
	t.Helper()
	obs, err := a.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

// Each root session a live TUI shows (as a tab or on screen, a subagent on
// screen counting as its root) is a run in that TUI. Sessions no TUI shows
// (opencode run), subagents and archived sessions are not runs. Each run
// carries its folder, title, model, context, spend with its subagents,
// running subagent count, activity and tab place.
func TestWhichSessionsAreRuns(t *testing.T) {
	path, _ := openCodeDB(t)
	a, _ := testAdapter(t, path, nil)
	e := model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Version: "2.1.0", TerminalID: itermSession, Screen: "ses_fakechild0005",
		Tabs: []model.HookTab{{SessionID: "ses_fakedone0002"}, {SessionID: "ses_fakenew00005"}, {SessionID: "ses_fakearch0007"}, {SessionID: "ses_fakechild0003"}}}
	a.Take(withReporter(e, tuiKey))
	obs := observe(t, a)
	runs := byKey(obs.Runs)
	if keys := slices.Sorted(func(yield func(string) bool) {
		for k := range runs {
			if !yield(k) {
				return
			}
		}
	}); !slices.Equal(keys, []string{"opencode:ses_fakedone0002", "opencode:ses_fakenew00005", "opencode:ses_fakeroot0001"}) {
		t.Fatalf("runs %v", keys)
	}
	root := runs["opencode:ses_fakeroot0001"]
	want := node.Run{
		Key: "opencode:ses_fakeroot0001", Harness: ID, Kind: model.KindInteractive, StartedAt: time.UnixMilli(1792500000000),
		Cwd: "/Users/test/projects/proj-1", TTY: "/dev/ttys001", Terminal: model.TerminalITerm2, TerminalID: itermSession,
		Pane:         node.Pane{Key: tuiKey, PID: 901, StartedAt: tuiStart, Screen: true},
		Conversation: node.Conversation{SessionID: "ses_fakeroot0001", Title: "proj-1 task", Model: "opencode/fake-model-1", Context: node.Context{Tokens: 1590}},
		Activity:     model.ActivityRunning, Detail: "busy", ChangedAt: time.UnixMilli(1792500060000), By: node.ByPoll, Version: "2.1.0",
		Work: model.WorkCounts{Subagents: 1},
	}
	spent, tab := root.Conversation.Spent, root.Tab
	root.Conversation.Spent, root.Tab = nil, nil
	if fmt.Sprintf("%+v", root) != fmt.Sprintf("%+v", want) {
		t.Errorf("root run:\n got %+v\nwant %+v", root, want)
	}
	if want := (model.Spent{Input: 6 * 1200, Output: 6 * 340}); spent == nil || *spent != want {
		t.Errorf("what the root spent with its five subagents: %+v, want %+v", spent, want)
	}
	for key, want := range map[string]model.Tab{"opencode:ses_fakedone0002": {N: 1, Of: 4}, "opencode:ses_fakenew00005": {N: 2, Of: 4}} {
		if got := runs[key].Tab; got == nil || *got != want {
			t.Errorf("%s: tab %+v, want %+v", key, got, want)
		}
	}
	if want := (model.Tab{N: 4, Of: 4}); tab == nil || *tab != want {
		t.Errorf("the root, its subagent's session the fourth tab: tab %+v, want %+v", tab, want)
	}
	if fresh := runs["opencode:ses_fakenew00005"]; fresh.Conversation.Title != "" || fresh.Because != model.BecauseTurnDone || fresh.ChangedAt != time.UnixMilli(1792500004000) {
		t.Errorf("a session never prompted: %+v", fresh)
	}
	if obs.Path != "/opt/homebrew/bin/opencode" {
		t.Errorf("path %q", obs.Path)
	}
}

// A TUI in Rex is in the Rex pane its reports name, never in an iTerm2
// session it inherited. The ids are made up.
func TestATUIInRex(t *testing.T) {
	const pane = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"
	path, _ := openCodeDB(t)
	for _, tt := range []struct {
		said, want string
	}{
		{pane, pane},
		{itermSession, ""},
	} {
		a, _ := testAdapter(t, path, nil)
		a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), TerminalID: tt.said,
			Tabs: []model.HookTab{{SessionID: "ses_fakedone0002", Active: true}}, Screen: "ses_fakedone0002"}, rexTUIKey))
		r := byKey(observe(t, a).Runs)["opencode:ses_fakedone0002"]
		if r.Pane.Key != rexTUIKey || r.Terminal != model.TerminalRex || r.TTY != "/dev/ttys003" || r.TerminalID != tt.want {
			t.Errorf("its reports naming %q: %+v, want in Rex, in %q", tt.said, r, tt.want)
		}
	}
}

// The TUI in attn's tmux is the pane of the session on its screen, whatever TUI of
// yours has it in front too, and of no other.
func TestTheTUIAttnHostsComesFirst(t *testing.T) {
	path, _ := openCodeDB(t)
	a, _ := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakedone0002", "ses_fakefail0004")
	hosted := model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Hosted: true,
		Tabs: []model.HookTab{{SessionID: "ses_fakedone0002", Active: true}}, Screen: "ses_fakedone0002"}
	a.Take(withReporter(hosted, otherTUIKey))
	runs := byKey(observe(t, a).Runs)
	if r := runs["opencode:ses_fakedone0002"]; r.Pane.Key != otherTUIKey || !r.Pane.Screen {
		t.Errorf("the session both show: pane %+v, want attn's", r.Pane)
	}
	if r := runs["opencode:ses_fakefail0004"]; r.Pane.Key != tuiKey {
		t.Errorf("one that yours alone shows: pane %+v", r.Pane)
	}
	tuiCloses(a, otherTUIKey)
	hosted.At, hosted.Tabs, hosted.Screen = time.Now(), []model.HookTab{{SessionID: "ses_fakefail0004", Active: true}}, "ses_fakefail0004"
	a.Take(withReporter(hosted, otherTUIKey))
	if r := byKey(observe(t, a).Runs)["opencode:ses_fakedone0002"]; r.Pane.Key != tuiKey {
		t.Errorf("once attn's shows another: pane %+v, want yours", r.Pane)
	}
}

// When two TUIs show a session, its pane is the TUI where its tab is in
// front; one TUI can be the pane of several runs.
func TestTwoTUIsOneSession(t *testing.T) {
	path, _ := openCodeDB(t)
	a, _ := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakeintr0003", "ses_fakedone0002", "ses_fakefail0004")
	tuiShows(a, otherTUIKey, "ses_fakedone0002")
	runs := byKey(observe(t, a).Runs)
	if r := runs["opencode:ses_fakedone0002"]; r.Pane.Key != otherTUIKey || r.Terminal != model.TerminalGhostty || r.TerminalID != "" {
		t.Errorf("the session two TUIs show: %+v", r)
	}
	for _, s := range []string{"ses_fakeintr0003", "ses_fakefail0004"} {
		if r := runs["opencode:"+s]; r.Pane.Key != tuiKey {
			t.Errorf("%s: pane %q, want the first TUI", s, r.Pane.Key)
		}
	}
}

// A run's tab place is the first tab showing it in its pane's TUI,
// 1-based in reported order, when that TUI has more than one tab. A session
// shown on screen only (tabs off), the only tab, or a background run has no
// tab place.
func TestTabPlaces(t *testing.T) {
	path, _ := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakeintr0003", "ses_fakedone0002", "ses_fakefail0004")
	tuiShows(a, otherTUIKey, "ses_fakedone0002", "ses_fakeroot0001")
	runs := byKey(observe(t, a).Runs)
	for session, want := range map[string]model.Tab{
		"ses_fakeintr0003": {N: 1, Of: 3},
		"ses_fakefail0004": {N: 3, Of: 3},
		// In front in the second TUI, its pane, so its place is there, not
		// the first TUI's second tab.
		"ses_fakedone0002": {N: 1, Of: 2},
		"ses_fakeroot0001": {N: 2, Of: 2},
	} {
		if r := runs[RunKey(session)]; r.Tab == nil || *r.Tab != want || r.Kind != model.KindInteractive {
			t.Errorf("%s: tab %+v, kind %s; want %+v", session, r.Tab, r.Kind, want)
		}
	}

	// The first TUI's other tabs close; the second turns tabs off, showing
	// the root on screen only.
	tuiShows(a, tuiKey, "ses_fakeintr0003")
	a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Version: "2.1.0", Screen: "ses_fakeroot0001"}, otherTUIKey))
	runs = byKey(observe(t, a).Runs)
	for _, session := range []string{"ses_fakeintr0003", "ses_fakeroot0001"} {
		if r, ok := runs[RunKey(session)]; !ok || r.Tab != nil || r.Kind != model.KindInteractive {
			t.Errorf("%s: shown %v, tab %+v, kind %s; want no tab", session, ok, r.Tab, r.Kind)
		}
	}

	// The second TUI closes while the root's turn runs on in the background.
	tuiShows(a, otherTUIKey, "ses_fakedone0002", "ses_fakeroot0001")
	observe(t, a)
	tuiCloses(a, otherTUIKey)
	p.end(902)
	if bg := byKey(observe(t, a).Runs)[RunKey("ses_fakeroot0001")]; bg.Kind != model.KindBackground || bg.Tab != nil {
		t.Errorf("in the background: kind %s, tab %+v; want no tab", bg.Kind, bg.Tab)
	}
}

// A TUI whose process has ended is gone, though its parent never collects it.
func TestADeadTUIIsGone(t *testing.T) {
	path, _ := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakedone0002")
	if obs := observe(t, a); len(obs.Runs) != 1 {
		t.Fatalf("runs %v, want its session's", runStrings(obs.Runs))
	}
	tuiCloses(a, tuiKey)
	p.die(901)
	if obs := observe(t, a); len(obs.Runs) != 0 || obs.Exits["opencode:ses_fakedone0002"] != model.ExitOnPurpose {
		t.Errorf("runs %v, exits %v; want its run ended on purpose", runStrings(obs.Runs), obs.Exits)
	}
}

// A run ends on purpose when its tab closes or its TUI reports closing and
// exits. If the TUI exits silently, the run vanishes one observation after
// it was found gone. A run whose turn outlives its last TUI is a background
// run with no pane until the turn ends, then ends as its TUI left it.
func TestHowRunsEnd(t *testing.T) {
	path, db := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakedone0002", "ses_fakeroot0001")
	tuiShows(a, otherTUIKey, "ses_fakefail0004")
	observe(t, a)

	tuiShows(a, tuiKey, "ses_fakeroot0001")
	obs := observe(t, a)
	if got := obs.Exits["opencode:ses_fakedone0002"]; got != model.ExitOnPurpose {
		t.Errorf("its tab closed: exit %q", got)
	}

	tuiCloses(a, tuiKey)
	if obs := observe(t, a); len(obs.Exits) != 0 || len(obs.Runs) != 2 {
		t.Errorf("the TUI said it was closing, and lives (its plugin reloading): %+v", obs)
	}
	p.end(901)
	obs = observe(t, a)
	bg := byKey(obs.Runs)["opencode:ses_fakeroot0001"]
	if bg.Kind != model.KindBackground || bg.Pane != (node.Pane{}) || bg.TTY != "" || bg.Activity != model.ActivityRunning || bg.Version != "2.1.0" {
		t.Errorf("its turn running on after its TUI closed: %+v", bg)
	}
	if _, err := db.Exec("UPDATE session_v2 SET time_suspended = NULL, time_idle = 1792500200000, idle_outcome = 'succeeded' WHERE id = 'ses_fakeroot0001'"); err != nil {
		t.Fatal(err)
	}
	obs = observe(t, a)
	if got := obs.Exits["opencode:ses_fakeroot0001"]; got != model.ExitOnPurpose || len(obs.Runs) != 1 {
		t.Errorf("its turn ended: exit %q, runs %v", got, runStrings(obs.Runs))
	}

	p.end(902)
	if obs := observe(t, a); len(obs.Exits) != 0 || len(obs.Runs) != 1 {
		t.Errorf("its TUI found gone, a closing report maybe on its way: %+v", obs)
	}
	obs = observe(t, a)
	if got := obs.Exits["opencode:ses_fakefail0004"]; got != model.ExitVanished || len(obs.Runs) != 0 {
		t.Errorf("its TUI gone without a word: exit %q, runs %v", got, runStrings(obs.Runs))
	}
	if got := a.Reporting(); got != (model.Reporting{Servers: 1}) {
		t.Errorf("reporting %+v", got)
	}
}

// A closing report whose hook started as the TUI exited (so its ancestry is
// gone) still finds the TUI by the pid it gives and ends its sessions on
// purpose, even if an observation saw the TUI gone first. A pid no ancestry
// has named isn't trusted, and a report older than the TUI's last one is
// ignored, since the hooks race.
func TestAClosingReportAsItsTUIExits(t *testing.T) {
	path, _ := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakedone0002")
	tuiShows(a, otherTUIKey, "ses_fakefail0004")
	observe(t, a)

	stale := model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now().Add(-time.Minute), PID: 901}
	a.Take(withReporter(stale, tuiKey))
	a.Take(model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Tabs: []model.HookTab{{SessionID: "ses_fakeintr0003"}}, PID: 903})
	if obs := observe(t, a); len(obs.Runs) != 2 || len(obs.Exits) != 0 || a.Reporting().TUIs != 2 {
		t.Errorf("after a stale report and one of a pid never seen: %v, exits %v, reporting %+v", runStrings(obs.Runs), obs.Exits, a.Reporting())
	}

	closing := func(pid int) model.HookEvent {
		return model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Kind: kindClosing, Version: "2.1.0", PID: pid}
	}
	p.end(901)
	a.Take(closing(901))
	if got := observe(t, a).Exits["opencode:ses_fakedone0002"]; got != model.ExitOnPurpose {
		t.Errorf("its closing report came as it exited: exit %q", got)
	}

	p.end(902)
	if obs := observe(t, a); len(obs.Exits) != 0 {
		t.Errorf("found gone, its closing report still coming: exits %v", obs.Exits)
	}
	a.Take(closing(902))
	if got := observe(t, a).Exits["opencode:ses_fakefail0004"]; got != model.ExitOnPurpose {
		t.Errorf("its closing report came after an observation found it gone: exit %q", got)
	}
}

// Two hooks of one TUI may name it by starts a hundredth of a second apart,
// as on Linux, where each reads the start itself: it is one TUI, under the
// key it was first known by, and whichever its closing report names, its
// session ends on purpose at the first look after it exits.
func TestATUINamedByTwoStarts(t *testing.T) {
	path, _ := openCodeDB(t)
	later := node.ProcessKey(901, tuiStart.Add(10*time.Millisecond))
	for name, tt := range map[string]struct{ first, then, closes string }{
		"closing as first named":                 {tuiKey, later, tuiKey},
		"closing as named next":                  {tuiKey, later, later},
		"the later start first":                  {later, tuiKey, later},
		"the later start first, closing as next": {later, tuiKey, tuiKey},
	} {
		t.Run(name, func(t *testing.T) {
			a, p := testAdapter(t, path, nil)
			tuiShows(a, tt.first, "ses_fakedone0002")
			tuiShows(a, tt.then, "ses_fakedone0002")
			obs := observe(t, a)
			if len(obs.Runs) != 1 || obs.Runs[0].Pane.Key != tt.first || a.Reporting().TUIs != 1 {
				t.Errorf("reported twice: %v, reporting %+v; want one TUI, %s", runStrings(obs.Runs), a.Reporting(), tt.first)
			}
			tuiCloses(a, tt.closes)
			p.end(901)
			if obs := observe(t, a); len(obs.Runs) != 0 || obs.Exits["opencode:ses_fakedone0002"] != model.ExitOnPurpose {
				t.Errorf("once it exited: %v, exits %v; want its session ended on purpose", runStrings(obs.Runs), obs.Exits)
			}
		})
	}
}

// A TUI found gone at a look whose database read failed, its closing report
// still coming, is the one that report names, by whichever start: its
// session ends on purpose.
func TestAClosingReportAfterAFailedRead(t *testing.T) {
	for name, closes := range map[string]string{"as first named": tuiKey, "by another start": node.ProcessKey(901, tuiStart.Add(10*time.Millisecond))} {
		t.Run(name, func(t *testing.T) {
			path, _ := openCodeDB(t)
			a, p := testAdapter(t, path, nil)
			tuiShows(a, tuiKey, "ses_fakedone0002")
			observe(t, a)
			p.end(901)
			observe(t, a) // one more look, for its closing report
			if err := os.Rename(path, path+".aside"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Observe(t.Context()); !errors.Is(err, ErrNoDatabase) || a.Reporting().TUIs != 0 {
				t.Fatalf("the look that drops it: %v, reporting %+v; want ErrNoDatabase and no TUI", err, a.Reporting())
			}
			if err := os.Rename(path+".aside", path); err != nil {
				t.Fatal(err)
			}
			tuiCloses(a, closes)
			if got := observe(t, a).Exits["opencode:ses_fakedone0002"]; got != model.ExitOnPurpose {
				t.Errorf("its closing report came after: exit %q", got)
			}
		})
	}
}

// A TUI under a pid another had, begun past platform.StartSlack after it, is
// a TUI of its own: the first one's session ends, and its own shows.
func TestATUIUnderAPidUsedAgain(t *testing.T) {
	path, _ := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakedone0002")
	observe(t, a)
	tuiCloses(a, tuiKey)
	start := tuiStart.Add(platform.StartSlack + 10*time.Millisecond)
	p.begin(901, start)
	again := node.ProcessKey(901, start)
	tuiShows(a, again, "ses_fakefail0004")
	obs := observe(t, a)
	if len(obs.Runs) != 1 || obs.Runs[0].Key != "opencode:ses_fakefail0004" || obs.Runs[0].Pane.Key != again {
		t.Errorf("under the pid used again: %v, want ses_fakefail0004 in %s", runStrings(obs.Runs), again)
	}
	if got := obs.Exits["opencode:ses_fakedone0002"]; got != model.ExitOnPurpose {
		t.Errorf("the first one's session: exit %q", got)
	}
}

// One server named by two starts is one server, so the only one: it serves a
// session whose events none has passed. Beside a second one, it still serves
// the session whose event named it by its other start.
func TestAServerNamedByTwoStarts(t *testing.T) {
	path, _ := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	later := node.ProcessKey(950, tuiStart.Add(10*time.Millisecond))
	a.Take(withReporter(ServerReport(time.Now()), later))
	a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: EventExecutionStarted, At: time.Now(), SessionID: "ses_fakebusy0001"}, later))
	if n := a.Reporting().Servers; n != 1 {
		t.Errorf("%d servers reporting, want 1", n)
	}
	serves := func(session string) {
		t.Helper()
		if pid, start, ok := a.Server(session); !ok || pid != 950 || !start.Equal(tuiStart) {
			t.Errorf("the server of %s: %d, %s, %v; want 950 as first named", session, pid, start, ok)
		}
	}
	serves("ses_fakedone0002")
	p.begin(951, tuiStart)
	a.Take(withReporter(ServerReport(time.Now()), node.ProcessKey(951, tuiStart)))
	if n := a.Reporting().Servers; n != 2 {
		t.Errorf("%d servers reporting beside a second one, want 2", n)
	}
	serves("ses_fakebusy0001")
}

// Attn started anew, a session at work is so once the plugins have reported, or,
// with no server to run its turn, unknown until one does.
func TestAcrossAStart(t *testing.T) {
	path, _ := openCodeDB(t) // outside the bubble, where its connections outlive the test
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(tuiStart) + time.Hour) // the processes have begun
		a, p := testAdapter(t, path, nil)
		reports := func() {
			tuiShows(a, tuiKey, "ses_fakeroot0001")
			if _, err := p.info(950); err == nil {
				a.Take(withReporter(ServerReport(time.Now()), serverKey))
			}
		}
		statetest.AcrossAStart(t, statetest.Harness{Node: func() statetest.Node {
			cfg := a.cfg
			cfg.Now, cfg.Warmup = time.Now, Warmup
			cfg.Run = func(context.Context, procutil.Cmd) ([]byte, error) { return []byte("2.1.0\n"), nil }
			a = New(cfg)
			return local.New(harness.NewRegistry(a), local.Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})
		}, First: func() {
			time.Sleep(PluginBeat)
			reports()
			time.Sleep(Warmup)
		}, Lose: func() { p.end(950) }, Back: func() {
			p.begin(950, tuiStart)
			reports()
		}})
	})
}

// A server under a pid another had, begun past platform.StartSlack after it,
// is a server of its own: it serves the sessions whose events it passes, and
// the first one goes.
func TestAServerUnderAPidUsedAgain(t *testing.T) {
	path, _ := openCodeDB(t)
	a, p := testAdapter(t, path, nil) // whose 950 has reported
	start := tuiStart.Add(platform.StartSlack + 10*time.Millisecond)
	p.begin(950, start)
	again := node.ProcessKey(950, start)
	a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: EventExecutionStarted, At: time.Now(), SessionID: "ses_fakebusy0001"}, again))
	if pid, began, ok := a.Server("ses_fakebusy0001"); !ok || pid != 950 || !began.Equal(start) {
		t.Errorf("its server: %d, %s, %v; want 950 begun %s", pid, began, ok, start)
	}
	observe(t, a)
	if n := a.Reporting().Servers; n != 1 {
		t.Errorf("%d servers reporting once the first has gone, want 1", n)
	}
}

// A claim with no live server is unknown, saying the turn resumes when a
// server starts; the run's version then comes from its TUI.
func TestAClaimWithNoServer(t *testing.T) {
	path, _ := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	p.end(950)
	tuiShows(a, tuiKey, "ses_fakeroot0001")
	r := byKey(observe(t, a).Runs)["opencode:ses_fakeroot0001"]
	if r.Activity != model.ActivityUnknown || r.Detail != detailNoServer || !r.ChangedAt.IsZero() || r.Version != "2.1.0" {
		t.Errorf("claimed, no server: %+v", r)
	}
	if got := a.Reporting(); got != (model.Reporting{TUIs: 1}) {
		t.Errorf("reporting %+v", got)
	}
}

// Without attn's plugin there are no OpenCode runs; until the plugins have
// had time to report after the adapter starts, it can't say yet.
func TestWithoutThePluginAndBeforeItReports(t *testing.T) {
	path, _ := openCodeDB(t)
	a, _ := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakeroot0001")
	if _, err := UninstallPlugin(a.cfg.ConfigDir); err != nil {
		t.Fatal(err)
	}
	if obs := observe(t, a); len(obs.Runs) != 0 {
		t.Errorf("runs without the plugin: %v", runStrings(obs.Runs))
	}

	now := time.Now()
	b := New(Config{Database: path, ConfigDir: t.TempDir(), Warmup: PluginBeat, Now: func() time.Time { return now }})
	files, err := PluginFiles("/opt/test/attn")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallPlugin(b.cfg.ConfigDir, files); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Observe(t.Context()); err == nil || err.Error() != "waiting for attn's plugins in OpenCode to report, as attn has just started" {
		t.Errorf("Observe as it starts: %v, want it not yet, saying why", err)
	} else if notYet, ok := errors.AsType[*harness.NotYet](err); !ok || !notYet.Until.Equal(now.Add(PluginBeat)) {
		t.Errorf("Observe as it starts: %#v, want *harness.NotYet until a beat on", err)
	}
	now = now.Add(PluginBeat)
	if _, err := b.Observe(t.Context()); err != nil {
		t.Errorf("Observe a beat on: %v", err)
	}
}

// A plugin put in after the adapter looked and found none has no TUI from
// before to wait for: the first agent there shows at once.
func TestAPluginPutInSinceItStarted(t *testing.T) {
	path, _ := openCodeDB(t)
	now := time.Now()
	a := New(Config{Database: path, ConfigDir: t.TempDir(), Warmup: PluginBeat, Now: func() time.Time { return now }})
	observe(t, a)
	files, err := PluginFiles("/opt/test/attn")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallPlugin(a.cfg.ConfigDir, files); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if _, err := a.Observe(t.Context()); err != nil {
		t.Errorf("Observe a second in, the plugin just put in: %v", err)
	}
}

// A missing database means OpenCode has never run, unless a TUI shows
// sessions: then the look fails, naming the path, and ends no run (the runs
// go unknown as the view goes stale). A database of another shape fails.
func TestObserveOverNoDatabaseAndAnother(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "opencode.db")
	a, _ := testAdapter(t, missing, nil)
	if obs := observe(t, a); len(obs.Runs) != 0 {
		t.Errorf("runs with no database: %v", runStrings(obs.Runs))
	}
	tuiShows(a, tuiKey, "ses_fakeroot0001")
	if _, err := a.Observe(t.Context()); !errors.Is(err, ErrNoDatabase) || !strings.Contains(err.Error(), missing) {
		t.Errorf("Observe with no database, a TUI showing a session: %v, want ErrNoDatabase naming its path", err)
	}

	path, _ := openCodeDB(t)
	moved, _ := testAdapter(t, path, nil)
	tuiShows(moved, tuiKey, "ses_fakedone0002")
	observe(t, moved)
	if err := os.Rename(path, path+".aside"); err != nil {
		t.Fatal(err)
	}
	if obs, err := moved.Observe(t.Context()); !errors.Is(err, ErrNoDatabase) || len(obs.Exits) != 0 {
		t.Errorf("Observe once the database moved aside: %v, exits %v", err, obs.Exits)
	}
	if err := os.Rename(path+".aside", path); err != nil {
		t.Fatal(err)
	}
	if obs := observe(t, moved); len(obs.Runs) != 1 || len(obs.Exits) != 0 {
		t.Errorf("the database back: %v, exits %v", runStrings(obs.Runs), obs.Exits)
	}

	v1, _ := fixtureDB(t, "forbidden-2.1.0.sql")
	b, _ := testAdapter(t, v1, nil)
	if _, err := b.Observe(t.Context()); !errors.Is(err, ErrNotV2) {
		t.Errorf("Observe of OpenCode 1's: %v, want ErrNotV2", err)
	}
}

// A subagent's events go to its root's run, mapped from session.created or
// the last read. The plugins' own reports and a form no session owns are no
// run's event.
func TestTakeMapsSubagentsToTheirRoots(t *testing.T) {
	path, _ := openCodeDB(t)
	a, _ := testAdapter(t, path, nil)
	child := withReporter(model.HookEvent{V: 1, Harness: ID, Event: EventCreated, SessionID: "ses_new_child", Parent: "ses_fakeroot0001"}, serverKey)
	if _, forRun := a.Take(child); !forRun {
		t.Error("session.created is no run's event")
	}
	ask := withReporter(model.HookEvent{V: 1, Harness: ID, Event: EventPermissionAsked, SessionID: "ses_new_child"}, serverKey)
	if got, forRun := a.Take(ask); !forRun || got.SessionID != "ses_fakeroot0001" || !got.Subagent {
		t.Errorf("a new subagent's ask: %+v, %v", got, forRun)
	}
	tuiShows(a, tuiKey, "ses_fakeroot0001")
	observe(t, a)
	ask.SessionID = "ses_fakechild0005"
	if got, _ := a.Take(ask); got.SessionID != "ses_fakeroot0001" || !got.Subagent {
		t.Errorf("a subagent the database holds: %+v", got)
	}
	ask.SessionID = "ses_fakedone0002"
	if got, _ := a.Take(ask); got.SessionID != "ses_fakedone0002" || got.Subagent {
		t.Errorf("a root's own ask: %+v", got)
	}
	if _, forRun := a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: EventFormCreated, SessionID: globalSession}, serverKey)); forRun {
		t.Error("a form no session owns was a run's")
	}
	if _, forRun := a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: ReportTabs}, tuiKey)); forRun {
		t.Error("a TUI's report was a run's")
	}
}

// A session a TUI shows, its subagents, and one whose turn runs on after
// its TUI closed are shown; one no TUI shows (opencode run) isn't, so no
// run claiming its events loses nothing.
func TestShows(t *testing.T) {
	path, _ := openCodeDB(t)
	a, p := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, "ses_fakeroot0001")
	observe(t, a)
	for session, want := range map[string]bool{"ses_fakeroot0001": true, "ses_fakechild0003": true, "ses_fakedone0002": false} {
		if got := a.Shows(session); got != want {
			t.Errorf("Shows(%s) = %t, want %t", session, got, want)
		}
	}
	tuiCloses(a, tuiKey)
	p.end(901)
	observe(t, a)
	if !a.Shows("ses_fakeroot0001") {
		t.Error("a turn running on in the background isn't shown")
	}
}

// OpenCode's rules: events route by session, the database keeps no wait, it
// reports how runs end, and names what it takes off a queue.
func TestTheHarness(t *testing.T) {
	a := New(Config{})
	if a.Rules() != (harness.Rules{NamesQueued: true}) {
		t.Errorf("rules %+v", a.Rules())
	}
	if got := strings.Join(harness.Capabilities(a), ","); got != "hooks,transcripts,end,arguments,versions,served,begin,interrupt,restart,move,reply,queue" {
		t.Errorf("capabilities %s", got)
	}
	if a.ID() != model.HarnessOpenCode || a.Name() != "OpenCode" {
		t.Errorf("%s, %s", a.ID(), a.Name())
	}
}

// Matches accepts an OpenCode TUI: no command, optionally a folder.
func TestMatches(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want bool
	}{
		{[]string{"opencode"}, true},
		{[]string{"/opt/homebrew/bin/opencode", "/Users/test/projects/proj-1"}, true},
		{[]string{"opencode", "--session", "ses_fakeroot0001"}, true},
		{[]string{"opencode", "-s", "run"}, true},
		{[]string{"opencode", "-c", "--auto"}, true},
		{[]string{"/opt/homebrew/Cellar/opencode/2.1.0/bin/opencode", "serve", "--service"}, false},
		{[]string{"opencode", "run", "fake prompt"}, false},
		{[]string{"opencode", "api", "session.list"}, false},
		{[]string{"opencode", "--standalone", "mini"}, false},
		{[]string{"opencode", "-p", "run"}, true},
		{[]string{"opencode", "--prompt", "run"}, true},
		{[]string{"opencode", "--log-level", "debug"}, true},
		{[]string{"opencode", "--completions", "zsh"}, true},
		{[]string{"opencode", "machine"}, false},
		{[]string{"opencode", "update"}, false},
		{[]string{"opencode", "login"}, false},
		{[]string{"claude"}, false},
		{nil, false},
	} {
		if got := Matches(c.argv); got != c.want {
			t.Errorf("Matches(%q) = %v, want %v", c.argv, got, c.want)
		}
	}
}

// An install's version is its Homebrew Cellar folder's, found through the
// link; any other path has none.
func TestVersions(t *testing.T) {
	for path, want := range map[string]string{
		"/opt/homebrew/Cellar/opencode/2.1.0/bin/opencode":  "2.1.0",
		"/usr/local/Cellar/opencode/2.0.32/bin/opencode":    "2.0.32",
		"/opt/homebrew/Cellar/opencode/latest/bin/opencode": "",
		"/opt/homebrew/Cellar/other/2.1.0/bin/opencode":     "",
		"/Users/test/.local/bin/opencode":                   "",
	} {
		if got := VersionOfPath(path); got != want {
			t.Errorf("VersionOfPath(%s) = %q, want %q", path, got, want)
		}
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "Cellar", "opencode", "2.1.0", "bin", "opencode")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "opencode")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	if got := InstalledVersion(link); got != "2.1.0" {
		t.Errorf("through the link: %q", got)
	}
	if !V2("2.1.0") || !V2("2.0.30") || V2("1.19.3") || V2("") {
		t.Error("V2")
	}
}

// OpenCode's paths come from its own variables, else XDG's, else defaults.
func TestPaths(t *testing.T) {
	env := func(kv ...string) func(string) string {
		return func(name string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == name {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	home := "/Users/test"
	for _, c := range []struct {
		getenv           func(string) string
		database, config string
	}{
		{env(), "/Users/test/.local/share/opencode/opencode.db", "/Users/test/.config/opencode"},
		{env("XDG_DATA_HOME", "/x/data", "XDG_CONFIG_HOME", "/x/config"), "/x/data/opencode/opencode.db", "/x/config/opencode"},
		{env("XDG_DATA_HOME", "relative"), "/Users/test/.local/share/opencode/opencode.db", "/Users/test/.config/opencode"},
		{env("OPENCODE_DB", "/y/oc.db", "OPENCODE_CONFIG_DIR", "/y/config"), "/y/oc.db", "/y/config"},
		{env("OPENCODE_DB", "other.db"), "/Users/test/.local/share/opencode/other.db", "/Users/test/.config/opencode"},
		{env("OPENCODE_DB", ":memory:"), "", "/Users/test/.config/opencode"},
	} {
		if got := DatabasePath(c.getenv, home); got != c.database {
			t.Errorf("DatabasePath = %q, want %q", got, c.database)
		}
		if got := ConfigDir(c.getenv, home); got != c.config {
			t.Errorf("ConfigDir = %q, want %q", got, c.config)
		}
	}
}
