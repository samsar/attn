package config

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// harnesses: sets the default harness and Claude's path, parsed as
// strictly as every other setting: each problem at its line and column,
// and nothing taken while there is one.
func TestParseHarnesses(t *testing.T) {
	tests := []struct {
		name, file string
		want       Harnesses
		errs       []string // "line:column: message"
	}{
		{name: "none", file: "mouse: on\n"},
		{name: "with nothing", file: "harnesses:\n"},
		{name: "the design's", file: "harnesses:\n  default: claude\n  claude:\n    path: /opt/claude/bin/claude   # ATTN_CLAUDE_BIN wins\n",
			want: Harnesses{Default: "claude", Set: map[string]HarnessSetting{"claude": {Path: "/opt/claude/bin/claude"}}}},
		{name: "the default alone", file: "harnesses:\n  default: claude\n", want: Harnesses{Default: "claude"}},
		{name: "a path from ~", file: "harnesses:\n  claude:\n    path: ~/.local/bin/claude\n", want: Harnesses{Set: map[string]HarnessSetting{"claude": {Path: "~/.local/bin/claude"}}}},
		{name: "claude with nothing", file: "harnesses:\n  claude:\n"},
		{name: "beside the keys", file: "keys:\n  archived: A\nharnesses:\n  claude:\n    path: /usr/local/bin/claude\ntheme: dark\n",
			want: Harnesses{Set: map[string]HarnessSetting{"claude": {Path: "/usr/local/bin/claude"}}}},

		{name: "opencode on", file: "harnesses:\n  opencode:\n    enabled: true\n", want: Harnesses{Set: map[string]HarnessSetting{"opencode": {Enabled: true}}}},
		{name: "opencode off", file: "harnesses:\n  opencode:\n    enabled: false\n", want: Harnesses{Set: map[string]HarnessSetting{"opencode": {Off: true}}}},
		{name: "opencode with nothing", file: "harnesses:\n  opencode:\n"},
		{name: "opencode's path", file: "harnesses:\n  opencode:\n    enabled: true\n    path: ~/bin/opencode\n",
			want: Harnesses{Set: map[string]HarnessSetting{"opencode": {Enabled: true, Path: "~/bin/opencode"}}}},
		{name: "opencode's path, off", file: "harnesses:\n  opencode:\n    path: /opt/homebrew/bin/opencode\n",
			want: Harnesses{Set: map[string]HarnessSetting{"opencode": {Path: "/opt/homebrew/bin/opencode"}}}},
		{name: "enabled, not a boolean", file: "harnesses:\n  opencode:\n    enabled: yes\n",
			errs: []string{"3:14: harnesses: opencode: enabled: give it true or false"}},
		{name: "opencode's relative path", file: "harnesses:\n  opencode:\n    path: bin/opencode\n",
			errs: []string{`3:11: harnesses: opencode: path: "bin/opencode" isn't an absolute path; give one from / or ~/`}},
		{name: "opencode's empty path", file: "harnesses:\n  opencode:\n    path: \"\"\n",
			errs: []string{"3:11: harnesses: opencode: path: give it opencode's absolute path, such as /opt/homebrew/bin/opencode"}},
		{name: "a key opencode doesn't take", file: "harnesses:\n  opencode:\n    home: ~/.config/opencode\n",
			errs: []string{`3:5: harnesses: opencode: there is no "home"; opencode: takes enabled: and path:`}},
		{name: "opencode not a mapping", file: "harnesses:\n  opencode: true\n",
			errs: []string{"2:13: harnesses: opencode: takes enabled: and path:, such as enabled: true"}},
		{name: "codex on", file: "harnesses:\n  codex:\n    enabled: true\n    path: ~/.local/bin/codex\n",
			want: Harnesses{Set: map[string]HarnessSetting{"codex": {Enabled: true, Path: "~/.local/bin/codex"}}}},
		{name: "codex with nothing", file: "harnesses:\n  codex: {}\n"},
		{name: "codex's home", file: "harnesses:\n  codex:\n    home: ~/.codex\n",
			errs: []string{"3:5: harnesses: codex: home: isn't set here: Codex's home is CODEX_HOME's, else ~/.codex"}},
		{name: "antigravity on", file: "harnesses:\n  antigravity:\n    enabled: true\n    path: ~/.local/bin/agy\n",
			want: Harnesses{Set: map[string]HarnessSetting{"antigravity": {Enabled: true, Path: "~/.local/bin/agy"}}}},
		{name: "antigravity's home", file: "harnesses:\n  antigravity:\n    home: ~/.gemini\n",
			errs: []string{`3:5: harnesses: antigravity: there is no "home"; antigravity: takes enabled: and path:`}},
		{name: "antigravity by its command", file: "harnesses:\n  agy:\n    enabled: true\n",
			errs: []string{`2:3: harnesses: there is no "agy"; harnesses: takes default: and a harness's settings, such as claude:`}},
		{name: "antigravity the default", file: "harnesses:\n  default: antigravity\n  antigravity:\n    enabled: true\n",
			want: Harnesses{Default: "antigravity", Set: map[string]HarnessSetting{"antigravity": {Enabled: true}}}},
		{name: "a default that is off", file: "harnesses:\n  default: opencode\n  opencode:\n    enabled: false\n",
			want: Harnesses{Set: map[string]HarnessSetting{"opencode": {Off: true}}},
			errs: []string{"2:12: harnesses: default: opencode is turned off: take out harnesses: opencode: enabled: false"}},
		{name: "a default attn is to find", file: "harnesses:\n  default: opencode\n", want: Harnesses{Default: "opencode"}},
		{name: "OpenCode the default", file: "harnesses:\n  default: opencode\n  opencode:\n    enabled: true\n",
			want: Harnesses{Default: "opencode", Set: map[string]HarnessSetting{"opencode": {Enabled: true}}}},
		{name: "Codex the default", file: "harnesses:\n  default: codex\n  codex:\n    enabled: true\n",
			want: Harnesses{Default: "codex", Set: map[string]HarnessSetting{"codex": {Enabled: true}}}},
		{name: "a default that is no harness", file: "harnesses:\n  default: gpt\n",
			errs: []string{`2:12: harnesses: default: there is no harness "gpt"; attn runs claude, opencode, codex, antigravity`}},
		{name: "a default in capitals", file: "harnesses:\n  default: Claude\n",
			errs: []string{`2:12: harnesses: default: there is no harness "Claude"; attn runs claude, opencode, codex, antigravity`}},
		{name: "a default with nothing", file: "harnesses:\n  default:\n", errs: []string{"2:11: harnesses: default: give it a harness attn runs: claude, opencode, codex, antigravity"}},
		{name: "a default that is a list", file: "harnesses:\n  default: [claude]\n", errs: []string{"2:12: harnesses: default: give it a harness attn runs: claude, opencode, codex, antigravity"}},
		{name: "a relative path", file: "harnesses:\n  claude:\n    path: bin/claude\n",
			errs: []string{`3:11: harnesses: claude: path: "bin/claude" isn't an absolute path; give one from / or ~/`}},
		{name: "another's home", file: "harnesses:\n  claude:\n    path: ~alice/claude\n",
			errs: []string{`3:11: harnesses: claude: path: "~alice/claude" isn't an absolute path; give one from / or ~/`}},
		{name: "an empty path", file: "harnesses:\n  claude:\n    path: \"\"\n",
			errs: []string{"3:11: harnesses: claude: path: give it claude's absolute path, such as ~/.local/bin/claude"}},
		{name: "a path with nothing", file: "harnesses:\n  claude:\n    path:\n",
			errs: []string{"3:10: harnesses: claude: path: give it claude's absolute path, such as ~/.local/bin/claude"}},
		{name: "a home", file: "harnesses:\n  claude:\n    home: ~/.claude\n",
			errs: []string{"3:5: harnesses: claude: home: isn't set here: Claude's home is CLAUDE_CONFIG_DIR's, else ~/.claude"}},
		{name: "a key claude doesn't take", file: "harnesses:\n  claude:\n    model: opus\n",
			errs: []string{`3:5: harnesses: claude: there is no "model"; claude: takes path:`}},
		{name: "a key harnesses doesn't take", file: "harnesses:\n  defaults: claude\n",
			errs: []string{`2:3: harnesses: there is no "defaults"; harnesses: takes default: and a harness's settings, such as claude:`}},
		{name: "not a mapping", file: "harnesses: claude\n",
			errs: []string{"1:12: harnesses: takes default: and a harness's settings, such as claude:"}},
		{name: "claude not a mapping", file: "harnesses:\n  claude: /usr/local/bin/claude\n",
			errs: []string{"2:11: harnesses: claude: takes path:, such as path: ~/.local/bin/claude"}},
		{name: "a name that isn't a word", file: "harnesses:\n  [claude]: {}\n", errs: []string{"2:3: harnesses: a name in it is a word, such as claude"}},
		{name: "the default twice", file: "harnesses:\n  default: claude\n  default: claude\n", want: Harnesses{Default: "claude"},
			errs: []string{"3:3: harnesses: default: is given twice"}},
		{name: "claude twice", file: "harnesses:\n  claude:\n    path: /a/claude\n  claude:\n    path: /b/claude\n", want: Harnesses{Set: map[string]HarnessSetting{"claude": {Path: "/a/claude"}}},
			errs: []string{"4:3: harnesses: claude: is given twice"}},
		{name: "the path twice", file: "harnesses:\n  claude:\n    path: /a/claude\n    path: /b/claude\n", want: Harnesses{Set: map[string]HarnessSetting{"claude": {Path: "/a/claude"}}},
			errs: []string{"4:5: harnesses: claude: path: is given twice"}},
		{name: "harnesses twice", file: "harnesses:\n  default: claude\nharnesses:\n  default: claude\n", want: Harnesses{Default: "claude"},
			errs: []string{"3:1: harnesses: is given twice"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, problems := Parse([]byte(tt.file))
			if !file.Harnesses.Equal(tt.want) {
				t.Errorf("harnesses %+v, want %+v", file.Harnesses, tt.want)
			}
			var errs []string
			for _, p := range problems {
				errs = append(errs, fmt.Sprintf("%d:%d: %s", p.Line, p.Column, p.Message))
			}
			if !slices.Equal(errs, tt.errs) {
				t.Errorf("problems\n %q\nwant\n %q", errs, tt.errs)
			}
		})
	}
}

