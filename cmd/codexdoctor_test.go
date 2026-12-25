package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

const codexOn = "harnesses:\n  codex:\n    enabled: true\n"

// codexSaying writes at path a codex that says said of its sign-in, as codex
// login status does, exiting with code; its provider needs an account.
func codexSaying(t *testing.T, path, said string, code int) {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
"login status") echo '%s' >&2; exit %d ;;
app-server) read -r l; echo '{"id":1,"result":{}}'; read -r l; read -r l; echo '{"id":2,"result":{"requiresOpenaiAuth":true}}'; read -r l ;;
*) exit 9 ;;
esac
`, said, code)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

// codexCLI is a CLI that runs Codex, with a codex on PATH, signed in, and a
// home for it.
func codexCLI(t *testing.T) (c *testCLI, codexHome string) {
	t.Helper()
	c, _ = harnessCLI(t, codexOn)
	codexHome = t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	dir := filepath.Join(t.TempDir(), "releases", "0.180.0-aarch64-apple-darwin", "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c.onPath["codex"] = filepath.Join(dir, "codex")
	codexSaying(t, c.onPath["codex"], "Logged in using ChatGPT", 0)
	return c, codexHome
}

// writeRollout writes the rollout of session n, whose first line is of the
// form attn knows, or isn't.
func writeRollout(t *testing.T, codexHome string, n int, known bool) {
	t.Helper()
	id := fmt.Sprintf("01b00000-0000-7000-9000-%012d", n)
	kind := "session_meta"
	if !known {
		kind = "session_header"
	}
	path := filepath.Join(codexHome, "sessions", "2026", "01", "02", fmt.Sprintf("rollout-2026-01-02T13-00-%02d-%s.jsonl", n, id))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"timestamp":"2026-01-02T13:00:00Z","ordinal":0,"type":%q,"payload":{"id":%q,"cwd":"/p","source":"cli","history_mode":"paginated"}}`+"\n", kind, id)
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

func installCodexHooks(t *testing.T, codexHome string) {
	t.Helper()
	if _, err := codex.Kind.Hooks.Put(harness.Site{In: codex.HooksFile(codexHome), Attn: "/opt/attn", Backups: t.TempDir(), Now: cliNow}); err != nil {
		t.Fatal(err)
	}
}

