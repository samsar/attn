package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// libraryHome serves a library of a rule, a workflow, a note and a rule attn
// doesn't read, and is its folder.
func libraryHome(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(startAPI(t, nil, healthy).Home, "library")
	for i, f := range []struct{ at, text string }{
		{"rules/scope.md", "# Scope\n\nDo what was asked, and stop there: what you notice besides\ngoes in the report.\n"},
		{"rules/everything.md", strings.Repeat("all of it\n", 7000)},
		{"workflows/large-feature.md", "# Large feature\n\nOne agent plans."},
		{"notes/bell.md", "A bell: \x1b]0;gotcha\x07 and on."},
	} {
		at := filepath.Join(dir, f.at)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(f.text), 0o600); err != nil {
			t.Fatal(err)
		}
		when := cliNow.Add(-time.Duration(i+1) * 5 * time.Hour)
		if err := os.Chtimes(at, when, when); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// ranLibrary runs attn library args, which must exit with code.
func ranLibrary(t *testing.T, c *testCLI, code int, args ...string) (stdout, stderr string) {
	t.Helper()
	c.t = t
	if got := c.run(append([]string{"library"}, args...)...); got != code {
		t.Fatalf("attn library %s: exit %d, want %d\n%s%s", strings.Join(args, " "), got, code, c.stdout.String(), c.stderr.String())
	}
	return c.stdout.String(), c.stderr.String()
}

func TestLibraryList(t *testing.T) {
	dir := libraryHome(t)
	out, _ := ranLibrary(t, &testCLI{}, 0, "list")
	golden(t, "library_list.golden", out)

	out, _ = ranLibrary(t, &testCLI{}, 0, "list", "--search", "ASKED report")
	if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 2 || !strings.HasPrefix(lines[1], "rule  scope  Scope  5h ") {
		t.Errorf("--search:\n%s", out)
	}
	if out, _ = ranLibrary(t, &testCLI{}, 0, "list", "--search", "nonesuch"); out != "nothing in the library holds \"nonesuch\"\n" {
		t.Errorf("nothing found: %q", out)
	}
	out, _ = ranLibrary(t, &testCLI{}, 0, "list", "--json")
	var l model.Library
	if err := json.Unmarshal([]byte(out), &l); err != nil || len(l.Items) != 4 || l.Dir != dir {
		t.Errorf("--json: %v\n%s", err, out)
	}

	notes := filepath.Join(dir, "notes")
	if err := errors.Join(os.Rename(notes, notes+"-old"), os.Symlink(notes+"-old", notes)); err != nil {
		t.Fatal(err)
	}
	if out, _ = ranLibrary(t, &testCLI{}, 0, "list"); !strings.HasSuffix(out, "\n⚠ notes is a link, which attn doesn't follow\n") {
		t.Errorf("a linked folder:\n%s", out)
	}
}

func TestLibraryListEmpty(t *testing.T) {
	dir := filepath.Join(startAPI(t, nil, healthy).Home, "library")
	out, _ := ranLibrary(t, &testCLI{}, 0, "list")
	if want := "no rules, workflows or notes yet: attn library add adds one, and so does a markdown file in rules, workflows or notes in " + dir + "\n"; out != want {
		t.Errorf("%q, want %q", out, want)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("listing made the folder: %v", err)
	}
}

// show prints a file as it is, but to a terminal, where nothing in it acts.
func TestLibraryShow(t *testing.T) {
	libraryHome(t)
	if out, _ := ranLibrary(t, &testCLI{}, 0, "show", "note", "bell"); out != "A bell: \x1b]0;gotcha\x07 and on.\n" {
		t.Errorf("to a file: %q", out)
	}
	if out, _ := ranLibrary(t, &testCLI{term: true}, 0, "show", "note", "bell"); strings.ContainsAny(out, "\x1b\x07") || !strings.HasPrefix(out, "A bell: ") {
		t.Errorf("to a terminal: %q", out)
	}
	out, _ := ranLibrary(t, &testCLI{}, 0, "show", "--json", "workflow", "large-feature")
	var it model.LibraryText
	if err := json.Unmarshal([]byte(out), &it); err != nil || it.Title != "Large feature" || it.Version == "" || it.Text != "# Large feature\n\nOne agent plans." {
		t.Errorf("--json: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		kind, name string
		code       int
		want       string
	}{
		{"rule", "none", exitFailure, "your library has no rule none"},
		{"rule", "everything", exitFailure, "the rule everything is 69 KiB, and attn reads 64 at most"},
		{"rule", "../../config", exitFailure, "a name is letters, digits, - and _, 64 at most"},
		{"rules", "scope", exitUsage, "a kind is rule, workflow or note, not \"rules\""},
	} {
		if _, says := ranLibrary(t, &testCLI{}, tc.code, "show", tc.kind, tc.name); !strings.Contains(says, tc.want) {
			t.Errorf("show %s %s: %q, want %q", tc.kind, tc.name, says, tc.want)
		}
	}
}

func TestLibraryAdd(t *testing.T) {
	dir := libraryHome(t)
	at := filepath.Join(dir, "rules", "prs.md")
	if out, _ := ranLibrary(t, &testCLI{stdin: "# PRs\n\nSmall.\n"}, 0, "add", "rule", "prs"); out != "added the rule prs: "+at+"\n" {
		t.Errorf("stdin: %q", out)
	}
	if text, err := os.ReadFile(at); err != nil || string(text) != "# PRs\n\nSmall.\n" {
		t.Errorf("%q, %v", text, err)
	}
	from := filepath.Join(t.TempDir(), "mine.txt")
	if err := os.WriteFile(from, []byte("Mine."), 0o600); err != nil {
		t.Fatal(err)
	}
	ranLibrary(t, &testCLI{term: true}, 0, "add", "note", "mine", "--file", from)
	if text, err := os.ReadFile(filepath.Join(dir, "notes", "mine.md")); err != nil || string(text) != "Mine." {
		t.Errorf("--file: %q, %v", text, err)
	}

	for _, tc := range []struct {
		name string
		cli  testCLI
		args []string
		code int
		want string
	}{
		{"one there", testCLI{stdin: "over it"}, []string{"rule", "scope"}, exitFailure, "your library has a rule scope already: attn library edit rule scope changes it"},
		{"nothing to add", testCLI{stdin: " \n"}, []string{"rule", "empty"}, exitFailure, "stdin has no text to add"},
		{"a terminal", testCLI{term: true}, []string{"rule", "typed"}, exitUsage, "give the text on stdin, or name its file with --file"},
		{"no such file", testCLI{}, []string{"rule", "gone", "--file", filepath.Join(dir, "gone")}, exitFailure, "no such file"},
		{"a name that leaves", testCLI{stdin: "x"}, []string{"rule", "../x"}, exitFailure, "a name is letters"},
		{"too long", testCLI{stdin: strings.Repeat("x", 70<<10)}, []string{"rule", "long"}, exitFailure, "the text is 70 KiB, and attn reads 64 at most"},
	} {
		if _, says := ranLibrary(t, &tc.cli, tc.code, append([]string{"add"}, tc.args...)...); !strings.Contains(says, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, says, tc.want)
		}
	}
	if text, err := os.ReadFile(filepath.Join(dir, "rules", "scope.md")); err != nil || !strings.HasPrefix(string(text), "# Scope") {
		t.Errorf("add replaced an item: %q, %v", text, err)
	}
}

// edit opens the item's file, one attn doesn't read too, with the words of
// $VISUAL, and says how an editor failed.
func TestLibraryEdit(t *testing.T) {
	dir := libraryHome(t)
	t.Setenv("VISUAL", "code --wait")
	t.Setenv("EDITOR", "ed")
	for _, name := range []string{"scope", "everything"} {
		c := &testCLI{term: true}
		ranLibrary(t, c, 0, "edit", "rule", name)
		if want := []string{"code", "--wait", filepath.Join(dir, "rules", name+".md")}; len(c.edited) != 1 || !slices.Equal(c.edited[0], want) {
			t.Errorf("ran %q, want %q", c.edited, want)
		}
	}
	missing := func(string) error { return &exec.Error{Name: "code", Err: exec.ErrNotFound} }
	if _, says := ranLibrary(t, &testCLI{term: true, edits: missing}, exitFailure, "edit", "rule", "scope"); !strings.Contains(says, "there is no code, which $VISUAL or $EDITOR names") {
		t.Errorf("no such editor: %q", says)
	}
	for _, tc := range []struct {
		cli  testCLI
		name string
		want string
	}{
		{testCLI{}, "scope", "this isn't one"},
		{testCLI{term: true}, "none", "your library has no rule none: attn library list shows what it has, and attn library add adds one"},
	} {
		if _, says := ranLibrary(t, &tc.cli, exitFailure, "edit", "rule", tc.name); !strings.Contains(says, tc.want) || len(tc.cli.edited) != 0 {
			t.Errorf("edit rule %s: %q, ran %q", tc.name, says, tc.cli.edited)
		}
	}
}

// remove asks, then moves the file aside.
func TestLibraryRemove(t *testing.T) {
	dir := libraryHome(t)
	at := filepath.Join(dir, "rules", "scope.md")
	if _, says := ranLibrary(t, &testCLI{}, exitFailure, "remove", "rule", "scope"); !strings.Contains(says, "attn library remove asks first: run it in a terminal, or pass --yes") {
		t.Errorf("no terminal: %q", says)
	}
	c := &testCLI{t: t, term: true, stdin: "n\n"}
	c.run("library", "remove", "rule", "scope")
	if _, err := os.Stat(at); err != nil || !strings.Contains(c.stdout.String(), "The rule scope moves to the library's .removed folder. Remove it? [y/N]") {
		t.Fatalf("declined: %v, %q", err, c.stdout.String())
	}
	out, _ := ranLibrary(t, &testCLI{term: true, stdin: "y\n"}, 0, "remove", "rule", "scope")
	_, to, ok := strings.Cut(strings.TrimSpace(out), "its file is now ")
	if text, err := os.ReadFile(to); !ok || err != nil || !strings.HasPrefix(string(text), "# Scope") || filepath.Dir(to) != filepath.Join(dir, ".removed", "rules") {
		t.Errorf("%q: %q, %v", out, text, err)
	}
	if _, err := os.Stat(at); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("still there: %v", err)
	}
	ranLibrary(t, &testCLI{}, 0, "remove", "--yes", "rule", "everything")

	// A folder beside the item of its name isn't the one removed.
	beside := filepath.Join(dir, "workflows", "large-feature")
	if err := os.Mkdir(beside, 0o700); err != nil {
		t.Fatal(err)
	}
	ranLibrary(t, &testCLI{}, 0, "remove", "--yes", "workflow", "large-feature")
	if _, says := ranLibrary(t, &testCLI{}, exitFailure, "remove", "--yes", "workflow", "large-feature"); !strings.Contains(says, "the workflow large-feature is a folder: remove it by hand") {
		t.Errorf("a folder: %q", says)
	}
	if _, err := os.Stat(beside); err != nil {
		t.Error(err)
	}
	if _, says := ranLibrary(t, &testCLI{}, exitFailure, "remove", "--yes", "rule", "scope"); !strings.Contains(says, "your library has no rule scope") {
		t.Errorf("gone already: %q", says)
	}
}