// Each harness attn runs has an entry in the table of what attn says and types
// of it, whose command is the one looked up here: without one its agents would
// get no command and only neutral words.
func TestKnownHarnessesHaveTheirWords(t *testing.T) {
	for _, k := range Known {
		i := slices.IndexFunc(model.Harnesses, func(w model.HarnessWords) bool { return w.ID == k.ID })
		if i < 0 {
			t.Errorf("model.Harnesses has no entry for %s", k.ID)
			continue
		}
		if w := model.Harnesses[i]; w.Word == "" || w.Site == "" || w.Command == "" || w.Command != k.Command {
			t.Errorf("%s: the word %q, the site %q and the command %q, want each, and the command %q", k.ID, w.Word, w.Site, w.Command, k.Command)
		}
	}
}

// A harness joins harnesses: by its line in Known alone: its settings, what
// is wrong with them, its place on this machine and whether attn runs it.
func TestAThirdHarness(t *testing.T) {
	known := Known
	t.Cleanup(func() { Known = known })
	Known = append(slices.Clip(known), Harness{ID: "third", Command: "third-cli", BinEnv: "ATTN_THIRD_BIN", HomeEnv: "THIRD_HOME", Home: ".third", Example: "~/bin/third-cli"})

	for file, want := range map[string]string{
		"harnesses:\n  third:\n    home: ~/x\n":                        "3:5: harnesses: third: home: isn't set here: third's home is THIRD_HOME's, else ~/.third",
		"harnesses:\n  third:\n    model: x\n":                         `3:5: harnesses: third: there is no "model"; third: takes enabled: and path:`,
		"harnesses:\n  third:\n    path: x\n":                          `3:11: harnesses: third: path: "x" isn't an absolute path; give one from / or ~/`,
		"harnesses:\n  third:\n    path: \"\"\n":                       "3:11: harnesses: third: path: give it third's absolute path, such as ~/bin/third-cli",
		"harnesses:\n  third:\n    enabled: 1\n":                       "3:14: harnesses: third: enabled: give it true or false",
		"harnesses:\n  third: on\n":                                    "2:10: harnesses: third: takes enabled: and path:, such as enabled: true",
		"harnesses:\n  default: third\n  third:\n    enabled: false\n": "2:12: harnesses: default: third is turned off: take out harnesses: third: enabled: false",
		"harnesses:\n  default: fourth\n":                              `2:12: harnesses: default: there is no harness "fourth"; attn runs claude, opencode, codex, antigravity, third`,
	} {
		_, problems := Parse([]byte(file))
		if len(problems) != 1 || fmt.Sprintf("%d:%d: %s", problems[0].Line, problems[0].Column, problems[0].Message) != want {
			t.Errorf("%q: problems %+v, want %q", file, problems, want)
		}
	}

	file, problems := Parse([]byte("harnesses:\n  default: third\n  third:\n    enabled: true\n    path: ~/bin/third-cli\n"))
	if h := file.Harnesses; len(problems) != 0 || !h.Names("third") || h.Names("opencode") || h.Default != "third" {
		t.Fatalf("read %+v, problems %+v", h, problems)
	}
	env := map[string]string{}
	getenv := func(name string) string { return env[name] }
	want := Install{ID: "third", Command: "third-cli", Path: "/Users/test/bin/third-cli", PathFrom: FromConfig, Home: "/Users/test/.third"}
	if got := file.Harnesses.Resolve(getenv, "/Users/test"); len(got) != 5 || got[0].ID != "claude" || got[4] != want {
		t.Errorf("resolved %+v, want Claude's and %+v", got, want)
	}
	env["ATTN_THIRD_BIN"], env["THIRD_HOME"] = "/opt/third", "/srv/third"
	want = Install{ID: "third", Command: "third-cli", Path: "/opt/third", PathFrom: "ATTN_THIRD_BIN", Home: "/srv/third", HomeFrom: "THIRD_HOME"}
	if got := file.Harnesses.Install("third", getenv, "/Users/test"); got != want {
		t.Errorf("with its variables: %+v, want %+v", got, want)
	}
}

