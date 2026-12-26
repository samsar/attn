package config

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Parse reads keys: entries with positions, mouse:, theme:, status_line:
// and view: (chief: is in chief_test.go), and reports every problem not
// about the keys themselves, at its line and column.
func TestParse(t *testing.T) {
	tests := []struct {
		name, file string
		entries    []string // "name@line:column = key@line:column …"
		mouse      model.Mouse
		theme      model.Theme
		statusLine model.StatusLine
		view       model.View
		errs       []string // "line:column: message"
	}{
		{name: "empty", file: ""},
		{name: "comments alone", file: "# my keys\n# none yet\n"},
		{name: "keys with nothing", file: "keys:\n"},
		{name: "keys, null", file: "keys: ~\n"},
		{name: "a key and a list", file: "# mine\nkeys:\n  archived: A   # capital\n  move_down: [j, down]\n  first:\n    - g\n    - home\n  drop: []\n",
			entries: []string{"archived@3:3 = A@3:13", "move_down@4:3 = j@4:15 down@4:18", "first@5:3 = g@6:7 home@7:7", "drop@8:3 ="}},
		{name: "symbols in quotes", file: "keys:\n  next_needs_you: \"!\"\n  help: '?'\n",
			entries: []string{"next_needs_you@2:3 = !@2:19", "help@3:3 = ?@3:9"}},
		{name: "words YAML takes for others", file: "keys:\n  done: y\n  first: 1\n  last: true\n",
			entries: []string{"done@2:3 = y@2:9", "first@3:3 = 1@3:10", "last@4:3 = true@4:9"}},

		{name: "the mouse on", file: "keys:\n  archived: A\nmouse: on   # clicks too\n", entries: []string{"archived@2:3 = A@2:13"}, mouse: model.MouseOn},
		{name: "the mouse off", file: "mouse: off\n", mouse: model.MouseOff},
		{name: "the mouse's default, written", file: "mouse: wheel\n", mouse: model.MouseWheel},
		{name: "the mouse quoted", file: "mouse: \"on\"\n", mouse: model.MouseOn},
		{name: "a mouse attn doesn't have", file: "keys:\n  archived: A\nmouse: yes\n", entries: []string{"archived@2:3 = A@2:13"},
			errs: []string{`3:8: mouse: there is no "yes"; it is wheel, on or off (wheel by default)`}},
		{name: "a mouse in capitals", file: "mouse: On\n", errs: []string{`1:8: mouse: there is no "On"; it is wheel, on or off (wheel by default)`}},
		{name: "a mouse with nothing", file: "mouse:\n", errs: []string{"1:7: mouse: give it wheel, on or off (wheel by default)"}},
		{name: "a mouse that is a list", file: "mouse: [on]\n", errs: []string{"1:8: mouse: give it wheel, on or off (wheel by default)"}},
		{name: "a mouse tagged", file: "mouse: !m on\n", errs: []string{"1:8: mouse: give it wheel, on or off (wheel by default)"}},
		{name: "the mouse twice", file: "mouse: on\nmouse: off\n", mouse: model.MouseOn, errs: []string{"2:1: mouse: is given twice"}},

		{name: "the theme dark", file: "keys:\n  archived: A\ntheme: dark   # mine\nmouse: on\n", entries: []string{"archived@2:3 = A@2:13"},
			mouse: model.MouseOn, theme: model.ThemeDark},
		{name: "the theme light", file: "theme: light\n", theme: model.ThemeLight},
		{name: "the theme's default, written", file: "theme: auto\n", theme: model.ThemeAuto},
		{name: "the theme quoted", file: "theme: 'dark'\n", theme: model.ThemeDark},
		{name: "a theme attn doesn't have", file: "theme: black\n", errs: []string{`1:8: theme: there is no "black"; it is auto, dark or light (auto by default)`}},
		{name: "a theme in capitals", file: "theme: Dark\n", errs: []string{`1:8: theme: there is no "Dark"; it is auto, dark or light (auto by default)`}},
		{name: "a theme with nothing", file: "theme:\n", errs: []string{"1:7: theme: give it auto, dark or light (auto by default)"}},
		{name: "a theme that is a mapping", file: "theme: {dark: true}\n", errs: []string{"1:8: theme: give it auto, dark or light (auto by default)"}},
		{name: "the theme twice", file: "theme: dark\ntheme: light\n", theme: model.ThemeDark, errs: []string{"2:1: theme: is given twice"}},

		{name: "the status line on the board's tab alone", file: "theme: dark\nstatus_line: board   # mine\nmouse: on\n",
			mouse: model.MouseOn, theme: model.ThemeDark, statusLine: model.StatusLineBoard},
		{name: "the status line off", file: "status_line: off\n", statusLine: model.StatusLineOff},
		{name: "the status line's default, written", file: "status_line: on\n", statusLine: model.StatusLineOn},
		{name: "the status line quoted", file: "status_line: \"board\"\n", statusLine: model.StatusLineBoard},
		{name: "a status line attn doesn't have", file: "status_line: tabs\n",
			errs: []string{`1:14: status_line: there is no "tabs"; it is on, board or off (on by default)`}},
		{name: "a status line as YAML's true", file: "status_line: yes\n",
			errs: []string{`1:14: status_line: there is no "yes"; it is on, board or off (on by default)`}},
		{name: "a status line with nothing", file: "status_line:\n", errs: []string{"1:13: status_line: give it on, board or off (on by default)"}},
		{name: "a status line that is a list", file: "status_line: [on, off]\n", errs: []string{"1:14: status_line: give it on, board or off (on by default)"}},
		{name: "the full view", file: "view: full   # every hint\n", view: model.ViewFull},
		{name: "the zen view, written", file: "view: zen\n", view: model.ViewZen},
		{name: "a view attn doesn't have", file: "view: minimal\n",
			errs: []string{`1:7: view: there is no "minimal"; it is zen or full (zen by default)`}},
		{name: "a view with nothing", file: "view:\n", errs: []string{"1:6: view: give it zen or full (zen by default)"}},
		{name: "the view twice", file: "view: full\nview: zen\n", view: model.ViewFull, errs: []string{"2:1: view: is given twice"}},
		{name: "the status line twice", file: "status_line: off\nstatus_line: on\n", statusLine: model.StatusLineOff,
			errs: []string{"2:1: status_line: is given twice"}},
		{name: "the status line by another name", file: "statusline: off\n",
			errs: []string{`1:1: there is no setting "statusline": config.yaml has keys:, mouse:, theme:, status_line:, view:, harnesses:, chief:, transcripts:, search:, hosts: and ask_star:`}},

		{name: "a setting attn doesn't have", file: "colors: dark\nkeys:\n  archived: A\n",
			entries: []string{"archived@3:3 = A@3:13"}, errs: []string{`1:1: there is no setting "colors": config.yaml has keys:, mouse:, theme:, status_line:, view:, harnesses:, chief:, transcripts:, search:, hosts: and ask_star:`}},
		{name: "keys twice", file: "keys:\n  archived: A\nkeys:\n  done: D\n",
			entries: []string{"archived@2:3 = A@2:13"}, errs: []string{"3:1: keys: is given twice"}},
		{name: "not settings", file: "- archived\n", errs: []string{"1:1: config.yaml holds settings by name, such as keys:"}},
		{name: "keys not a mapping", file: "keys: [archived, A]\n", errs: []string{"1:7: keys: maps names to keys, one per line, such as archived: A"}},
		{name: "a name that isn't a word", file: "keys:\n  [a]: A\n", errs: []string{"2:3: a name in keys: is a word, such as archived"}},
		{name: "no key", file: "keys:\n  archived:\n", entries: []string{"archived@2:3 ="},
			errs: []string{`2:12: archived: no key given; a symbol goes in quotes ("!"), and [] gives none`}},
		{name: "a bang unquoted", file: "keys:\n  next_needs_you: !\n", entries: []string{"next_needs_you@2:3 ="},
			errs: []string{`2:19: next_needs_you: no key given; a symbol goes in quotes ("!"), and [] gives none`}},
		{name: "a tag", file: "keys:\n  archived: !k A\n", entries: []string{"archived@2:3 ="},
			errs: []string{`2:13: archived: !k is a YAML tag, not a key; a symbol goes in quotes ("!")`}},
		{name: "a mapping", file: "keys:\n  archived: {a: b}\n", errs: []string{"2:13: archived: give it a key, or a list of keys, such as [j, down]"}},
		{name: "bindings gone, whatever they are given", file: "keys:\n  park_until:\n  reply: {a: b}\n", entries: []string{"park_until@2:3 =", "reply@3:3 ="}},
		{name: "a list in a list", file: "keys:\n  move_down: [[j]]\n", entries: []string{"move_down@2:3 ="},
			errs: []string{"2:15: move_down: a key is a word or a character, such as a, enter or ctrl+d"}},
		{name: "an alias", file: "keys:\n  archived: &a A\n  details: *a\n", entries: []string{"archived@2:3 = A@2:13"},
			errs: []string{"3:12: details: give it a key, or a list of keys, such as [j, down]"}},
		{name: "a symbol unquoted", file: "keys:\n  help: ?\n", errs: []string{`2: not YAML attn can read: mapping keys are not allowed in this context (a key that is a symbol goes in quotes: "!")`}},
		{name: "a tab", file: "keys:\n\tarchived: A\n", errs: []string{"2: not YAML attn can read: found character that cannot start any token (YAML indents with spaces, never tabs)"}},
		{name: "a second document", file: "keys:\n  archived: A\n---\nkeys: {}\n", entries: []string{"archived@2:3 = A@2:13"},
			errs: []string{"3:1: config.yaml holds one document, and this begins a second"}},
		{name: "a control character", file: "keys:\n  archived: \"\x01\"\n", errs: []string{"not YAML attn can read: control characters are not allowed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, problems := Parse([]byte(tt.file))
			var got []string
			for _, e := range file.Keys {
				got = append(got, entryText(e))
			}
			if !slices.Equal(got, tt.entries) {
				t.Errorf("entries\n %q\nwant\n %q", got, tt.entries)
			}
			if want := cmp.Or(tt.mouse, model.MouseWheel); file.Mouse != want {
				t.Errorf("mouse %q, want %q", file.Mouse, want)
			}
			if want := cmp.Or(tt.theme, model.ThemeAuto); file.Theme != want {
				t.Errorf("theme %q, want %q", file.Theme, want)
			}
			if want := cmp.Or(tt.statusLine, model.StatusLineOn); file.StatusLine != want {
				t.Errorf("status line %q, want %q", file.StatusLine, want)
			}
			if want := cmp.Or(tt.view, model.ViewZen); file.View != want {
				t.Errorf("view %q, want %q", file.View, want)
			}
			var errs []string
			for _, p := range problems {
				at := ""
				switch {
				case p.Line > 0 && p.Column > 0:
					at = fmt.Sprintf("%d:%d: ", p.Line, p.Column)
				case p.Line > 0:
					at = fmt.Sprintf("%d: ", p.Line)
				}
				errs = append(errs, at+p.Message)
			}
			if !slices.Equal(errs, tt.errs) {
				t.Errorf("problems\n %q\nwant\n %q", errs, tt.errs)
			}
		})
	}
}

func entryText(e keys.Entry) string {
	parts := make([]string, 0, 1+len(e.Keys))
	parts = append(parts, fmt.Sprintf("%s@%d:%d =", e.Name, e.At.Line, e.At.Column))
	for _, k := range e.Keys {
		parts = append(parts, fmt.Sprintf("%s@%d:%d", k.Name, k.At.Line, k.At.Column))
	}
	return strings.Join(parts, " ")
}
