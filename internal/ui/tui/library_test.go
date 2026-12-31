package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// libraryProblem is err as the daemon answers it.
func libraryProblem(err error) error {
	for _, p := range []struct {
		is     error
		status int
	}{
		{library.ErrInvalid, http.StatusBadRequest}, {library.ErrNotFound, http.StatusNotFound}, {library.ErrChanged, http.StatusPreconditionFailed},
		{library.ErrExists, http.StatusConflict}, {library.ErrRefused, http.StatusConflict},
	} {
		if errors.Is(err, p.is) {
			return &client.APIError{Status: p.status, Problem: model.Problem{Status: p.status, Detail: err.Error()}}
		}
	}
	return err
}

func (f *fakeAPI) Library(_ context.Context, search string) (model.Library, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.librarySearches = append(f.librarySearches, search)
	switch {
	case f.libraryErr != nil:
		return model.Library{}, f.libraryErr
	case f.files == nil:
		return model.Library{}, &client.APIError{Status: http.StatusNotFound}
	}
	l, err := f.files.List(search)
	return l, libraryProblem(err)
}

func (f *fakeAPI) LibraryItem(_ context.Context, kind, name string) (model.LibraryText, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.libraryErr != nil {
		return model.LibraryText{}, f.libraryErr
	}
	it, err := f.files.Read(kind, name)
	return it, libraryProblem(err)
}

func (f *fakeAPI) WriteLibraryItem(_ context.Context, kind, name, text, version string) (model.LibraryItem, error) {
	it, err := f.files.Write(kind, name, text, version)
	return it, libraryProblem(err)
}

func (f *fakeAPI) RemoveLibraryItem(_ context.Context, kind, name, version string) (model.LibraryRemoved, error) {
	to, err := f.files.Remove(kind, name, version)
	return model.LibraryRemoved{Path: to}, libraryProblem(err)
}

const scopeRule = `# Scope

Do what was asked, and stop there:
what you notice besides goes in the report.

- **Ask first** before you widen a task, as
  the diff is what gets reviewed
- never change ` + "`main`" + ` by hand

## When it is not clear

1. Say what you took it to mean.
2. Go on.

` + "```\nattn library show rule scope   # as it is\n```\n"

// libraryFiles is a library as its files are put there by hand: three rules,
// two workflows and a note, then a rule past attn's bound and a link.
func libraryFiles(t *testing.T) (home string) {
	t.Helper()
	home = t.TempDir()
	dir := filepath.Join(home, ".attn", "library")
	for i, f := range []struct{ at, text string }{
		{"rules/scope.md", scopeRule},
		{"rules/comments.md", "# Comments\n\nPrefer none. A comment says why, never what, and is as short as it can be."},
		{"rules/no-heading.md", "Tests come with the change they are for."},
		{"workflows/large-feature.md", "# Large feature\n\nOne agent plans and hands out the parts, another reviews each; a person looks before it goes out."},
		{"workflows/status-update.md", "# Status update\n"},
		{"notes/success.md", "# Success criteria\n\nWhat can be measured converges: give an agent a way to tell that it is done."},
		{"rules/everything.md", strings.Repeat("all of it\n", 7000)},
	} {
		putFile(t, filepath.Join(dir, f.at), f.text, testNow.Add(-time.Duration(i*i+1)*7*time.Hour))
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, "notes", "elsewhere.md")); err != nil {
		t.Fatal(err)
	}
	return home
}

func putFile(t *testing.T, path, text string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// libraryModel is the board at w×h with the library of home open.
func libraryModel(t *testing.T, home string, w, h int, pressed ...string) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, cardFixture(t), w, h)
	api.files = library.Open(filepath.Join(home, ".attn", "library"), func() time.Time { return testNow })
	m.homeDir = home
	m.environ = func() []string { return []string{"HOME=" + home, "EDITOR=ed"} }
	return switchBy(t, m, append([]string{"7"}, pressed...)...), api
}

