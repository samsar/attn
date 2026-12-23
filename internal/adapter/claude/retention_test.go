package claude

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
)

// The period is what your settings give, or Claude's 30 days, or a project's
// where that is shorter: a longer one there is no other Claude's. Managed
// settings win alone when they set it. A value Claude refuses counts for nothing; a file attn can't
// read is named, and the rest still count.
func TestReadRetention(t *testing.T) {
	const (
		user    = "claude/settings.json"
		remote  = "claude/remote-settings.json"
		managed = "managed/managed-settings.json"
		dropIn  = "managed/managed-settings.d/10-it.json"
		project = "app/.claude/settings.json"
		local   = "app/.claude/settings.local.json"
	)
	for _, tt := range []struct {
		name       string
		files      map[string]string
		want       int
		set        bool
		unreadable []string
	}{
		{name: "nothing sets it", files: map[string]string{user: `{"theme":"dark"}`}, want: 30},
		{name: "no files", want: 30},
		{name: "yours", files: map[string]string{user: `{"cleanupPeriodDays":365}`}, want: 365, set: true},
		{name: "the shortest of yours and a project's", files: map[string]string{user: `{"cleanupPeriodDays":60}`, project: `{"cleanupPeriodDays":20}`, local: `{"cleanupPeriodDays":45}`}, want: 20, set: true},
		{name: "a project's local one alone", files: map[string]string{local: `{"cleanupPeriodDays":7}`}, want: 7, set: true},
		{name: "a project's longer one, yours unset", files: map[string]string{user: `{}`, project: `{"cleanupPeriodDays":365}`}, want: 30},
		{name: "a project's longer one, yours refused", files: map[string]string{user: `{"cleanupPeriodDays":0}`, project: `{"cleanupPeriodDays":365}`}, want: 30},
		{name: "a project's longer one, yours unreadable", files: map[string]string{user: `{"cleanupPeriodDays":`, project: `{"cleanupPeriodDays":365}`}, want: 30, unreadable: []string{user}},
		{name: "a project's longer one than yours", files: map[string]string{user: `{"cleanupPeriodDays":60}`, project: `{"cleanupPeriodDays":365}`}, want: 60, set: true},
		{name: "managed wins, though longer", files: map[string]string{user: `{"cleanupPeriodDays":5}`, managed: `{"cleanupPeriodDays":90}`}, want: 90, set: true},
		{name: "a managed drop-in", files: map[string]string{user: `{"cleanupPeriodDays":5}`, dropIn: `{"cleanupPeriodDays":80}`}, want: 80, set: true},
		{name: "Claude's kept remote settings", files: map[string]string{user: `{"cleanupPeriodDays":5}`, remote: `{"cleanupPeriodDays":70}`}, want: 70, set: true},
		{name: "managed settings that don't set it", files: map[string]string{user: `{"cleanupPeriodDays":5}`, managed: `{}`}, want: 5, set: true},
		{name: "zero, refused by Claude", files: map[string]string{user: `{"cleanupPeriodDays":0}`}, want: 30},
		{name: "a part of a day", files: map[string]string{user: `{"cleanupPeriodDays":1.5}`}, want: 30},
		{name: "a word", files: map[string]string{user: `{"cleanupPeriodDays":"60"}`}, want: 30},
		{name: "longer than a duration holds", files: map[string]string{user: `{"cleanupPeriodDays":1e12}`}, want: maxRetention, set: true},
		{name: "one unreadable, the rest count", files: map[string]string{user: `{"cleanupPeriodDays":`, project: `{"cleanupPeriodDays":12}`}, want: 12, set: true, unreadable: []string{user}},
		{name: "too big", files: map[string]string{user: strings.Repeat(" ", maxSettingsBytes+1)}, want: 30, unreadable: []string{user}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range tt.files {
				writeFile(t, filepath.Join(dir, name), text)
			}
			got := ReadRetention(filepath.Join(dir, "claude"), filepath.Join(dir, "managed"), []string{filepath.Join(dir, "app"), filepath.Join(dir, "gone"), filepath.Join(dir, "app")})
			unreadable := make([]string, 0, len(got.Unreadable))
			for _, path := range got.Unreadable {
				unreadable = append(unreadable, strings.TrimPrefix(path, dir+"/"))
			}
			if got.Days != tt.want || got.Set != tt.set || !slices.Equal(unreadable, tt.unreadable) {
				t.Errorf("%d days, set %v, unreadable %q; want %d, %v, %q", got.Days, got.Set, unreadable, tt.want, tt.set, tt.unreadable)
			}
		})
	}
}

