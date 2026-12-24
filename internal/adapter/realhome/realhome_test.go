package realhome

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
)

// Every harness has a folder to keep out of, one added later too.
func TestEveryHarnessHasRoots(t *testing.T) {
	for _, k := range adapter.Kinds {
		if len(places(k, InHome("/Users/test"))) == 0 {
			t.Errorf("%s has no folder of its own that the tests keep out of", k.ID)
		}
	}
}

// A folder of a harness's in your home is yours however a path gets there: by
// its name, below it, through links, one to what isn't there yet too, or in
// another case. Anywhere else isn't.
func TestWithin(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	link := func(name, to string) string {
		t.Helper()
		path := filepath.Join(other, name)
		if err := os.Symlink(to, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, dir := range []string{filepath.Join(home, ".claude", "projects"), filepath.Join(home, "x")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../.codex", filepath.Join(home, "x", "up")); err != nil {
		t.Fatal(err)
	}
	all := folders(filepath.SplitList(Yours(InHome(home))))
	for _, tt := range []struct {
		name, path string
		yours      bool
	}{
		{"Claude's", filepath.Join(home, ".claude"), true},
		{"Claude's settings", filepath.Join(home, ".claude", "settings.json"), true},
		{"Codex's", filepath.Join(home, ".codex"), true},
		{"OpenCode's config", filepath.Join(home, ".config", "opencode", "plugins"), true},
		{"OpenCode's database", filepath.Join(home, ".local", "share", "opencode", "opencode.db"), true},
		{"Antigravity's", filepath.Join(home, ".gemini", "config", "plugins", "attn"), true},
		{"in another case", filepath.Join(home, ".Claude", "config"), true},
		{"with dots in it", home + "/x/../.claude/projects", true},
		{"a link to it", link("claude", filepath.Join(home, ".claude")), true},
		{"below a link to it", filepath.Join(link("claude2", filepath.Join(home, ".claude")), "settings.json"), true},
		{"a link to your home", filepath.Join(link("me", home), ".claude"), true},
		{"a link to one that isn't there yet", link("codex", filepath.Join(home, ".codex")), true},
		{"below a link to one that isn't there yet", filepath.Join(link("codex2", filepath.Join(home, ".codex")), "hooks.json"), true},
		{"a link to a link", link("again", filepath.Join(other, "codex")), true},
		{"a relative link, below a link", filepath.Join(link("x", filepath.Join(home, "x")), "up", "hooks.json"), true},
		{"a link to itself", link("loop", filepath.Join(other, "loop")), false},
		{"a link to what is below itself", link("deep", filepath.Join(other, "deep", "er")), false},
		{"another folder of yours", filepath.Join(home, "projects"), false},
		{"one that begins like it", filepath.Join(home, ".claude-test"), false},
		{"your home", home, false},
		{"elsewhere", filepath.Join(other, ".claude"), false},
	} {
		err := within(all, model.HarnessClaude, tt.path)
		if errors.Is(err, ErrYours) != tt.yours {
			t.Errorf("%s: %v, want it yours: %v", tt.name, err, tt.yours)
		}
	}
}

// Each harness, named, whose things the environment puts in the home of whoever
// runs this, by HOME or by a variable of its own, whatever HOME says.
func TestCheck(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	throwaway := t.TempDir()
	env := func(set map[string]string) func(string) string {
		return func(name string) string {
			if v, ok := set[name]; ok {
				return v
			}
			if name == "HOME" {
				return throwaway
			}
			return ""
		}
	}
	if err := Check(env(nil)); err != nil {
		t.Errorf("in a throwaway home: %v", err)
	}
	err = Check(env(map[string]string{"HOME": me.HomeDir}))
	for _, id := range adapter.Kinds.IDs() {
		if !errors.Is(err, ErrYours) || !strings.Contains(err.Error(), model.HarnessWord(id)+": ") {
			t.Errorf("in your home, %s isn't named: %v", id, err)
		}
	}
	for _, name := range []string{config.ClaudeHomeEnv, config.CodexHomeEnv, "OPENCODE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		folder := map[string]string{
			config.ClaudeHomeEnv: ".claude", config.CodexHomeEnv: ".codex", "OPENCODE_CONFIG_DIR": ".config/opencode",
			"XDG_CONFIG_HOME": ".config", "XDG_DATA_HOME": ".local/share",
		}[name]
		if err := Check(env(map[string]string{name: filepath.Join(me.HomeDir, folder)})); !errors.Is(err, ErrYours) {
			t.Errorf("%s in your home: %v", name, err)
		}
	}
}

// What your environment named before the tests moved it is yours too, wherever it
// is: a HOME that isn't your account's, a folder that a variable names, and
// OpenCode's database, but not the folder that holds it. So is a link to it.
func TestCheckWhereYouKeepThem(t *testing.T) {
	yours, elsewhere := t.TempDir(), t.TempDir()
	was := map[string]string{
		"HOME": filepath.Join(yours, "home"), config.ClaudeHomeEnv: filepath.Join(yours, "work", "claude"),
		opencode.DatabaseEnv: filepath.Join(yours, "dbs", "oc.db"), "OPENCODE_CONFIG_DIR": "relative",
	}
	t.Setenv(YoursEnv, Yours(func(name string) string { return was[name] }))
	link := filepath.Join(elsewhere, "linked.db")
	if err := os.Symlink(was[opencode.DatabaseEnv], link); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, value, own string // own is the folder of yours it names, "" for none
	}{
		{"HOME", was["HOME"], filepath.Join(was["HOME"], ".claude")},
		{config.ClaudeHomeEnv, was[config.ClaudeHomeEnv], was[config.ClaudeHomeEnv]},
		{config.CodexHomeEnv, filepath.Join(was[config.ClaudeHomeEnv], "below"), was[config.ClaudeHomeEnv]},
		{opencode.DatabaseEnv, was[opencode.DatabaseEnv], was[opencode.DatabaseEnv]},
		{opencode.DatabaseEnv, link, was[opencode.DatabaseEnv]},
		{opencode.DatabaseEnv, filepath.Join(yours, "dbs", "another.db"), ""},
		{config.ClaudeHomeEnv, filepath.Join(yours, "work"), ""},
	} {
		err := Check(func(name string) string {
			switch name {
			case tt.name:
				return tt.value
			case "HOME":
				return elsewhere
			}
			return ""
		})
		if errors.Is(err, ErrYours) != (tt.own != "") || tt.own != "" && !strings.Contains(err.Error(), "("+tt.own+")") {
			t.Errorf("%s=%s: %v, want it yours by %q", tt.name, tt.value, err, tt.own)
		}
	}
}