// linkless is home's library without the link, whose time can't be set.
func linkless(t *testing.T, home string) string {
	t.Helper()
	if err := os.Remove(filepath.Join(home, ".attn", "library", "notes", "elsewhere.md")); err != nil {
		t.Fatal(err)
	}
	return home
}

func titlesShown(m Model) []string {
	rows := m.libraryTable().shownRows(m.library.list)
	out := make([]string, 0, len(rows))
	for _, it := range rows {
		out = append(out, it.Title)
	}
	return out
}

func itemTitle(t *testing.T, m Model) string {
	t.Helper()
	it, ok := m.itemSelected()
	if !ok {
		t.Fatalf("nothing is selected:\n%s", stripped(m))
	}
	return it.Title
}

// due is m once the library's next read is done.
func due(t *testing.T, m Model) Model {
	t.Helper()
	next, cmd := m.Update(libraryDueMsg{})
	return settle(t, next.(Model), cmd)
}

func TestLibraryGolden(t *testing.T) {
	for _, tc := range []struct {
		name    string
		w, h    int
		pressed []string
	}{
		{"library_120x32", 120, 32, nil},
		{"library_80x24", 80, 24, nil},
		{"library_60x20", 60, 20, []string{"j"}},
		{"library_200x50", 200, 50, []string{"G"}},
		{"library_zen_120x32", 120, 32, []string{"z"}},
		{"library_search_120x32", 120, 32, []string{"/", "a", "g", "e", "n", "t"}},
		{"library_kept_search_80x24", 80, 24, []string{"/", "a", "g", "e", "n", "t", "enter"}},
		{"library_no_match_120x32", 120, 32, []string{"/", "q", "q", "enter"}},
		{"library_item_120x32", 120, 32, []string{"G", "k", "k", "k", "k", "enter"}},
		{"library_item_80x20", 80, 20, []string{"j", "j", "j", "enter", "G"}},
		{"library_new_120x32", 120, 32, []string{"n"}},
		{"library_new_named_80x24", 80, 24, []string{"n", "tab", "r", "e", "v", "space", "2"}},
		{"library_new_wrong_80x24", 80, 24, []string{"n", "tab", "a", "/", "b"}},
		{"library_new_taken_80x24", 80, 24, []string{"n", "s", "c", "o", "p", "e", "enter"}},
		{"library_remove_120x32", 120, 32, []string{"X"}},
		{"library_problem_120x32", 120, 32, []string{"j", "enter"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := libraryModel(t, linkless(t, libraryFiles(t)), tc.w, tc.h, tc.pressed...)
			golden(t, tc.name, m)
			fitsTheWindow(t, m)
		})
	}
	for _, size := range [][2]int{{120, 32}, {60, 20}} {
		name := fmt.Sprintf("library_empty_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) {
			m, _ := libraryModel(t, t.TempDir(), size[0], size[1])
			golden(t, name, m)
			fitsTheWindow(t, m)
		})
	}
	t.Run("library_older_daemon_80x24", func(t *testing.T) {
		m, _ := apiModel(t, cardFixture(t), 80, 24)
		m = switchBy(t, m, "7")
		golden(t, "library_older_daemon_80x24", m)
	})
}

// The items are the rules, then the workflows, then the notes, each by title,
// with those attn doesn't read, which Enter opens nothing of.
func TestLibraryLists(t *testing.T) {
	m, _ := libraryModel(t, libraryFiles(t), 120, 32)
	want := []string{"Comments", "everything", "no-heading", "Scope", "Large feature", "Status update", "elsewhere", "Success criteria"}
	if got := titlesShown(m); !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
	m = press(t, m, "j", "enter")
	if m.library.reading() || !strings.Contains(stripped(m), "“everything” is 69 KiB, and attn reads 64 at most") {
		t.Errorf("a file past the bound: %q\n%s", toastTexts(m), stripped(m))
	}
	m = press(t, m, "j", "j", "j", "j", "j", "e")
	if m.opening != nil || !slices.Contains(toastTexts(m), "“elsewhere” is a link, which attn doesn't follow") {
		t.Errorf("a link: %q", toastTexts(m))
	}
}

