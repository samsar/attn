package config

import (
	"fmt"
	"iter"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/internal/model"
)

// DefaultHarness is the harness agents start on when config.yaml names
// none.
const DefaultHarness = model.HarnessClaude

// Harness is a harness attn runs, as config.yaml and the environment name it.
type Harness struct {
	// ID is its id in attn.db, the API and config.yaml.
	ID string
	// Command is its executable's name, looked up on PATH where neither
	// BinEnv, a variable of attn's, nor config.yaml's path: says where it is.
	Command string
	BinEnv  string
	// HomeEnv is its own variable for the folder it keeps its things in, empty
	// for one that has none, and Home that folder below the user's home where no
	// variable says otherwise, empty for one whose folders its adapter finds.
	// config.yaml doesn't set it: the harness's sessions, which don't read
	// config.yaml, wouldn't follow.
	HomeEnv string
	Home    string
	// Always means attn runs it whatever config.yaml says; any other runs unless
	// config.yaml turns it off (enabled: false). One whose CLI isn't installed is
	// no failure: attn looks for it at every poll.
	Always bool
	// Example is a path: its problems cite.
	Example string
}

// Variables that name a harness's executable, or its home, each over
// config.yaml.
const (
	ClaudeBinEnv   = "ATTN_CLAUDE_BIN"
	ClaudeHomeEnv  = "CLAUDE_CONFIG_DIR"
	OpenCodeBinEnv = "ATTN_OPENCODE_BIN"
	CodexBinEnv    = "ATTN_CODEX_BIN"
	CodexHomeEnv   = "CODEX_HOME"

	AntigravityBinEnv = "ATTN_AGY_BIN"
)

// Known are the harnesses attn runs, in the order it names them. Only a test
// changes it, adding a harness of its own.
var Known = []Harness{
	{ID: model.HarnessClaude, Command: "claude", BinEnv: ClaudeBinEnv, HomeEnv: ClaudeHomeEnv, Home: ".claude", Always: true, Example: "~/.local/bin/claude"},
	{ID: model.HarnessOpenCode, Command: "opencode", BinEnv: OpenCodeBinEnv, Example: "/opt/homebrew/bin/opencode"},
	{ID: model.HarnessCodex, Command: "codex", BinEnv: CodexBinEnv, HomeEnv: CodexHomeEnv, Home: ".codex", Example: "~/.local/bin/codex"},
	{ID: model.HarnessAntigravity, Command: "agy", BinEnv: AntigravityBinEnv, Home: ".gemini", Example: "~/.local/bin/agy"},
}

// KnownHarnesses returns the ids of the harnesses attn runs, in order.
func KnownHarnesses() []string {
	ids := make([]string, 0, len(Known))
	for _, k := range Known {
		ids = append(ids, k.ID)
	}
	return ids
}

// HarnessOf returns harness id as attn knows it; false for one it doesn't run.
func HarnessOf(id string) (Harness, bool) {
	i := slices.IndexFunc(Known, func(k Harness) bool { return k.ID == id })
	if i < 0 {
		return Harness{}, false
	}
	return Known[i], true
}

// Where a harness's executable came from, besides its variable's name.
const (
	FromConfig = "config.yaml"
	FromPATH   = "PATH"
)

// Harnesses is config.yaml's harnesses: the default harness for new agents,
// "" when unset, and each harness's own settings by its id, for those that
// have any.
type Harnesses struct {
	Default string
	Set     map[string]HarnessSetting
}

// HarnessSetting is what config.yaml says of one harness: that it is on
// (enabled: true) or off (enabled: false), neither where it doesn't say, and its
// executable's path as written, absolute or from ~, which Resolve expands.
type HarnessSetting struct {
	Enabled bool
	Off     bool
	Path    string
}

// Equal reports whether h and o say the same.
func (h Harnesses) Equal(o Harnesses) bool {
	return h.Default == o.Default && maps.Equal(h.Set, o.Set)
}

// Here is h with each harness off that attn would run and this Mac hasn't, unless
// config.yaml names it: those attn takes from hosts, whose images may come with
// harnesses you never use.
func (h Harnesses) Here(getenv func(string) string, lookPath func(string) (string, error)) Harnesses {
	set := maps.Clone(h.Set)
	for _, k := range Known {
		if !k.Always && !h.Names(k.ID) && !h.Finds(k.ID, getenv, lookPath) {
			if set == nil {
				set = map[string]HarnessSetting{}
			}
			set[k.ID] = HarnessSetting{Off: true}
		}
	}
	return Harnesses{Default: h.Default, Set: set}
}

