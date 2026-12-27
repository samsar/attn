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

// EditHosts adds an ssh host after the last, or under a new hosts: at the
// end, and drops one host's lines, its trailing comment going with the
// next host; every other byte stays. Braces it refuses, as it does a
// host named twice or one not there.
func TestEditHosts(t *testing.T) {
	const yours = `# my attn settings
keys:
  archived: A
hosts:
  # the Linux box
  dev: {exec: [ssh, dev, attn, node, dial-stdio]}
  old:
    exec: [ssh, old]   # going
theme: dark
`
	box := &Host{Name: "box", SSH: "dev@box.exe.xyz"}
	for _, tt := range []struct {
		name, file, host string
		add              *Host
		want, err        string
	}{
		{name: "added after the last host", file: yours, host: "box", add: box, want: `# my attn settings
keys:
  archived: A
hosts:
  # the Linux box
  dev: {exec: [ssh, dev, attn, node, dial-stdio]}
  old:
    exec: [ssh, old]   # going
  box:
    ssh: dev@box.exe.xyz
theme: dark
`},
		{name: "dropped", file: yours, host: "old", want: `# my attn settings
keys:
  archived: A
hosts:
  # the Linux box
  dev: {exec: [ssh, dev, attn, node, dial-stdio]}
theme: dark
`},
		{name: "the first dropped, the next's comment staying", file: "hosts:\n  dev: {exec: [ssh, dev]}\n  # next\n  box:\n    ssh: box\n", host: "dev",
			want: "hosts:\n  # next\n  box:\n    ssh: box\n"},
		{name: "the last dropped, and hosts: with it", file: "theme: dark\nhosts:\n  box:\n    ssh: box\n", host: "box", want: "theme: dark\n"},
		{name: "the last dropped before a setting", file: "hosts:\n  box:\n    ssh: box\ntheme: dark\n", host: "box", want: "theme: dark\n"},
		{name: "the last dropped, hosts: kept for its comment", file: "hosts:   # mine\n  box:\n    ssh: box\n", host: "box", want: "hosts:   # mine\n"},
		{name: "the last dropped, hosts: kept for the comment under it", file: "hosts:\n  # the box\n  box:\n    ssh: box\n", host: "box", want: "hosts:\n  # the box\n"},
		{name: "a new hosts: at the end", file: "theme: dark", host: "box", add: box, want: "theme: dark\nhosts:\n  box:\n    ssh: dev@box.exe.xyz\n"},
		{name: "a new file", file: "", host: "box", add: box, want: "hosts:\n  box:\n    ssh: dev@box.exe.xyz\n"},
		{name: "under an empty hosts:", file: "hosts:   # none yet\ntheme: dark\n", host: "box", add: box,
			want: "hosts:   # none yet\n  box:\n    ssh: dev@box.exe.xyz\ntheme: dark\n"},
		{name: "a destination YAML would misread, quoted", file: "", host: "box", add: &Host{Name: "box", SSH: "[fe80::1]"},
			want: "hosts:\n  box:\n    ssh: \"[fe80::1]\"\n"},
		{name: "hosts: in braces", file: "hosts: {dev: {exec: [ssh, dev]}}\n", host: "box", add: box, err: "hosts: is written in braces"},
		{name: "the file in braces", file: "{theme: dark}\n", host: "box", add: box, err: "it is written in braces"},
		{name: "named already, replaced where it was", file: yours, host: "dev", add: &Host{Name: "dev", SSH: "dev"}, want: `# my attn settings
keys:
  archived: A
hosts:
  # the Linux box
  dev:
    ssh: dev
  old:
    exec: [ssh, old]   # going
theme: dark
`},
		{name: "an ssh host moved onto a provider, its ssh: kept", file: "hosts:\n  box:\n    ssh: dev@box.exe.xyz   # mine\n  # next\n  lab:\n    ssh: lab\n",
			host: "box", add: &Host{Name: "box", Provider: "exe", Machine: "box", SSH: "dev@box.exe.xyz"},
			want: "hosts:\n  box:\n    provider: exe\n    machine: box\n    ssh: dev@box.exe.xyz\n  # next\n  lab:\n    ssh: lab\n"},
		{name: "a provider host put back, idle: with it", file: "hosts:\n  box:\n    provider: exe\n    machine: box\n    idle: {pause: 30m}\n    ssh: dev@box\ntheme: dark\n",
			host: "box", add: &Host{Name: "box", SSH: "dev@box"}, want: "hosts:\n  box:\n    ssh: dev@box\ntheme: dark\n"},
		{name: "a provider's new host", file: "hosts:\n  box:\n    ssh: box\n", host: "sb1", add: &Host{Name: "sb1", Provider: "exe", Machine: "sb1-3fa9c2"},
			want: "hosts:\n  box:\n    ssh: box\n  sb1:\n    provider: exe\n    machine: sb1-3fa9c2\n"},
		{name: "a machine YAML would misread, quoted", file: "", host: "sb1", add: &Host{Name: "sb1", Provider: "exe", Machine: "123"},
			want: "hosts:\n  sb1:\n    provider: exe\n    machine: \"123\"\n"},
		{name: "a file with problems", file: "theme: purple\n", host: "box", add: box, err: "line 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := EditHosts([]byte(tt.file), tt.host, tt.add)
			if tt.err != "" {
				if !errors.Is(err, ErrCantEdit) || !strings.Contains(err.Error(), tt.err) {
					t.Errorf("EditHosts = %q, %v; want ErrCantEdit saying %q", out, err, tt.err)
				}
				return
			}
			if err != nil || string(out) != tt.want {
				t.Errorf("EditHosts = %v\n%s\nwant\n%s", err, out, tt.want)
			}
		})
	}
	if out, err := EditHosts([]byte(yours), "nowhere", nil); err != nil || string(out) != yours {
		t.Errorf("dropping a host not there: %v\n%s", err, out)
	}
}

func TestRestoreHostWhileAnotherHostChanges(t *testing.T) {
	before := []byte("hosts:\n  box:\n    ssh: dev@box  # keep this")
	moved := Host{Name: "box", Provider: "exe", Machine: "box", SSH: "dev@box"}
	edited, err := EditHosts(before, moved.Name, &moved)
	if err != nil {
		t.Fatal(err)
	}
	const other = "  other:\n    ssh: another\n"
	now := string(edited) + other
	got, err := RestoreHost([]byte(now), before, moved)
	if err != nil || string(got) != string(before)+"\n"+other {
		t.Fatalf("restored %q, %v", got, err)
	}
	for _, data := range []string{strings.Replace(now, "dev@box", "dev@changed", 1), "hosts:\n" + other, "hosts: ["} {
		if _, err := RestoreHost([]byte(data), before, moved); err == nil {
			t.Errorf("overwrote changed host in %q", data)
		}
	}
}
