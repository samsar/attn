//go:build darwin || linux

package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProcDir(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := func(name string) string { return filepath.Join(root, name) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name string
		then func()
		want string
	}{
		{"where it is", func() {}, in("dir")},
		{"moved since", func() { must(os.Rename(in("dir"), in("moved"))) }, in("moved")},
		{"removed since", func() { must(os.Remove(in("dir"))) }, ""},
		{"removed, and another made at its path", func() { must(errors.Join(os.Remove(in("dir")), os.Mkdir(in("dir"), 0o700))) }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			must(errors.Join(os.RemoveAll(in("dir")), os.RemoveAll(in("moved")), os.RemoveAll(in("link"))))
			must(errors.Join(os.Mkdir(in("dir"), 0o700), os.Symlink(in("dir"), in("link"))))
			child := exec.Command("/bin/sleep", "30")
			child.Dir = in("link")
			must(child.Start())
			defer func() {
				_ = child.Process.Kill()
				_ = child.Wait()
			}()
			tt.then()
			if got, err := ProcDir(child.Process.Pid); err != nil || got != tt.want {
				t.Errorf("ProcDir = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestProcDirOfAProcessItCantReadOrThatIsGone(t *testing.T) {
	child := exec.Command("/usr/bin/true")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	if dir, err := ProcDir(child.Process.Pid); dir != "" || !errors.Is(err, ErrNoProcess) {
		t.Errorf("a gone process: %q, %v; want ErrNoProcess", dir, err)
	}
	init, err := ProcInfo(1)
	if err != nil {
		t.Fatal(err)
	}
	if uid := os.Getuid(); uid == 0 || uid == init.UID {
		t.Skip("init is a process this user may read")
	}
	if dir, err := ProcDir(1); dir != "" || !errors.Is(err, ErrNotPermitted) {
		t.Errorf("another user's process: %q, %v; want ErrNotPermitted", dir, err)
	}
}