// A harness's home can have no variable of its own: it is the default one then,
// whatever the environment holds. One with no home either is its adapter's to
// find.
func TestAHomeWithNoVariable(t *testing.T) {
	known := Known
	t.Cleanup(func() { Known = known })
	Known = append(slices.Clip(known), Harness{ID: "third", Command: "third-cli", BinEnv: "ATTN_THIRD_BIN", Home: ".third", Example: "~/bin/third-cli"})
	env := func(name string) string {
		if name == "" {
			t.Error("asked for a variable with no name")
		}
		return ""
	}
	want := Install{ID: "third", Command: "third-cli", PathFrom: FromPATH, Home: "/Users/test/.third"}
	if got := (Harnesses{}).Install("third", env, "/Users/test"); got != want {
		t.Errorf("found %+v, want %+v", got, want)
	}
	if got := (Harnesses{}).Install("opencode", env, "/Users/test"); got.Home != "" {
		t.Errorf("OpenCode's home is %q, want none", got.Home)
	}
	const file = "harnesses:\n  third:\n    home: ~/x\n"
	if _, problems := Parse([]byte(file)); len(problems) != 1 || problems[0].Message != `harnesses: third: there is no "home"; third: takes enabled: and path:` {
		t.Errorf("%q: problems %+v", file, problems)
	}
}

