// Package config reads and writes config.yaml, attn's settings in its
// home: keys, mouse handling, theme, where tmux's status line shows, how
// much the board shows, harnesses, the chief of staff, the transcripts attn
// keeps, whether it indexes what was said, the hosts whose nodes attn connects
// to, and whether attn asks once for a star. Reading is strict, reporting every problem with its line and
// column; writing changes only the lines of the changed keys and settings, so
// the user's comments and layout stay.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Setting names and how a problem lists them, then the words each
// enumerated setting accepts, as problems quote them.
const (
	keysSetting        = "keys"
	mouseSetting       = "mouse"
	themeSetting       = "theme"
	statusLineSetting  = "status_line"
	viewSetting        = "view"
	harnessesSetting   = "harnesses"
	chiefSetting       = "chief"
	askStarSetting     = "ask_star"
	transcriptsSetting = "transcripts"
	searchSetting      = "search"
	settingNames       = "keys:, mouse:, theme:, status_line:, view:, harnesses:, chief:, transcripts:, search:, hosts: and ask_star:"

	mouseWords      = "wheel, on or off (wheel by default)"
	themeWords      = "auto, dark or light (auto by default)"
	statusLineWords = "on, board or off (on by default)"
	viewWords       = "zen or full (zen by default)"
	searchWords     = "on or off (on by default)"
)

var (
	// settings are the settings config.yaml takes. providers: isn't named in
	// settingNames while no provider is built in.
	settings = []string{keysSetting, mouseSetting, themeSetting, statusLineSetting, viewSetting, harnessesSetting, chiefSetting, hostsSetting,
		askStarSetting, transcriptsSetting, searchSetting, providersSetting}
	// wordSettings are the settings whose value is one of a few words.
	wordSettings = []string{mouseSetting, themeSetting, statusLineSetting, viewSetting}
)

// syntaxLine extracts the line from the YAML parser's message.
var syntaxLine = regexp.MustCompile(`^yaml: line (\d+): (.*)$`)

// File is what config.yaml says: its keys: entries, mouse: (MouseWheel by
// default), theme: (ThemeAuto), status_line: (StatusLineOn), view:
// (ViewZen), harnesses:, chief:, hosts:, ask_star: (true), transcripts:,
// search: (SearchOn) and providers: (hands-off by default).
type File struct {
	Keys       []keys.Entry
	Mouse      model.Mouse
	Theme      model.Theme
	StatusLine model.StatusLine
	View       model.View
	Harnesses  Harnesses
	Chief      model.ChiefSetting
	Hosts      []Host
	// AskStar is false when ask_star: false turns off the ask for a star,
	// for those who script or package attn.
	AskStar     bool
	Transcripts model.TranscriptsSetting
	Search      model.SearchSetting
	Providers   Providers
	// Unused names the settings it gives that do nothing ("chief: rotate:").
	Unused []string
}

// setting returns the file's value of setting name, one of wordSettings.
func (f File) setting(name string) string {
	switch name {
	case themeSetting:
		return string(f.Theme)
	case statusLineSetting:
		return string(f.StatusLine)
	case viewSetting:
		return string(f.View)
	}
	return string(f.Mouse)
}

// Parse parses config.yaml: the keys: bindings, mouse:, theme:,
// status_line:, view:, harnesses:, chief:, hosts:, ask_star:, transcripts:,
// search: and providers:, and every problem that resolving the keys wouldn't find:
// unparseable YAML, a second document, an unknown or repeated setting,
// values that aren't keys, a mouse, theme or status line not one of its
// three or a view or search not one of its two, a harness attn doesn't run, a
// non-absolute path, an unacceptable key, an unreadable chief:, host,
// transcripts: or providers:, an ask_star: neither true nor false. An empty or
// comments-only file gives no keys and the default settings.
func Parse(data []byte) (File, []model.ConfigProblem) {
	p := parse(data)
	return p.file, p.problems
}

