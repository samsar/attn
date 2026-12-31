package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// deskBuild is the attn build the chief fixtures' daemon runs, which starts
// their desks.
var deskBuild = model.Build{Version: "v1", Commit: "c1", Executable: model.Executable{Path: "/opt/attn/bin/attn", Device: 1, Inode: 11}}

// fakeTerminals is the terminals showing the desk: when one last had a key,
// what was asked of them, and every note told, as run then words.
type fakeTerminals struct {
	mu      sync.Mutex
	lastKey time.Time
	asked   []string
	notes   []string
	// busy is why the desk isn't at rest, and typed what attn typed there of
	// itself. empty is what Empty says, and answered when Answered was told.
	busy     error
	typed    []string
	empty    bool
	answered []time.Time
}

func (f *fakeTerminals) AtRest(context.Context, string, node.Rest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.busy
}

func (f *fakeTerminals) SendAtRest(_ context.Context, _, text string, _ node.Rest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.busy != nil {
		return f.busy
	}
	f.typed = append(f.typed, text)
	return nil
}

func (f *fakeTerminals) Empty(context.Context, string, time.Time, time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.empty, nil
}

func (f *fakeTerminals) Answered(_ context.Context, _ string, since time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answered = append(f.answered, since)
	return nil
}

// wakes is every line attn typed into the desk.
func (f *fakeTerminals) wakes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.typed)
}

func (f *fakeTerminals) LastKey(_ context.Context, run string) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, run)
	return f.lastKey, nil
}

func (f *fakeTerminals) Note(_ context.Context, run, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, run+" "+note)
	return nil
}

func (f *fakeTerminals) told() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.notes)
}

// deskFixture is a chief fixture with a desk running, started under k-desk,
// listed at its prompt, with its transcript present. Its node starts each run
// in its own process, and restarts a run in a new process in its place,
// carrying the conversation it resumes.
func deskFixture(t *testing.T) (*chiefFixture, *fakeTerminals) {
	t.Helper()
	c := newChiefFixture(t)
	terms := &fakeTerminals{}
	c.srv.opts.Terminals = terms
	c.node.transcripts = present{}
	pid := 41
	c.setStart(func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		c.node.mu.Lock()
		defer c.node.mu.Unlock()
		pid++
		r := testRun(fmt.Sprintf("pid:%d:1", pid), model.ActivityNeedsYou, model.BecauseTurnDone)
		r.Cwd, r.Terminal, r.RunID, r.Version = spec.Dir, model.TerminalTmux, spec.ID, "2.1.304"
		r.Conversation = node.Conversation{SessionID: fmt.Sprintf("00000000-0000-4000-8000-0000000000%02d", pid), Title: "chief"}
		c.node.snap.Runs = append(c.node.snap.Runs, r)
		c.node.hosting.Server, c.node.hosting.Runs = "4242@1791858682", append(c.node.hosting.Runs, spec.ID)
		return node.Started{ID: spec.ID, Key: r.Key}, nil
	})
	c.node.mu.Lock()
	c.node.restart = func(_ context.Context, spec node.RestartSpec) (node.Started, error) {
		c.node.mu.Lock()
		defer c.node.mu.Unlock()
		pid++
		for i, r := range c.node.snap.Runs {
			if r.RunID == spec.ID {
				r.Key, r.PID = fmt.Sprintf("pid:%d:2", pid), pid
				c.node.snap.Runs[i] = r
				return node.Started{ID: spec.ID, Key: r.Key}, nil
			}
		}
		return node.Started{}, node.ErrNoRun
	}
	c.node.mu.Unlock()
	if code, _, why := c.ask(t, "k-desk", ""); code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	c.srv.judgeHosting(t.Context(), model.HostLocal, c.srv.opts.Node)
	return c, terms
}

// rebuilt replaces the fixture's daemon with one of build b, as an in-place
// build and the next command would: a new desk over the same home, a new
// server over the same state and node.
func (c *chiefFixture) rebuilt(b model.Build) {
	c.desk = c.deskOf(b)
	opts := c.srv.opts
	opts.Chief, opts.Build = c.desk, b
	c.srv = New(opts)
	c.srv.Sync()
}