// doctor says which codex attn finds, whether it is signed in, whether attn can
// read its sessions, and whether Codex runs attn's hooks, which Codex alone knows.
func TestDoctorOnCodex(t *testing.T) {
	heard := func(events, quiet int) model.Status {
		return model.Status{Harnesses: []model.HarnessStatus{{ID: "codex", Hooks: model.Hooks{Installed: true, Events: events, Quiet: quiet}}}}
	}
	trusted := func(t *testing.T, c *testCLI, codexHome string) {
		installCodexHooks(t, codexHome)
		c.codexHooks = codex.HooksTrusted
	}
	const noHooks = "until then attn goes by its transcripts, where one that waits for your approval reads as running"
	for _, tt := range []struct {
		name  string
		setUp func(t *testing.T, c *testCLI, codexHome string)
		st    model.Status
		codex string // its line, CODEX and HOME standing for the paths
		hooks string // likewise; "" for none
	}{
		{"as you start with it", func(*testing.T, *testCLI, string) {}, model.Status{},
			"✓ CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no sessions in HOME yet",
			"! not installed in HOME/hooks.json: attn install hooks adds them; " + noHooks},
		{"all well", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			writeRollout(t, codexHome, 1, true)
		}, heard(3, 1),
			"! CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no index of Codex's threads that attn can read: there is no state_5.sqlite in HOME, so attn reads each transcript instead: 1 session",
			"✓ installed in HOME/hooks.json, and Codex runs them"},
		{"transcripts of another form", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			for n := range 7 {
				writeRollout(t, codexHome, n, n < 4)
			}
		}, heard(0, 0),
			"! CODEX (PATH), Codex 0.180.0; signed in (chatgpt); 3 of the 5 newest transcripts in HOME can't be read, or aren't of a form this attn knows, so it can't tell what their sessions do",
			"✓ installed in HOME/hooks.json, and Codex runs them"},
		{"never heard from", trusted, heard(0, 2),
			"✓ CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no sessions in HOME yet",
			"! installed in HOME/hooks.json, and Codex says it runs them, but none has reached attn, though 2 sessions began a turn: close each session and open it again"},
		{"the daemon can't ask", trusted, model.Status{Harnesses: []model.HarnessStatus{{ID: "codex", Hooks: model.Hooks{Unsure: "attn finds no codex"}}}},
			"✓ CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no sessions in HOME yet",
			"! installed in HOME/hooks.json, and Codex runs them, but the running daemon can't tell: attn finds no codex"},
		{"some the daemon can't see", trusted, model.Status{Harnesses: []model.HarnessStatus{{ID: "codex", Hooks: model.Hooks{Installed: true}, Poll: model.Poll{SkippedEntries: 2}}}},
			"! CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no sessions in HOME yet; attn can't see 2 of its processes or sessions: the daemon's log says why",
			"✓ installed in HOME/hooks.json, and Codex runs them"},
		{"waiting for you", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			c.codexHooks = codex.HooksUntrusted
		}, model.Status{},
			"✓ CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no sessions in HOME yet",
			"! attn's hooks in it wait for you: run codex, then /hooks, and trust attn's (HOME/hooks.json); " + noHooks},
		{"turned off", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			c.codexHooks = codex.HooksOff
		}, model.Status{},
			"✓ CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no sessions in HOME yet",
			"! installed in HOME/hooks.json, and Codex lists none of them: its config, or your organization's, turns such hooks off; " + noHooks},
		{"no answer", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			c.codexSays = errors.New("it didn't answer")
		}, model.Status{},
			"✓ CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no sessions in HOME yet",
			"! installed in HOME/hooks.json; doctor couldn't learn whether Codex runs them: it didn't answer"},
		{"an event's hook gone", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			doc := fmt.Sprintf(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":%q}]}]}}`, codex.Hooks("/opt/attn")[9].Command)
			if err := os.WriteFile(codex.HooksFile(codexHome), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}, model.Status{},
			"✓ CODEX (PATH), Codex 0.180.0; signed in (chatgpt); no sessions in HOME yet",
			"! installed in HOME/hooks.json for 1 of 12 events: attn install hooks adds the others"},
		{"no codex", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			delete(c.onPath, "codex")
		}, model.Status{},
			"! codex isn't on your PATH, so attn can't tell which version is installed, or ask it whether it runs attn's hooks; " +
				"set ATTN_CODEX_BIN to its path, or give it in config.yaml (harnesses: codex: path:); no sessions in HOME yet",
			"! installed in HOME/hooks.json; doctor finds no codex to ask whether it runs them"},
		{"signed out", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			codexSaying(t, c.onPath["codex"], "Not logged in", 1)
		}, model.Status{},
			"! CODEX (PATH), Codex 0.180.0; not signed in: codex login signs it in; no sessions in HOME yet",
			"✓ installed in HOME/hooks.json, and Codex runs them"},
		{"a sign-in attn can't read", func(t *testing.T, c *testCLI, codexHome string) {
			trusted(t, c, codexHome)
			codexSaying(t, c.onPath["codex"], "Error loading configuration: sk-planted", 1)
		}, model.Status{},
			"! CODEX (PATH), Codex 0.180.0; attn can't tell whether it is signed in: codex login status exited with status 1; no sessions in HOME yet",
			"✓ installed in HOME/hooks.json, and Codex runs them"},
		{"no home", func(t *testing.T, _ *testCLI, codexHome string) {
			if err := os.Remove(codexHome); err != nil {
				t.Fatal(err)
			}
		}, model.Status{},
			"! CODEX (PATH), Codex 0.180.0; there is no HOME: Codex makes it as it first runs, and then attn install hooks adds attn's hooks", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, codexHome := codexCLI(t)
			path := c.onPath["codex"]
			tt.setUp(t, c, codexHome)
			h, err := home.Resolve()
			if err != nil {
				t.Fatal(err)
			}
			m := macLook{cfg: harnessesOf(h), userHome: os.Getenv("HOME"), st: tt.st, running: true}
			var got []string
			for _, f := range checkCodex(t.Context(), c.deps(), m) {
				mark := map[verdict]string{pass: "✓", warn: "!", fail: "✗"}[f.verdict]
				text := strings.ReplaceAll(strings.ReplaceAll(f.text, codexHome, "HOME"), path, "CODEX")
				got = append(got, f.topic+" "+mark+" "+text)
			}
			want := []string{"codex " + tt.codex}
			if tt.hooks != "" {
				want = append(want, "codex-hooks "+tt.hooks)
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// Doctor and status speak of Codex where config.yaml enables it alone.
func TestDoctorWithCodexOff(t *testing.T) {
	c := doctorCLI(t)
	c.run("doctor")
	if out := c.stdout.String(); strings.Contains(out, "codex") {
		t.Errorf("Codex off, doctor says:\n%s", out)
	}
	c, _ = codexCLI(t)
	c.run("doctor")
	if out := c.stdout.String(); !strings.Contains(out, "codex-hooks") || !strings.Contains(out, "codex (Codex 0.180.0)") {
		t.Errorf("Codex on, doctor says:\n%s", out)
	}
}

func TestStatusOnCodex(t *testing.T) {
	for _, tt := range []struct {
		hooks model.Hooks
		poll  model.Poll
		want  string
	}{
		{model.Hooks{}, model.Poll{}, "/opt/codex (0.180.0) · hooks not installed (attn install hooks)"},
		{model.Hooks{Waiting: codex.Trust}, model.Poll{}, "/opt/codex (0.180.0) · hooks waiting for you: run codex, then /hooks, and trust attn's"},
		{model.Hooks{Unsure: "Codex lists none of them"}, model.Poll{}, "/opt/codex (0.180.0) · hooks installed, but Codex lists none of them"},
		{model.Hooks{Installed: true}, model.Poll{SkippedEntries: 1},
			"/opt/codex (0.180.0) · hooks installed · none heard yet · ⚠ attn can't see 1 of its processes or sessions"},
		{model.Hooks{Installed: true, Events: 2, LastEventAt: cliNow.Add(-time.Minute)}, model.Poll{ConsecutiveFailures: 1, LastError: "it took longer than 2s"},
			"/opt/codex (0.180.0) · hooks installed · last heard 1m ago · 2 events, 0 from the spool · ⚠ read failing 1 time: it took longer than 2s"},
	} {
		hs := model.HarnessStatus{ID: "codex", Path: "/opt/codex", Version: "0.180.0", Hooks: tt.hooks, Poll: tt.poll}
		if got := harnessLine(hs, model.ClaudeInfo{}, cliNow); got != tt.want {
			t.Errorf("%+v:\n got %q\nwant %q", tt.hooks, got, tt.want)
		}
	}
}

// attn install hooks puts attn's in Codex where config.yaml enables it, and
// uninstall takes them out whether or not it does.
func TestHooksInCodex(t *testing.T) {
	c, codexHome := codexCLI(t)
	markHome(t, os.Getenv("ATTN_HOME"))
	if err := os.Mkdir(filepath.Join(os.Getenv("HOME"), ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	const yours = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/Users/test/bin/fake-hook"}]}]}}`
	file := codex.HooksFile(codexHome)
	if err := os.WriteFile(file, []byte(yours), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("install", "hooks"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	out := c.stdout.String()
	if !strings.Contains(out, "attn: installed hooks for 12 events in "+file) || !strings.Contains(out, "Codex runs them once you trust them: run codex, then /hooks, and trust attn's") {
		t.Errorf("install says:\n%s", out)
	}
	// This test's binary isn't named attn, so a real attn's hooks are put in.
	if err := os.WriteFile(file, []byte(yours), 0o600); err != nil {
		t.Fatal(err)
	}
	installCodexHooks(t, codexHome)
	if err := os.WriteFile(filepath.Join(os.Getenv("ATTN_HOME"), "config.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("uninstall", "hooks"); code != 0 || !strings.Contains(c.stdout.String(), "attn: removed attn's hooks from "+file) {
		t.Fatalf("exit %d: %s%s", code, c.stdout.String(), c.stderr.String())
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != yours {
		t.Errorf("left %s, %v", b, err)
	}
}