// parse parses data, recording the problem that kept harnesses:, hosts:,
// providers:, transcripts: or search: from being read, if any (harnessesBad,
// hostsBad, providersBad, transcriptsBad, searchBad). Unparseable YAML spoils
// them all, a top level that isn't settings by name spoils hosts:,
// transcripts: and search:, and a section given twice or with its own problem
// spoils itself. A missing section reads well, but transcripts: or search: in
// a file whose misspelled name or second document may be where it is: taking
// the default for transcripts: could delete copies, and for search: index what
// it says not to.
func parse(data []byte) *parser {
	p := &parser{file: File{Mouse: model.MouseWheel, Theme: model.ThemeAuto, StatusLine: model.StatusLineOn, View: model.ViewZen, AskStar: true,
		Search: model.SearchOn, Providers: Providers{HandsOff: true}}}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	switch err := dec.Decode(&doc); {
	case errors.Is(err, io.EOF):
		return p
	case err != nil:
		bad := syntaxProblem(err, data)
		p.problems, p.harnessesBad, p.hostsBad, p.providersBad = []model.ConfigProblem{bad}, &bad, &bad, &bad
		p.transcriptsBad, p.searchBad = &bad, &bad
		return p
	}
	var second yaml.Node
	switch err := dec.Decode(&second); {
	case errors.Is(err, io.EOF):
	case err != nil:
		p.problems = append(p.problems, syntaxProblem(err, data))
	default:
		p.problem(&second, "config.yaml holds one document, and this begins a second")
	}
	var stray *model.ConfigProblem
	p.unread(&stray, 0)
	if len(doc.Content) == 0 {
		return p
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		p.problem(root, "config.yaml holds settings by name, such as keys:")
		p.unread(&p.hostsBad, len(p.problems)-1)
		p.unread(&p.transcriptsBad, len(p.problems)-1)
		p.unread(&p.searchBad, len(p.problems)-1)
		return p
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		name, value := root.Content[i], root.Content[i+1]
		switch {
		case !slices.Contains(settings, name.Value):
			p.problem(name, fmt.Sprintf("there is no setting %q: config.yaml has %s", name.Value, settingNames))
			p.unread(&stray, len(p.problems)-1)
		case seen[name.Value]:
			p.problem(name, name.Value+": is given twice")
			switch name.Value {
			case harnessesSetting:
				p.unread(&p.harnessesBad, len(p.problems)-1)
			case hostsSetting:
				p.unread(&p.hostsBad, len(p.problems)-1)
			case providersSetting:
				p.unread(&p.providersBad, len(p.problems)-1)
			case transcriptsSetting:
				p.unread(&p.transcriptsBad, len(p.problems)-1)
			case searchSetting:
				p.unread(&p.searchBad, len(p.problems)-1)
			}
		case name.Value == keysSetting:
			p.keys(value)
		case name.Value == hostsSetting:
			p.hosts(value)
		case name.Value == mouseSetting:
			if p.oneOf(value, mouseSetting, mouseWords, model.Mouse(value.Value).Known()) {
				p.file.Mouse = model.Mouse(value.Value)
			}
		case name.Value == statusLineSetting:
			if p.oneOf(value, statusLineSetting, statusLineWords, model.StatusLine(value.Value).Known()) {
				p.file.StatusLine = model.StatusLine(value.Value)
			}
		case name.Value == viewSetting:
			if p.oneOf(value, viewSetting, viewWords, model.View(value.Value).Known()) {
				p.file.View = model.View(value.Value)
			}
		case name.Value == harnessesSetting:
			before := len(p.problems)
			p.harnesses(value)
			p.unread(&p.harnessesBad, before)
		case name.Value == chiefSetting:
			p.chief(value)
		case name.Value == transcriptsSetting:
			before := len(p.problems)
			p.transcripts(value)
			p.unread(&p.transcriptsBad, before)
		case name.Value == searchSetting:
			before := len(p.problems)
			if p.oneOf(value, searchSetting, searchWords, model.SearchSetting(value.Value).Known()) {
				p.file.Search = model.SearchSetting(value.Value)
			}
			p.unread(&p.searchBad, before)
		case name.Value == providersSetting:
			before := len(p.problems)
			p.providers(value)
			p.unread(&p.providersBad, before)
		case name.Value == askStarSetting:
			if on, ok := p.boolean(value, "ask_star:"); ok {
				p.file.AskStar = on
			}
		default:
			if p.oneOf(value, themeSetting, themeWords, model.Theme(value.Value).Known()) {
				p.file.Theme = model.Theme(value.Value)
			}
		}
		seen[name.Value] = true
	}
	if !seen[transcriptsSetting] {
		p.missing(stray, &p.transcriptsBad, names(root, transcriptsSetting, func(*yaml.Node) bool { return true }))
	}
	if !seen[searchSetting] {
		// keys: has a search: of its own, whose value is a key.
		p.missing(stray, &p.searchBad, names(root, searchSetting, func(v *yaml.Node) bool { return model.SearchSetting(v.Value).Known() }))
	}
	return p
}

// missing records in *bad what may hide a setting the file's top level lacks:
// stray, a problem with a name there, or, where the setting is indented under
// another, the file's first problem, which is that one's.
func (p *parser) missing(stray *model.ConfigProblem, bad **model.ConfigProblem, indented bool) {
	if *bad == nil {
		*bad = stray
	}
	if indented {
		p.unread(bad, 0)
	}
}

// names reports whether a mapping in n, at any depth, has the key name with a
// value that fits.
func names(n *yaml.Node, name string, fits func(value *yaml.Node) bool) bool {
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && c.Value == name && fits(n.Content[i+1]) || names(c, name, fits) {
			return true
		}
	}
	return false
}

