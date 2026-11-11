package executable

import (
	"os"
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