// A problem in harnesses: refuses the whole file, as any problem does;
// attn keeps its own harnesses and default keys.
func TestCheckHarnesses(t *testing.T) {
	defaults := keys.Defaults(state.Actions())
	path := filepath.Join(t.TempDir(), "config.yaml")
	write(t, path, "keys:\n  archived: O\nharnesses:\n  default: claude\n  claude:\n    path: ~/bin/claude\n")
	if _, s, problems := Check(path, defaults); len(problems) != 0 || !s.Harnesses.Equal(Harnesses{Default: "claude", Set: map[string]HarnessSetting{"claude": {Path: "~/bin/claude"}}}) {
		t.Errorf("a good file: %+v, %v", s.Harnesses, problems)
	}
	write(t, path, "keys:\n  archived: O\nharnesses:\n  default: opencode\n  opencode:\n    enabled: false\n")
	if _, s, problems := Check(path, defaults); len(problems) != 1 || !s.Harnesses.Equal(Harnesses{}) || s.Bindings != nil {
		t.Errorf("a default that is off: %+v, %v; want nothing taken, one problem", s, problems)
	}
}

// The daemon takes harnesses: whenever that section has no problem of its
// own, whatever is wrong elsewhere, and Claude alone when it has one or the
// file can't be read, which may turn the others off.
func TestHarnessesIn(t *testing.T) {
	const good = "harnesses:\n  default: claude\n  claude:\n    path: ~/bin/claude\n"
	taken := Harnesses{Default: "claude", Set: map[string]HarnessSetting{"claude": {Path: "~/bin/claude"}}}
	alone := Harnesses{Set: map[string]HarnessSetting{"opencode": {Off: true}, "codex": {Off: true}, "antigravity": {Off: true}}}
	for _, tt := range []struct {
		name, file string
		want       Harnesses
		read       bool
	}{
		{"read well", good, taken, true},
		{"a key that isn't one", "keys:\n  archivd: A\n" + good, taken, true},
		{"a theme that isn't one", "theme: purple\n" + good, taken, true},
		{"a setting attn doesn't have", "colour: red\n" + good, taken, true},
		{"a problem in it", "keys:\n  archived: A\nharnesses:\n  claude:\n    path: bin/claude\n", alone, false},
		{"given twice", good + "harnesses:\n  default: claude\n", alone, false},
		{"YAML attn can't read", "keys: [\n" + good, alone, false},
		{"none of it", "theme: dark\n", Harnesses{}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			write(t, path, tt.file)
			if got, read := HarnessesIn(path); !got.Equal(tt.want) || read != tt.read {
				t.Errorf("HarnessesIn = %+v, %v; want %+v, %v", got, read, tt.want, tt.read)
			}
		})
	}
	if got, read := HarnessesIn(filepath.Join(t.TempDir(), "config.yaml")); !got.Equal(Harnesses{}) || !read {
		t.Errorf("no file: %+v, %v; want attn's own, read well", got, read)
	}
}

