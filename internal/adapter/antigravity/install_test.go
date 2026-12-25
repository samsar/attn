package antigravity

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// The attn whose plugin a test puts in, and the home agy keeps everything in.
const testAttn = "/opt/my attn/attn"

// ready has attn put its plugin in agy until t ends, as it will once nothing
// holds it back.
func ready(t *testing.T) {
	t.Helper()
	known := model.Harnesses
	t.Cleanup(func() { model.Harnesses = known })
	model.Harnesses = slices.Clone(known)
	for i := range model.Harnesses {
		if model.Harnesses[i].ID == ID {
			model.Harnesses[i].Facts.HooksHeld = ""
		}
	}
}

// siteIn is where attn's plugin goes in the user's home, beside an agy that says
// it is version, or nothing where that is "".
func siteIn(t *testing.T, userHome, version string) harness.Site {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "agy")
	script := "#!/bin/sh\necho " + version + "\n"
	if version == "" {
		script = "#!/bin/sh\nexit 1\n"
	}
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return harness.Site{In: Kind.Hooks.In(harness.Place{UserHome: userHome, Getenv: func(string) string { return "/elsewhere" }}), Attn: testAttn, Bin: bin}
}

// holds is each file and folder in dir, by its path there, with a file's text.
func holds(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if e.IsDir() {
			found[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(path)
		found[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// For now nothing puts attn's plugin in an agy, on this Mac or on a host: a
// waiting step in agy's records must stand over a hook's word first.
func TestThePluginIsHeldBack(t *testing.T) {
	userHome := t.TempDir()
	put(t, filepath.Join(userHome, ".gemini", "settings.json"), "{}")
	before := holds(t, userHome)
	for _, onHost := range []bool{false, true} {
		s := siteIn(t, userHome, "1.6.4")
		s.OnHost = onHost
		e, err := Kind.Hooks.Put(s)
		if want := "attn doesn't put its plugin in Antigravity yet: it goes by Antigravity's own records"; err == nil || err.Error() != want || e != (harness.Edit{}) {
			t.Errorf("on a host %v: %+v, %v; want %q", onHost, e, err, want)
		}
	}
	if after := holds(t, userHome); !maps.Equal(after, before) {
		t.Errorf("left %q", after)
	}
}

// The plugin goes in as two files agy reads, runs attn for both events without
// ever failing a session, goes in again without a change, and comes out leaving
// agy's home as it was, whether agy had made its plugins' folder or not.
func TestThePluginInAndOut(t *testing.T) {
	ready(t)
	for name, had := range map[string]string{"a new home": "", "one with plugins": "config/plugins", "one with a config": "config"} {
		t.Run(name, func(t *testing.T) {
			userHome := t.TempDir()
			put(t, filepath.Join(userHome, ".gemini", "antigravity-cli", "settings.json"), "{}")
			if err := os.MkdirAll(filepath.Join(userHome, ".gemini", had), 0o700); err != nil {
				t.Fatal(err)
			}
			before, s := holds(t, userHome), siteIn(t, userHome, OldestVersion)
			dir := filepath.Join(userHome, ".gemini", "config", "plugins", "attn")
			if got := Kind.Hooks.Path(s.In); got != dir {
				t.Fatalf("goes in %s, want %s", got, dir)
			}
			if Kind.Hooks.Stand(s).In {
				t.Error("there before it is put there")
			}
			e, err := Kind.Hooks.Put(s)
			if err != nil || !e.Changed || e.Did != "installed its plugin in "+dir || e.Next == "" || e.Reports == "" {
				t.Fatalf("put: %+v, %v", e, err)
			}
			if stand := Kind.Hooks.Stand(s); stand != (harness.Stand{In: true}) {
				t.Errorf("stands %+v", stand)
			}
			there := holds(t, dir)
			var hooks map[string]map[string][]map[string]any
			if err := json.Unmarshal([]byte(there["hooks.json"]), &hooks); err != nil {
				t.Fatal(err)
			}
			for _, event := range []string{"PreInvocation", "Stop"} {
				got := hooks["attn"][event]
				if want := "'/opt/my attn/attn' hook antigravity " + event + " 2>/dev/null || true"; len(got) != 1 || got[0]["type"] != "command" || got[0]["command"] != want || got[0]["timeout"] != 2.0 {
					t.Errorf("%s runs %v, want %q", event, got, want)
				}
			}
			if len(hooks) != 1 || len(hooks["attn"]) != 2 {
				t.Errorf("hooks.json: %s", there["hooks.json"])
			}
			var says map[string]string
			if err := json.Unmarshal([]byte(there["plugin.json"]), &says); err != nil || says["name"] != "attn" {
				t.Errorf("plugin.json: %s, %v", there["plugin.json"], err)
			}
			all := holds(t, userHome)
			if e, err := Kind.Hooks.Put(s); err != nil || e.Changed || e.Did != "its plugin already installed in "+dir || !maps.Equal(holds(t, userHome), all) {
				t.Errorf("put again: %+v, %v", e, err)
			}
			if e, err := Kind.Hooks.Take(s); err != nil || !e.Changed || e.Did != "removed its plugin from "+dir {
				t.Errorf("take: %+v, %v", e, err)
			}
			if after := holds(t, userHome); !maps.Equal(after, before) {
				t.Errorf("left %q, want %q", after, before)
			}
			if e, err := Kind.Hooks.Take(s); err != nil || e != (harness.Edit{}) {
				t.Errorf("take again: %+v, %v", e, err)
			}
		})
	}
}

// Nothing is written without an agy that has run here and says a version attn's
// plugin goes in, and each refusal says what to do.
func TestThePluginRefused(t *testing.T) {
	ready(t)
	for _, tt := range []struct {
		name, version string
		noHome, noBin bool
		want          string
	}{
		{name: "never run", version: "1.6.4", noHome: true, want: "run agy once, then attn install hooks again"},
		{name: "not there", noBin: true, want: "agy isn't on your PATH"},
		{name: "says no version", want: "didn't say its own"},
		{name: "too old", version: "1.6.2", want: "attn's plugin needs agy 1.6.3 or later, and "},
		{name: "older by a number of two digits", version: "1.5.30", want: "is 1.5.30: run agy update, then attn install hooks again"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			userHome := t.TempDir()
			if !tt.noHome {
				put(t, filepath.Join(userHome, ".gemini", "settings.json"), "{}")
			}
			before, s := holds(t, userHome), siteIn(t, userHome, tt.version)
			if tt.noBin {
				s.Bin = ""
			}
			e, err := Kind.Hooks.Put(s)
			if err == nil || !strings.Contains(err.Error(), tt.want) || e.Changed || errors.Is(err, ErrNoHome) != tt.noHome {
				t.Errorf("%+v, %v; want %q", e, err, tt.want)
			}
			if after := holds(t, userHome); !maps.Equal(after, before) {
				t.Errorf("left %q", after)
			}
		})
	}
}

// A folder named attn that holds anything attn didn't write stays as it is, put
// and take: another's plugin, one with a file of yours beside attn's, a link.
func TestAnothersFolderIsLeftAlone(t *testing.T) {
	ready(t)
	attns, err := PluginFiles(testAttn)
	if err != nil {
		t.Fatal(err)
	}
	for name, files := range map[string]map[string]string{
		"a stranger's":            {"plugin.json": `{"name":"attn"}`, "hooks.json": `{"attn":{"Stop":[{"type":"command","command":"say done"}]}}`},
		"attn's name, no hooks":   {"plugin.json": `{"name":"attn"}`},
		"yours beside attn's":     {"plugin.json": string(attns["plugin.json"]), "hooks.json": string(attns["hooks.json"]), "skills/mine/SKILL.md": "mine"},
		"your hook among attn's":  {"plugin.json": string(attns["plugin.json"]), "hooks.json": strings.Replace(string(attns["hooks.json"]), `"attn": {`, `"mine": {}, "attn": {`, 1)},
		"no JSON":                 {"plugin.json": "{", "hooks.json": "{"},
		"a folder for hooks.json": {"plugin.json": string(attns["plugin.json"]), "hooks.json/x": ""},
	} {
		t.Run(name, func(t *testing.T) {
			userHome := t.TempDir()
			s := siteIn(t, userHome, "1.6.4")
			dir := Kind.Hooks.Path(s.In)
			for file, text := range files {
				put(t, filepath.Join(dir, file), text)
			}
			before := holds(t, userHome)
			if e, err := Kind.Hooks.Put(s); !errors.Is(err, ErrNotAttns) || !strings.Contains(err.Error(), dir) || e.Changed {
				t.Errorf("put: %+v, %v", e, err)
			}
			if Kind.Hooks.Stand(s).In {
				t.Error("stands as attn's")
			}
			onHost := s
			onHost.OnHost = true
			if e, err := Kind.Hooks.Put(onHost); err != nil || !e.Theirs || e.Changed {
				t.Errorf("put, on a host: %+v, %v", e, err)
			}
			if after := holds(t, userHome); !maps.Equal(after, before) {
				t.Errorf("put left %q", after)
			}
			if _, err := Kind.Hooks.Take(s); err != nil {
				t.Error(err)
			}
			after := holds(t, dir)
			for file, text := range files {
				if name := filepath.Base(file); after[file] != text && string(attns[name]) != text {
					t.Errorf("take left %s as %q, want %q", file, after[file], text)
				}
			}
		})
	}

	userHome, elsewhere := t.TempDir(), t.TempDir()
	s := siteIn(t, userHome, "1.6.4")
	if err := os.MkdirAll(s.In, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, Kind.Hooks.Path(s.In)); err != nil {
		t.Fatal(err)
	}
	if _, err := Kind.Hooks.Put(s); !errors.Is(err, ErrNotAttns) {
		t.Errorf("a link: put: %v", err)
	}
	if e, err := Kind.Hooks.Take(s); err != nil || e.Changed {
		t.Errorf("a link: take: %+v, %v", e, err)
	}
	if left := holds(t, elsewhere); len(left) != 1 {
		t.Errorf("wrote through the link: %q", left)
	}
}

// On this Mac the plugin of an older or a moved attn is replaced, and comes out
// whoever's it is; on a host it is someone else's, and stays.
func TestAnotherAttnsPlugin(t *testing.T) {
	ready(t)
	userHome := t.TempDir()
	put(t, filepath.Join(userHome, ".gemini", "settings.json"), "{}")
	s := siteIn(t, userHome, "1.6.4")
	other := s
	other.Attn = "/opt/other/attn"
	if _, err := Kind.Hooks.Put(other); err != nil {
		t.Fatal(err)
	}
	theirs, onHost := holds(t, userHome), s
	onHost.OnHost = true
	if e, err := Kind.Hooks.Put(onHost); err != nil || !e.Theirs || !maps.Equal(holds(t, userHome), theirs) {
		t.Errorf("put, on a host: %+v, %v", e, err)
	}
	if e, err := Kind.Hooks.Take(onHost); err != nil || e.Changed || !maps.Equal(holds(t, userHome), theirs) {
		t.Errorf("take, on a host: %+v, %v", e, err)
	}
	if e, err := Kind.Hooks.Put(s); err != nil || !e.Changed || !Kind.Hooks.Stand(s).In || Kind.Hooks.Stand(other).In {
		t.Errorf("put: %+v, %v", e, err)
	}
	if e, err := Kind.Hooks.Take(other); err != nil || !e.Changed {
		t.Errorf("take: %+v, %v", e, err)
	}
	if left := holds(t, filepath.Join(userHome, ".gemini")); len(left) != 2 {
		t.Errorf("left %q", left)
	}
	// What a write left as it was cut short comes out too.
	put(t, filepath.Join(Kind.Hooks.Path(s.In), ".hooks.json.attn-123"), "{")
	if _, err := Kind.Hooks.Take(s); err != nil {
		t.Error(err)
	}
	if left := holds(t, s.In); len(left) != 1 {
		t.Errorf("left %q", left)
	}
}

// A plugin you turned off in agy is there and waits for you: by agy's config,
// which wins over the plugin's own word, or in the plugin's files. The adapter
// says the same, and doesn't count it as installed.
func TestThePluginTurnedOff(t *testing.T) {
	ready(t)
	inWorld(t, func(t *testing.T, w *world) {
		files, err := PluginFiles(testAttn)
		if err != nil {
			t.Fatal(err)
		}
		in := filepath.Join(w.home, "config", "plugins")
		s := harness.Site{In: in, Attn: testAttn}
		for _, tt := range []struct {
			name, config    string
			disabled, unset bool // in plugin.json, and in hooks.json
			off             bool
		}{
			{name: "nothing said"},
			{name: "turned off", config: `{"plugins":{"attn":{"enabled":false}}}`, off: true},
			{name: "turned on", config: `{"plugins":{"attn":{"enabled":true}}}`},
			{name: "another turned off", config: `{"plugins":{"mine":{"enabled":false}}}`},
			{name: "a config attn can't read", config: `{"plugins":[`},
			{name: "off in its own file", disabled: true, off: true},
			{name: "off in its own file, turned on", config: `{"plugins":{"attn":{"enabled":true}}}`, disabled: true},
			{name: "its hooks off", config: `{"plugins":{"attn":{"enabled":true}}}`, unset: true, off: true},
		} {
			texts := map[string]string{"plugin.json": string(files["plugin.json"]), "hooks.json": string(files["hooks.json"])}
			if tt.disabled {
				texts["plugin.json"] = strings.Replace(texts["plugin.json"], `"name"`, `"disabled": true, "name"`, 1)
			}
			if tt.unset {
				texts["hooks.json"] = strings.Replace(texts["hooks.json"], `"attn": {`, `"attn": {"enabled": false,`, 1)
			}
			for name, text := range texts {
				put(t, filepath.Join(in, "attn", name), text)
			}
			if err := os.Remove(filepath.Join(w.home, "config", "config.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if tt.config != "" {
				put(t, filepath.Join(w.home, "config", "config.json"), tt.config)
			}
			waiting := ""
			if tt.off {
				waiting = "run agy plugin enable attn"
			}
			if got := Kind.Hooks.Stand(s); got != (harness.Stand{In: true, Waiting: waiting}) {
				t.Errorf("%s: stands %+v", tt.name, got)
			}
			for range 2 {
				if got := w.a.HooksInstalled(); got == tt.off || w.a.HooksWaiting() != waiting || w.a.HooksUnsure() != "" {
					t.Errorf("%s: installed %v, waiting %q", tt.name, got, w.a.HooksWaiting())
				}
			}
		}
		if _, err := Kind.Hooks.Take(s); err != nil {
			t.Fatal(err)
		}
		if w.a.HooksInstalled() || w.a.HooksWaiting() != "" {
			t.Errorf("taken out: installed, or waiting %q", w.a.HooksWaiting())
		}
	})
}

// What ties a process to an agy's session goes from anything attn leaves
// running, its server's token first; how you set agy up stays.
func TestSessionVariables(t *testing.T) {
	for name, want := range map[string]bool{
		"ANTIGRAVITY_CONVERSATION_ID": true, "ANTIGRAVITY_CSRF_TOKEN": true, "ANTIGRAVITY_LS_ADDRESS": true,
		"AGY_CLI_THEME": false, "AGY_CLI_DISABLE_AUTO_UPDATE": false, "GEMINI_API_KEY": false, "PATH": false,
	} {
		if got := Kind.Env.Session(name); got != want {
			t.Errorf("%s: %t", name, got)
		}
	}
	if len(Kind.Env.Places) != 0 || len(Kind.SignIn.Args) != 0 {
		t.Errorf("attn takes a home from %q and signs in by %q, want neither yet", Kind.Env.Places, Kind.SignIn.Args)
	}
}

// The id is the one the rest of attn knows, and attn's plugin is a folder of its
// own there.
func TestKind(t *testing.T) {
	if facts := model.HarnessFactsOf(ID); ID != model.HarnessAntigravity || Kind.ID != ID || !facts.Plugin || !facts.Polled || !facts.LocalOnly || facts.HooksHeld == "" {
		t.Errorf("%q, %q: %+v", ID, Kind.ID, facts)
	}
	if got := model.HarnessWordsOf(ID); got.Command != command {
		t.Errorf("attn types %q and finds %q", got.Command, command)
	}
}
