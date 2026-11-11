package config

import (
	"cmp"
	"fmt"
	"iter"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/internal/model"
)

// DefaultHarness is the harness agents start on when config.yaml names
// none.
const DefaultHarness = model.HarnessClaude

// KnownHarnesses returns the harnesses attn runs, by the ids attn.db, the
// API and config.yaml use: Claude Code, and OpenCode, which attn observes
// when config.yaml enables it (harnesses: opencode: enabled: true) but
// doesn't start agents on yet.
func KnownHarnesses() []string { return []string{DefaultHarness, model.HarnessOpenCode} }

// comingHarnesses are harnesses attn plans to run; config.yaml naming one
// gets a "not yet" problem.
var comingHarnesses = []string{"codex"}

// Environment variables that locate Claude, each overriding config.yaml:
// attn's ATTN_CLAUDE_BIN, the claude to run, and Claude's own
// CLAUDE_CONFIG_DIR, its home. config.yaml doesn't set the latter, since
// that would move Claude's global config into that directory.
const (
	ClaudeBinEnv  = "ATTN_CLAUDE_BIN"
	ClaudeHomeEnv = "CLAUDE_CONFIG_DIR"
)

// OpenCodeBinEnv names the OpenCode whose version attn reads, overriding
// config.yaml. OpenCode's own variables locate its database and config
// (internal/adapter/opencode).
const OpenCodeBinEnv = "ATTN_OPENCODE_BIN"

// Where a harness's executable came from, besides its variable's name.
const (
	FromConfig = "config.yaml"
	FromPATH   = "PATH"
)

// Harnesses is config.yaml's harnesses: the default harness for new
// agents, Claude's executable, whether attn observes OpenCode (off unless
// true), and OpenCode's executable, each zero when unset. Paths are as
// written, absolute or from ~, which Resolve expands.
type Harnesses struct {
	Default         string
	ClaudePath      string
	OpenCodeEnabled bool
	OpenCodePath    string
}

// TheDefault returns the harness new agents start on: config.yaml's, else
// attn's.
func (h Harnesses) TheDefault() string { return cmp.Or(h.Default, DefaultHarness) }

// Install is a harness as found on this machine: its id; Path, its
// executable when a variable or config.yaml names one, else "" and Command
// is looked up on PATH at run time; PathFrom, the source (the variable's
// name, FromConfig or FromPATH); and Home, its config directory, with
// HomeFrom naming the variable that set it, or "" for the default.
type Install struct {
	ID       string
	Command  string
	Path     string
	PathFrom string
	Home     string
	HomeFrom string
}

// Resolve returns each harness attn runs, in KnownHarnesses order: Claude,
// and OpenCode when enabled. Each is found from the environment (getenv),
// then config.yaml, then its default; userHome is what ~ means. It is the
// one place attn decides where a harness is: the daemon, attn install,
// attn doctor and attn daemon install all use it.
func (h Harnesses) Resolve(getenv func(string) string, userHome string) []Install {
	out := []Install{h.Claude(getenv, userHome)}
	if h.OpenCodeEnabled {
		out = append(out, h.OpenCode(getenv, userHome))
	}
	return out
}

// OpenCode returns OpenCode as Resolve finds it: its executable from
// ATTN_OPENCODE_BIN, else config.yaml's path:, else opencode on PATH. Its
// homes are OpenCode's to define (OPENCODE_DB, OPENCODE_CONFIG_DIR, the
// XDG folders), as the adapter reads them.
func (h Harnesses) OpenCode(getenv func(string) string, userHome string) Install {
	opencode := Install{ID: model.HarnessOpenCode, Command: "opencode", PathFrom: FromPATH}
	switch {
	case getenv(OpenCodeBinEnv) != "":
		opencode.Path, opencode.PathFrom = getenv(OpenCodeBinEnv), OpenCodeBinEnv
	case h.OpenCodePath != "":
		opencode.Path, opencode.PathFrom = expandHome(h.OpenCodePath, userHome), FromConfig
	}
	return opencode
}

// Claude returns Claude Code as Resolve finds it: its executable from
// ATTN_CLAUDE_BIN, else config.yaml's path:, else claude on PATH; its home
// from CLAUDE_CONFIG_DIR, else ~/.claude.
func (h Harnesses) Claude(getenv func(string) string, userHome string) Install {
	claude := Install{ID: model.HarnessClaude, Command: "claude", PathFrom: FromPATH, Home: filepath.Join(userHome, ".claude")}
	switch {
	case getenv(ClaudeBinEnv) != "":
		claude.Path, claude.PathFrom = getenv(ClaudeBinEnv), ClaudeBinEnv
	case h.ClaudePath != "":
		claude.Path, claude.PathFrom = expandHome(h.ClaudePath, userHome), FromConfig
	}
	if dir := getenv(ClaudeHomeEnv); dir != "" {
		claude.Home, claude.HomeFrom = dir, ClaudeHomeEnv
	}
	return claude
}