// The problem that keeps harnesses: or hosts: unread is the first in that
// section, never an earlier one elsewhere; a section that reads well has
// none.
func TestTheProblemThatKeepsASectionUnread(t *testing.T) {
	p := parse([]byte("colors: dark\nharnesses:\n  claude:\n    path: bin/claude\n  pi: {}\nhosts:\n  local: {exec: [ssh, mac]}\n"))
	if p.harnessesBad == nil || p.harnessesBad.Line != 4 || !strings.Contains(p.harnessesBad.Message, "bin/claude") {
		t.Errorf("harnesses: kept unread by %+v; want its own first problem, on line 4", p.harnessesBad)
	}
	if p.hostsBad == nil || p.hostsBad.Line != 7 || !strings.Contains(p.hostsBad.Message, "local is this machine's name") {
		t.Errorf("hosts: kept unread by %+v; want its own problem, on line 7", p.hostsBad)
	}
	if len(p.problems) < 3 || p.problems[0].Line != 1 {
		t.Errorf("problems %+v; want the setting attn doesn't have first", p.problems)
	}
	p = parse([]byte("colors: dark\nharnesses:\n  default: claude\nhosts:\n  box: {exec: [ssh, box]}\n"))
	if p.harnessesBad != nil || p.hostsBad != nil || len(p.problems) != 1 {
		t.Errorf("both reading well beside a problem elsewhere: %+v, %+v, %+v", p.harnessesBad, p.hostsBad, p.problems)
	}
}

