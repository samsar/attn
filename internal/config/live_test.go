package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

var testNow = time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

// actions are the registry's actions, as far as keys go.
var actions = []model.Action{
	{Name: model.ActionPark, Label: "Park", Key: "p"},
	{Name: model.ActionDone, Label: "Done", Key: "D"},
	{Name: model.ActionDrop, Label: "Drop", Key: "X"},
	{Name: model.ActionSeen, Label: "Mark read"},
}

// load loads the keys of a config.yaml holding file (none when empty) in a
// test directory.
func load(t *testing.T, file string) (*Keys, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if file != "" {
		write(t, path, file)
	}
	return Load(path, keys.Defaults(actions), slog.New(slog.DiscardHandler), func() time.Time { return testNow }), path
}

func write(t *testing.T, path, file string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// keyOf returns the keys binding name has in m.
func keyOf(m model.KeyMap, name string) string {
	b, _ := m.Binding(name)
	return strings.Join(b.Keys, " ")
}

// Without a file, keys, mouse and theme are the defaults and no file is
// reported.
func TestLoadWithoutAFile(t *testing.T) {
	k, path := load(t, "")
	m := k.Map()
	if keyOf(m, keys.Archived) != "a" || m.Mouse != model.MouseWheel || m.Theme != model.ThemeAuto || m.Config.Exists || m.Config.Path != path ||
		!m.Config.ReadAt.Equal(testNow) || m.Config.Yours != 0 || len(m.Config.Problems) != 0 {
		t.Errorf("map %+v, mouse %q, theme %q", m.Config, m.Mouse, m.Theme)
	}
	if len(m.Reserved) != 2 {
		t.Errorf("reserved %+v", m.Reserved)
	}
}

// A file's keys are used and counted as the user's; a file with problems
// from the start leaves the defaults, reporting its problems with lines.
func TestLoad(t *testing.T) {
	k, _ := load(t, "keys:\n  archived: A\n  done: [D, ctrl+d]\n")
	m := k.Map()
	if keyOf(m, keys.Archived) != "A" || keyOf(m, model.ActionDone) != "D ctrl+d" || m.Config.Yours != 2 || !m.Config.Exists {
		t.Errorf("good file: %+v", m)
	}

	k, _ = load(t, "keys:\n  archived: A\n  park: X\n")
	m = k.Map()
	if keyOf(m, keys.Archived) != "a" || len(m.Config.Problems) != 1 || m.Config.Problems[0].String() != "line 3, column 9: X is both Park and Drop on the board, in Agents, in Archived and in an agent's view" {
		t.Errorf("bad file: keys %q, problems %+v", keyOf(m, keys.Archived), m.Config.Problems)
	}
}

// A save is reloaded; a bad one keeps the last good keys and reports its
// problems; a removed file restores the defaults; an unchanged one isn't
// read.
func TestReload(t *testing.T) {
	k, path := load(t, "keys:\n  archived: A\n")
	if k.Reload() {
		t.Error("an unchanged file changed something")
	}
	write(t, path, "keys:\n  archived: [A, Z]\n  done: alt+d\n")
	if !k.Reload() {
		t.Fatal("a bad save changed nothing")
	}
	m := k.Map()
	if keyOf(m, keys.Archived) != "A" || len(m.Config.Problems) != 1 || !strings.Contains(m.Config.Problems[0].Message, `"alt+d" isn't a key attn takes`) {
		t.Errorf("after a bad save: %q, %+v", keyOf(m, keys.Archived), m.Config.Problems)
	}
	write(t, path, "keys:\n  archived: O\n")
	if !k.Reload() || keyOf(k.Map(), keys.Archived) != "O" || len(k.Map().Config.Problems) != 0 {
		t.Errorf("after a good save: %+v", k.Map())
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !k.Reload() || keyOf(k.Map(), keys.Archived) != "a" || k.Map().Config.Exists {
		t.Errorf("after the file went: %+v", k.Map())
	}

	// An unreadable file is a problem, and the keys stay.
	write(t, path, "keys:\n  archived: A\n")
	k.Reload()
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	if !k.Reload() || keyOf(k.Map(), keys.Archived) != "A" || len(k.Map().Config.Problems) != 1 || !strings.HasPrefix(k.Map().Config.Problems[0].Message, "attn can't read it") {
		t.Errorf("unreadable: %+v", k.Map())
	}
}

// A file's mouse setting is used, and a saved change applies without a
// restart; a bad save keeps the last good keys and mouse, reporting the
// problem with its line; a removed file restores the default.
func TestReloadTheMouse(t *testing.T) {
	k, path := load(t, "keys:\n  archived: A\nmouse: on\n")
	if m := k.Map(); m.Mouse != model.MouseOn || keyOf(m, keys.Archived) != "A" {
		t.Fatalf("at the start: mouse %q, archived %q", m.Mouse, keyOf(m, keys.Archived))
	}
	write(t, path, "keys:\n  archived: A\nmouse: off\n")
	if !k.Reload() || k.Map().Mouse != model.MouseOff {
		t.Errorf("a save of off: mouse %q", k.Map().Mouse)
	}
	write(t, path, "keys:\n  archived: O\nmouse: clicks\n")
	if !k.Reload() {
		t.Fatal("a bad save changed nothing")
	}
	m := k.Map()
	if m.Mouse != model.MouseOff || keyOf(m, keys.Archived) != "A" || len(m.Config.Problems) != 1 ||
		m.Config.Problems[0].String() != `line 3, column 8: mouse: there is no "clicks"; it is wheel, on or off (wheel by default)` {
		t.Errorf("after a bad save: mouse %q, archived %q, problems %+v", m.Mouse, keyOf(m, keys.Archived), m.Config.Problems)
	}
	write(t, path, "keys:\n  archived: A\n")
	if !k.Reload() || k.Map().Mouse != model.MouseWheel || len(k.Map().Config.Problems) != 0 {
		t.Errorf("mouse: taken out: mouse %q, %+v", k.Map().Mouse, k.Map().Config.Problems)
	}
	write(t, path, "keys:\n  archived: A\nmouse: wheel\n")
	if k.Reload() {
		t.Error("the default, written, changed something")
	}
}

// A file's theme is used, and a saved change applies without a restart; a
// bad save keeps the last good theme, reporting the problem with its line;
// a file without one gives the default.
func TestReloadTheTheme(t *testing.T) {
	k, path := load(t, "theme: dark\n")
	if m := k.Map(); m.Theme != model.ThemeDark {
		t.Fatalf("at the start: theme %q", m.Theme)
	}
	write(t, path, "theme: light\n")
	if !k.Reload() || k.Map().Theme != model.ThemeLight {
		t.Errorf("a save of light: theme %q", k.Map().Theme)
	}
	write(t, path, "theme: black\n")
	if !k.Reload() {
		t.Fatal("a bad save changed nothing")
	}
	if m := k.Map(); m.Theme != model.ThemeLight || len(m.Config.Problems) != 1 ||
		m.Config.Problems[0].String() != `line 1, column 8: theme: there is no "black"; it is auto, dark or light (auto by default)` {
		t.Errorf("after a bad save: theme %q, problems %+v", m.Theme, m.Config.Problems)
	}
	write(t, path, "# none\n")
	if !k.Reload() || k.Map().Theme != model.ThemeAuto {
		t.Errorf("theme: taken out: %q", k.Map().Theme)
	}
}

// A change of mouse, theme or status line is written to the file, only its
// line changing, and used at once, with a key change in the same write; a
// value the file already has writes nothing; an invalid value is refused
// and writes nothing.
func TestChangeSettings(t *testing.T) {
	k, path := load(t, "# mine\nkeys:\n  done: ctrl+d\nmouse: wheel   # the default\n")
	m, err := k.Change(model.KeyChange{Theme: model.ThemeDark})
	if err != nil || m.Theme != model.ThemeDark || read(t, path) != "# mine\nkeys:\n  done: ctrl+d\nmouse: wheel   # the default\ntheme: dark\n" {
		t.Errorf("the theme: %v, %q, file\n%s", err, m.Theme, read(t, path))
	}
	if k.Reload() {
		t.Error("the change was read again as news")
	}
	m, err = k.Change(model.KeyChange{Mouse: model.MouseOn, Set: map[string][]string{keys.Archived: {"A"}}})
	if err != nil || m.Mouse != model.MouseOn || m.Theme != model.ThemeDark || keyOf(m, keys.Archived) != "A" ||
		read(t, path) != "# mine\nkeys:\n  done: ctrl+d\n  archived: A\nmouse: on   # the default\ntheme: dark\n" {
		t.Errorf("the mouse and a key: %v, %+v, file\n%s", err, m, read(t, path))
	}
	m, err = k.Change(model.KeyChange{StatusLine: model.StatusLineBoard})
	if err != nil || m.StatusLine != model.StatusLineBoard || m.Mouse != model.MouseOn || m.Theme != model.ThemeDark ||
		read(t, path) != "# mine\nkeys:\n  done: ctrl+d\n  archived: A\nmouse: on   # the default\ntheme: dark\nstatus_line: board\n" {
		t.Errorf("the status line: %v, %+v, file\n%s", err, m, read(t, path))
	}
	if m, err = k.Change(model.KeyChange{View: model.ViewZen}); err != nil || m.View != model.ViewZen || read(t, path) !=
		"# mine\nkeys:\n  done: ctrl+d\n  archived: A\nmouse: on   # the default\ntheme: dark\nstatus_line: board\n" {
		t.Errorf("the view's default the file doesn't set: %v, %+v, file\n%s", err, m, read(t, path))
	}
	m, err = k.Change(model.KeyChange{View: model.ViewFull})
	if err != nil || m.View != model.ViewFull || m.StatusLine != model.StatusLineBoard ||
		read(t, path) != "# mine\nkeys:\n  done: ctrl+d\n  archived: A\nmouse: on   # the default\ntheme: dark\nstatus_line: board\nview: full\n" {
		t.Errorf("the view: %v, %+v, file\n%s", err, m, read(t, path))
	}
	before := read(t, path)
	if m, err = k.Change(model.KeyChange{Theme: model.ThemeDark}); err != nil || m.Theme != model.ThemeDark || read(t, path) != before {
		t.Errorf("the theme it has: %v, file\n%s", err, read(t, path))
	}
	for name, c := range map[string]model.KeyChange{
		"a mouse there isn't":       {Mouse: "yes"},
		"a theme there isn't":       {Theme: "black", Set: map[string][]string{keys.Archived: {"B"}}},
		"a status line there isn't": {StatusLine: "tabs"},
		"a view there isn't":        {View: "minimal"},
	} {
		if _, err := k.Change(c); !errors.Is(err, ErrRefused) || read(t, path) != before {
			t.Errorf("%s: %v, file\n%s", name, err, read(t, path))
		}
	}
	if m := k.Map(); m.Theme != model.ThemeDark || m.Mouse != model.MouseOn || m.StatusLine != model.StatusLineBoard || m.View != model.ViewFull ||
		keyOf(m, keys.Archived) != "A" {
		t.Errorf("after the refusals: %+v", m)
	}
	if _, err := k.Change(model.KeyChange{View: "minimal"}); err == nil || err.Error() != `refused: view: there is no "minimal"; it is zen or full (zen by default)` {
		t.Errorf("a view there isn't: %v", err)
	}
}

// A file's view is used, zen by default; a saved change applies without a
// restart, and a bad one keeps the last good view. Changing the view keeps
// the file's chief: setting.
func TestReloadTheView(t *testing.T) {
	k, path := load(t, "")
	if m := k.Map(); m.View != model.ViewZen {
		t.Fatalf("without a file: view %q", m.View)
	}
	write(t, path, "view: full\nchief: off\n")
	if !k.Reload() || k.Map().View != model.ViewFull {
		t.Errorf("a save of full: view %q", k.Map().View)
	}
	write(t, path, "view: none\nchief: off\n")
	if !k.Reload() {
		t.Fatal("a bad save changed nothing")
	}
	if m := k.Map(); m.View != model.ViewFull || len(m.Config.Problems) != 1 {
		t.Errorf("after a bad save: view %q, problems %+v", m.View, m.Config.Problems)
	}
	write(t, path, "view: full\nchief: off\n")
	k.Reload()
	if m, err := k.Change(model.KeyChange{View: model.ViewZen}); err != nil || m.View != model.ViewZen || !k.Chief().Off {
		t.Errorf("a change of the view: %v, view %q, chief %+v", err, m.View, k.Chief())
	}
}

// A file's status line is used, as Map and StatusLine report, on by
// default; a saved change applies without a restart; a bad one keeps the
// last good value, reporting the problem with its line.
func TestReloadTheStatusLine(t *testing.T) {
	k, path := load(t, "")
	if m := k.Map(); m.StatusLine != model.StatusLineOn || k.StatusLine() != model.StatusLineOn {
		t.Fatalf("without a file: status line %q, %q", m.StatusLine, k.StatusLine())
	}
	write(t, path, "status_line: off\n")
	if !k.Reload() || k.Map().StatusLine != model.StatusLineOff || k.StatusLine() != model.StatusLineOff {
		t.Errorf("a save of off: status line %q, %q", k.Map().StatusLine, k.StatusLine())
	}
	write(t, path, "status_line: none\n")
	if !k.Reload() {
		t.Fatal("a bad save changed nothing")
	}
	if m := k.Map(); m.StatusLine != model.StatusLineOff || k.StatusLine() != model.StatusLineOff || len(m.Config.Problems) != 1 ||
		m.Config.Problems[0].String() != `line 1, column 14: status_line: there is no "none"; it is on, board or off (on by default)` {
		t.Errorf("after a bad save: status line %q, problems %+v", m.StatusLine, m.Config.Problems)
	}
	write(t, path, "status_line: board\n")
	if !k.Reload() || k.Map().StatusLine != model.StatusLineBoard || k.StatusLine() != model.StatusLineBoard {
		t.Errorf("a save of board: status line %q, %q", k.Map().StatusLine, k.StatusLine())
	}
}

// Without a file, setting a default writes nothing, and anything else
// creates one.
func TestChangeSettingsWithoutAFile(t *testing.T) {
	k, path := load(t, "")
	if _, err := k.Change(model.KeyChange{Theme: model.ThemeAuto, Mouse: model.MouseWheel}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the defaults made a file: %v", err)
	}
	if m, err := k.Change(model.KeyChange{Theme: model.ThemeLight}); err != nil || m.Theme != model.ThemeLight || read(t, path) != "theme: light\n" {
		t.Errorf("%v, %q", err, read(t, path))
	}
}

// A change is written with the file's other lines intact and used at once;
// a binding set to its defaults leaves the file; a swap writes both
// bindings at once.
func TestChange(t *testing.T) {
	k, path := load(t, "# mine\nkeys:\n  done: ctrl+d   # quicker\n")
	m, err := k.Change(model.KeyChange{Set: map[string][]string{keys.Archived: {"A"}}})
	if err != nil {
		t.Fatal(err)
	}
	if keyOf(m, keys.Archived) != "A" || m.Config.Yours != 2 || read(t, path) != "# mine\nkeys:\n  done: ctrl+d   # quicker\n  archived: A\n" {
		t.Errorf("free: %q, file\n%s", keyOf(m, keys.Archived), read(t, path))
	}
	if k.Reload() {
		t.Error("the change was read again as news")
	}
	m, err = k.Change(model.KeyChange{Set: map[string][]string{model.ActionPark: {"d"}, keys.Details: {"p"}}})
	if err != nil || keyOf(m, model.ActionPark) != "d" || keyOf(m, keys.Details) != "p" {
		t.Errorf("swap: %v, %+v", err, m)
	}
	m, err = k.Change(model.KeyChange{Set: map[string][]string{model.ActionPark: {"p"}, keys.Details: {"d"}}, Reset: []string{model.ActionDone}})
	if err != nil || read(t, path) != "# mine\nkeys:\n  archived: A\n" || m.Config.Yours != 1 {
		t.Errorf("back to the defaults: %v, file\n%s", err, read(t, path))
	}
	if m, err = k.Change(model.KeyChange{Set: map[string][]string{keys.MoveDown: {"ctrl+J", "down"}}}); err != nil || keyOf(m, keys.MoveDown) != "ctrl+j down" ||
		!strings.Contains(read(t, path), "move_down: [ctrl+j, down]") {
		t.Errorf("as attn names it: %v, %q", err, read(t, path))
	}
}

// A change keeps the file's mouse line and setting, even one saved since
// the last read.
func TestChangeKeepsTheMouse(t *testing.T) {
	k, path := load(t, "keys:\n  done: ctrl+d\n\nmouse: on   # clicks too\n")
	write(t, path, "keys:\n  done: ctrl+d\n\nmouse: off   # nothing\n")
	m, err := k.Change(model.KeyChange{Set: map[string][]string{keys.Archived: {"A"}}})
	if err != nil || m.Mouse != model.MouseOff || read(t, path) != "keys:\n  done: ctrl+d\n  archived: A\n\nmouse: off   # nothing\n" {
		t.Errorf("%v, mouse %q, file\n%s", err, m.Mouse, read(t, path))
	}
}

// A change that would leave the keys with a problem is refused with a
// reason and writes nothing.
func TestChangeRefused(t *testing.T) {
	const file = "keys:\n  archived: A\n"
	tests := map[string]model.KeyChange{
		"an unknown name":     {Set: map[string][]string{"archive": {"x"}}},
		"a key it can't take": {Set: map[string][]string{keys.Archived: {"alt+a"}}},
		"a reserved key":      {Set: map[string][]string{keys.Archived: {"esc"}}},
		"a conflict":          {Set: map[string][]string{keys.Archived: {"d"}}},
		"a conflict with one": {Set: map[string][]string{model.ActionPark: {"A"}}},
		"reset unknown":       {Reset: []string{"nope"}},
		"set and reset":       {Set: map[string][]string{keys.Archived: {"b"}}, Reset: []string{keys.Archived}},
	}
	for name, c := range tests {
		k, path := load(t, file)
		if _, err := k.Change(c); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
		if read(t, path) != file || keyOf(k.Map(), keys.Archived) != "A" {
			t.Errorf("%s: the file or the keys changed", name)
		}
	}
}

// A change to a removed binding is refused as config.yaml's line for it
// would be, saying what replaces it, and writes nothing.
func TestChangeAGoneBinding(t *testing.T) {
	const file = "keys:\n  archived: A\n"
	for _, tt := range []struct {
		change model.KeyChange
		want   string
	}{
		{model.KeyChange{Set: map[string][]string{"reply": {"c"}}}, "refused: reply is gone: go_to_tab (Enter) goes to the agent, to answer it there"},
		{model.KeyChange{Reset: []string{"park_until"}}, "refused: park_until is gone: wait (Waiting on…), on a time, brings an agent back at it"},
	} {
		k, path := load(t, file)
		if _, err := k.Change(tt.change); !errors.Is(err, ErrRefused) || err.Error() != tt.want {
			t.Errorf("%+v: %v, want %q", tt.change, err, tt.want)
		}
		if read(t, path) != file {
			t.Errorf("%+v: the file changed", tt.change)
		}
	}
}

// A swap resets in one change, both bindings leaving the file; resetting
// either alone is refused, since it binds its default twice, and writes
// nothing.
func TestResetASwap(t *testing.T) {
	const file = "# mine\nkeys:\n  park: d\n  details: p   # swapped\n  archived: A\n"
	k, path := load(t, file)
	for _, name := range []string{model.ActionPark, keys.Details} {
		if _, err := k.Change(model.KeyChange{Reset: []string{name}}); !errors.Is(err, ErrRefused) || read(t, path) != file {
			t.Errorf("%s alone: %v, file\n%s", name, err, read(t, path))
		}
	}
	m, err := k.Change(model.KeyChange{Reset: []string{model.ActionPark, keys.Details}})
	if err != nil || keyOf(m, model.ActionPark) != "p" || keyOf(m, keys.Details) != "d" || m.Config.Yours != 1 {
		t.Fatalf("both: %v, %+v", err, m)
	}
	if got := read(t, path); got != "# mine\nkeys:\n  archived: A\n" {
		t.Errorf("the file after:\n%s", got)
	}
}

// A file attn can't read or replace must be fixed first, like one with
// problems: no permission, a directory in its place, or a missing parent
// directory.
func TestChangeBlockedByTheFilesState(t *testing.T) {
	unreadable := func(t *testing.T, path string) {
		write(t, path, "keys:\n  archived: A\n")
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) }) // so the test directory can be removed
	}
	tests := map[string]struct {
		make func(t *testing.T, path string)
		want string
	}{
		"no permission": {unreadable, "permission denied"},
		"a directory": {func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
		"a directory missing": {func(t *testing.T, path string) {
			if err := os.Symlink(filepath.Join(filepath.Dir(path), "nowhere", "attn.yaml"), path); err != nil {
				t.Fatal(err)
			}
		}, "no such file or directory"},
	}
	if os.Geteuid() == 0 {
		delete(tests, "no permission") // root reads anything
	}
	for name, tt := range tests {
		k, path := load(t, "")
		tt.make(t, path)
		_, err := k.Change(model.KeyChange{Set: map[string][]string{keys.Archived: {"A"}}})
		pe, ok := errors.AsType[*ProblemsError](err)
		if !ok || !strings.HasPrefix(err.Error(), "config.yaml has a problem to fix first: attn can't change it as it is: ") || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(pe.Problems) != 1 || keyOf(k.Map(), keys.Archived) != "a" {
			t.Errorf("%s: problems %+v, archived %q", name, pe.Problems, keyOf(k.Map(), keys.Archived))
		}
	}
}

