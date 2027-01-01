package cmd

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
)

const antigravityOn = "harnesses:\n  antigravity:\n    enabled: true\n"

// agyCLI is a CLI that runs Antigravity, with an agy on PATH that says version,
// and its home below the user's.
func agyCLI(t *testing.T, version string) (c *testCLI, agyHome string) {
	t.Helper()
	c, userHome := harnessCLI(t, antigravityOn)
	c.onPath["agy"] = filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(c.onPath["agy"], []byte("#!/bin/sh\necho "+version+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	agyHome = filepath.Join(userHome, ".gemini")
	if err := os.MkdirAll(filepath.Join(agyHome, "antigravity-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	return c, agyHome
}

func antigravityFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "internal", "adapter", "antigravity", "testdata", "hooks", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// attn install hooks puts attn's plugin in agy, in a folder of its own, and changes
// nothing that is there; attn uninstall hooks leaves agy's home as it was.
func TestThePluginInAntigravity(t *testing.T) {
	c, agyHome := agyCLI(t, "1.6.4")
	markHome(t, os.Getenv("ATTN_HOME"))
	link := filepath.Join(t.TempDir(), "attn") // this test's binary isn't named attn
	if err := errors.Join(os.Mkdir(filepath.Join(os.Getenv("HOME"), ".claude"), 0o700), os.Symlink(c.self.Path, link)); err != nil {
		t.Fatal(err)
	}
	var err error
	if c.self, err = executable.At(link); err != nil {
		t.Fatal(err)
	}
	c.onPath["attn"] = link
	for name, text := range map[string]string{
		"settings.json": `{"theme":"dark"}`, "config/config.json": `{"plugins":{"yours":{"enabled":true}}}`, "config/plugins/yours/hooks.json": `{"yours":{}}`,
	} {
		path := filepath.Join(agyHome, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	there := func() map[string]string {
		t.Helper()
		found := map[string]string{}
		if err := filepath.WalkDir(agyHome, func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				found[path] = "a folder"
				return err
			}
			b, err := os.ReadFile(path)
			found[path] = string(b)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	before, dir := there(), filepath.Join(agyHome, "config", "plugins", "attn")
	want, err := antigravity.PluginFiles(link)
	if err != nil {
		t.Fatal(err)
	}
	for _, says := range []string{"attn: installed its plugin in " + dir + "\n", "attn: its plugin already installed in " + dir + "\n"} {
		c.stdout.Reset()
		if code := c.run("install", "hooks"); code != 0 || !strings.Contains(c.stdout.String(), says) {
			t.Fatalf("exit %d, %s%s; want %q", code, c.stdout.String(), c.stderr.String(), says)
		}
		after := there()
		for path, text := range before {
			if after[path] != text {
				t.Errorf("%s holds %q, was %q", path, after[path], text)
			}
		}
		if len(after) != len(before)+3 || after[filepath.Join(dir, "plugin.json")] != string(want["plugin.json"]) || after[filepath.Join(dir, "hooks.json")] != string(want["hooks.json"]) {
			t.Errorf("agy's home holds %q", after)
		}
	}
	c.stdout.Reset()
	if code := c.run("uninstall", "hooks"); code != 0 || !strings.Contains(c.stdout.String(), "attn: removed its plugin from "+dir+"\n") {
		t.Errorf("uninstall: exit %d, %s%s", code, c.stdout.String(), c.stderr.String())
	}
	if after := there(); !maps.Equal(after, before) {
		t.Errorf("uninstall left %q, want %q", after, before)
	}
}

// The daemon has agy asked for your limits in a home of attn's own, in the daemon's
// environment without what ties a process to a session: a daemon can be started by
// hand in an agy.
func TestHowAgyIsAskedForYourLimits(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("attn asks on a Mac alone")
	}
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "planted")
	t.Setenv("OF_YOURS", "kept")
	dir, userHome := t.TempDir(), t.TempDir()
	h := home.Home{Path: filepath.Join(dir, "attn")}
	agy, asked := filepath.Join(dir, "agy"), filepath.Join(dir, "asked")
	ran := filepath.Join(userHome, ".gemini", "antigravity-cli", "conversation_summaries.db")
	if err := os.MkdirAll(filepath.Dir(ran), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		ran: "",
		agy: "#!/bin/sh\n[ \"$1\" = --version ] && echo 1.6.4 && exit\n{ echo \"$*\"; env; } > '" + asked + `'
echo '{"status":"SUCCESS","command":{"data":{"groups":[]}}}'
`,
	} {
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Harnesses{Set: map[string]config.HarnessSetting{antigravity.ID: {Enabled: true, Path: agy}}}
	a, ok := daemonHarnesses(cfg, func(string) string { return "" }, h, userHome, slog.New(slog.DiscardHandler)).Get(antigravity.ID)
	if !ok {
		t.Fatal("no antigravity")
	}
	if err := a.(harness.Refreshes).RefreshUsage(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(asked)
	if err != nil {
		t.Fatal(err)
	}
	args, env, _ := strings.Cut(string(b), "\n")
	if want := "--gemini_dir=" + h.Agy() + " --log-file=/dev/null usage --json"; args != want {
		t.Errorf("asked with %s, want %s", args, want)
	}
	// It isn't shown: it is that of whoever runs the test.
	if !strings.Contains(env, "OF_YOURS=kept\n") {
		t.Error("asked without the daemon's environment")
	}
	if strings.Contains(env, "planted") {
		t.Error("asked with a session's token")
	}
}

// attn hook antigravity answers {} alone, whatever it is given, and hands on what
// attn uses of the event: never the prompt's words.
func TestHookAntigravity(t *testing.T) {
	s := startAPI(t, nil, healthy)
	markHome(t, s.Home)
	t.Setenv("ITERM_SESSION_ID", "w0t1p0:0D5F2A6E-1111-4222-8333-944455556666")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli") // Claude's check stays Claude's
	run := func(event, input string) []model.HookEvent {
		t.Helper()
		before := len(s.Node.Ingested())
		c := &testCLI{t: t, stdin: input}
		if code := c.run("hook", "antigravity", event); code != 0 || c.stdout.String() != "{}\n" || c.stderr.Len() != 0 {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", event, code, c.stdout.String(), c.stderr.String())
		}
		return s.Node.Ingested()[before:]
	}
	got := slices.Concat(run("PreInvocation", antigravityFixture(t, "PreInvocation")), run("Stop", antigravityFixture(t, "Stop-stillrunning")), run("Stop", antigravityFixture(t, "Stop-subagent-fullyidle")))
	if len(got) != 3 {
		t.Fatalf("ingested %+v", got)
	}
	for i, e := range got {
		if e.Harness != "antigravity" || e.ID == "" || e.SessionID == "" || !e.At.Equal(cliNow) || e.TerminalID != "0D5F2A6E-1111-4222-8333-944455556666" || e.Subagent != (i == 2) {
			t.Errorf("%d: %+v", i, e)
		}
		// The test, no agy, ran it.
		if len(e.Ancestry) != 0 {
			t.Errorf("%d names %q", i, e.Ancestry)
		}
	}
	if got[0].PromptHash == "" || got[1].Background == nil || *got[1].Background == 0 {
		t.Errorf("the prompt's: %+v, the turn's end: %+v", got[0], got[1])
	}
	if b, err := json.Marshal(got); err != nil || strings.Contains(string(b), "multiple-choice") || strings.Contains(string(b), "transcript_full") {
		t.Errorf("handed on %s, %v", b, err)
	}
	for name, given := range map[string]struct{ event, input string }{
		"an event attn doesn't take": {"PreToolUse", antigravityFixture(t, "PreInvocation")},
		"none":                       {"", "{}"},
		"two":                        {"Stop Stop", "{}"},
	} {
		if e := run(given.event, given.input); len(e) != 0 {
			t.Errorf("%s: handed on %+v", name, e)
		}
	}
}

// An event of agy's goes by the agy that ran the hook, through the shell agy runs
// it in, by either name an agy goes by, and by no other process above it.
func TestWhichAgyRanTheHook(t *testing.T) {
	args, input := []string{antigravity.ID, "Stop"}, antigravityFixture(t, "Stop-fullyidle")
	for _, tt := range []struct {
		name  string
		links []string
		want  int // which of those named, from 0; -1 for none
	}{
		{"an agy", []string{"agy", "sh", chainHook}, 0},
		{"an agy since updated", []string{"agy.1798086561585268000.old", "sh", chainHook}, 0},
		{"a headless one an agy runs", []string{"agy", "sh", "agy", "sh", chainHook}, 1},
		{"another program", []string{"agy", "agyx", "sh", chainHook}, -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, keys := runChain(t, input, args, tt.links...)
			var want []string
			if tt.want >= 0 {
				want = keys[tt.want : tt.want+1]
			}
			if !slices.Equal(pidsOf(t, e.Ancestry), pidsOf(t, want)) || e.Harness != antigravity.ID || e.SessionID == "" {
				t.Errorf("%+v, want the one of %q in %q", e, want, keys)
			}
		})
	}
}

// With no daemon the event waits in the spool, by its harness.
func TestHookAntigravitySpools(t *testing.T) {
	marked := t.TempDir()
	markHome(t, marked)
	t.Setenv("ATTN_HOME", marked)
	c := &testCLI{t: t, stdin: antigravityFixture(t, "Stop-fullyidle")}
	if code := c.run("hook", "antigravity", "Stop"); code != 0 || c.stdout.String() != "{}\n" {
		t.Fatalf("exit %d, %q", code, c.stdout.String())
	}
	events, bad, err := hook.Spool{Path: home.Home{Path: marked}.HookSpool()}.Drain()
	if err != nil || bad != 0 || len(events) != 1 || events[0].Harness != "antigravity" || events[0].Event != "Stop" {
		t.Errorf("spooled %+v, %d, %v", events, bad, err)
	}
}

// doctor says which agy attn finds, whether it can read what agy keeps, and how
// attn's plugin stands in it.
func TestDoctorOnAntigravity(t *testing.T) {
	const (
		found   = "✓ AGY (PATH); "
		none    = "no conversations in HOME/antigravity-cli yet"
		plugins = "HOME/config/plugins/attn"
		missing = "! not installed in " + plugins + ": attn install hooks puts it there; until then attn sees a turn's end at its next look, up to 15s later"
	)
	installed := func(attn string) func(t *testing.T, c *testCLI, agyHome string) {
		return func(t *testing.T, c *testCLI, agyHome string) {
			// This test's binary isn't named attn.
			c.onPath["attn"] = filepath.Join(filepath.Dir(c.onPath["agy"]), "attn")
			if err := os.WriteFile(c.onPath["attn"], nil, 0o700); err != nil {
				t.Fatal(err)
			}
			site := harness.Site{In: filepath.Join(agyHome, "config", "plugins"), Attn: cmp.Or(attn, c.onPath["attn"]), Bin: c.onPath["agy"]}
			if _, err := antigravity.Kind.Hooks.Put(site); err != nil {
				t.Fatal(err)
			}
		}
	}
	heard := func(hooks model.Hooks) model.Status {
		hooks.Installed = true
		return model.Status{Harnesses: []model.HarnessStatus{{ID: "antigravity", Hooks: hooks}}}
	}
	for _, tt := range []struct {
		name  string
		setUp func(t *testing.T, c *testCLI, agyHome string)
		st    model.Status
		agy   string // its line, AGY and HOME standing for the paths
		hooks string // likewise
	}{
		{name: "as you start with it", agy: found + none, hooks: missing},
		{name: "no agy", setUp: func(_ *testing.T, c *testCLI, _ string) { delete(c.onPath, "agy") },
			agy: "! agy isn't on your PATH, so attn can't tell which version is installed; set ATTN_AGY_BIN to its path, " +
				"or give it in config.yaml (harnesses: antigravity: path:); " + none,
			hooks: missing},
		{name: "one that says no version", setUp: func(t *testing.T, c *testCLI, _ string) {
			if err := os.WriteFile(c.onPath["agy"], []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, agy: "✓ AGY (PATH); " + none, hooks: missing},
		{name: "a conversation of another kind", setUp: func(t *testing.T, _ *testCLI, agyHome string) {
			dir := filepath.Join(agyHome, "antigravity-cli", "conversations")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "a.db"), []byte("not a database, and long enough to be read as one"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, agy: "! AGY (PATH); 1 of the 1 newest conversations in HOME/antigravity-cli can't be read, or are written in a way this attn doesn't know " +
			"(read it: file is not a database (26)), so it can't tell what their agents do", hooks: missing},
		{name: "some the daemon can't see", st: model.Status{Harnesses: []model.HarnessStatus{{ID: "antigravity", Poll: model.Poll{SkippedEntries: 2}}}},
			agy: "! AGY (PATH); " + none + "; attn can't see 2 of its processes or sessions: the daemon's log says why", hooks: missing},
		{name: "enabled since the daemon started", st: model.Status{Harnesses: []model.HarnessStatus{{ID: "claude"}}},
			agy: "! AGY (PATH); " + none + "; config.yaml enables it, but the running daemon doesn't know it yet: attn daemon restart takes it", hooks: missing},
		{name: "another attn's", setUp: installed("/opt/other/attn"),
			agy: found + none, hooks: "! " + plugins + " holds a plugin that isn't this attn's: attn install hooks puts attn's there, unless the folder is someone else's"},
		{name: "active", setUp: installed(""), st: heard(model.Hooks{Events: 4, Unmatched: model.UnmatchedHooks{NoProcess: 1}}),
			agy: found + none, hooks: "✓ installed in " + plugins + ", and turned on"},
		{name: "turned off", setUp: func(t *testing.T, c *testCLI, agyHome string) {
			installed("")(t, c, agyHome)
			if err := os.WriteFile(filepath.Join(agyHome, "config", "config.json"), []byte(`{"plugins":{"attn":{"enabled":false}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, agy: found + none, hooks: "! attn's plugin in it waits for you: run agy plugin enable attn (" + plugins + ")"},
		{name: "nothing heard", setUp: installed(""), st: heard(model.Hooks{Quiet: 2}),
			agy: found + none, hooks: "! installed in " + plugins + ", but nothing has come from it, though 2 sessions began a turn: close each session and open it again"},
		{name: "nothing matched", setUp: installed(""), st: heard(model.Hooks{Events: 3, Unmatched: model.UnmatchedHooks{NoProcess: 3}}),
			agy: found + none, hooks: "! installed in " + plugins + ", but attn could match none of the 3 events it sent to a session: the daemon's log says why (hook event lost)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, agyHome := agyCLI(t, "1.6.4")
			path := c.onPath["agy"]
			if tt.setUp != nil {
				tt.setUp(t, c, agyHome)
			}
			h, err := home.Resolve()
			if err != nil {
				t.Fatal(err)
			}
			m := macLook{cfg: harnessesOf(h), userHome: os.Getenv("HOME"), st: tt.st, running: true}
			var got []string
			for _, f := range checkAntigravity(t.Context(), c.deps(), m) {
				mark := map[verdict]string{pass: "✓", warn: "!", fail: "✗"}[f.verdict]
				got = append(got, f.topic+" "+mark+" "+strings.ReplaceAll(strings.ReplaceAll(f.text, agyHome, "HOME"), path, "AGY"))
			}
			if want := []string{"antigravity " + tt.agy, "antigravity-hooks " + tt.hooks}; !slices.Equal(got, want) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// Doctor says so where agy is there but doesn't say its version, asking it once at
// most (a slow machine may cut it off before it begins), and nothing of a version
// where there is no agy to ask.
func TestDoctorOnAnAgyWithoutItsVersion(t *testing.T) {
	const unknown = "antigravity (Antigravity, its version unknown: agy --version took too long or failed)"
	for _, tt := range []struct {
		name, agy string // agy is what the one on PATH does, "" where there is none
		asked     int
		want      string
	}{
		{"it fails", "exit 1", 1, unknown},
		{"it says something else", "echo hello", 1, unknown},
		{"none", "", 0, "Antigravity"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, agyHome := agyCLI(t, "1.6.4")
			ran := filepath.Join(agyHome, "ran")
			if err := os.WriteFile(c.onPath["agy"], []byte("#!/bin/sh\necho x >> '"+ran+"'\n"+tt.agy+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			if tt.agy == "" {
				delete(c.onPath, "agy")
			}
			c.run("doctor")
			b, err := os.ReadFile(ran)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if n := strings.Count(string(b), "x"); n > tt.asked {
				t.Errorf("doctor ran agy %d times, want %d at most", n, tt.asked)
			}
			for line := range strings.Lines(c.stdout.String()) {
				if strings.Contains(line, " harnesses ") && (!strings.HasPrefix(line, "✓") || !strings.Contains(line, tt.want)) {
					t.Errorf("it says %q, want %q in it", line, tt.want)
				}
			}
			if !strings.Contains(c.stdout.String(), tt.want) {
				t.Errorf("it says\n%s", c.stdout.String())
			}
		})
	}
}

// Doctor says of an Antigravity that isn't installed only that, and asks agy its
// version once.
func TestDoctorWithAgyOff(t *testing.T) {
	c := doctorCLI(t)
	c.run("doctor")
	if out := c.stdout.String(); strings.Contains(out, "antigravity") || strings.Count(out, "Antigravity") != 1 {
		t.Errorf("Antigravity not installed, doctor says:\n%s", out)
	}
	c, agyHome := agyCLI(t, "1.6.4")
	ran := filepath.Join(agyHome, "ran")
	if err := os.WriteFile(c.onPath["agy"], []byte("#!/bin/sh\necho x >> '"+ran+"'\necho 1.6.4\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.run("doctor")
	if b, err := os.ReadFile(ran); err != nil || string(b) != "x\n" {
		t.Errorf("doctor ran agy %d times, %v", len(b)/2, err)
	}
	if out := c.stdout.String(); !strings.Contains(out, "antigravity-hooks") || !strings.Contains(out, "antigravity (Antigravity 1.6.4)") {
		t.Errorf("Antigravity on, doctor says:\n%s", out)
	}
}

func TestStatusOnAntigravity(t *testing.T) {
	const missing = "/opt/agy (1.6.4) · plugin not installed (attn install hooks)"
	for _, tt := range []struct {
		hooks model.Hooks
		poll  model.Poll
		want  string
	}{
		{model.Hooks{}, model.Poll{}, missing},
		{model.Hooks{}, model.Poll{SkippedEntries: 1}, missing + " · ⚠ attn can't see 1 of its processes or sessions"},
		{model.Hooks{Waiting: antigravity.Enable}, model.Poll{}, "/opt/agy (1.6.4) · plugin waiting for you: run agy plugin enable attn"},
		{model.Hooks{Installed: true, Events: 3, LastEventAt: cliNow.Add(-time.Minute), Unmatched: model.UnmatchedHooks{NoProcess: 1}}, model.Poll{},
			"/opt/agy (1.6.4) · plugin installed · last heard 1m ago · 3 events, 0 from the spool · 1 unmatched: 1 not from a session's own process"},
	} {
		hs := model.HarnessStatus{ID: "antigravity", Path: "/opt/agy", Version: "1.6.4", Hooks: tt.hooks, Poll: tt.poll}
		if got := harnessLine(hs, model.ClaudeInfo{}, cliNow); got != tt.want {
			t.Errorf("%+v:\n got %q\nwant %q", tt.hooks, got, tt.want)
		}
	}
}