// expandHome expands a leading ~/ in path to userHome.
func expandHome(path, userHome string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(userHome, rest)
	}
	return path
}

// How problems with harnesses: describe what it accepts.
const (
	harnessesWords = "harnesses: takes default: and a harness's settings, such as claude:"
	claudeWords    = "claude: takes path:"
	openCodeWords  = "opencode: takes enabled: and path:"
)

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
	known := KnownHarnesses()
	for name, value := range p.entries(n, "harnesses: ", "claude") {
		switch {
		case name.Value == "default":
			if p.harnessID(value, known) {
				p.file.Harnesses.Default = value.Value
			}
		case name.Value == model.HarnessClaude:
			p.claude(value)
		case name.Value == model.HarnessOpenCode:
			p.openCode(value)
		case slices.Contains(comingHarnesses, name.Value):
			p.problem(name, fmt.Sprintf("harnesses: attn doesn't run %s yet; it runs %s", name.Value, strings.Join(known, ", ")))
		default:
			p.problem(name, fmt.Sprintf("harnesses: there is no %q; %s", name.Value, harnessesWords))
		}
	}
}

// harnessID reports whether n, harnesses: default:'s value, is one of
// known, recording a problem otherwise.
func (p *parser) harnessID(n *yaml.Node, known []string) bool {
	runs := strings.Join(known, ", ")
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n):
		p.problem(n, "harnesses: default: give it a harness attn runs: "+runs)
	case slices.Contains(comingHarnesses, n.Value):
		p.problem(n, fmt.Sprintf("harnesses: default: attn doesn't run %s yet; it runs %s", n.Value, runs))
	case !slices.Contains(known, n.Value):
		p.problem(n, fmt.Sprintf("harnesses: default: there is no harness %q; attn runs %s", n.Value, runs))
	case model.ObservedOnly(n.Value):
		p.problem(n, fmt.Sprintf("harnesses: default: attn starts no %s agents yet; it starts %s's", n.Value, strings.Join(hosted(known), "'s, ")))
	default:
		return true
	}
	return false
}

// hosted returns the ids attn starts agents on.
func hosted(ids []string) []string {
	var out []string
	for _, id := range ids {
		if !model.ObservedOnly(id) {
			out = append(out, id)
		}
	}
	return out
}

// claude parses harnesses: claude:, whose path: is absolute or from ~
// (~/.local/bin/claude). An empty claude: sets nothing.
func (p *parser) claude(n *yaml.Node) {
	switch {
	case isNull(n):
		return
	case n.Kind != yaml.MappingNode:
		p.problem(n, "harnesses: "+claudeWords+", such as path: ~/.local/bin/claude")
		return
	}
	for name, value := range p.entries(n, "harnesses: claude: ", "path") {
		switch name.Value {
		case "path":
			if p.absolute(value, model.HarnessClaude, "~/.local/bin/claude") {
				p.file.Harnesses.ClaudePath = value.Value
			}
		case "home":
			p.problem(name, fmt.Sprintf("harnesses: claude: home: isn't set here: Claude's home is %s's, else ~/.claude", ClaudeHomeEnv))
		default:
			p.problem(name, fmt.Sprintf("harnesses: claude: there is no %q; %s", name.Value, claudeWords))
		}
	}
}

// openCode parses harnesses: opencode:: enabled: (true or false, off when
// unset) and path:, as for Claude (/opt/homebrew/bin/opencode). An empty
// opencode: sets nothing.
func (p *parser) openCode(n *yaml.Node) {
	switch {
	case isNull(n):
		return
	case n.Kind != yaml.MappingNode:
		p.problem(n, "harnesses: "+openCodeWords+", such as enabled: true")
		return
	}
	for name, value := range p.entries(n, "harnesses: opencode: ", "enabled") {
		switch name.Value {
		case "enabled":
			if on, ok := p.boolean(value, "harnesses: opencode: enabled:"); ok {
				p.file.Harnesses.OpenCodeEnabled = on
			}
		case "path":
			if p.absolute(value, model.HarnessOpenCode, "/opt/homebrew/bin/opencode") {
				p.file.Harnesses.OpenCodePath = value.Value
			}
		default:
			p.problem(name, fmt.Sprintf("harnesses: opencode: there is no %q; %s", name.Value, openCodeWords))
		}
	}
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
