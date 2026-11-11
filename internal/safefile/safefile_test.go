package safefile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func appendX(f File) ([]byte, error) { return append(f.Data, 'x'), nil }

func write(t *testing.T, path, data string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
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

// noTemps fails if Edit left a temporary file in dir.
func noTemps(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".attn-") {
			t.Errorf("left %s", e.Name())
		}
	}
}

// before sees the file as it was.
func TestEditReplacesKeepingTheMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	write(t, path, "a", 0o640)
	var seen File
	wrote, err := Edit(path, 0o600, appendX, func(f File) error { seen = f; return nil })
	if err != nil || !wrote {
		t.Fatalf("Edit = %v, %v", wrote, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o640 || read(t, path) != "ax" {
		t.Errorf("after: %v, %v, %q", info, err, read(t, path))
	}
	if !seen.Exists || string(seen.Data) != "a" || seen.Mode != 0o640 {
		t.Errorf("before saw %+v", seen)
	}
	noTemps(t, dir)
}

func TestEditMakesAMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	var seen File
	if _, err := Edit(path, 0o600, appendX, func(f File) error { seen = f; return nil }); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 || read(t, path) != "x" || seen.Exists {
		t.Errorf("made %v, %v, before saw %+v", info, err, seen)
	}
}

// Nor is before called.
func TestEditWithoutAChangeWritesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	called := false
	before := func(File) error { called = true; return nil }
	same := func(f File) ([]byte, error) { return f.Data, nil }
	if wrote, err := Edit(path, 0o600, same, before); err != nil || wrote || called {
		t.Errorf("missing: %v, %v, before %v", wrote, err, called)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file was made: %v", err)
	}
	write(t, path, "a", 0o600)
	if wrote, err := Edit(path, 0o600, same, before); err != nil || wrote || called {
		t.Errorf("same: %v, %v, before %v", wrote, err, called)
	}
}

// A symlink keeps pointing where it did; the file it leads to is the one
// replaced.
func TestEditFollowsASymlink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	write(t, target, "a", 0o600)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Edit(link, 0o600, appendX, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&fs.ModeSymlink == 0 || read(t, target) != "ax" {
		t.Errorf("link %v, %v, target %q", info, err, read(t, target))
	}
}

// The target is made through a chain of links, relative ones resolved
// from their directory; a link whose directory is missing writes nothing.
func TestEditFollowsASymlinkToAFileNotThereYet(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "dotfiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "dotfiles", "target")
	link, hop := filepath.Join(dir, "link"), filepath.Join(dir, "dotfiles", "hop")
	if err := os.Symlink("dotfiles/hop", link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", hop); err != nil {
		t.Fatal(err)
	}
	if _, err := Edit(link, 0o600, appendX, nil); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{link, hop} {
		if info, err := os.Lstat(l); err != nil || info.Mode()&fs.ModeSymlink == 0 {
			t.Errorf("%s is no longer a link: %v, %v", l, info, err)
		}
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o600 || read(t, target) != "x" {
		t.Errorf("the target: %v, %v", info, err)
	}

	nowhere := filepath.Join(dir, "nowhere")
	if err := os.Symlink(filepath.Join(dir, "missing", "target"), nowhere); err != nil {
		t.Fatal(err)
	}
	if _, err := Edit(nowhere, 0o600, appendX, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing directory: %v", err)
	}
	if info, err := os.Lstat(nowhere); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the link to a missing directory: %v, %v", info, err)
	}
	noTemps(t, dir)
}

// A file that changes between reading and replacing is read again and the
// change kept; one that keeps changing is left alone.
func TestEditStartsAgainWhenTheFileChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	write(t, path, "a", 0o600)
	tries := 0
	_, err := Edit(path, 0o600, func(f File) ([]byte, error) {
		tries++
		if tries == 1 {
			write(t, path, "b", 0o600)
		}
		return append(f.Data, 'x'), nil
	}, nil)
	if err != nil || tries != 2 || read(t, path) != "bx" {
		t.Errorf("Edit = %v after %d tries: %q", err, tries, read(t, path))
	}

	tries = 0
	_, err = Edit(path, 0o600, func(f File) ([]byte, error) {
		tries++
		write(t, path, strings.Repeat("c", tries), 0o600)
		return append(f.Data, 'x'), nil
	}, nil)
	if !errors.Is(err, ErrChanged) || tries != attempts || read(t, path) != "ccc" {
		t.Errorf("Edit = %v after %d tries: %q", err, tries, read(t, path))
	}
	noTemps(t, filepath.Dir(path))
}

// Non-regular files are refused; errors from change or before stop the
// edit with nothing written.
func TestEditRefuses(t *testing.T) {
	dir := t.TempDir()
	if _, err := Edit(dir, 0o600, appendX, nil); !errors.Is(err, ErrNotRegular) {
		t.Errorf("a directory: %v", err)
	}
	path := filepath.Join(dir, "f")
	write(t, path, "a", 0o600)
	failed := errors.New("no")
	if _, err := Edit(path, 0o600, func(File) ([]byte, error) { return nil, failed }, nil); !errors.Is(err, failed) {
		t.Errorf("change failing: %v", err)
	}
	if _, err := Edit(path, 0o600, appendX, func(File) error { return failed }); !errors.Is(err, failed) || read(t, path) != "a" {
		t.Errorf("before failing: %v, %q", err, read(t, path))
	}
}