// Runs reports whether attn runs harness id: unless config.yaml turns it off.
func (h Harnesses) Runs(id string) bool {
	k, ok := HarnessOf(id)
	return ok && (k.Always || !h.Set[id].Off)
}

// Names reports whether config.yaml turns harness id on, or says where it is:
// one it names is missed where it isn't found, and has your word to be asked
// about your usage limits.
func (h Harnesses) Names(id string) bool {
	set := h.Set[id]
	return h.Runs(id) && (set.Enabled || set.Path != "")
}

// Finds reports whether attn runs harness id and has an executable to run it
// with: one its variable or config.yaml names, else its command where lookPath
// finds it.
func (h Harnesses) Finds(id string, getenv func(string) string, lookPath func(string) (string, error)) bool {
	k, ok := HarnessOf(id)
	if !ok || !h.Runs(id) {
		return false
	}
	if getenv(k.BinEnv) != "" || h.Set[id].Path != "" {
		return true
	}
	_, err := lookPath(k.Command)
	return err == nil
}

// Install is a harness as found on this machine: its id; Path, its
// executable when a variable or config.yaml names one, else "" and Command
// is looked up on PATH at run time; PathFrom, the source (the variable's
// name, FromConfig or FromPATH); and Home, its config directory, with
// HomeFrom naming the variable that set it, or "" for the default. Home is ""
// for a harness whose folders its adapter finds.
type Install struct {
	ID       string
	Command  string
	Path     string
	PathFrom string
	Home     string
	HomeFrom string
}

// Resolve returns each harness attn runs, in KnownHarnesses order, as Install
// finds it. It is the one place attn decides where a harness is: the daemon,
// attn install, attn doctor and attn daemon install all use it.
func (h Harnesses) Resolve(getenv func(string) string, userHome string) []Install {
	var out []Install
	for _, k := range Known {
		if h.Runs(k.ID) {
			out = append(out, h.install(k, getenv, userHome))
		}
	}
	return out
}

// Install returns harness id, one of KnownHarnesses, whether or not attn runs
// it: its executable from its variable, else config.yaml's path:, else its
// command on PATH; its home from its own variable, else the default. userHome
// is what ~ means.
func (h Harnesses) Install(id string, getenv func(string) string, userHome string) Install {
	k, _ := HarnessOf(id)
	return h.install(k, getenv, userHome)
}

func (h Harnesses) install(k Harness, getenv func(string) string, userHome string) Install {
	in := Install{ID: k.ID, Command: k.Command, PathFrom: FromPATH}
	path := h.Set[k.ID].Path
	switch bin := getenv(k.BinEnv); {
	case bin != "":
		in.Path, in.PathFrom = bin, k.BinEnv
	case path != "":
		in.Path, in.PathFrom = expandHome(path, userHome), FromConfig
	}
	if k.Home == "" {
		return in
	}
	in.Home = filepath.Join(userHome, k.Home)
	if k.HomeEnv == "" {
		return in
	}
	if dir := getenv(k.HomeEnv); dir != "" {
		in.Home, in.HomeFrom = dir, k.HomeEnv
	}
	return in
}

// expandHome expands a leading ~/ in path to userHome.
func expandHome(path, userHome string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(userHome, rest)
	}
	return path
}

// harnessesWords says what harnesses: accepts, in its problems.
const harnessesWords = "harnesses: takes default: and a harness's settings, such as " + DefaultHarness + ":"

// takes says what k's settings accept, in their problems.
func (k Harness) takes() string {
	if k.Always {
		return k.ID + ": takes path:"
	}
	return k.ID + ": takes enabled: and path:"
}

// harnesses parses the harnesses: mapping. An empty harnesses: keeps
// attn's defaults.
func (p *parser) harnesses(n *yaml.Node) {
	switch {
	case isNull(n):
		return
	case n.Kind != yaml.MappingNode:
		p.problem(n, harnessesWords)
		return
	}
	var def *yaml.Node
	for name, value := range p.entries(n, "harnesses: ", DefaultHarness) {
		k, ok := HarnessOf(name.Value)
		switch {
		case name.Value == "default":
			if p.harnessID(value) {
				def = value
			}
		case ok:
			p.harness(k, value)
		default:
			p.problem(name, fmt.Sprintf("harnesses: there is no %q; %s", name.Value, harnessesWords))
		}
	}
	switch {
	case def == nil:
	case !p.file.Harnesses.Runs(def.Value):
		p.problem(def, fmt.Sprintf("harnesses: default: %s is turned off: take out harnesses: %s: enabled: false", def.Value, def.Value))
	default:
		p.file.Harnesses.Default = def.Value
	}
}

