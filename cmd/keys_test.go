package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

const yoursFile = "# mine\nkeys:\n  archived: A\n  done: [D, ctrl+d]\n"

// startWithConfig serves the fixture board with file as the home's
// config.yaml, returning the server and the file's path.
func startWithConfig(t *testing.T, file string) (*apitest.Server, string) {
	t.Helper()
	s := startAPI(t, boardRuns(), healthy)
	path := filepath.Join(s.Home, "config.yaml")
	save(t, s, path, file)
	return s, path
}

// save writes file to path and has the daemon read it, as its watch would.
func save(t *testing.T, s *apitest.Server, path, file string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Keys.Reload()
}

// attn keys lists every key by view, yours marked with their defaults,
// then where they come from.
func TestKeysListing(t *testing.T) {
	_, path := startWithConfig(t, yoursFile)
	c := &testCLI{t: t}
	if code := c.run("keys"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	got := strings.ReplaceAll(c.stdout.String(), path, "<config>")
	golden(t, "keys_default.golden", got)
	for _, want := range []string{"ON THE BOARD\n", "IN ARCHIVED\n", "ON AN AGENT'S OVERVIEW\n", "ON A TRANSCRIPT\n", "ON AN AGENT'S CONVERSATIONS\n", "ON AN AGENT'S EVENTS\n", "IN THE KEYS\n",
		"<config>: 2 bindings of yours, read"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if !regexp.MustCompile(`\n  A +archived +Archived +yours; a by default\n`).MatchString(got) {
		t.Errorf("Archived isn't marked yours:\n%s", got)
	}
}

// A config.yaml saved with problems lists the keys the daemon last read
// well.
func TestKeysListingWithProblems(t *testing.T) {
	s, path := startWithConfig(t, yoursFile)
	save(t, s, path, "keys:\n  archived: A\n  park: X\n  nope: x\n")
	c := &testCLI{t: t}
	if code := c.run("keys"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	got := c.stdout.String()
	for _, want := range []string{
		"⚠ " + path + ", as saved, has 2 problems, so the keys and settings above are the ones attn last read well:\n",
		"  line 3, column 9: X is both Park and Drop on the board, in Agents, in Archived and in an agent's view\n",
		"  line 4, column 3: there is no \"nope\" to give keys to (attn keys lists them all)\n",
		"  A         archived",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}

// More problems than the daemon serves: it says how many more, which attn
// keys check lists.
func TestKeysListingWithManyProblems(t *testing.T) {
	var file strings.Builder
	file.WriteString("keys:\n")
	for i := range 25 {
		fmt.Fprintf(&file, "  nope%d: x\n", i)
	}
	startWithConfig(t, file.String())
	c := &testCLI{t: t}
	if code := c.run("keys"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	got := c.stdout.String()
	if !strings.Contains(got, ", as saved, has 25 problems, so") || !strings.HasSuffix(got, "\n  and 5 more: attn keys check lists every one\n") ||
		strings.Count(got, "to give keys to") != 20 {
		t.Errorf("listing:\n%s", got)
	}
}

// An older daemon serves no keys: attn keys says so and how to run this
// one.
func TestKeysFromAnOlderDaemon(t *testing.T) {
	startOldDaemon(t, boardRuns())
	c := &testCLI{t: t}
	if code := c.run("keys"); code != exitFailure ||
		c.stderr.String() != "attn: this daemon is an attn from before your keys, and serves none (attn daemon restart runs this one)\n" {
		t.Errorf("exit %d, stderr %q", code, c.stderr.String())
	}
}

// --plain is one line per key: view, key, name, and its source; --json is
// the keys as the API serves them.
func TestKeysPlainAndJSON(t *testing.T) {
	startWithConfig(t, yoursFile)
	c := &testCLI{t: t}
	if code := c.run("keys", "--plain"); code != 0 {
		t.Fatalf("--plain: exit %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(c.stdout.String(), "\n"), "\n")
	for _, want := range []string{"board\tA\tarchived\tyours", "board\tctrl+d\tdone\tyours", "agent\t[\tprevious_agent\tdefault",
		"keys\tr\trebind\tdefault", "archived\tesc\tback\talways", "board\tctrl+c\tquit\talways"} {
		if !strings.Contains(c.stdout.String(), want+"\n") {
			t.Errorf("no line %q", want)
		}
	}
	for _, l := range lines {
		if len(strings.Split(l, "\t")) != 4 {
			t.Errorf("line %q", l)
		}
	}
	if code := c.run("keys", "--json"); code != 0 {
		t.Fatalf("--json: exit %d", code)
	}
	var km model.KeyMap
	if err := json.Unmarshal(c.stdout.Bytes(), &km); err != nil || km.Config.Yours != 2 {
		t.Errorf("--json: %v, %+v", err, km.Config)
	}
	if code := c.run("keys", "--json", "--plain"); code != exitUsage {
		t.Errorf("--json --plain: exit %d", code)
	}
}

func TestKeysFree(t *testing.T) {
	startWithConfig(t, yoursFile)
	c := &testCLI{t: t}
	if code := c.run("keys", "--free"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	board, _, _ := strings.Cut(strings.TrimPrefix(c.stdout.String(), "ON THE BOARD\n"), "\n\n")
	// c and P are free.
	for _, want := range []string{"  letters   a c f i m n r v x y\n", "  capitals  B C E F H I J K L M O P Q R", "  ctrl      ctrl+a ctrl+b ctrl+e"} {
		if !strings.Contains(board+"\n", want) {
			t.Errorf("no %q in:\n%s", want, board)
		}
	}
	if strings.Contains(board, " A ") || strings.Contains(board, "ctrl+d") {
		t.Errorf("a key of yours is free:\n%s", board)
	}
	if code := c.run("keys", "--free", "--plain"); code != 0 || !strings.Contains(c.stdout.String(), "board\ta\n") || strings.Contains(c.stdout.String(), "board\tA\n") {
		t.Errorf("--free --plain: exit %d", code)
	}
	var free map[model.KeyView][]string
	if code := c.run("keys", "--free", "--json"); code != 0 || json.Unmarshal(c.stdout.Bytes(), &free) != nil || len(free[model.KeyViewAgent]) == 0 {
		t.Errorf("--free --json: exit %d, %v", code, free)
	}
}

// attn keys shows the mouse, theme, status line and view in use, which a
// bad save keeps, before the file.
func TestKeysListingSaysTheSettings(t *testing.T) {
	s, path := startWithConfig(t, yoursFile+"mouse: on\ntheme: dark\nstatus_line: off\nview: full\n")
	c := &testCLI{t: t}
	if code := c.run("keys"); code != 0 || !strings.Contains(c.stdout.String(), "\nmouse: on\ntheme: dark\nstatus_line: off\nview: full\n"+path+": 2 bindings of yours") {
		t.Errorf("exit %d:\n%s", code, c.stdout.String())
	}
	save(t, s, path, yoursFile+"mouse: of\ntheme: dark\nstatus_line: off\nview: full\n")
	if code := c.run("keys"); code != 0 || !strings.Contains(c.stdout.String(), "\nmouse: on\ntheme: dark\nstatus_line: off\nview: full\n⚠ "+path) ||
		!strings.Contains(c.stdout.String(), `  line 5, column 8: mouse: there is no "of"; it is wheel, on or off (wheel by default)`) {
		t.Errorf("after a bad save: exit %d:\n%s", code, c.stdout.String())
	}
}

// attn keys check reads a file (the home's by default) without loading it:
// each problem as file:line:column, and exit 1 on any.
func TestKeysCheck(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ATTN_HOME", filepath.Join(dir, "attn"))
	c := &testCLI{t: t}
	inHome := filepath.Join(dir, "attn", "config.yaml")
	if code := c.run("keys", "check"); code != 0 || c.stdout.String() != inHome+": none yet, so attn takes its defaults (its keys, mouse: wheel, theme: auto, status_line: on and view: zen)\n" {
		t.Errorf("no file: exit %d, %q", code, c.stdout.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "attn")); err == nil {
		t.Error("check made the home")
	}

	good := filepath.Join(dir, "good.yaml")
	if err := os.WriteFile(good, []byte(yoursFile), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", good); code != 0 || c.stdout.String() != good+": ok, 2 bindings with keys of yours, mouse: wheel, theme: auto, status_line: on and view: zen\n" {
		t.Errorf("a good file: exit %d, %q", code, c.stdout.String())
	}
	if err := os.WriteFile(good, []byte(yoursFile+"mouse: on\ntheme: light\nstatus_line: board\nview: full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", good); code != 0 ||
		c.stdout.String() != good+": ok, 2 bindings with keys of yours, mouse: on, theme: light, status_line: board and view: full\n" {
		t.Errorf("a good file with the mouse on, a light theme, the status line in the board's tab alone and the full view: exit %d, %q", code, c.stdout.String())
	}
	if err := os.WriteFile(good, []byte("keys:\n  palette: [\";\", ctrl+p]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", good); code != 0 || c.stdout.String() != good+": ok, 1 binding with keys of yours, mouse: wheel, theme: auto, status_line: on and view: zen\n" {
		t.Errorf("the palette rebound: exit %d, %q", code, c.stdout.String())
	}

	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("mouse: drag\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", bad); code != exitFailure || c.stdout.String() != bad+`:1:8: mouse: there is no "drag"; it is wheel, on or off (wheel by default)`+"\n" {
		t.Errorf("a bad mouse: exit %d, %q", code, c.stdout.String())
	}
	if err := os.WriteFile(bad, []byte("theme: black\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", bad); code != exitFailure || c.stdout.String() != bad+`:1:8: theme: there is no "black"; it is auto, dark or light (auto by default)`+"\n" {
		t.Errorf("a bad theme: exit %d, %q", code, c.stdout.String())
	}
	if err := os.WriteFile(bad, []byte("status_line: tabs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", bad); code != exitFailure ||
		c.stdout.String() != bad+`:1:14: status_line: there is no "tabs"; it is on, board or off (on by default)`+"\n" {
		t.Errorf("a bad status line: exit %d, %q", code, c.stdout.String())
	}
	if err := os.WriteFile(bad, []byte("view: minimal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", bad); code != exitFailure ||
		c.stdout.String() != bad+`:1:7: view: there is no "minimal"; it is zen or full (zen by default)`+"\n" {
		t.Errorf("a bad view: exit %d, %q", code, c.stdout.String())
	}
	// The palette's keys are checked like any binding's: ctrl+k given to
	// another binding where the palette acts, and : given twice.
	if err := os.WriteFile(bad, []byte("keys:\n  archived: ctrl+k\n  search: \":\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := bad + ":2:13: ctrl+k is both Archived and Command palette on the board\n" +
		bad + ":3:11: : is both Search and Command palette on the board, in Agents, in Archived, on a transcript, in the chief's memory, in Search and in the library\n"
	if code := c.run("keys", "check", bad); code != exitFailure || c.stdout.String() != want {
		t.Errorf("the palette's keys taken: exit %d:\n%s\nwant\n%s", code, c.stdout.String(), want)
	}
	if err := os.WriteFile(bad, []byte("keys:\n  archived: alt+a\n  park: X\n  seen: m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want = bad + `:2:13: archived: "alt+a" isn't a key attn takes: macOS terminals type a character for Option+x (≈) unless set to send Esc+, so attn takes no alt` + "\n" +
		bad + ":3:9: X is both Park and Drop on the board, in Agents, in Archived and in an agent's view\n" +
		bad + ":4:3: seen takes no key: going to an agent, or opening it, marks it read\n"
	if code := c.run("keys", "check", bad); code != exitFailure || c.stdout.String() != want {
		t.Errorf("a bad file: exit %d:\n%s\nwant\n%s", code, c.stdout.String(), want)
	}
	// Removed bindings are refused like unknown ones, saying what does their
	// job now, and the whole file with them.
	if err := os.WriteFile(bad, []byte("keys:\n  archived: A\n  park_until: P\n  reply: [c, ctrl+r]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want = bad + ":3:3: park_until is gone: wait (Waiting on…), on a time, brings an agent back at it; take this line out\n" +
		bad + ":4:3: reply is gone: go_to_tab (Enter) goes to the agent, to answer it there; take this line out\n"
	if code := c.run("keys", "check", bad); code != exitFailure || c.stdout.String() != want {
		t.Errorf("gone bindings: exit %d:\n%s\nwant\n%s", code, c.stdout.String(), want)
	}
	// With no key, or one attn can't read, they say the same, not what is
	// wrong with the key.
	if err := os.WriteFile(bad, []byte("keys:\n  archived: A\n  park_until:\n  reply: {key: c}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", bad); code != exitFailure || c.stdout.String() != want {
		t.Errorf("gone bindings given no key: exit %d:\n%s\nwant\n%s", code, c.stdout.String(), want)
	}
	if err := os.WriteFile(bad, []byte("keys:\n  park: X\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("keys", "check", bad); code != exitFailure || c.stdout.String() != bad+":2:9: X is both Park and Drop on the board, in Agents, in Archived and in an agent's view\n" {
		t.Errorf("a conflict: exit %d, %q", code, c.stdout.String())
	}
	if code := c.run("keys", "check", filepath.Join(dir, "nope.yaml")); code != exitFailure || !strings.Contains(c.stderr.String(), "there is no ") {
		t.Errorf("a missing file named: exit %d, %q", code, c.stderr.String())
	}
	if c.ensured != 0 {
		t.Error("check started the daemon")
	}
}

// attn status says where the keys come from, and the first problem that
// keeps config.yaml from being used.
func TestStatusKeysLine(t *testing.T) {
	s, path := startWithConfig(t, yoursFile)
	lock, err := daemon.AcquireLock(home.Home{Path: s.Home}.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	c := &testCLI{t: t}
	if code := c.run("status"); code != 0 || !strings.Contains(c.stdout.String(), "\nkeys    2 bindings of yours, from "+path+", read ") {
		t.Errorf("exit %d:\n%s", code, c.stdout.String())
	}
	save(t, s, path, "keys:\n  park: X\n")
	c.run("status")
	if want := "\nkeys    ⚠ " + path + " has problems, so attn keeps the keys and settings it last read well: line 2, column 9: X is both Park and Drop on the board, in Agents, in Archived and in an agent's view; attn keys check lists them\n"; !strings.Contains(c.stdout.String(), want) {
		t.Errorf("no %q in:\n%s", want, c.stdout.String())
	}
}

// attn doctor checks config.yaml as attn keys check does; problems are a
// warning, since attn keeps working keys.
func TestDoctorKeys(t *testing.T) {
	c, _ := hooksCLI(t, installed(t))
	h, err := home.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	c.run("doctor")
	if want := "✓ keys         attn's defaults; " + h.Config() + " changes them (attn keys lists them)"; !strings.Contains(c.stdout.String(), want) {
		t.Errorf("no %q in:\n%s", want, c.stdout.String())
	}
	if err := os.MkdirAll(h.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Config(), []byte(yoursFile), 0o600); err != nil {
		t.Fatal(err)
	}
	c.run("doctor")
	if want := "✓ keys         " + h.Config() + ": 2 bindings with keys of yours"; !strings.Contains(c.stdout.String(), want) {
		t.Errorf("no %q in:\n%s", want, c.stdout.String())
	}
	if err := os.WriteFile(h.Config(), []byte("keys:\n  nope: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code := c.run("doctor")
	if want := "! keys         " + h.Config() + `: line 2, column 3: there is no "nope" to give keys to (attn keys lists them all); until it's fixed, attn keeps the keys and settings it last read well (attn keys check lists every problem)`; !strings.Contains(c.stdout.String(), want) {
		t.Errorf("no %q in:\n%s", want, c.stdout.String())
	}
	if strings.Contains(c.stdout.String(), "✗") && code == 0 {
		t.Error("doctor passed a failure")
	}
}