// parser collects what one file says, and its problems.
type parser struct {
	file     File
	problems []model.ConfigProblem
	// harnessesBad, hostsBad, providersBad, transcriptsBad and searchBad are the
	// problems that kept harnesses:, hosts:, providers:, transcripts: and
	// search: from being read; nil while they read well.
	harnessesBad, hostsBad, providersBad, transcriptsBad, searchBad *model.ConfigProblem
}

// unread records in *bad the first problem from index from on as the one
// that kept a section unread, unless one is recorded already or there are
// none.
func (p *parser) unread(bad **model.ConfigProblem, from int) {
	if *bad == nil && from >= 0 && from < len(p.problems) {
		kept := p.problems[from]
		*bad = &kept
	}
}

func (p *parser) problem(n *yaml.Node, msg string) {
	p.problems = append(p.problems, model.ConfigProblem{Line: n.Line, Column: n.Column, Message: msg})
}

// keys parses the keys: mapping of binding names to a key or a list of
// keys. An empty keys: gives none.
func (p *parser) keys(n *yaml.Node) {
	switch {
	case isNull(n):
		return
	case n.Kind != yaml.MappingNode:
		p.problem(n, "keys: maps names to keys, one per line, such as archived: A")
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		name, value := n.Content[i], n.Content[i+1]
		if name.Kind != yaml.ScalarNode || isNull(name) {
			p.problem(name, "a name in keys: is a word, such as archived")
			continue
		}
		e := keys.Entry{Name: name.Value, At: at(name)}
		if _, gone := keys.Gone(e.Name); gone {
			// Whatever it gives, a removed binding is the line's problem, which
			// resolving reports with its replacement.
			p.file.Keys = append(p.file.Keys, e)
			continue
		}
		switch value.Kind {
		case yaml.ScalarNode:
			if k, ok := p.key(e.Name, value); ok {
				e.Keys = []keys.Key{k}
			}
		case yaml.SequenceNode:
			e.Keys = []keys.Key{}
			for _, item := range value.Content {
				if k, ok := p.key(e.Name, item); ok {
					e.Keys = append(e.Keys, k)
				}
			}
		case yaml.DocumentNode, yaml.MappingNode, yaml.AliasNode:
			p.problem(value, e.Name+": give it a key, or a list of keys, such as [j, down]")
			continue
		}
		p.file.Keys = append(p.file.Keys, e)
	}
}

// oneOf reports whether n, setting name's value, is exactly one of its
// words (known reports that n's word is one; words lists them), recording
// a problem otherwise.
func (p *parser) oneOf(n *yaml.Node, name, words string, known bool) bool {
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n):
		p.problem(n, name+": give it "+words)
	case !known:
		p.problem(n, fmt.Sprintf("%s: there is no %q; it is %s", name, n.Value, words))
	default:
		return true
	}
	return false
}

// key parses n, a key given to binding name, recording a problem if it
// isn't one.
func (p *parser) key(name string, n *yaml.Node) (keys.Key, bool) {
	switch {
	case n.Kind != yaml.ScalarNode:
		p.problem(n, name+": a key is a word or a character, such as a, enter or ctrl+d")
	case isNull(n):
		p.problem(n, name+": no key given; a symbol goes in quotes (\"!\"), and [] gives none")
	case isTagged(n):
		p.problem(n, name+": "+n.Tag+" is a YAML tag, not a key; a symbol goes in quotes (\"!\")")
	default:
		return keys.Key{Name: n.Value, At: at(n)}, true
	}
	return keys.Key{}, false
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!null" }

// isTagged reports whether n has its own tag, such as !k, YAML's way of
// typing a value, which no setting accepts.
func isTagged(n *yaml.Node) bool {
	return strings.HasPrefix(n.Tag, "!") && !strings.HasPrefix(n.Tag, "!!")
}

func at(n *yaml.Node) keys.Pos { return keys.Pos{Line: n.Line, Column: n.Column} }

// syntaxProblem turns the YAML parser's err into a problem on the line it
// names, with a hint at the usual cause: a tab, or a symbol YAML reads
// specially unless quoted.
func syntaxProblem(err error, data []byte) model.ConfigProblem {
	m := syntaxLine.FindStringSubmatch(err.Error())
	if m == nil {
		return model.ConfigProblem{Message: "not YAML attn can read: " + strings.TrimPrefix(err.Error(), "yaml: ")}
	}
	line, _ := strconv.Atoi(m[1]) // the pattern matched digits
	msg := "not YAML attn can read: " + m[2]
	if text := lineOf(data, line); strings.Contains(text, "\t") {
		msg += " (YAML indents with spaces, never tabs)"
	} else if strings.ContainsAny(text, "?!&*|>%@`[]{},#'\"") {
		msg += ` (a key that is a symbol goes in quotes: "!")`
	}
	return model.ConfigProblem{Line: line, Message: msg}
}

// lineOf returns 1-based line n of data, or "" past its end.
func lineOf(data []byte, n int) string {
	lines := strings.Split(string(data), "\n")
	if n < 1 || n > len(lines) {
		return ""
	}
	return lines[n-1]
}