// takeSteps takes the restart steps due, and waits for them.
func (c *chiefFixture) takeSteps(t *testing.T) {
	t.Helper()
	var g errgroup.Group
	c.srv.takeRestartSteps(t.Context(), &g)
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	c.srv.Sync()
}

// deskRun is the running desk's run; the test fails if none runs.
func (c *chiefFixture) deskRun(t *testing.T) node.Run {
	t.Helper()
	ch := c.chiefNowOf(t)
	if !ch.Running || ch.Run == nil {
		t.Fatalf("no desk runs: %+v", ch)
	}
	for _, r := range c.node.Snapshot().Runs {
		if r.RunID == ch.Run.ID {
			return r
		}
	}
	t.Fatalf("the node shows no run %s", ch.Run.ID)
	return node.Run{}
}

// startedBeforeRelay rewrites the desk's started.json as an attn before
// the relay wrote it, naming neither relay nor ask: its attn mcp serves its
// own tools, so a new build reloads it.
func (c *chiefFixture) startedBeforeRelay(t *testing.T) {
	t.Helper()
	path := filepath.Join(c.home.ChiefConfig(), "claude", "started.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var start map[string]any
	if err := json.Unmarshal(b, &start); err != nil {
		t.Fatal(err)
	}
	delete(start, "relay")
	delete(start, "ask")
	if b, err = json.MarshalIndent(start, "", "  "); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// v2 is the build that replaces a test's daemon.
var v2 = model.Build{Version: "v2", Commit: "c2", Executable: model.Executable{Path: "/opt/attn/bin/attn", Device: 1, Inode: 12}}

// The daemon a new build replaced finds the desk an attn before the relay
// started, whose attn mcp serves its own tools, and reloads it at its safe
// point: a restart of its run that resumes with the desk's current recipe
// (never its run's start arguments), in your login shell's environment,
// with a line on its pane saying why. The chief's lifecycle then says it
// runs the daemon's build, with the last reload. The earlier daemon, on the
// same build, asked nothing.
func TestDeskReloadsOntoANewBuild(t *testing.T) {
	c, _ := deskFixture(t)
	before := c.deskRun(t)
	c.srv.keepDesk(t.Context())
	c.srv.keepDesk(t.Context())
	if l := c.chiefNowOf(t).Lifecycle; l == nil || l.Build != "v1" || !l.BuildCurrent || !l.ToolsCurrent || l.Reload.Waiting != nil || !l.StartedAt.Equal(testNow) {
		t.Fatalf("the desk on the daemon's build: %+v", l)
	}

	c.startedBeforeRelay(t)
	c.rebuilt(v2)
	c.srv.keepDesk(t.Context())
	ch := c.chiefNowOf(t)
	if l := ch.Lifecycle; l == nil || l.Build != "v1" || l.BuildCurrent || l.ToolsCurrent || l.Reload.Waiting == nil ||
		!slices.Equal(l.Reload.Waiting.Causes, []model.ReloadCause{model.ReloadBuild}) || l.Reload.Waiting.Build != "v2" {
		t.Fatalf("after the new build: %+v", ch.Lifecycle)
	}
	c.takeSteps(t)
	restarts := c.node.Restarts()
	if len(restarts) != 1 {
		t.Fatalf("%d restarts, want the desk's reload", len(restarts))
	}
	spec := restarts[0]
	wantArgs := []string{"--restricted", "--settings", filepath.Join(c.home.ChiefConfig(), "claude", "settings.json")}
	wantEnv := []string{"HOME=/Users/test", "SHELL=/bin/zsh", "ATTN_HOME=" + c.home.Path, "DESK=1"}
	if spec.ID != ch.Run.ID || spec.Replace != before.Key || spec.Resume != before.Conversation.SessionID || spec.Dir != c.home.Chief() ||
		!slices.Equal(spec.Args, wantArgs) || !slices.Equal(spec.Env, wantEnv) {
		t.Errorf("reloaded with %+v", spec)
	}
	if want := "attn restarted the desk onto build v2 (attn's build changed); your conversation continues"; spec.Note != want {
		t.Errorf("the pane's line %q, want %q", spec.Note, want)
	}
	after := c.chiefNowOf(t)
	if l := after.Lifecycle; l == nil || l.Build != "v2" || !l.BuildCurrent || l.Reload.Waiting != nil || l.Reload.Last == nil ||
		l.Reload.Last.State != model.OperationStarted || after.Desk == nil || after.Desk.ID != ch.Desk.ID || after.Run.ID != ch.Run.ID {
		t.Errorf("after the reload: %+v, desk %+v", after.Lifecycle, after.Desk)
	}
	checkDeskLog(t, c, before.Conversation.SessionID)
	c.srv.keepDesk(t.Context())
	c.srv.keepDesk(t.Context())
	if len(c.node.Restarts()) != 1 {
		t.Error("reloaded again with nothing changed since")
	}
	if started, err := c.desk.LastStarted(); err != nil || started.Relay != model.Relay || !slices.Equal(started.Ask, []string{"memory_forget"}) {
		t.Errorf("the start the reload recorded: %+v, %v; want its relay and ask", started, err)
	}
}

// A desk on a relay the daemon serves takes a new build's tools from it:
// the daemon a new build replaced reloads nothing for the build, the
// lifecycle saying its tools are current though another build started it,
// and attn status names no attn mcp of the desk's.
func TestDeskOnARelayKeepsItsBuild(t *testing.T) {
	c, _ := deskFixture(t)
	c.rebuilt(v2)
	for range 3 {
		c.srv.keepDesk(t.Context())
		c.takeSteps(t)
	}
	l := c.chiefNowOf(t).Lifecycle
	if n := len(c.node.Restarts()); n != 0 || l == nil || l.Reload.Waiting != nil || l.Build != "v1" || l.BuildCurrent || !l.ToolsCurrent {
		t.Fatalf("a desk on a relay after a new build: %d restarts, lifecycle %+v", n, l)
	}
	h := http.Header{"User-Agent": {"attn-mcp/v1"}, "X-Attn-Actor": {"chief"}, model.BuildHeader: {deskBuild.Header()}, model.RelayHeader: {"1"}}
	if rec := c.do(t, http.MethodGet, "/v1/mcp/tools", h); rec.Code != http.StatusOK {
		t.Fatalf("the desk's relay asks for its tools: %d %s", rec.Code, rec.Body)
	}
	if got := decode[model.Status](t, c.do(t, http.MethodGet, "/v1/status", nil), "application/json").Clients; len(got) != 0 {
		t.Errorf("clients %+v, want none: a relay is never behind", got)
	}
}

// checkDeskLog fails the test if a log line about the desk's reloads names
// its conversation or a path.
func checkDeskLog(t *testing.T, c *chiefFixture, session string) {
	t.Helper()
	for line := range strings.SplitSeq(strings.TrimSpace(c.log.String()), "\n") {
		if !strings.Contains(line, "reload") {
			continue
		}
		if strings.Contains(line, session) || strings.Contains(line, c.home.Path) || strings.Contains(line, "/Users/") {
			t.Errorf("a line of the log names the desk's conversation or a path: %s", line)
		}
	}
}

// A prompt.local.md change reloads the desk once it has held for two looks,
// so a save caught midway reloads nothing; the reload's line says its prompt
// changed.
func TestDeskReloadsForItsPrompt(t *testing.T) {
	c, _ := deskFixture(t)
	c.srv.keepDesk(t.Context())
	local := filepath.Join(c.home.Chief(), "prompt.local.md")
	if err := os.WriteFile(local, []byte("Call me S"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.srv.keepDesk(t.Context())
	if err := os.WriteFile(local, []byte("Call me Alex.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.srv.keepDesk(t.Context())
	if l := c.chiefNowOf(t).Lifecycle; l.Reload.Waiting != nil {
		t.Fatalf("a reload for a prompt seen once: %+v", l.Reload.Waiting)
	}
	c.srv.keepDesk(t.Context())
	l := c.chiefNowOf(t).Lifecycle
	if l.Reload.Waiting == nil || !slices.Equal(l.Reload.Waiting.Causes, []model.ReloadCause{model.ReloadPrompt}) {
		t.Fatalf("the prompt held for two looks: %+v", l.Reload.Waiting)
	}
	c.takeSteps(t)
	if r := c.node.Restarts(); len(r) != 1 || r[0].Note != "attn restarted the desk (its prompt changed); your conversation continues" {
		t.Errorf("reloaded %+v", r)
	}
	b, err := os.ReadFile(filepath.Join(c.home.ChiefConfig(), "claude", "started.json"))
	if err != nil {
		t.Fatal(err)
	}
	var started chief.Started
	if err := json.Unmarshal(b, &started); err != nil {
		t.Fatal(err)
	}
	if now, err := c.desk.Fingerprint(); err != nil || started.Fingerprint != now {
		t.Errorf("started.json after the reload names %+v, want the recipe now, %+v (%v)", started.Fingerprint, now, err)
	}
}

// A desk whose start isn't on record (no started.json, as for a desk an
// older attn started) has an unknown build: it is reloaded once at its safe
// point, logged once, never with a path.
func TestDeskStartNotOnRecord(t *testing.T) {
	c, _ := deskFixture(t)
	if err := os.Remove(filepath.Join(c.home.ChiefConfig(), "claude", "started.json")); err != nil {
		t.Fatal(err)
	}
	c.rebuilt(deskBuild)
	c.srv.keepDesk(t.Context())
	c.srv.keepDesk(t.Context())
	if got := strings.Count(c.log.String(), "the chief's desk's start isn't on record"); got != 1 {
		t.Errorf("logged %d times that its start isn't on record, want once:\n%s", got, c.log)
	}
	c.takeSteps(t)
	if len(c.node.Restarts()) != 1 {
		t.Fatalf("%d reloads, want one", len(c.node.Restarts()))
	}
	c.srv.keepDesk(t.Context())
	c.srv.keepDesk(t.Context())
	if l := c.chiefNowOf(t).Lifecycle; l.Build != "v1" || !l.BuildCurrent || l.Reload.Waiting != nil {
		t.Errorf("after the reload, its start on record: %+v", l)
	}
}

// While a terminal shows the desk, its reload waits until the terminal's
// keys have been quiet for 2 minutes, RunDesk reading them and the desk's
// status line saying so meanwhile; once none shows it, the line is cleared.
func TestDeskReloadWaitsForTheTerminal(t *testing.T) {
	c, terms := deskFixture(t)
	run := c.attachedDesk(t, terms, testNow.Add(-time.Minute))
	c.startedBeforeRelay(t)
	c.rebuilt(v2)
	c.srv.keepDesk(t.Context())
	want := run.RunID + " attn restarts the desk onto build v2 once you leave it, or after 2 minutes without a key"
	if told := terms.told(); !slices.Contains(told, want) {
		t.Fatalf("the desk's status line was told %q, want %q", told, want)
	}
	if l := c.chiefNowOf(t).Lifecycle; l.Reload.Waiting == nil || l.Reload.Waiting.Waits != state.WaitsLeave {
		t.Fatalf("the reload waiting: %+v", l.Reload.Waiting)
	}
	if steps := c.srv.opts.State.RestartSteps(); len(steps) != 0 {
		t.Fatalf("a step due while you type: %+v", steps)
	}
	terms.mu.Lock()
	asked := slices.Clone(terms.asked)
	terms.mu.Unlock()
	if !slices.Equal(asked, []string{run.RunID}) {
		t.Errorf("asked the terminals of %q, want the desk's run", asked)
	}

	// The terminal left: the reload goes, and the line is cleared.
	c.node.set(run)
	c.srv.Sync()
	c.srv.keepDesk(t.Context())
	if told := terms.told(); told[len(told)-1] != run.RunID+" " {
		t.Errorf("the line after it was left: %q, want it told nothing more", told)
	}
	c.takeSteps(t)
	if len(c.node.Restarts()) != 1 {
		t.Errorf("%d reloads once it was left, want one", len(c.node.Restarts()))
	}
}

// A new desk asked for while one works waits for its turn to end (202, as
// the lifecycle says), then begins, the old one ended as done ends a hosted
// agent after the new one started. Asked at its safe point, it begins at
// once (201).
func TestNewDeskWhileOneRuns(t *testing.T) {
	c, _ := deskFixture(t)
	old := c.deskRun(t)
	working := old
	working.Activity, working.Because = model.ActivityRunning, ""
	c.node.set(working)
	c.srv.Sync()
	code, ch, why := c.ask(t, "k-new", `{"new":true,"env":["HOME=/Users/test"]}`)
	if code != http.StatusAccepted || ch.Run == nil || ch.Run.ID != old.RunID || ch.Lifecycle == nil || ch.Lifecycle.NewDesk == nil ||
		ch.Lifecycle.NewDesk.Waits != "its turn to end" {
		t.Fatalf("a new desk while one works: %d %+v %s", code, ch.Lifecycle, why)
	}
	if n := len(c.node.Starts()); n != 1 {
		t.Fatalf("%d starts while it works, want the first alone", n)
	}

	// Its turn ends: the new desk begins, then the old one ends.
	c.node.set(old)
	c.srv.Sync()
	c.srv.keepDesk(t.Context())
	c.srv.Sync()
	starts := c.node.Starts()
	if len(starts) != 2 || starts[1].ID != state.RunID("k-new") || starts[1].Resume != "" || !slices.Contains(starts[1].Env, "HOME=/Users/test") {
		t.Fatalf("starts %+v, want the new desk's, in its asker's environment", starts)
	}
	c.srv.recover(t.Context())
	if stops := c.node.stops; !slices.Contains(stops, old.RunID) {
		t.Errorf("stopped %q, want the desk before's run", stops)
	}
	now := c.chiefNowOf(t)
	if !now.Running || now.Run == nil || now.Run.ID != state.RunID("k-new") || now.Lifecycle == nil || now.Lifecycle.NewDesk != nil {
		t.Errorf("the desk after: %+v", now)
	}
	if before, err := c.srv.opts.State.Agent(state.AgentID("local", old.Key)); err != nil || before.Agent.Intent != model.IntentDone {
		t.Errorf("the desk before: %+v, %v; want it done, its conversation kept", before.Agent, err)
	}

	// At its safe point it begins at once.
	code, again, why := c.ask(t, "k-newer", `{"new":true}`)
	if code != http.StatusCreated || again.Run == nil || again.Run.ID != state.RunID("k-newer") {
		t.Errorf("a new desk at its safe point: %d %+v %s", code, again, why)
	}
}

// attachedDesk has a terminal show the fixture's desk with its last key at
// at, and returns the desk's run.
func (c *chiefFixture) attachedDesk(t *testing.T, terms *fakeTerminals, at time.Time) node.Run {
	t.Helper()
	run := c.deskRun(t)
	attached := run
	attached.Attached, attached.AttachedIn = true, model.PlaceBoard
	c.node.set(attached)
	c.srv.Sync()
	terms.keyAt(at)
	return run
}

// keyAt sets the terminals' last key to at.
func (f *fakeTerminals) keyAt(at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastKey = at
}

// While a terminal shows the desk, its reload goes once the terminal's keys
// have been quiet for 2 minutes, even though the terminal never leaves:
// Claude is ended once, on the key read just before, and the status line is
// cleared. The fixture's clock stands still, so the key is made older
// instead.
func TestDeskReloadOnceTheKeysAreQuiet(t *testing.T) {
	c, terms := deskFixture(t)
	run := c.attachedDesk(t, terms, testNow.Add(-time.Minute))
	c.startedBeforeRelay(t)
	c.rebuilt(v2)
	c.srv.keepDesk(t.Context())
	c.takeSteps(t)
	if n := len(c.node.Restarts()); n != 0 {
		t.Fatalf("%d reloads a minute after a key, want none", n)
	}
	waiting := run.RunID + " attn restarts the desk onto build v2 once you leave it, or after 2 minutes without a key"
	if told := terms.told(); !slices.Contains(told, waiting) {
		t.Fatalf("the status line was told %q, want %q", told, waiting)
	}

	terms.keyAt(testNow.Add(-3 * time.Minute))
	for range 3 {
		c.srv.keepDesk(t.Context())
		c.takeSteps(t)
	}
	if n := len(c.node.Restarts()); n != 1 {
		t.Fatalf("%d reloads with the keys quiet for 3 minutes, want one", n)
	}
	if told := terms.told(); told[len(told)-1] != run.RunID+" " {
		t.Errorf("the status line after the reload: %q, want it told nothing more", told)
	}
	if l := c.chiefNowOf(t).Lifecycle; l == nil || l.Reload.Waiting != nil || l.Reload.Last == nil || l.Reload.Last.State != model.OperationStarted ||
		l.Build != "v2" || !l.BuildCurrent {
		t.Errorf("after the reload: %+v", l)
	}
}

// A key as the reload starts holds it: the key is read again just before
// Claude is ended, and the reload keeps waiting with nothing ended.
func TestDeskReloadHeldByAKeyAsItStarts(t *testing.T) {
	c, terms := deskFixture(t)
	c.attachedDesk(t, terms, testNow.Add(-3*time.Minute))
	c.startedBeforeRelay(t)
	c.rebuilt(v2)
	c.srv.keepDesk(t.Context())
	terms.keyAt(testNow)
	c.takeSteps(t)
	if n := len(c.node.Restarts()); n != 0 {
		t.Fatalf("%d reloads with a key just now, want none", n)
	}
	if l := c.chiefNowOf(t).Lifecycle; l.Reload.Waiting == nil || l.Reload.Waiting.Waits != state.WaitsLeave {
		t.Errorf("the reload after a key: %+v, want it waiting for you", l.Reload.Waiting)
	}
	if b, err := os.ReadFile(filepath.Join(c.home.ChiefConfig(), "claude", "started.json")); err != nil || !strings.Contains(string(b), `"version": "v1"`) {
		t.Errorf("started.json after a reload held: %s, %v; want the start before it", b, err)
	}
}

// A reload whose new Claude doesn't start restores the desk's previous
// start: the old Claude runs on, and nothing claims it runs the daemon's
// build. Its cause isn't retried on its own until you ask, which reloads it.
func TestDeskReloadThatEndsNothing(t *testing.T) {
	c, _ := deskFixture(t)
	c.node.mu.Lock()
	works := c.node.restart
	c.node.restart = func(context.Context, node.RestartSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: tmux has no session", node.ErrNoRun)
	}
	c.node.mu.Unlock()
	c.startedBeforeRelay(t)
	c.rebuilt(v2)
	c.srv.keepDesk(t.Context())
	c.takeSteps(t)
	if n := len(c.node.Restarts()); n != 1 {
		t.Fatalf("%d restarts asked, want one", n)
	}
	l := c.chiefNowOf(t).Lifecycle
	if l == nil || l.Build != "v1" || l.BuildCurrent || l.Reload.Last == nil || l.Reload.Last.State != model.OperationFailed {
		t.Fatalf("after a reload that ended nothing: %+v", l)
	}
	if started, err := c.desk.LastStarted(); err != nil || started.Build.Version != "v1" {
		t.Errorf("the desk's start on record: %+v, %v; want the one before the reload", started, err)
	}
	c.srv.keepDesk(t.Context())
	if l := c.chiefNowOf(t).Lifecycle; l.Reload.Waiting != nil {
		t.Fatalf("the failed reload's cause tried again alone: %+v", l.Reload.Waiting)
	}

	c.node.mu.Lock()
	c.node.restart = works
	c.node.mu.Unlock()
	if code, _, why := c.ask(t, "k-ask", ""); code != http.StatusOK {
		t.Fatalf("attn chief: %d %s", code, why)
	}
	c.srv.keepDesk(t.Context())
	c.takeSteps(t)
	if l := c.chiefNowOf(t).Lifecycle; len(c.node.Restarts()) != 2 || l.Build != "v2" || !l.BuildCurrent {
		t.Errorf("asked again: %d restarts, lifecycle %+v", len(c.node.Restarts()), l)
	}
}

// The chief's attn mcp on another build than the daemon's is listed while
// the desk runs on another build, which its reload will fix. Once the desk
// has reloaded, the one heard before is forgotten, and none is listed while
// no desk runs.
func TestChiefsOlderMCPListed(t *testing.T) {
	c, _ := deskFixture(t)
	c.startedBeforeRelay(t)
	c.rebuilt(v2)
	chiefAsks := func() {
		t.Helper()
		h := http.Header{"User-Agent": {"attn-mcp/v1"}, "X-Attn-Actor": {"chief"}, model.BuildHeader: {deskBuild.Header()}}
		if rec := c.do(t, http.MethodGet, "/v1/views/board", h); rec.Code != http.StatusOK {
			t.Fatalf("GET: %d", rec.Code)
		}
	}
	listed := func() []model.ClientBuild {
		t.Helper()
		return decode[model.Status](t, c.do(t, http.MethodGet, "/v1/status", nil), "application/json").Clients
	}
	chiefAsks()
	if got := listed(); len(got) != 1 || got[0].Actor != "chief" || got[0].Version != "v1" {
		t.Fatalf("the desk on v1, the daemon v2: clients %+v, want the chief's attn mcp", got)
	}
	c.srv.keepDesk(t.Context())
	c.takeSteps(t)
	if got := listed(); len(got) != 0 {
		t.Errorf("the desk reloaded onto v2: clients %+v, want none", got)
	}
	c.node.set()
	c.srv.Sync()
	chiefAsks()
	if got := listed(); len(got) != 0 {
		t.Errorf("no desk running: clients %+v, want none", got)
	}
}

// A desk on a relay whose attn mcp got no list as it started serves its own
// tools. Once a daemon of another build hears it (acting for the chief, on
// the desk's build, not relaying), the lifecycle says its tools aren't
// current, attn status names it, and the desk reloads for the build; then
// nothing is named, and nothing more reloads.
func TestDeskHeardServingItsOwnTools(t *testing.T) {
	c, _ := deskFixture(t)
	c.rebuilt(v2)
	c.srv.keepDesk(t.Context())
	if l := c.chiefNowOf(t).Lifecycle; l == nil || !l.ToolsCurrent || l.Reload.Waiting != nil {
		t.Fatalf("a desk on a relay after a new build: %+v", l)
	}
	own := http.Header{"User-Agent": {"attn-mcp/v1"}, "X-Attn-Actor": {"chief"}, model.BuildHeader: {deskBuild.Header()}}
	if rec := c.do(t, http.MethodGet, "/v1/views/board", own); rec.Code != http.StatusOK {
		t.Fatalf("its attn mcp's read: %d", rec.Code)
	}
	listed := func() []model.ClientBuild {
		t.Helper()
		return decode[model.Status](t, c.do(t, http.MethodGet, "/v1/status", nil), "application/json").Clients
	}
	if got := listed(); len(got) != 1 || got[0].Actor != "chief" || got[0].Version != "v1" {
		t.Errorf("clients %+v, want the chief's attn mcp serving its own tools", got)
	}
	c.srv.keepDesk(t.Context())
	if l := c.chiefNowOf(t).Lifecycle; l == nil || l.ToolsCurrent || l.Reload.Waiting == nil ||
		!slices.Equal(l.Reload.Waiting.Causes, []model.ReloadCause{model.ReloadBuild}) || l.Reload.Waiting.Build != "v2" {
		t.Fatalf("its attn mcp heard serving its own tools: lifecycle %+v", l)
	}
	c.takeSteps(t)
	for range 2 {
		c.srv.keepDesk(t.Context())
		c.takeSteps(t)
	}
	if n, got := len(c.node.Restarts()), listed(); n != 1 || len(got) != 0 {
		t.Errorf("%d restarts, clients %+v; want the reload once, then none named", n, got)
	}
	if l := c.chiefNowOf(t).Lifecycle; l == nil || !l.BuildCurrent || !l.ToolsCurrent || l.Reload.Waiting != nil {
		t.Errorf("after the reload: %+v", l)
	}
}