// A file added, changed or deleted by hand shows at the next read, which comes
// every 2 s while the library is open, the selection on its item.
func TestLibraryFollowsItsFiles(t *testing.T) {
	home := libraryFiles(t)
	dir := filepath.Join(home, ".attn", "library")
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.files = library.Open(dir, time.Now)
	m, cmd := pressCmd(t, m, "7")
	m, timers := settleTimers(t, m, cmd)
	if timer, ok := timerOf[libraryDueMsg](timers); !ok || timer.d != 2*time.Second || len(timers) != 1 {
		t.Fatalf("timers %+v", timers)
	}
	m = press(t, m, "G", "k", "k") // Status update
	putFile(t, filepath.Join(dir, "rules", "a-new-one.md"), "# A new one\n", testNow)
	putFile(t, filepath.Join(dir, "rules", "comments.md"), "# Say why\n\nOr nothing.", testNow)
	if err := os.Remove(filepath.Join(dir, "rules", "everything.md")); err != nil {
		t.Fatal(err)
	}
	m = due(t, m)
	if got, want := titlesShown(m)[:4], []string{"A new one", "no-heading", "Say why", "Scope"}; !slices.Equal(got, want) || itemTitle(t, m) != "Status update" {
		t.Errorf("%q, want %q, selected %q", got, want, itemTitle(t, m))
	}

	// Off the screen nothing is read, and a switch back reads it anew.
	m = switchBy(t, m, "1")
	reads := len(api.librarySearches)
	next, cmd := m.Update(libraryDueMsg{})
	if m = next.(Model); cmd != nil || len(api.librarySearches) != reads {
		t.Error("the library is read under another view")
	}
	if m = switchBy(t, m, "7"); len(api.librarySearches) != reads+1 || itemTitle(t, m) != "Status update" {
		t.Errorf("%d reads, selected %q", len(api.librarySearches)-reads, itemTitle(t, m))
	}
}

// What is open follows its file too, and closes once that is gone.
func TestLibraryItemFollowsItsFile(t *testing.T) {
	home := libraryFiles(t)
	at := filepath.Join(home, ".attn", "library", "rules", "comments.md")
	m, api := libraryModel(t, home, 120, 32, "enter")
	if !m.library.reading() || !strings.Contains(stripped(m), "Prefer none. A comment says why") {
		t.Fatalf("Enter reads nothing:\n%s", stripped(m))
	}
	putFile(t, at, "# Comments\n\nOnly why.\x1b[31m", testNow)
	if m = due(t, m); !strings.Contains(stripped(m), "Only why.") || strings.Contains(m.View().Content, "\x1b[31m") {
		t.Errorf("a changed file:\n%s", stripped(m))
	}
	api.libraryErr = errors.New("no route")
	if m = due(t, m); !strings.Contains(stripped(m), "no route") || !strings.Contains(stripped(m), "Only why.") {
		t.Errorf("a failed read:\n%s", stripped(m))
	}
	api.libraryErr = nil
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	if m = due(t, m); m.library.reading() || !slices.Contains(toastTexts(m), "“Comments” is no longer in your library") {
		t.Errorf("a file gone: %q\n%s", toastTexts(m), stripped(m))
	}
}