// A saved file with problems isn't changed until they're fixed; nor are
// keys written in a way attn can't edit line by line, though settings, on
// lines of their own, still are.
func TestChangeBlocked(t *testing.T) {
	k, path := load(t, "keys:\n  archive: A\n")
	_, err := k.Change(model.KeyChange{Set: map[string][]string{keys.Archived: {"A"}}})
	if pe, ok := errors.AsType[*ProblemsError](err); !ok || len(pe.Problems) != 1 ||
		err.Error() != `config.yaml has a problem to fix first: line 2, column 3: there is no "archive" to give keys to; did you mean archived? (attn keys lists them all)` {
		t.Errorf("a file with a problem: %v", err)
	}
	if read(t, path) != "keys:\n  archive: A\n" {
		t.Error("it changed")
	}
	k, path = load(t, "keys: {archived: A}\n")
	if _, err := k.Change(model.KeyChange{Set: map[string][]string{model.ActionDone: {"Z"}}}); !errors.Is(err, ErrCantEdit) {
		t.Errorf("keys in braces: %v", err)
	}
	m, err := k.Change(model.KeyChange{Theme: model.ThemeDark, Mouse: model.MouseOn})
	if err != nil || m.Theme != model.ThemeDark || m.Mouse != model.MouseOn || keyOf(m, keys.Archived) != "A" ||
		read(t, path) != "keys: {archived: A}\nmouse: on\ntheme: dark\n" {
		t.Errorf("settings beside keys in braces: %v, %+v, file\n%s", err, m, read(t, path))
	}
}

