package hookfile

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var editTime = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func appendX(b []byte) ([]byte, error) { return append(b, 'x'), nil }

// RemoveBackups takes every copy of its file and nothing else.
func TestRemoveBackups(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"settings-1.json", "settings-2.json", "hooks-1.json", "attn-1.db", "other.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveBackups(dir, "/Users/test/.claude/settings.json"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"attn-1.db", "hooks-1.json", "other.json"}) {
		t.Errorf("kept %v, want the database, the foreign file and another file's copies", names)
	}
}

// leftovers lists the temporary files an edit left beside path.
func leftovers(t *testing.T, path string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.attn-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEditReplacesAndBacksUp(t *testing.T) {
	dir := t.TempDir()
	path, backups := filepath.Join(dir, "settings.json"), filepath.Join(dir, "backups")
	if err := os.WriteFile(path, []byte("{}"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil { // past the umask
		t.Fatal(err)
	}
	edited, err := Edit(path, backups, editTime, appendX)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "{}x" || !edited.Changed {
		t.Errorf("file %q, changed %v", got, edited.Changed)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v, want 0640 kept", info.Mode().Perm())
	}
	if got, _ := os.ReadFile(edited.Backup); string(got) != "{}" {
		t.Errorf("backup %q holds %q", edited.Backup, got)
	}
	if info, _ := os.Stat(edited.Backup); info.Mode().Perm() != 0o600 {
		t.Errorf("backup mode %v", info.Mode().Perm())
	}
	if l := leftovers(t, path); len(l) != 0 {
		t.Errorf("left %v", l)
	}
}

func TestEditWithoutChangeWritesNothing(t *testing.T) {
	dir := t.TempDir()
	path, backups := filepath.Join(dir, "settings.json"), filepath.Join(dir, "backups")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	edited, err := Edit(path, backups, editTime, func(b []byte) ([]byte, error) { return b, nil })
	if err != nil || edited != (Edited{}) {
		t.Fatalf("Edit = %+v, %v", edited, err)
	}
	if _, err := os.Stat(backups); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a backup was made: %v", err)
	}
}

func TestEditMakesAMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	edited, err := Edit(path, filepath.Join(dir, "backups"), editTime, func(b []byte) ([]byte, error) {
		if b != nil {
			t.Errorf("a missing file read as %q", b)
		}
		return []byte("{}"), nil
	})
	if err != nil || !edited.Changed || edited.Backup != "" {
		t.Fatalf("Edit = %+v, %v", edited, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("new file: %v, %v", info, err)
	}
}

// A settings file kept elsewhere (dotfiles) stays a symlink.
func TestEditFollowsASymlink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "dotfiles-settings.json"), filepath.Join(dir, "settings.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Edit(link, filepath.Join(dir, "backups"), editTime, appendX); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v, %v", info, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "{}x" {
		t.Errorf("target %q", got)
	}
}

// Claude Code writes the file during attn's edit: attn starts again from
// Claude's version and never overwrites it.
func TestEditStartsAgainWhenTheFileChanges(t *testing.T) {
	dir := t.TempDir()
	path, backups := filepath.Join(dir, "settings.json"), filepath.Join(dir, "backups")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	edited, err := Edit(path, backups, editTime, func(b []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			if err := os.WriteFile(path, []byte(`{"claude":1}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return append(b, 'x'), nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("Edit = %+v, %v after %d calls", edited, err, calls)
	}
	if got, _ := os.ReadFile(path); string(got) != `{"claude":1}x` {
		t.Errorf("file %q", got)
	}
	if l := leftovers(t, path); len(l) != 0 {
		t.Errorf("left %v", l)
	}
}

func TestEditGivesUpOnAFileThatKeepsChanging(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := 0
	_, err := Edit(path, filepath.Join(dir, "backups"), editTime, func(b []byte) ([]byte, error) {
		n++
		if err := os.WriteFile(path, []byte(strings.Repeat(" ", n)+"{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return append(b, 'x'), nil
	})
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("Edit = %v, want ErrChanged", err)
	}
	if got, _ := os.ReadFile(path); string(got) != strings.Repeat(" ", n)+"{}" {
		t.Errorf("attn wrote over the last change: %q", got)
	}
	if l := leftovers(t, path); len(l) != 0 {
		t.Errorf("left %v", l)
	}
}

func TestEditKeepsTenBackups(t *testing.T) {
	dir := t.TempDir()
	path, backups := filepath.Join(dir, "settings.json"), filepath.Join(dir, "backups")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		if _, err := Edit(path, backups, editTime.Add(time.Duration(i)*time.Second), appendX); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(backups)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != keepBackups {
		t.Fatalf("%d backups, want %d", len(entries), keepBackups)
	}
	if got, _ := os.ReadFile(filepath.Join(backups, entries[0].Name())); string(got) != "xx" {
		t.Errorf("oldest kept holds %q, want the third", got)
	}
}

func TestEditRefusesWhatIsNotAFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Edit(path, filepath.Join(dir, "backups"), editTime, appendX); !errors.Is(err, ErrNotEditable) {
		t.Errorf("Edit of a directory = %v", err)
	}
}

func TestEditPassesOnChangeErrors(t *testing.T) {
	dir := t.TempDir()
	boom := errors.New("boom")
	if _, err := Edit(filepath.Join(dir, "settings.json"), dir, editTime, func([]byte) ([]byte, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Errorf("Edit = %v", err)
	}
}