// The search is the daemon's, by any word in an item, whatever the case; the
// first item found is selected, and Esc brings the rest back, then the board.
func TestLibrarySearch(t *testing.T) {
	m, api := libraryModel(t, libraryFiles(t), 120, 32, "G", "/")
	m = typeText(t, m, "TASK diff")
	if got := titlesShown(m); !slices.Equal(got, []string{"Scope"}) || !strings.Contains(stripped(m), "library (1 of 8)") {
		t.Fatalf("%q, asked %q\n%s", got, api.librarySearches, stripped(m))
	}
	m = switchBy(t, m, "enter", "enter")
	if !m.library.reading() {
		t.Fatalf("Enter on what was found:\n%s", stripped(m))
	}
	m = switchBy(t, m, "esc")
	if m.library.reading() || !m.library.search.on() {
		t.Fatal("Esc goes back to what was found")
	}
	if m = switchBy(t, m, "esc"); len(titlesShown(m)) != 8 || shownView(m) != viewLibrary {
		t.Errorf("Esc clears the search: %q", titlesShown(m))
	}
	if m = switchBy(t, m, "esc"); shownView(m) != viewBoard {
		t.Errorf("Esc shows %s", shownView(m))
	}
	m = switchBy(t, switchBy(t, m, "7"), "/")
	m = send(t, m, tea.PasteMsg{Content: "converges"})
	if m.library.wanted() != "converges" {
		t.Errorf("pasted: %q", m.library.wanted())
	}
}

// editing is m with its editor's handovers recorded, none of them run.
func editing(m Model) (Model, *[][]string) {
	var opened [][]string
	m.edits = func(ctx context.Context, argv []string) *terminal.Handover {
		opened = append(opened, argv)
		return terminal.NewEditor(ctx, argv)
	}
	return m, &opened
}

// e opens the item's file in your editor, with the arguments its variable
// has, one at a time, and once it ends the library is read again, a failure said.
func TestLibraryEdit(t *testing.T) {
	home := libraryFiles(t)
	at := filepath.Join(home, ".attn", "library", "rules", "comments.md")
	m, _ := libraryModel(t, home, 120, 32)
	m, opened := editing(m)
	m.environ = func() []string { return []string{"EDITOR=ed", "VISUAL=code --wait 'a b'"} }
	m = press(t, m, "e")
	if want := [][]string{{"code", "--wait", "a b", at}}; len(*opened) != 1 || !slices.Equal((*opened)[0], want[0]) || m.opening == nil {
		t.Fatalf("opened %q, want %q", *opened, want)
	}
	if m = press(t, m, "e"); len(*opened) != 1 || !slices.Contains(toastTexts(m), "Still editing “Comments”: one at a time, so that did nothing") {
		t.Errorf("a second editor: %q, %q", *opened, toastTexts(m))
	}
	putFile(t, at, "# Comments\n\nOnly why.", testNow)
	next, cmd := m.Update(editedMsg{item: m.library.lib.Items[0], editor: "code"})
	if m = settle(t, next.(Model), cmd); m.opening != nil || !strings.Contains(stripped(m), "Only why.") || len(m.toasts) != 0 {
		t.Errorf("the editor ended: %q\n%s", toastTexts(m), stripped(m))
	}

	for _, tc := range []struct {
		err  error
		want string
	}{
		{&exec.Error{Name: "code", Err: exec.ErrNotFound}, "Couldn't edit “Comments”: there is no code, which $VISUAL or $EDITOR names"},
		{exec.Command("/bin/sh", "-c", "exit 3").Run(), "Couldn't edit “Comments”: your editor, code, failed: exit status 3"},
		{errors.New("no terminal"), "Couldn't edit “Comments”: no terminal"},
	} {
		if m := send(t, m, editedMsg{item: m.library.lib.Items[0], editor: "/usr/bin/code", err: tc.err}); !slices.Contains(toastTexts(m), tc.want) {
			t.Errorf("%v: %q, want %q", tc.err, toastTexts(m), tc.want)
		}
	}
	m.environ = func() []string { return []string{"VISUAL='code"} }
	if m = press(t, m, "e"); len(*opened) != 1 || !slices.Contains(toastTexts(m), "Couldn't open your editor: $VISUAL has a quote that isn't closed") {
		t.Errorf("a variable that isn't words: %q", toastTexts(m))
	}
}