// attn runs every harness but one turned off, whether or not it is installed;
// from hosts it takes Claude, what config.yaml names and what this Mac has.
func TestWhichHarnessesRun(t *testing.T) {
	h := Harnesses{Set: map[string]HarnessSetting{"codex": {Off: true}, "antigravity": {Enabled: true}}}
	none := func(string) string { return "" }
	only := func(command string) func(string) (string, error) {
		return func(name string) (string, error) {
			if name == command {
				return "/bin/" + name, nil
			}
			return "", exec.ErrNotFound
		}
	}
	which := func(is func(id string) bool) string {
		return strings.Join(slices.DeleteFunc(KnownHarnesses(), func(id string) bool { return !is(id) }), " ")
	}
	for _, tt := range []struct {
		name, got, want string
	}{
		{"runs", which(h.Runs), "claude opencode antigravity"},
		{"named", which(h.Names), "antigravity"},
		{"found", which(func(id string) bool { return h.Finds(id, none, only("opencode")) }), "opencode"},
		{"found, turned off", which(func(id string) bool { return h.Finds(id, none, only("codex")) }), ""},
		{"found by its variable", which(func(id string) bool {
			return h.Finds(id, func(name string) string { return map[string]string{"ATTN_CLAUDE_BIN": "/c"}[name] }, only(""))
		}), "claude"},
		{"from hosts", which(h.Here(none, only("opencode")).Runs), "claude opencode antigravity"},
		{"from hosts, this machine having none", which(h.Here(none, only("")).Runs), "claude antigravity"},
		{"from hosts, with no config.yaml", which(Harnesses{}.Here(none, only("codex")).Runs), "claude codex"},
	} {
		if tt.got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, tt.got, tt.want)
		}
	}
}