// harnessID reports whether n, harnesses: default:'s value, is a harness attn
// starts, recording a problem otherwise.
func (p *parser) harnessID(n *yaml.Node) bool {
	starts := slices.DeleteFunc(KnownHarnesses(), func(id string) bool { return model.HarnessFactsOf(id).Watched })
	runs := strings.Join(starts, ", ")
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n):
		p.problem(n, "harnesses: default: give it a harness attn runs: "+runs)
	case model.HarnessFactsOf(n.Value).Watched:
		p.problem(n, fmt.Sprintf("harnesses: default: attn doesn't start %s yet; it starts %s", n.Value, runs))
	case !slices.Contains(starts, n.Value):
		p.problem(n, fmt.Sprintf("harnesses: default: there is no harness %q; attn runs %s", n.Value, runs))
	default:
		return true
	}
	return false
}

// harness parses harnesses: <k's id>:: path:, absolute or from ~, and, for
// one attn doesn't always run, enabled:, true or false (wherever it is found
// when unset). An empty one sets nothing.
func (p *parser) harness(k Harness, n *yaml.Node) {
	at, first, such := "harnesses: "+k.ID+": ", "enabled", "enabled: true"
	if k.Always {
		first, such = "path", "path: "+k.Example
	}
	switch {
	case isNull(n):
		return
	case n.Kind != yaml.MappingNode:
		p.problem(n, "harnesses: "+k.takes()+", such as "+such)
		return
	}
	var set HarnessSetting
	for name, value := range p.entries(n, at, first) {
		switch {
		case name.Value == "path":
			if p.absolute(value, k.ID, k.Example) {
				set.Path = value.Value
			}
		case name.Value == "enabled" && !k.Always:
			if on, ok := p.boolean(value, at+"enabled:"); ok {
				set.Enabled, set.Off = on, !on
			}
		case name.Value == "home" && k.HomeEnv != "":
			p.problem(name, fmt.Sprintf("%shome: isn't set here: %s's home is %s's, else ~/%s", at, model.HarnessWord(k.ID), k.HomeEnv, k.Home))
		default:
			p.problem(name, fmt.Sprintf("%sthere is no %q; %s", at, name.Value, k.takes()))
		}
	}
	if set == (HarnessSetting{}) {
		return
	}
	if p.file.Harnesses.Set == nil {
		p.file.Harnesses.Set = map[string]HarnessSetting{}
	}
	p.file.Harnesses.Set[k.ID] = set
}

// boolean parses n, the value of setting at, as true or false, recording a
// problem otherwise.
func (p *parser) boolean(n *yaml.Node, at string) (on, ok bool) {
	if n.Kind == yaml.ScalarNode && !isTagged(n) && (n.Value == "true" || n.Value == "false") {
		return n.Value == "true", true
	}
	p.problem(n, at+" give it true or false")
	return false, false
}

// absolute reports whether n, a harnesses: <harness>: path: value, is
// absolute once ~ is expanded, recording a problem citing example
// otherwise.
func (p *parser) absolute(n *yaml.Node, harness, example string) bool {
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n) || n.Value == "":
		p.problem(n, fmt.Sprintf("harnesses: %s: path: give it %s's absolute path, such as %s", harness, harness, example))
	case !filepath.IsAbs(n.Value) && !strings.HasPrefix(n.Value, "~/"):
		p.problem(n, fmt.Sprintf("harnesses: %s: path: %q isn't an absolute path; give one from / or ~/", harness, n.Value))
	default:
		return true
	}
	return false
}

// entries yields each entry of mapping n once. A name that isn't a word
// (such as example), or a repeated one, is a problem located by at
// (harnesses: claude: ) and isn't yielded.
func (p *parser) entries(n *yaml.Node, at, example string) iter.Seq2[*yaml.Node, *yaml.Node] {
	return func(yield func(name, value *yaml.Node) bool) {
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			name, value := n.Content[i], n.Content[i+1]
			switch {
			case name.Kind != yaml.ScalarNode || isNull(name) || isTagged(name):
				p.problem(name, at+"a name in it is a word, such as "+example)
				continue
			case seen[name.Value]:
				p.problem(name, at+name.Value+": is given twice")
				continue
			}
			seen[name.Value] = true
			if !yield(name, value) {
				return
			}
		}
	}
}