// putBackFixture is an adapter over a temporary config dir and a session's
// folder there.
func putBackFixture(t *testing.T) (a *Adapter, projects, dir string) {
	t.Helper()
	config := t.TempDir()
	a = New(Config{ConfigDir: config, ManagedDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	return a, filepath.Join(config, "projects"), encodeProjectDir(testCwd)
}

func writes(text string) func(io.Writer) error {
	return func(w io.Writer) error {
		_, err := io.WriteString(w, text)
		return err
	}
}

// A transcript is put back in the folder it was in, made again if Claude
// removed it, whole and private to you, its time the present; it is found
// there, and nothing else is left.
func TestPutBack(t *testing.T) {
	a, projects, dir := putBackFixture(t)
	before := time.Now().Add(-time.Second)
	if put, err := a.PutBack(dir, testSession, writes("one\ntwo\n")); err != nil || !put {
		t.Fatalf("put %v, %v", put, err)
	}
	file, err := a.TranscriptFile(testCwd, testSession)
	if err != nil || file.Path != filepath.Join(projects, dir, testSession+".jsonl") || file.Dir != dir || file.Size != 8 {
		t.Fatalf("found %+v, %v", file, err)
	}
	if file.ModTime.Before(before) {
		t.Errorf("its time is %s, before it was put back", file.ModTime)
	}
	for path, want := range map[string]fs.FileMode{file.Path: 0o600, filepath.Dir(file.Path): 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: mode %v, %v; want %v", filepath.Base(path), info.Mode(), err, want)
		}
	}
	if got := namesIn(t, filepath.Dir(file.Path)); !slices.Equal(got, []string{testSession + ".jsonl"}) {
		t.Errorf("the folder holds %q", got)
	}
}

// A transcript Claude has is never replaced, a copy that can't be written
// whole leaves nothing, and a folder that isn't one name under projects/, or
// is a link, gets nothing.
func TestPutBackRefuses(t *testing.T) {
	a, projects, dir := putBackFixture(t)
	path := filepath.Join(projects, dir, testSession+".jsonl")

	broken := errors.New("damaged")
	if put, err := a.PutBack(dir, testSession, func(w io.Writer) error {
		_, err := io.WriteString(w, "half")
		return errors.Join(err, broken)
	}); put || !errors.Is(err, broken) {
		t.Errorf("a damaged copy: put %v, %v", put, err)
	}
	if got := namesIn(t, filepath.Join(projects, dir)); len(got) > 0 {
		t.Errorf("a damaged copy left %q", got)
	}

	// Claude writes it while attn's is still being written.
	put, err := a.PutBack(dir, testSession, func(w io.Writer) error {
		writeFile(t, path, "Claude's\n")
		_, err := io.WriteString(w, "attn's\n")
		return err
	})
	if put || err != nil {
		t.Errorf("with Claude's there: put %v, %v", put, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "Claude's\n" {
		t.Errorf("Claude's transcript is now %q, %v", b, err)
	}

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(projects, "linked")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"linked", "../elsewhere", "..", ".", "", "a/b", "/tmp"} {
		if put, err := a.PutBack(bad, testSession, writes("x")); put || err == nil {
			t.Errorf("in %q: put %v, %v", bad, put, err)
		}
	}
	if got := namesIn(t, outside); len(got) > 0 {
		t.Errorf("a linked folder got %q", got)
	}
	if put, err := a.PutBack(dir, "../../etc/passwd", writes("x")); put || err == nil {
		t.Errorf("for a session that isn't an id: put %v, %v", put, err)
	}
}

// What a restore cut short left is removed, and replaced by the next one; a
// folder that is gone holds none.
func TestDropLeftover(t *testing.T) {
	a, projects, dir := putBackFixture(t)
	left := filepath.Join(projects, dir, testSession+".jsonl"+restoring)
	writeFile(t, left, "half")
	if err := a.DropLeftover(dir, testSession); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the leftover: %v", err)
	}
	if err := a.DropLeftover("-gone", testSession); err != nil {
		t.Errorf("in a folder that is gone: %v", err)
	}
	writeFile(t, left, "half")
	if put, err := a.PutBack(dir, testSession, writes("whole\n")); err != nil || !put {
		t.Errorf("over a leftover: put %v, %v", put, err)
	}
}

// A transcript that is a link isn't one attn copies or takes for gone.
func TestTranscriptFile(t *testing.T) {
	a, projects, dir := putBackFixture(t)
	if file, err := a.TranscriptFile(testCwd, testSession); err != nil || file.Path != "" {
		t.Errorf("none yet: %+v, %v", file, err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere.jsonl")
	writeFile(t, target, "x\n")
	if err := os.MkdirAll(filepath.Join(projects, dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(projects, dir, testSession+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if file, err := a.TranscriptFile(testCwd, testSession); !errors.Is(err, errNotRegular) {
		t.Errorf("a link: %+v, %v", file, err)
	}
}

// A transcript Claude no longer has is read from attn's copy, by page and
// cursor, saying when it was kept and found deleted. A copy removed as it is
// read is looked up again; one put back becomes Claude's file, the cursor
// into the copy answered with a reset; and with no copy it is missing.
func TestTranscriptFromACopy(t *testing.T) {
	f := newReaderFixture(t)
	lines := conversation(t)
	copied := filepath.Join(t.TempDir(), "copy.jsonl")
	writeFile(t, copied, lines...)
	kept := harness.TranscriptCopy{Path: copied, KeptAt: time.Unix(1_790_000_000, 0), DeletedAt: time.Unix(1_790_300_000, 0)}
	stale := harness.TranscriptCopy{Path: copied + ".removed"}
	var answers []harness.TranscriptCopy
	var failure error
	f.reader.copyOf = func(session string) (harness.TranscriptCopy, error) {
		if session != testSession {
			t.Errorf("asked for the copy of %s", session)
		}
		if len(answers) == 0 {
			return harness.TranscriptCopy{}, failure
		}
		next := answers[0]
		answers = answers[1:]
		return next, nil
	}

	answers = []harness.TranscriptCopy{kept, kept}
	end := f.read(node.TranscriptQuery{Limit: 2})
	if end.Missing || !end.KeptAt.Equal(kept.KeptAt) || !end.DeletedAt.Equal(kept.DeletedAt) || len(end.Records) != 2 || end.Start == "" {
		t.Fatalf("the copy's end: %+v", end)
	}
	if page := f.read(node.TranscriptQuery{Before: end.Start, Limit: 2}); len(page.Records) != 2 || page.Reset || page.KeptAt.IsZero() {
		t.Errorf("the page before: %+v", page)
	}

	answers = []harness.TranscriptCopy{stale, kept}
	if tr := f.read(node.TranscriptQuery{Limit: 2}); tr.Missing || len(tr.Records) != 2 {
		t.Errorf("a copy removed as it was read: %+v", tr)
	}
	answers = []harness.TranscriptCopy{stale, stale}
	if tr := f.read(node.TranscriptQuery{}); !tr.Missing || !tr.KeptAt.IsZero() {
		t.Errorf("a copy removed twice: %+v", tr)
	}
	failure = errors.New("damaged")
	if _, err := f.readErr(node.TranscriptQuery{}); !errors.Is(err, failure) {
		t.Errorf("a damaged copy: %v", err)
	}
	failure = nil
	if tr := f.read(node.TranscriptQuery{}); !tr.Missing {
		t.Errorf("no copy: %+v", tr)
	}

	writeFile(t, f.path, lines...)
	if tr := f.read(node.TranscriptQuery{After: end.End}); !tr.Reset || !tr.KeptAt.IsZero() || len(tr.Records) == 0 {
		t.Errorf("once Claude has it again: reset %v, kept %v, %d records", tr.Reset, tr.KeptAt, len(tr.Records))
	}
}

func namesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}
