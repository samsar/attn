package executable

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A path leads to a new file once a build is renamed over it, as go build
// does; a path that leads nowhere is unknown.
func TestAt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "attn")
	if err := os.WriteFile(path, []byte("old build"), 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := At(path)
	if err != nil || !before.Known() || before.Path != path {
		t.Fatalf("At = %+v, %v", before, err)
	}
	if again, err := At(path); err != nil || !again.SameFile(before) {
		t.Errorf("the same file again: %+v, %v", again, err)
	}
	if err := os.WriteFile(path+".new", []byte("new build"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	if after, err := At(path); err != nil || after.SameFile(before) {
		t.Errorf("after a build: %+v, %v; want a file other than %+v", after, err, before)
	}

	gone, err := At(filepath.Join(dir, "removed"))
	if err == nil || gone.Known() || gone.Path != filepath.Join(dir, "removed") {
		t.Errorf("a path that leads nowhere: %+v, %v", gone, err)
	}
}

func TestSelf(t *testing.T) {
	self, err := Self()
	if err != nil || !self.Known() {
		t.Errorf("Self = %+v, %v", self, err)
	}
}

// go run's builds, /tmp and the build cache are temporary; a directory
// beside the build cache isn't.
func TestTemporaryDir(t *testing.T) {
	t.Setenv("GOCACHE", "/Users/test/Library/Caches/go-build")
	tests := []struct {
		name, path, want string
	}{
		{"installed", "/opt/homebrew/bin/attn", ""},
		{"go run", filepath.Join(os.TempDir(), "go-build1234", "b001", "exe", "attn"), os.TempDir()},
		{"in /tmp", "/tmp/attn-test/attn", "/tmp"},
		{"the build cache", "/Users/test/Library/Caches/go-build/ab/exe/attn", "/Users/test/Library/Caches/go-build"},
		{"beside the build cache", "/Users/test/Library/Caches/go-builds/attn", ""},
	}
	for _, tt := range tests {
		if got := TemporaryDir(tt.path); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// The path attn was started by is kept, a link among them; a first word that
// leads to another file is no path of attn's.
func TestAsStarted(t *testing.T) {
	dir := t.TempDir()
	file, link, other := filepath.Join(dir, "1.0", "attn"), filepath.Join(dir, "attn"), filepath.Join(dir, "other")
	if err := os.Mkdir(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, other} {
		if err := os.WriteFile(path, []byte("attn"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	onPath := func(attn string) func(string) (string, error) {
		return func(name string) (string, error) {
			if name == "attn" {
				name = attn
			}
			if name == "" {
				return "", exec.ErrNotFound
			}
			return name, nil
		}
	}
	for _, tt := range []struct{ name, arg0, attn, want string }{
		{"by its link", link, "", link},
		{"by its name on PATH", "attn", link, link},
		{"under another name", "a login shell's -attn", link, link},
		{"by a word that leads elsewhere", other, "", file},
		{"with nothing that leads to it", "gone", "", file},
	} {
		if got := asStarted(file, tt.arg0, onPath(tt.attn)); got != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
		}
	}
}