// The file is replaced whole, keeping its mode and any symlink; a new one
// is 0600; no temporary file is left.
func TestChangeWritesSafely(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "attn.yaml")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("keys:\n  done: D   # mine\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	k := Load(link, keys.Defaults(actions), slog.New(slog.DiscardHandler), time.Now)
	if _, err := k.Change(model.KeyChange{Set: map[string][]string{keys.Archived: {"A"}}}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the link: %v, %v", info, err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o640 || read(t, target) != "keys:\n  done: D   # mine\n  archived: A\n" {
		t.Errorf("the target: %v, %v\n%s", info, err, read(t, target))
	}
	for _, d := range []string{dir, filepath.Dir(target)} {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				t.Errorf("left %s in %s", e.Name(), d)
			}
		}
	}

	k, path := load(t, "")
	m, err := k.Change(model.KeyChange{Reset: []string{keys.Archived}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a change of nothing made a file: %v", err)
	}
	if m.Config.Exists || k.Map().Config.Exists {
		t.Error("a change of nothing says there is a file")
	}
	if _, err := k.Change(model.KeyChange{Set: map[string][]string{keys.Archived: {"A"}}}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("a new file: %v, %v", info, err)
	}
}

// watching runs Watch on k in a synctest bubble every 500 ms until the
// test ends, counting reloads that changed something.
func watching(t *testing.T, k *Keys) *atomic.Int32 {
	t.Helper()
	var changed atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.Watch(ctx, 500*time.Millisecond, func() { changed.Add(1) })
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return &changed
}

