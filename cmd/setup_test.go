package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/setup"
)

// setupCLI is a CLI over a new attn home and a user home with a claude and a
// codex, whose folders are its own.
func setupCLI(t *testing.T) (c *testCLI, claudeSettings, codexHooks string) {
	t.Helper()
	c, userHome := harnessCLI(t, "")
	claudeHome, codexHome := filepath.Join(userHome, ".claude"), filepath.Join(userHome, ".codex")
	for _, dir := range []string{claudeHome, codexHome} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
	t.Setenv("CODEX_HOME", codexHome)
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.onPath["codex"] = bin
	// attn knows its own hooks by the name of the file they run.
	link := filepath.Join(t.TempDir(), "attn")
	if err := os.Symlink(c.self.Path, link); err != nil {
		t.Fatal(err)
	}
	c.onPath["attn"] = link
	c.codexHooks = codex.HooksUntrusted
	return c, filepath.Join(claudeHome, "settings.json"), filepath.Join(codexHome, "hooks.json")
}

// setUp runs attn setup --json with args, which exits code.
func (c *testCLI) setUp(code int, args ...string) model.Setup {
	c.t.Helper()
	c.stdout.Reset()
	c.stderr.Reset()
	if got := c.run(append([]string{"setup", "--json"}, args...)...); got != code {
		c.t.Fatalf("attn setup --json %q: exit %d, want %d: %s%s", args, got, code, c.stderr.String(), c.stdout.String())
	}
	var s model.Setup
	if err := json.Unmarshal(c.stdout.Bytes(), &s); err != nil {
		c.t.Fatalf("%v: %s", err, c.stdout.String())
	}
	return s
}

// states are s's steps, in words.
func states(s model.Setup) []string {
	out := make([]string, 0, len(s.Steps))
	for _, step := range s.Steps {
		out = append(out, strings.TrimSpace(step.Kind+" "+step.CLI)+" "+string(step.State))
	}
	return out
}

func wantStates(t *testing.T, s model.Setup, want ...string) {
	t.Helper()
	if got := states(s); !slices.Equal(got, want) {
		t.Errorf("steps %q\nwant  %q", got, want)
	}
}

