package library

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

var testNow = time.Date(2026, 12, 29, 9, 30, 0, 0, time.UTC)

// opened is a library in a home of its own, and the library's folder.
func opened(t *testing.T) (*Library, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "library")
	return Open(dir, func() time.Time { return testNow }), dir
}

// put writes a file of the library by hand.
func put(t *testing.T, dir, file, text string) string {
	t.Helper()
	at := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return at
}

func content(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// listed is what a list shows: each item's kind and name, with its problem.
func listed(t *testing.T, l *Library, search string) []string {
	t.Helper()
	out, err := l.List(search)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) == 0 {
		return nil
	}
	got := make([]string, 0, len(out.Items))
	for _, it := range out.Items {
		s := it.Kind + " " + it.Name
		if it.Problem != "" {
			s += ": " + it.Problem
		}
		got = append(got, s)
	}
	return got
}

func TestListByKindThenTitle(t *testing.T) {
	l, dir := opened(t)
	if got := listed(t, l, ""); got != nil {
		t.Fatalf("no folder yet: %q", got)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("listing made the folder: %v", err)
	}
	put(t, dir, "notes/criteria.md", "# Success criteria\n\nWhat can be measured\nconverges.\n\nMore.")
	put(t, dir, "rules/a.md", "# zebra\n")
	put(t, dir, "rules/z.md", "# Alpha\n")
	put(t, dir, "rules/m.md", "no heading here")
	put(t, dir, "workflows/large-feature.md", "")
	put(t, dir, "rules/.hidden.md", "x")
	put(t, dir, "rules/a.md~", "x")
	put(t, dir, "rules/#a.md#", "x")
	put(t, dir, ".removed/rules/old.md", "x")
	put(t, dir, "elsewhere/x.md", "x")
	if got, want := listed(t, l, ""), []string{"rule z", "rule m", "rule a", "workflow large-feature", "note criteria"}; !slices.Equal(got, want) {
		t.Errorf("listed %q, want %q", got, want)
	}

	out, err := l.List("")
	if err != nil {
		t.Fatal(err)
	}
	note := out.Items[4]
	if note.Title != "Success criteria" || note.About != "What can be measured converges." || note.Path != filepath.Join(dir, "notes/criteria.md") || note.Version == "" || note.ChangedAt.IsZero() {
		t.Errorf("the note: %+v", note)
	}
	if wf := out.Items[3]; wf.Title != "large-feature" || wf.About != "" || wf.Version == "" {
		t.Errorf("an empty file: %+v", wf)
	}
}

// A file added, changed and deleted by hand is read as it is.
func TestListReadsTheFilesAsTheyAre(t *testing.T) {
	l, dir := opened(t)
	at := put(t, dir, "rules/scope.md", "# Scope\n")
	before, err := l.Read(model.LibraryRule, "scope")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "rules/scope.md", "# Scopf\n")
	after, err := l.Read(model.LibraryRule, "scope")
	if err != nil || after.Title != "Scopf" || after.Version == before.Version {
		t.Errorf("changed by hand: %+v, %v", after, err)
	}
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	if got := listed(t, l, ""); got != nil {
		t.Errorf("deleted by hand, and listed: %q", got)
	}
}