// tick lets the watcher look once more.
func tick() {
	time.Sleep(500 * time.Millisecond)
	synctest.Wait()
}

// A save is read only once it has held still for a look: never halfway
// through an editor's write, nor mid-replace.
func TestWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, path := load(t, "keys:\n  archived: A\n")
		changed := watching(t, k)
		tick()
		if changed.Load() != 0 {
			t.Fatal("an unchanged file changed something")
		}

		// Half a file, then the rest before the next look: never read half.
		write(t, path, "keys:\n  archived: [")
		tick()
		write(t, path, "keys:\n  archived: [O, Z]\n")
		tick()
		if changed.Load() != 0 || keyOf(k.Map(), keys.Archived) != "A" {
			t.Errorf("read before it held still: %d, %q", changed.Load(), keyOf(k.Map(), keys.Archived))
		}
		tick()
		if changed.Load() != 1 || keyOf(k.Map(), keys.Archived) != "O Z" || len(k.Map().Config.Problems) != 0 {
			t.Errorf("after it held still: %d, %+v", changed.Load(), k.Map())
		}

		// An editor that writes a new file and renames it over.
		tmp := path + ".swp"
		write(t, tmp, "keys:\n  archived: B\n")
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		tick()
		tick()
		if changed.Load() != 2 || keyOf(k.Map(), keys.Archived) != "B" {
			t.Errorf("after a rename: %d, %q", changed.Load(), keyOf(k.Map(), keys.Archived))
		}

		// A bad save keeps the keys, reporting its problems.
		write(t, path, "keys:\n  archived: alt+a\n")
		tick()
		tick()
		if changed.Load() != 3 || keyOf(k.Map(), keys.Archived) != "B" || len(k.Map().Config.Problems) != 1 {
			t.Errorf("after a bad save: %d, %+v", changed.Load(), k.Map())
		}

		// An editor that removes the file, then writes it anew.
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		tick()
		write(t, path, "keys:\n  archived: C\n")
		tick()
		tick()
		if changed.Load() != 4 || keyOf(k.Map(), keys.Archived) != "C" {
			t.Errorf("after a remove and a write: %d, %q", changed.Load(), keyOf(k.Map(), keys.Archived))
		}
	})
}