// OpenCode is resolved after Claude, only when config.yaml enables it: its
// executable from ATTN_OPENCODE_BIN, path: (~ expanded) or opencode on
// PATH.
func TestResolveOpenCode(t *testing.T) {
	const userHome = "/Users/test"
	for _, tt := range []struct {
		name   string
		env    map[string]string
		config Harnesses
		want   []string // id and the source of its path, each
	}{
		{"off", nil, Harnesses{Set: map[string]HarnessSetting{"opencode": {Off: true, Path: "/opt/oc"}}}, []string{"claude PATH "}},
		{"unset", nil, Harnesses{}, []string{"claude PATH ", "opencode PATH "}},
		{"on, from PATH", nil, Harnesses{Set: map[string]HarnessSetting{"opencode": {Enabled: true}}}, []string{"claude PATH ", "opencode PATH "}},
		{"config.yaml's, from ~", nil, Harnesses{Set: map[string]HarnessSetting{"opencode": {Enabled: true, Path: "~/bin/opencode"}}}, []string{"claude PATH ", "opencode config.yaml /Users/test/bin/opencode"}},
		{"the variable over it", map[string]string{"ATTN_OPENCODE_BIN": "/env/opencode"}, Harnesses{Set: map[string]HarnessSetting{"opencode": {Enabled: true, Path: "/opt/oc"}}},
			[]string{"claude PATH ", "opencode ATTN_OPENCODE_BIN /env/opencode"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, inst := range tt.config.Resolve(func(name string) string { return tt.env[name] }, userHome) {
				if inst.ID == "claude" || inst.ID == "opencode" {
					got = append(got, inst.ID+" "+inst.PathFrom+" "+inst.Path)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Resolve = %q, want %q", got, tt.want)
			}
		})
	}
}

// Antigravity is off until config.yaml enables it; its command isn't its id,
// and its home is one folder, whatever the environment says.
func TestResolveAntigravity(t *testing.T) {
	env := map[string]string{"GEMINI_HOME": "/elsewhere"}
	on := Harnesses{Set: map[string]HarnessSetting{"antigravity": {Enabled: true}}}
	getenv := func(name string) string { return env[name] }
	off := Harnesses{Set: map[string]HarnessSetting{"antigravity": {Off: true, Path: "/opt/agy"}}}
	if got := off.Resolve(getenv, "/Users/test"); len(got) != 3 || off.Runs("antigravity") {
		t.Errorf("off: %+v", got)
	}
	want := Install{ID: "antigravity", Command: "agy", PathFrom: FromPATH, Home: "/Users/test/.gemini"}
	if got := on.Resolve(getenv, "/Users/test"); len(got) != 4 || got[3] != want {
		t.Errorf("on: %+v, want %+v", got, want)
	}
	env["ATTN_AGY_BIN"] = "/opt/agy"
	want.Path, want.PathFrom = "/opt/agy", "ATTN_AGY_BIN"
	if got := on.Resolve(getenv, "/Users/test"); len(got) != 4 || got[3] != want {
		t.Errorf("by its variable: %+v, want %+v", got, want)
	}
}

// Each harness is found from the environment, then config.yaml, then its
// default, with the source recorded: Claude's executable from
// ATTN_CLAUDE_BIN, path: (~ expanded) or claude on PATH; its home from
// CLAUDE_CONFIG_DIR, or ~/.claude.
func TestResolve(t *testing.T) {
	const userHome = "/Users/test"
	for _, tt := range []struct {
		name   string
		env    map[string]string
		config Harnesses
		want   Install
	}{
		{"neither", nil, Harnesses{},
			Install{ID: "claude", Command: "claude", PathFrom: FromPATH, Home: "/Users/test/.claude"}},
		{"config.yaml's", nil, Harnesses{Set: map[string]HarnessSetting{"claude": {Path: "/opt/claude/claude"}}},
			Install{ID: "claude", Command: "claude", Path: "/opt/claude/claude", PathFrom: FromConfig, Home: "/Users/test/.claude"}},
		{"config.yaml's, from ~", nil, Harnesses{Set: map[string]HarnessSetting{"claude": {Path: "~/.local/bin/claude"}}},
			Install{ID: "claude", Command: "claude", Path: "/Users/test/.local/bin/claude", PathFrom: FromConfig, Home: "/Users/test/.claude"}},
		{"the variable over config.yaml's", map[string]string{"ATTN_CLAUDE_BIN": "/env/claude"}, Harnesses{Set: map[string]HarnessSetting{"claude": {Path: "/opt/claude/claude"}}},
			Install{ID: "claude", Command: "claude", Path: "/env/claude", PathFrom: "ATTN_CLAUDE_BIN", Home: "/Users/test/.claude"}},
		{"the variable alone, as it is", map[string]string{"ATTN_CLAUDE_BIN": "relative/claude"}, Harnesses{},
			Install{ID: "claude", Command: "claude", Path: "relative/claude", PathFrom: "ATTN_CLAUDE_BIN", Home: "/Users/test/.claude"}},
		{"its home elsewhere", map[string]string{"CLAUDE_CONFIG_DIR": "/Users/test/.claude-work"}, Harnesses{Default: "claude"},
			Install{ID: "claude", Command: "claude", PathFrom: FromPATH, Home: "/Users/test/.claude-work", HomeFrom: "CLAUDE_CONFIG_DIR"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.Resolve(func(name string) string { return tt.env[name] }, userHome)
			if len(got) != 4 || got[0] != tt.want {
				t.Errorf("Resolve = %+v, want %+v first", got, tt.want)
			}
		})
	}
}