func TestListSaysWhyItDoesNotReadAFile(t *testing.T) {
	l, dir := opened(t)
	outside := put(t, t.TempDir(), "secret.md", "# Secret\n")
	put(t, dir, "rules/fits.md", strings.Repeat("a", MaxBytes))
	put(t, dir, "rules/long.md", strings.Repeat("a", MaxBytes+1))
	put(t, dir, "rules/binary.md", "\xff\xfe")
	put(t, dir, "rules/plain.txt", "x")
	put(t, dir, "rules/two words.md", "x")
	put(t, dir, "rules/folder.md/in.md", "x")
	put(t, dir, "rules/"+strings.Repeat("n", 65)+".md", "x")
	if err := os.Symlink(outside, filepath.Join(dir, "rules/link.md")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "rules/pipe.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"rule binary: isn't text in UTF-8",
		"rule fits",
		"rule folder: is a folder",
		"rule link: is a link, which attn doesn't follow",
		"rule long: is 65 KiB, and attn reads 64 at most",
		"rule " + strings.Repeat("n", 65) + ": has a name attn doesn't take: letters, digits, - and _, 64 at most",
		"rule pipe: isn't a plain file",
		"rule plain.txt: isn't a .md file",
		"rule two words: has a name attn doesn't take: letters, digits, - and _, 64 at most",
	}
	if got := listed(t, l, ""); !slices.Equal(got, want) {
		t.Errorf("listed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	out, err := l.List("")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range out.Items {
		if it.Problem != "" && it.Version != "" {
			t.Errorf("%s isn't read, and has a version", it.Name)
		}
		if opens := it.Path != ""; opens != !slices.Contains([]string{"folder", "link", "pipe"}, it.Name) {
			t.Errorf("%s: path %q", it.Name, it.Path)
		}
	}
	for _, name := range []string{"link", "long", "binary", "folder", "pipe"} {
		if _, err := l.Read(model.LibraryRule, name); !errors.Is(err, ErrRefused) {
			t.Errorf("read %s: %v", name, err)
		}
	}
}

func TestListSaysHowManyItLeftOut(t *testing.T) {
	l, dir := opened(t)
	for i := range MaxFiles + 2 {
		put(t, dir, fmt.Sprintf("notes/n%04d.md", i), "x")
	}
	out, err := l.List("")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != MaxFiles || !slices.Equal(out.Problems, []string{"notes holds 502 files, and attn lists 500 of a kind: 2 aren't listed"}) {
		t.Errorf("%d items, problems %q", len(out.Items), out.Problems)
	}
	if _, err := l.Write(model.LibraryNote, "one-more", "x", ""); !errors.Is(err, ErrRefused) {
		t.Errorf("one more: %v", err)
	}
	if _, err := l.Write(model.LibraryRule, "one-more", "x", ""); err != nil {
		t.Errorf("another kind: %v", err)
	}
}

// A kind's folder, and the library's own, are never a way out of the home.
func TestLinkedFoldersAreNotFollowed(t *testing.T) {
	outside := t.TempDir()
	put(t, outside, "x.md", "# Outside\n")
	l, dir := opened(t)
	put(t, dir, "notes/mine.md", "x")
	if err := os.Symlink(outside, filepath.Join(dir, "rules")); err != nil {
		t.Fatal(err)
	}
	out, err := l.List("")
	if err != nil || len(out.Items) != 1 || !slices.Equal(out.Problems, []string{"rules is a link, which attn doesn't follow"}) {
		t.Errorf("a linked kind: %+v, %v", out, err)
	}
	if _, err := l.Read(model.LibraryRule, "x"); !errors.Is(err, ErrRefused) {
		t.Errorf("read through it: %v", err)
	}
	if _, err := l.Write(model.LibraryRule, "y", "text", ""); !errors.Is(err, ErrRefused) {
		t.Errorf("write through it: %v", err)
	}
	if _, err := l.Remove(model.LibraryRule, "x", ""); !errors.Is(err, ErrRefused) {
		t.Errorf("remove through it: %v", err)
	}

	whole := filepath.Join(t.TempDir(), "library")
	if err := os.Symlink(outside, whole); err != nil {
		t.Fatal(err)
	}
	linked := Open(whole, time.Now)
	if _, err := linked.List(""); err == nil {
		t.Error("listed a library that leads out of the home")
	}
	if _, err := linked.Write(model.LibraryRule, "y", "text", ""); err == nil {
		t.Error("wrote to a library that leads out of the home")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 1 {
		t.Errorf("outside: %v, %v", files, err)
	}
}

func TestNamesThatNameNoItem(t *testing.T) {
	l, dir := opened(t)
	put(t, dir, "rules/scope.md", "x")
	put(t, filepath.Dir(dir), "config.md", "x")
	for _, c := range []struct{ kind, name string }{
		{"rule", ""}, {"rule", "."}, {"rule", ".."}, {"rule", "../config"}, {"rule", "../../config"}, {"rule", "a/b"}, {"rule", `a\b`}, {"rule", "/etc/passwd"},
		{"rule", "scope.md"}, {"rule", "sc ope"}, {"rule", "scope\n"}, {"rule", "scope\x00"}, {"rule", "é"}, {"rule", strings.Repeat("a", 65)},
		{"rules", "scope"}, {"", "scope"}, {"..", "config"}, {"Rule", "scope"}, {".removed", "scope"},
	} {
		if _, err := l.Read(c.kind, c.name); !errors.Is(err, ErrInvalid) {
			t.Errorf("read %q %q: %v", c.kind, c.name, err)
		}
		if _, err := l.Write(c.kind, c.name, "x", ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("write %q %q: %v", c.kind, c.name, err)
		}
		if _, err := l.Remove(c.kind, c.name, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("remove %q %q: %v", c.kind, c.name, err)
		}
	}
	for _, name := range []string{"a", "A-1_b", strings.Repeat("a", 64)} {
		if _, err := l.Write("rule", name, "x", ""); err != nil {
			t.Errorf("write %q: %v", name, err)
		}
	}
}

func TestWrite(t *testing.T) {
	l, dir := opened(t)
	first, err := l.Write("rule", "scope", "# Scope\n\nOne thing.\n", "")
	if err != nil || first.Title != "Scope" || first.About != "One thing." || first.Version == "" {
		t.Fatalf("a new one: %+v, %v", first, err)
	}
	at := filepath.Join(dir, "rules/scope.md")
	for path, mode := range map[string]os.FileMode{dir: 0o700, filepath.Dir(at): 0o700, at: 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v", path, info.Mode(), err)
		}
	}
	if _, err := l.Write("rule", "scope", "other", ""); !errors.Is(err, ErrExists) {
		t.Errorf("a new one over another: %v", err)
	}
	second, err := l.Write("rule", "scope", "second", first.Version)
	if err != nil || second.Version == first.Version || content(t, at) != "second" {
		t.Errorf("over the version read: %+v, %v", second, err)
	}
	if _, err := l.Write("rule", "scope", "third", first.Version); !errors.Is(err, ErrChanged) || content(t, at) != "second" {
		t.Errorf("over an older version: %v, and %q", err, content(t, at))
	}
	put(t, dir, "rules/scope.md", "by hand")
	if _, err := l.Write("rule", "scope", "third", second.Version); !errors.Is(err, ErrChanged) || content(t, at) != "by hand" {
		t.Errorf("over a change by hand: %v, and %q", err, content(t, at))
	}
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write("rule", "scope", "third", second.Version); !errors.Is(err, ErrChanged) {
		t.Errorf("over one removed by hand: %v", err)
	}
	for _, text := range []string{strings.Repeat("a", MaxBytes+1), "\xff"} {
		if _, err := l.Write("rule", "bad", text, ""); !errors.Is(err, ErrRefused) {
			t.Errorf("a text of %d bytes: %v", len(text), err)
		}
	}
	if files, err := os.ReadDir(filepath.Dir(at)); err != nil || len(files) != 0 {
		t.Errorf("left behind: %v, %v", files, err)
	}
}

// A link in an item's place is neither written through nor replaced.
func TestWriteNeverFollowsALink(t *testing.T) {
	l, dir := opened(t)
	target := put(t, filepath.Dir(dir), "config.yaml", "mine")
	put(t, dir, "rules/x.md", "x")
	link := filepath.Join(dir, "rules/link.md")
	if err := os.Symlink("../../config.yaml", link); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write("rule", "link", "text", ""); !errors.Is(err, ErrExists) {
		t.Errorf("a new one: %v", err)
	}
	if _, err := l.Write("rule", "link", "text", version("mine")); !errors.Is(err, ErrChanged) {
		t.Errorf("over its target's version: %v", err)
	}
	if _, err := l.Remove("rule", "link", ""); err != nil {
		t.Errorf("remove the link: %v", err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) || content(t, target) != "mine" {
		t.Errorf("the link %v, its target %q", err, content(t, target))
	}
}

func TestRemoveKeepsEveryFile(t *testing.T) {
	l, dir := opened(t)
	to := make([]string, 0, 3)
	for i := range 3 {
		it, err := l.Write("workflow", "ship", fmt.Sprintf("text %d", i), "")
		if err != nil {
			t.Fatal(err)
		}
		at, err := l.Remove("workflow", "ship", it.Version)
		if err != nil {
			t.Fatal(err)
		}
		to = append(to, at)
	}
	folder := filepath.Join(dir, ".removed/workflows")
	want := []string{filepath.Join(folder, "ship-20261229T093000Z.md"), filepath.Join(folder, "ship-20261229T093000Z-2.md"), filepath.Join(folder, "ship-20261229T093000Z-3.md")}
	if !slices.Equal(to, want) {
		t.Errorf("removed to %q", to)
	}
	for i, at := range to {
		if got := content(t, at); got != fmt.Sprintf("text %d", i) {
			t.Errorf("%s holds %q", at, got)
		}
	}
	if got := listed(t, l, ""); got != nil {
		t.Errorf("listed after: %q", got)
	}
}

func TestRemoveRefused(t *testing.T) {
	l, dir := opened(t)
	if _, err := l.Remove("rule", "scope", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("no library: %v", err)
	}
	put(t, dir, "rules/scope.md", "x")
	put(t, dir, "rules/folder.md/in.md", "x")
	put(t, dir, "rules/long.md", strings.Repeat("a", MaxBytes+1))
	if _, err := l.Remove("rule", "none", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("none: %v", err)
	}
	if _, err := l.Remove("rule", "scope", version("other")); !errors.Is(err, ErrChanged) {
		t.Errorf("a version it isn't: %v", err)
	}
	if _, err := l.Remove("rule", "folder", ""); !errors.Is(err, ErrRefused) {
		t.Errorf("a folder: %v", err)
	}
	if _, err := l.Remove("rule", "long", ""); err != nil {
		t.Errorf("one attn doesn't read: %v", err)
	}
	if got, want := listed(t, l, ""), []string{"rule folder: is a folder", "rule scope"}; !slices.Equal(got, want) {
		t.Errorf("left %q", got)
	}
}

func TestSearchFindsAnyWord(t *testing.T) {
	l, dir := opened(t)
	put(t, dir, "rules/scope.md", "# Scope\n\nOne thing.\n\nDeep in it, a Zebra.")
	put(t, dir, "rules/checks.md", "# Checks\n\nRun the tests.")
	put(t, dir, "notes/proof.md", "# Proof\n\nA test is one.")
	put(t, dir, "rules/long.md", strings.Repeat("zebra ", MaxBytes))
	for search, want := range map[string][]string{
		"zebra":     {"rule scope"},
		"ZEBRA one": {"rule scope"},
		"test":      {"rule checks", "note proof"},
		"note":      {"note proof"},
		"long":      {"rule long: is 384 KiB, and attn reads 64 at most"},
		"nonesuch":  nil,
	} {
		if got := listed(t, l, search); !slices.Equal(got, want) {
			t.Errorf("%q finds %q, want %q", search, got, want)
		}
	}
}