// Problems are the latest file's, not every one seen.
func TestProblemsAreTheLatestFiles(t *testing.T) {
	k, path := load(t, "keys:\n  archive: A\n  done: alt+d\n")
	if got := len(k.Map().Config.Problems); got != 2 {
		t.Fatalf("%d problems", got)
	}
	write(t, path, "keys:\n  archive: A\n")
	k.Reload()
	if got := k.Map().Config.Problems; len(got) != 1 || !slices.ContainsFunc(got, func(p model.ConfigProblem) bool { return p.Line == 2 }) {
		t.Errorf("problems %+v", got)
	}
}

// Only the first problems are kept, the rest counted (attn keys check
// lists them all): a file can hold tens of thousands, and keys are served
// with every status.
func TestProblemsAreBounded(t *testing.T) {
	var file strings.Builder
	file.WriteString("keys:\n")
	for i := range maxServedProblems + 7 {
		fmt.Fprintf(&file, "  nope%d: x\n", i)
	}
	k, path := load(t, file.String())
	c := k.Map().Config
	if len(c.Problems) != maxServedProblems || c.MoreProblems != 7 || c.ProblemCount() != maxServedProblems+7 || c.Problems[0].Line != 2 {
		t.Fatalf("%d problems served, %d more, the first on line %d", len(c.Problems), c.MoreProblems, c.Problems[0].Line)
	}
	if _, _, all := Check(path, keys.Defaults(actions)); len(all) != maxServedProblems+7 {
		t.Errorf("check found %d", len(all))
	}
	write(t, path, "keys:\n  nope: x\n")
	if !k.Reload() {
		t.Fatal("fewer problems changed nothing")
	}
	if c := k.Map().Config; len(c.Problems) != 1 || c.MoreProblems != 0 {
		t.Errorf("after: %d problems, %d more", len(c.Problems), c.MoreProblems)
	}
}