// n asks a kind and a name, writes the item with its title and opens it in your
// editor, selected; a name taken or that no file can have is said in the form.
func TestLibraryNew(t *testing.T) {
	home := libraryFiles(t)
	m, _ := libraryModel(t, home, 120, 32, "/", "s", "c", "o", "p", "e", "enter")
	m, opened := editing(m)
	m = switchBy(t, m, "n", "right", "right", "right", "right", "enter", "enter")
	if f := m.newItem; f == nil || !f.onName || model.LibraryKinds[f.kind] != model.LibraryWorkflow || len(*opened) != 0 {
		t.Fatalf("the form %+v, opened %q", m.newItem, *opened)
	}
	m = typeText(t, m, "ask a")
	m = send(t, m, tea.PasteMsg{Content: " second reader \n"})
	m = switchBy(t, m, "enter")
	at := filepath.Join(home, ".attn", "library", "workflows", "ask-asecond-reader.md")
	if m.newItem != nil || len(*opened) != 1 || !slices.Equal((*opened)[0], []string{"ed", at}) {
		t.Fatalf("the form %+v, opened %q, toasts %q", m.newItem, *opened, toastTexts(m))
	}
	if text, err := os.ReadFile(at); err != nil || string(text) != "# Ask asecond reader\n\n" {
		t.Errorf("%q, %v", text, err)
	}
	if m.library.search.on() || itemTitle(t, m) != "Ask asecond reader" {
		t.Errorf("searching %v, selected %q", m.library.search.on(), itemTitle(t, m))
	}

	m.opening = nil
	m = typeText(t, switchBy(t, m, "n"), "large-feature")
	m = switchBy(t, m, "enter")
	if m.newItem == nil || m.newItem.busy || !strings.Contains(stripped(m), "your library has a workflow large-feature already") || len(*opened) != 1 {
		t.Errorf("a name taken: %+v\n%s", m.newItem, stripped(m))
	}
	m = typeText(t, m, "/")
	if m = switchBy(t, m, "enter"); m.newItem == nil || m.newItem.busy || len(*opened) != 1 {
		t.Errorf("a name no file can have: %+v", m.newItem)
	}
	if m = press(t, m, "esc"); m.newItem != nil {
		t.Error("Esc leaves the form open")
	}
}

// X asks, then moves the file aside, unless it changed since the board read it.
func TestLibraryRemove(t *testing.T) {
	home := libraryFiles(t)
	dir := filepath.Join(home, ".attn", "library")
	m, _ := libraryModel(t, home, 120, 32, "X", "esc")
	if m.removing != nil || len(titlesShown(m)) != 8 {
		t.Fatal("Esc removes nothing")
	}
	at := filepath.Join(dir, "rules", "comments.md")
	m = press(t, m, "X")
	putFile(t, at, "# Comments\n\nMine.", testNow)
	m = switchBy(t, m, "enter")
	if _, err := os.Stat(at); err != nil || !slices.Contains(toastTexts(m), "Couldn't remove “Comments”: the rule comments changed since it was read") {
		t.Fatalf("a changed file: %v, %q", err, toastTexts(m))
	}
	m = switchBy(t, m, "enter", "X", "enter") // while it is read
	if _, err := os.Stat(at); !errors.Is(err, os.ErrNotExist) || m.library.reading() || titlesShown(m)[0] != "everything" {
		t.Errorf("%v, reading %v, %q", err, m.library.reading(), titlesShown(m))
	}
	if !slices.Contains(toastTexts(m), "“Comments” removed: its file is in ~/.attn/library/.removed/rules") {
		t.Errorf("toasts %q", toastTexts(m))
	}
	if kept, _ := filepath.Glob(filepath.Join(dir, ".removed", "rules", "comments-*.md")); len(kept) != 1 {
		t.Errorf("kept %q", kept)
	}

	// One whose name leads to no file, or to another's, is yours to remove.
	putFile(t, filepath.Join(dir, "rules", "a b.md"), "# Spaced", testNow)
	putFile(t, filepath.Join(dir, "rules", "a-scope"), "the scope as it was", testNow)
	putFile(t, filepath.Join(dir, "rules", "a-scope.md"), "# The scope", testNow)
	m = press(t, due(t, m), "g")
	for _, want := range []string{"“a b” has a name attn doesn't take: letters, digits, - and _, 64 at most", "“a-scope” isn't a .md file"} {
		if m = press(t, m, "X"); m.removing != nil || !slices.Contains(toastTexts(m), want+": remove it by hand, in ~/.attn/library/rules") {
			t.Errorf("want %q, toasts %q", want, toastTexts(m))
		}
		m = press(t, m, "j")
	}
}