func missing(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// The plan changes nothing, not even attn's home; --yes puts it in place, and
// a second run finds it so.
func TestSetup(t *testing.T) {
	c, claudeSettings, codexHooks := setupCLI(t)
	left := []string{"mcp claude left_out", "mcp codex left_out"}
	for _, args := range [][]string{nil, {"--plan"}} {
		wantStates(t, c.setUp(0, args...), append([]string{"hooks claude todo", "hooks codex todo", "login todo"}, left...)...)
	}
	if !missing(claudeSettings) || !missing(codexHooks) || !missing(os.Getenv("ATTN_HOME")) || c.installed != nil {
		t.Fatal("the plan changed something")
	}

	s := c.setUp(0, "--yes")
	wantStates(t, s, append([]string{"hooks claude done", "hooks codex done", "login done"}, left...)...)
	if missing(claudeSettings) || missing(codexHooks) || c.installed == nil {
		t.Fatal("setup left something out")
	}
	if !slices.ContainsFunc(s.NeedsHuman, func(h model.HumanTodo) bool { return strings.Contains(h.What, "/hooks") }) {
		t.Errorf("Codex's hooks wait for a yes nobody is told of: %+v", s.NeedsHuman)
	}
	answers, err := setup.Read(home.Home{Path: os.Getenv("ATTN_HOME")})
	if err != nil || !answers.Answered() || !slices.Equal(answers.Offered, []string{"claude", "codex"}) || len(answers.Hooks["claude"]) == 0 {
		t.Errorf("answers %+v, %v", answers, err)
	}

	c.loaded, c.codexHooks = true, codex.HooksTrusted
	before, err := os.ReadFile(claudeSettings)
	if err != nil {
		t.Fatal(err)
	}
	s = c.setUp(0, "--yes")
	wantStates(t, s, append([]string{"hooks claude in_place", "hooks codex in_place", "login in_place"}, left...)...)
	if after, err := os.ReadFile(claudeSettings); err != nil || string(after) != string(before) {
		t.Errorf("a second setup changed Claude's settings: %v", err)
	}
	if want := []model.HumanTodo{{What: "open the board", Command: "attn"}}; !slices.Equal(s.NeedsHuman, want) {
		t.Errorf("left for you %+v, want %+v", s.NeedsHuman, want)
	}
}

// A part that fails leaves the others done, says why, and exits 1.
func TestSetupGoesOnPastAFailure(t *testing.T) {
	c, claudeSettings, codexHooks := setupCLI(t)
	c.installErr = &fs.PathError{Op: "open", Path: "/x", Err: fs.ErrPermission}
	s := c.setUp(1, "--yes")
	wantStates(t, s, "hooks claude done", "hooks codex done", "login failed", "mcp claude left_out", "mcp codex left_out")
	if missing(claudeSettings) || missing(codexHooks) {
		t.Error("hooks left out")
	}
	if why := s.Steps[2].Why; !strings.Contains(why, "outside the sandbox") {
		t.Errorf("why %q", why)
	}
}

func TestSetupTakesWhatYouName(t *testing.T) {
	c, claudeSettings, codexHooks := setupCLI(t)
	c.runs = func(line string) error {
		if strings.Contains(line, "mcp get") {
			return errors.New("no such server")
		}
		return nil
	}
	s := c.setUp(0, "--yes", "--only", "codex", "--no-login", "--mcp", "claude")
	wantStates(t, s, "hooks claude left_out", "hooks codex done", "login left_out", "mcp claude done", "mcp codex left_out")
	if !missing(claudeSettings) || missing(codexHooks) || c.installed != nil {
		t.Error("--only and --no-login weren't kept to")
	}
	want := "claude mcp add -e ATTN_HOME=" + os.Getenv("ATTN_HOME") + " --scope user attn -- " + c.onPath["attn"] + " mcp"
	if len(c.ran) != 2 || c.ran[1] != want {
		t.Errorf("ran %q, want its last %q", c.ran, want)
	}
	for _, args := range [][]string{{"--only", "nosuch"}, {"--mcp", "opencode"}, {"--plan", "--yes"}} {
		if code := c.run(append([]string{"setup"}, args...)...); code != exitUsage {
			t.Errorf("attn setup %q: exit %d, want %d", args, code, exitUsage)
		}
	}
}

// In a terminal attn setup opens the board on setup's panel; with a flag it
// asks there, and no leaves everything as it was.
func TestSetupAsks(t *testing.T) {
	c, claudeSettings, _ := setupCLI(t)
	c.term, c.stdin = true, "n\n"
	if code := c.run("setup", "--no-login"); code == 0 || !missing(claudeSettings) || !strings.Contains(c.stdout.String(), "Do it? [y/N]") {
		t.Fatalf("exit %d:\n%s", code, c.stdout.String())
	}
	c.stdin = "y\n"
	if code := c.run("setup", "--no-login"); code != 0 || missing(claudeSettings) {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
}

// Lingering is asked for only where systemd wants it and no desktop is there;
// refused, the command that needs root is left to you.
func TestSetupLingers(t *testing.T) {
	c, _, _ := setupCLI(t)
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	c.noLinger, c.lingerErr = true, errors.New("interactive authentication required")
	s := c.setUp(1, "--yes")
	if !s.Has(model.SetupLinger, model.SetupFailed) || !c.lingered {
		t.Errorf("steps %q", states(s))
	}
	if !slices.ContainsFunc(s.NeedsHuman, func(h model.HumanTodo) bool { return h.Command == "sudo loginctl enable-linger you" }) {
		t.Errorf("left for you %+v", s.NeedsHuman)
	}
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if s := c.setUp(0); s.Has(model.SetupLinger, model.SetupTodo) {
		t.Error("a desktop is asked to linger")
	}

	// Over ssh, a display is one that ssh forwards. With attn at login already
	// in place, lingering is still to do, and never said to be in place.
	t.Setenv("SSH_CONNECTION", "192.0.2.1 50000 192.0.2.2 22")
	c.loaded, c.lingerErr = true, nil
	if s := c.setUp(0, "--no-login"); !s.Has(model.SetupLinger, model.SetupLeft) {
		t.Errorf("--no-login: steps %q", states(s))
	}
	if s := c.setUp(0, "--yes"); !s.Has(model.SetupLinger, model.SetupDone) || !s.Has(model.SetupLogin, model.SetupInPlace) {
		t.Errorf("steps %q", states(s))
	}
	c.stdout.Reset()
	if code := c.run("uninstall", "--yes"); code != 0 || !strings.Contains(c.stdout.String(), "loginctl disable-linger") {
		t.Errorf("uninstall: exit %d, %s", code, c.stdout.String())
	}
}

// Setup run again leaves out a hook you took out, and puts back all of them
// once every one is gone.
func TestSetupKeepsWhatYouTookOut(t *testing.T) {
	c, claudeSettings, _ := setupCLI(t)
	c.setUp(0, "--yes", "--no-login")
	var doc map[string]any
	read := func() map[string]any {
		b, err := os.ReadFile(claudeSettings)
		if err == nil {
			doc = nil
			err = json.Unmarshal(b, &doc)
		}
		if err != nil {
			t.Fatal(err)
		}
		hooks, _ := doc["hooks"].(map[string]any)
		return hooks
	}
	write := func() {
		b, err := json.Marshal(doc)
		if err == nil {
			err = os.WriteFile(claudeSettings, b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	gone, all := claude.Hooks[0].Event, len(read())
	delete(read(), gone)
	write()
	if s := c.setUp(0, "--yes", "--no-login"); !s.Has(model.SetupHooks, model.SetupInPlace) || read()[gone] != nil {
		t.Errorf("steps %q; the one you took out is back: %v", states(s), read()[gone] != nil)
	}
	read()
	delete(doc, "hooks")
	write()
	if c.setUp(0, "--yes", "--no-login"); len(read()) != all {
		t.Errorf("%d events have attn's hooks, want %d", len(read()), all)
	}
}

// Whether agy is signed in, which it asks Google, waits for your yes.
func TestSetupAsksAgyOnceYouSayYes(t *testing.T) {
	c, _, _ := setupCLI(t)
	agy := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(agy, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.onPath["agy"] = agy
	d := c.deps()
	var asked []harness.Asking
	ask := d.auth
	d.auth = func(ctx context.Context, k harness.Kind, q harness.Asking) (harness.Auth, error) {
		if k.ID == "antigravity" {
			asked = append(asked, q)
			return harness.Auth{}, nil
		}
		return ask(ctx, k, q)
	}
	s, err := d.settingUp()
	if err != nil {
		t.Fatal(err)
	}
	choice := model.SetupChoice{CLIs: s.found()}
	plan := s.look(t.Context(), choice)
	if len(asked) != 0 || !slices.Contains(choice.CLIs, "antigravity") {
		t.Fatalf("asked %d times before a yes, of %q", len(asked), choice.CLIs)
	}
	now := s.do(t.Context(), plan, choice, func(model.Setup) {})
	if len(asked) != 1 || asked[0].Dir != s.h.Path {
		t.Errorf("asked %+v, want once in %s", asked, s.h.Path)
	}
	if !slices.ContainsFunc(now.NeedsHuman, func(h model.HumanTodo) bool { return h.Command == "agy login" }) {
		t.Errorf("left for you %+v", now.NeedsHuman)
	}
}

// attn uninstall takes out what setup put in, and says what stays.
func TestUninstall(t *testing.T) {
	c, claudeSettings, codexHooks := setupCLI(t)
	c.runs = func(line string) error {
		if strings.Contains(line, "mcp get") {
			return errors.New("no such server")
		}
		return nil
	}
	c.setUp(0, "--yes", "--mcp", "codex")
	c.ran, c.removed, c.stopped = nil, true, 4242
	if code := c.run("uninstall"); code == 0 || missing(claudeSettings) {
		t.Fatalf("without a terminal or --yes: exit %d", code)
	}
	c.stdout.Reset()
	if code := c.run("uninstall", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	for _, path := range []string{claudeSettings, codexHooks} {
		if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), c.onPath["attn"]) {
			t.Errorf("%s still runs attn:\n%s", path, b)
		}
	}
	if !slices.Equal(c.ran, []string{"codex mcp remove attn"}) {
		t.Errorf("ran %q", c.ran)
	}
	for _, want := range []string{"no longer starts at login", "stopped the daemon (pid 4242)", "Left: attn's own folder"} {
		if !strings.Contains(c.stdout.String(), want) {
			t.Errorf("no %q in:\n%s", want, c.stdout.String())
		}
	}
}

// Where nothing here can start attn at login, setup has no such step.
func TestSetupWithoutALoginService(t *testing.T) {
	c, _, _ := setupCLI(t)
	d := c.deps()
	d.atLogin = noLoginService
	s, err := d.settingUp()
	if err != nil {
		t.Fatal(err)
	}
	wantStates(t, s.look(t.Context(), model.SetupChoice{CLIs: s.found(), Login: true}),
		"hooks claude todo", "hooks codex todo", "mcp claude left_out", "mcp codex left_out")
}

func noLoginService(context.Context, home.Home) (bool, error) { return false, loginitem.ErrNoSession }

func TestCameAt(t *testing.T) {
	for _, tt := range []struct {
		file string
		want originKind
	}{
		{"/opt/homebrew/Cellar/attn/0.5.0/bin/attn", byBrew},
		{"/home/you/.local/share/attn/versions/0.5.0/attn", byScript},
		{"/usr/bin/attn", byPackage},
		{"/home/you/src/attn/bin/attn", byHand},
	} {
		if got := cameAt(tt.file, tt.file, "/home/you"); got.kind != tt.want || got.remove == "" {
			t.Errorf("%s: %+v", tt.file, got)
		}
	}

	// ~/.local/share is on another disk.
	userHome, disk := t.TempDir(), t.TempDir()
	disk, err := filepath.EvalSymlinks(disk)
	if err == nil {
		err = errors.Join(os.MkdirAll(filepath.Join(disk, "attn/versions/0.5.0"), 0o700), os.Mkdir(filepath.Join(userHome, ".local"), 0o700),
			os.Symlink(disk, filepath.Join(userHome, ".local/share")))
	}
	if err != nil {
		t.Fatal(err)
	}
	if file := filepath.Join(disk, "attn/versions/0.5.0/attn"); cameAt(file, file, userHome).kind != byScript {
		t.Error("the script's attn, behind a link, isn't known for its own")
	}
}

func TestDocs(t *testing.T) {
	c, _ := harnessCLI(t, "")
	for _, tt := range []struct{ topic, want string }{
		{"", "operations"}, {"operations", "operations#"}, {"start at login", "login"},
	} {
		c.stdout.Reset()
		if code := c.run("docs", tt.topic); code != 0 || !strings.Contains(c.stdout.String(), tt.want) {
			t.Errorf("attn docs %q: exit %d, no %q: %.200s%s", tt.topic, code, tt.want, c.stdout.String(), c.stderr.String())
		}
	}
	if code := c.run("docs", "operations#nosuch"); code == 0 {
		t.Error("a section there isn't: exit 0")
	}
}

// The board's own setup: a new home asks once a coding agent is there; put
// off, it isn't asked again; and hooks taken out after setup put them in are
// broken, those you took out with attn aren't.
func TestBoardSetup(t *testing.T) {
	c, claudeSettings, codexHooks := setupCLI(t)
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	b := boardSetup{c.deps()}
	if g := b.Glance(t.Context()); !g.Ask || len(g.New) != 2 || g.Off {
		t.Errorf("a new home: %+v", g)
	}
	if err := b.Later(t.Context()); err != nil {
		t.Fatal(err)
	}
	if g := b.Glance(t.Context()); g.Ask || len(g.New) != 0 || !g.Off {
		t.Errorf("put off: %+v", g)
	}

	said := 0
	s := b.Do(t.Context(), model.SetupChoice{CLIs: []string{"claude"}}, func(model.Setup) { said++ })
	if said != 1 || s.Failed() || missing(claudeSettings) || !missing(codexHooks) || c.installed != nil {
		t.Errorf("said %d times: %q", said, states(s))
	}
	if g := b.Glance(t.Context()); g.Off || len(g.Broken) != 0 {
		t.Errorf("set up: %+v", g)
	}
	if err := os.WriteFile(claudeSettings, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if g := b.Glance(t.Context()); len(g.Broken) != 1 || g.Broken[0].Name != "Claude Code" {
		t.Errorf("its hooks gone: %+v", g)
	}
	if c.stdout.Len()+c.stderr.Len() > 0 {
		t.Errorf("the board's setup wrote on its screen: %s%s", c.stdout.String(), c.stderr.String())
	}
	if code := c.run("uninstall", "hooks"); code != 0 {
		t.Fatal(c.stderr.String())
	}
	if g := b.Glance(t.Context()); len(g.Broken) != 0 || g.Ask {
		t.Errorf("taken out by you: %+v", g)
	}
}

func TestSetupOpensTheBoard(t *testing.T) {
	startAPI(t, nil, healthy)
	c := &testCLI{t: t, term: true}
	if code := c.run("setup"); code != 0 || !c.tuiRan || !c.onSetup {
		t.Errorf("exit %d, board %v, on setup %v: %s", code, c.tuiRan, c.onSetup, c.stderr.String())
	}
}