// A panic while reading the file is reported as the file's problem and
// logged with its stack, never crashing the daemon; keys and mouse stay as
// they were.
func TestAPanicReadingTheFileIsItsProblem(t *testing.T) {
	var logged strings.Builder
	log := slog.New(slog.NewTextHandler(&logged, nil))
	exists, s, problems := checkSafely(log, func() (bool, Settings, []model.ConfigProblem) { panic("index out of range") })
	if !exists || s.Bindings != nil || s.Mouse != "" || len(problems) != 1 ||
		problems[0].Message != "attn can't read it: reading it failed (index out of range), a bug of attn's" {
		t.Errorf("exists %v, settings %+v, problems %+v", exists, s, problems)
	}
	if got := logged.String(); !strings.Contains(got, "level=ERROR") || !strings.Contains(got, "reading config.yaml panicked") || !strings.Contains(got, "stack=") {
		t.Errorf("logged %q", got)
	}
}

// A file over the size limit is a problem and isn't read.
func TestLoadRefusesAHugeFile(t *testing.T) {
	k, path := load(t, "")
	write(t, path, "keys:\n  archived: A\n"+strings.Repeat("# padding\n", maxFileBytes/10+1))
	k.Reload()
	if m := k.Map(); keyOf(m, keys.Archived) != "a" || len(m.Config.Problems) != 1 || !strings.Contains(m.Config.Problems[0].Message, "past the 1048576 attn reads") {
		t.Errorf("map %+v", m.Config)
	}
}