// The palette goes to the library, and does there what its keys do.
func TestLibraryInThePalette(t *testing.T) {
	m, _ := libraryModel(t, libraryFiles(t), 120, 32, "1")
	if m = runPalette(t, m, "playbooks"); shownView(m) != viewLibrary {
		t.Fatalf("the palette shows %s", shownView(m))
	}
	if m = runPalette(t, m, "remove comments"); m.removing == nil || m.removing.Name != "comments" {
		t.Errorf("remove: %+v", m.removing)
	}
	m = press(t, m, "esc")
	if m = runPalette(t, m, "new in the library"); m.newItem == nil {
		t.Error("no form for a new item")
	}
}

// With the mouse, a click selects an item and another reads it, and the wheel
// moves through the items or the text.
func TestLibraryMouse(t *testing.T) {
	m, _ := libraryModel(t, libraryFiles(t), 80, 14)
	m.mouse = model.MouseOn
	click := func(m Model, y int) Model {
		next, cmd := m.Update(tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseLeft})
		return settle(t, next.(Model), cmd)
	}
	m = click(m, m.bodyTop()+5)
	if itemTitle(t, m) != "Scope" {
		t.Fatalf("a click selects %q", itemTitle(t, m))
	}
	if m = click(m, m.bodyTop()+5); !m.library.reading() {
		t.Fatal("a second click reads nothing")
	}
	wheel := tea.MouseWheelMsg{X: 10, Y: 8, Button: tea.MouseWheelDown}
	if m = send(t, m, wheel); m.library.read.scroll != wheelLines {
		t.Errorf("the wheel scrolls to %d", m.library.read.scroll)
	}
	if m = send(t, press(t, m, "esc", "g"), wheel); itemTitle(t, m) != "everything" {
		t.Errorf("the wheel selects %q", itemTitle(t, m))
	}
}

// Text wrapped by hand is a paragraph, and what begins something of its own,
// or is code, stays as it is.
func TestJoined(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"a paragraph", "one\ntwo\n  three\n\nfour", "one two three\n\nfour"},
		{"a list", "- one\n  more\n- two\n1. three\n* four", "- one more\n- two\n1. three\n* four"},
		{"after a heading", "# One\ntwo\nthree", "# One\ntwo three"},
		{"code", "one\n```\na\nb\n```\ntwo\nthree", "one\n```\na\nb\n```\ntwo three"},
		{"code in tildes", "~~~\na\nb\n~~~", "~~~\na\nb\n~~~"},
		{"code by its indent", "one\n\n    a\n    b\n\ntwo\n    three", "one\n\n    a\n    b\n\ntwo three"},
		{"a list in a list", "- one\n    - two\n      more", "- one\n    - two more"},
		{"a line broken on purpose", "one  \ntwo\nthree", "one  \ntwo three"},
		{"a table", "| a | b |\n| - | - |\n| c | d |", "| a | b |\n| - | - |\n| c | d |"},
	} {
		if got := joined(tc.text); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
