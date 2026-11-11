package config

import (
	"errors"
	"strings"
	"testing"
)

// Edit changes only the changed bindings' lines; every other byte stays:
// comments, blank lines, spacing and order.
func TestEdit(t *testing.T) {
	const yours = `# my attn settings

keys:
  # the view of agents off the board
  archived: A      # capital, as in k9s

  move_down: [j, down]
  first:
    - g
    # - home
  done: ctrl+d

# the end
`
	tests := []struct {
		name   string
		file   string
		set    map[string][]string
		remove []string
		want   string
	}{
		{name: "a value on its line, its comment kept", file: yours, set: map[string][]string{"archived": {"O"}},
			want: `# my attn settings

keys:
  # the view of agents off the board
  archived: O      # capital, as in k9s

  move_down: [j, down]
  first:
    - g
    # - home
  done: ctrl+d

# the end
`},
		{name: "a list on its line", file: yours, set: map[string][]string{"move_down": {"x", "down"}},
			want: `# my attn settings

keys:
  # the view of agents off the board
  archived: A      # capital, as in k9s

  move_down: [x, down]
  first:
    - g
    # - home
  done: ctrl+d

# the end
`},
		{name: "a list over lines becomes one", file: yours, set: map[string][]string{"first": {"0"}},
			want: `# my attn settings

keys:
  # the view of agents off the board
  archived: A      # capital, as in k9s

  move_down: [j, down]
  first: 0
    # - home
  done: ctrl+d

# the end
`},
		{name: "a new one after the last, before the comments after it", file: yours, set: map[string][]string{"next_needs_you": {"!"}, "help": {"?", "f1"}},
			want: `# my attn settings

keys:
  # the view of agents off the board
  archived: A      # capital, as in k9s

  move_down: [j, down]
  first:
    - g
    # - home
  done: ctrl+d
  help: ["?", f1]
  next_needs_you: "!"

# the end
`},
		{name: "one taken out", file: yours, remove: []string{"archived", "first"},
			want: `# my attn settings

keys:
  # the view of agents off the board

  move_down: [j, down]
    # - home
  done: ctrl+d

# the end
`},
		{name: "a swap", file: yours, set: map[string][]string{"done": {"p"}, "park": {"ctrl+d"}},
			want: `# my attn settings

keys:
  # the view of agents off the board
  archived: A      # capital, as in k9s

  move_down: [j, down]
  first:
    - g
    # - home
  done: p
  park: ctrl+d

# the end
`},
		{name: "no file", set: map[string][]string{"archived": {"A"}}, want: "keys:\n  archived: A\n"},
		{name: "comments alone", file: "# soon\n", set: map[string][]string{"archived": {"A"}}, want: "# soon\nkeys:\n  archived: A\n"},
		{name: "no line break at the end", file: "keys:\n  done: D", set: map[string][]string{"archived": {"A"}}, want: "keys:\n  done: D\n  archived: A\n"},
		{name: "keys with nothing", file: "keys:   # mine\n# later\n", set: map[string][]string{"archived": {"A"}}, want: "keys:   # mine\n  archived: A\n# later\n"},
		{name: "keys with nothing, at the end", file: "keys:", set: map[string][]string{"archived": {"A"}}, want: "keys:\n  archived: A\n"},
		{name: "indented by four", file: "keys:\n    done: D\n", set: map[string][]string{"archived": {"A"}}, want: "keys:\n    done: D\n    archived: A\n"},
		{name: "quoted where YAML would read it otherwise", file: "keys:\n  done: D\n",
			set:  map[string][]string{"done": {"y"}, "help": {`"`}, "search": {"\\"}, "first": {"é"}},
			want: "keys:\n  done: \"y\"\n  first: \"é\"\n  help: \"\\\"\"\n  search: \"\\\\\"\n"},
		{name: "the last taken out", file: "keys:\n  archived: A\n", remove: []string{"archived"}, want: "keys:\n"},
		{name: "nothing to take out", file: "keys:\n  archived: A\n", remove: []string{"done"}, want: "keys:\n  archived: A\n"},
		{name: "a new one before the mouse", file: "keys:\n  done: D\n\nmouse: on   # clicks\n", set: map[string][]string{"archived": {"A"}},
			want: "keys:\n  done: D\n  archived: A\n\nmouse: on   # clicks\n"},
		{name: "the mouse alone", file: "mouse: on\n", set: map[string][]string{"archived": {"A"}}, want: "mouse: on\nkeys:\n  archived: A\n"},
		{name: "the mouse first", file: "mouse: off\nkeys:\n  archived: A\n", remove: []string{"archived"}, want: "mouse: off\nkeys:\n"},
		{name: "after the harnesses", file: "harnesses:\n  claude:\n    path: ~/bin/claude\n", set: map[string][]string{"archived": {"A"}},
			want: "harnesses:\n  claude:\n    path: ~/bin/claude\nkeys:\n  archived: A\n"},
		{name: "beside the harnesses, theirs kept", file: "keys:\n  done: D\nharnesses:\n  default: claude\n", set: map[string][]string{"done": {"X"}},
			want: "keys:\n  done: X\nharnesses:\n  default: claude\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Edit([]byte(tt.file), tt.set, tt.remove)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

// What Edit can't change line by line it refuses, saying how to write it,
// and changes nothing.
func TestEditRefuses(t *testing.T) {
	for name, file := range map[string]string{
		"keys in braces":     "keys: {archived: A}\n",
		"settings in braces": "{keys: {archived: A}}\n",
		"keys: ~":            "keys: ~\n",
		"a problem":          "keys:\n  archived:\n",
	} {
		if _, err := Edit([]byte(file), map[string][]string{"done": {"x"}}, nil); !errors.Is(err, ErrCantEdit) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A file with line breaks YAML honors but line editing doesn't is refused,
// saying how to save it, since the parser's line numbers would point at
// different lines.
func TestEditRefusesOddLineBreaks(t *testing.T) {
	for name, file := range map[string]string{
		"a lone \\r":         "keys:\r  done: D\r",
		"a lone \\r at last": "keys:\n  done: D\r",
		"a line separator":   "keys:\u2028  done: D\n",
		"NEL, in a comment":  "keys:\n  done: D # \u0085\n",
	} {
		if _, problems := Parse([]byte(file)); len(problems) > 0 {
			t.Fatalf("%s: %v", name, problems)
		}
		if _, err := Edit([]byte(file), map[string][]string{"done": {"x"}}, nil); !errors.Is(err, ErrCantEdit) || !strings.Contains(err.Error(), "line breaks other than") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Edit([]byte("keys:\r\n  done: D\r\n"), map[string][]string{"done": {"x"}}, nil); err != nil {
		t.Errorf("\\r\\n: %v", err)
	}
}

// An edit that doesn't read back as asked is refused, guarding against
// writing a file that means something else.
func TestEditChecksWhatItWrote(t *testing.T) {
	before, _ := Parse([]byte("keys:\n  archived: A\n"))
	for name, out := range map[string]string{
		"lost another":   "keys:\n  done: D\n",
		"not as set":     "keys:\n  archived: A\n  done: E\n",
		"not YAML":       "keys:\n\tdone: D\n",
		"kept the taken": "keys:\n  archived: A\n  done: D\n  help: x\n",
		"set the mouse":  "keys:\n  archived: A\n  done: D\nmouse: on\n",
		"set the theme":  "keys:\n  archived: A\n  done: D\ntheme: dark\n",
	} {
		if err := check([]byte(out), before, map[string][]string{"done": {"D"}}, []string{"help"}); !errors.Is(err, ErrCantEdit) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := check([]byte("keys:\n  archived: A\n  done: D\n"), before, map[string][]string{"done": {"D"}}, []string{"help"}); err != nil {
		t.Errorf("as asked: %v", err)
	}
}

// EditSetting changes only the setting's line, keeping its comment and
// spacing and everything else; a multi-line setting becomes one line; a
// missing one is appended, indented like the others; one already set to
// the value, even by default, is left alone.
func TestEditSetting(t *testing.T) {
	const yours = "# my attn settings\n\nkeys:\n  archived: A   # capital\n\ntheme: light    # for the day\n\nmouse: wheel\n# the end\n"
	tests := []struct {
		name, file, setting, value, want string
	}{
		{name: "a value on its line, its comment kept", file: yours, setting: "theme", value: "dark",
			want: "# my attn settings\n\nkeys:\n  archived: A   # capital\n\ntheme: dark    # for the day\n\nmouse: wheel\n# the end\n"},
		{name: "the mouse, the theme as it was", file: yours, setting: "mouse", value: "on",
			want: "# my attn settings\n\nkeys:\n  archived: A   # capital\n\ntheme: light    # for the day\n\nmouse: on\n# the end\n"},
		{name: "back to its default, written", file: yours, setting: "theme", value: "auto",
			want: "# my attn settings\n\nkeys:\n  archived: A   # capital\n\ntheme: auto    # for the day\n\nmouse: wheel\n# the end\n"},
		{name: "the status line, at the end", file: yours, setting: "status_line", value: "board",
			want: "# my attn settings\n\nkeys:\n  archived: A   # capital\n\ntheme: light    # for the day\n\nmouse: wheel\n# the end\nstatus_line: board\n"},
		{name: "the status line on its line", file: "status_line: off  # quiet\ntheme: dark\n", setting: "status_line", value: "on",
			want: "status_line: on  # quiet\ntheme: dark\n"},
		{name: "the view, at the end", file: yours, setting: "view", value: "full",
			want: "# my attn settings\n\nkeys:\n  archived: A   # capital\n\ntheme: light    # for the day\n\nmouse: wheel\n# the end\nview: full\n"},
		{name: "the view's default the file doesn't set", file: yours, setting: "view", value: "zen", want: yours},
		{name: "a value given already", file: yours, setting: "mouse", value: "wheel", want: yours},
		{name: "the status line's default the file doesn't set", file: yours, setting: "status_line", value: "on", want: yours},
		{name: "a default the file doesn't set", file: "keys:\n  done: D\n", setting: "theme", value: "auto", want: "keys:\n  done: D\n"},
		{name: "no file", setting: "theme", value: "dark", want: "theme: dark\n"},
		{name: "comments alone", file: "# soon\n", setting: "mouse", value: "off", want: "# soon\nmouse: off\n"},
		{name: "after the keys", file: "keys:\n  done: D\n# later\n", setting: "theme", value: "light", want: "keys:\n  done: D\n# later\ntheme: light\n"},
		{name: "no line break at the end", file: "keys:\n  done: D", setting: "theme", value: "dark", want: "keys:\n  done: D\ntheme: dark\n"},
		{name: "quoted", file: "mouse: \"on\"  # q\n", setting: "mouse", value: "off", want: "mouse: off  # q\n"},
		{name: "over two lines", file: "theme:\n  light\nmouse: on\n", setting: "theme", value: "dark", want: "theme: dark\nmouse: on\n"},
		{name: "settings indented", file: "  mouse: on\n  keys:\n    done: D\n", setting: "theme", value: "dark",
			want: "  mouse: on\n  keys:\n    done: D\n  theme: dark\n"},
		{name: "\\r\\n kept on the line", file: "theme: light\r\nmouse: on\r\n", setting: "theme", value: "dark", want: "theme: dark\r\nmouse: on\r\n"},
		{name: "after the harnesses", file: "harnesses:\n  claude:\n    path: ~/bin/claude\n", setting: "theme", value: "dark",
			want: "harnesses:\n  claude:\n    path: ~/bin/claude\ntheme: dark\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := EditSetting([]byte(tt.file), tt.setting, tt.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

// What EditSetting can't change line by line it refuses, saying how to
// write it, as Edit does.
func TestEditSettingRefuses(t *testing.T) {
	for name, file := range map[string]string{
		"settings in braces":  "{mouse: on}\n",
		"a problem":           "theme: black\n",
		"a lone \\r":          "mouse: on\r",
		"a document after it": "mouse: on\n...\n",
	} {
		if _, err := EditSetting([]byte(file), "theme", "dark"); !errors.Is(err, ErrCantEdit) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