// A read overtaken by a change is dropped rather than replacing the
// change; the file is read again at the next look.
func TestAReadOvertakenByAChangeIsDropped(t *testing.T) {
	k, path := load(t, "keys:\n  archived: A\n")
	write(t, path, "keys:\n  archived: B\n")
	r, ok := k.readFile()
	if !ok || keyOf(model.KeyMap{Bindings: r.settings.Bindings}, keys.Archived) != "B" {
		t.Fatalf("read %v, %+v", ok, r.settings)
	}
	if _, err := k.Change(model.KeyChange{Set: map[string][]string{model.ActionDone: {"Z"}}}); err != nil {
		t.Fatal(err)
	}
	if k.takeRead(r) {
		t.Error("the overtaken read was taken")
	}
	if m := k.Map(); keyOf(m, keys.Archived) != "B" || keyOf(m, model.ActionDone) != "Z" {
		t.Errorf("after: %+v", m)
	}
}

// A save landing while attn writes is read at the next look: the file is
// marked as read only while it holds what attn wrote.
func TestASaveAsAttnWroteIsRead(t *testing.T) {
	k, path := load(t, "keys:\n  archived: A\n")
	written := []byte("keys:\n  archived: B\n")
	write(t, path, "keys:\n  archived: C\n") // the user's, after attn's B
	k.wrote(written, Settings{Bindings: keys.With(keys.Defaults(actions), map[string][]string{keys.Archived: {"B"}}, nil), Mouse: model.MouseWheel})
	if keyOf(k.Map(), keys.Archived) != "B" {
		t.Fatalf("attn's change isn't in use")
	}
	if !k.Reload() || keyOf(k.Map(), keys.Archived) != "C" {
		t.Errorf("your save was passed over: %q", keyOf(k.Map(), keys.Archived))
	}
}
