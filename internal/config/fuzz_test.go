package config

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

// seeds cover every file shape the docs show, and what the parser refuses.
var seeds = []string{
	"", "# mine\n", "keys:\n", "keys:", "keys: ~\n", "keys: {}\n",
	"# mine\n\nkeys:\n  # head\n  archived: A   # line\n\n  move_down: [j, down]  # list\n  first:\n    - g\n    # - home\n  done: ctrl+d\n# foot\n",
	"keys:\n    done: D\n", "keys:\n  done: \"!\"\n  help: '?'\n", "keys:\n  é: x\n  archived: \"é\" # c\n",
	"keys:\n  move_down: [j,\n    down]\n  done: D\n", "keys:\r\n  done: D\r\n", "keys:\n  done: D",
	"mouse: on\n", "keys:\n  done: D\nmouse: off  # mine\n", "mouse: wheel\nkeys:\n  done: D\n", "keys:\nmouse: on\n",
	// Refused: deep nesting, aliases and anchors, tabs, tags, a second
	// document, an unquoted symbol.
	"keys: " + strings.Repeat("[", 200) + strings.Repeat("]", 200) + "\n", "keys:\n  a: &k x\n  b: *k\n", "x: &a [*a]\n",
	"keys:\n\tdone: D\n", "keys:\n  done: !x D\n", "keys:\n  done: D\n---\nkeys: {}\n", "keys:\n  done: !\n", "keys:\n  done: [g g]\n",
	"theme: dark\n", "keys:\n  done: D\ntheme: light   # day\nmouse: on\n", "theme:\n  dark\n", "  theme: dark\n  mouse: on\n",
	"mouse: on\n...\n", "theme: 'light'\n",
	"status_line: board\n", "keys:\n  done: D\nstatus_line: off   # none\ntheme: dark\n", "status_line:\n  on\n",
	"providers:\n  hands_off: false\n  exe: {}\nhosts:\n  sb: {provider: exe, machine: box, ssh: \"vm+box@vm.exe.xyz\"}\n  vm:\n    ssh: dev@vm\n",
	"hosts:\n  sb:\n    provider: exe\n    machine: box\n    idle: {pause: 30m}\nkeys:\n  done: D\n",
}

// Reading any config.yaml never panics, and an edit of a valid file either
// fails with ErrCantEdit or binds the asked key, removes the asked
// binding, and leaves every other entry and the settings unchanged.
func FuzzEdit(f *testing.F) {
	for _, seed := range seeds {
		f.Add([]byte(seed), "archived", "O", "done")
	}
	f.Fuzz(func(t *testing.T, data []byte, name, key, remove string) {
		before, problems := Parse(data)
		if len(problems) > 0 || name == remove {
			return
		}
		out, err := Edit(data, map[string][]string{name: {key}}, []string{remove})
		if errors.Is(err, ErrCantEdit) {
			return
		}
		if err != nil {
			t.Fatalf("Edit = %v", err)
		}
		after, problems := Parse(out)
		if len(problems) > 0 {
			t.Fatalf("the edit reads with problems %v:\n%s", problems, out)
		}
		want := entryKeys(before.Keys)
		delete(want, remove)
		want[name] = []string{key}
		if got := entryKeys(after.Keys); !maps.EqualFunc(got, want, slices.Equal) || !sameSettings(after, before, "") {
			t.Fatalf("the edit gives %v and %+v, want %v and %+v:\n%s", got, after, want, before, out)
		}
	})
}

// A setting edit of a valid file either fails with ErrCantEdit or sets the
// value, leaving every key and other setting unchanged.
func FuzzEditSetting(f *testing.F) {
	for i, seed := range seeds {
		f.Add([]byte(seed), uint8(i))
	}
	choices := []struct{ name, value string }{
		{"mouse", "wheel"}, {"mouse", "on"}, {"mouse", "off"}, {"theme", "auto"}, {"theme", "dark"}, {"theme", "light"},
		{"status_line", "on"}, {"status_line", "board"}, {"status_line", "off"},
	}
	f.Fuzz(func(t *testing.T, data []byte, choice uint8) {
		c := choices[int(choice)%len(choices)]
		before, problems := Parse(data)
		if len(problems) > 0 {
			return
		}
		out, err := EditSetting(data, c.name, c.value)
		if errors.Is(err, ErrCantEdit) {
			return
		}
		if err != nil {
			t.Fatalf("EditSetting = %v", err)
		}
		after, problems := Parse(out)
		if len(problems) > 0 {
			t.Fatalf("the edit reads with problems %v:\n%s", problems, out)
		}
		if after.setting(c.name) != c.value || !sameSettings(after, before, c.name) ||
			!maps.EqualFunc(entryKeys(after.Keys), entryKeys(before.Keys), slices.Equal) {
			t.Fatalf("the edit of %s to %s gives %+v, from %+v:\n%s", c.name, c.value, after, before, out)
		}
	})
}
