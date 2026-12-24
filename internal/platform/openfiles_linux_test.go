package platform

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOpenFilesOfAPrivateProcess(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may read every process")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, self, "private")
	files, err := OpenFiles(h.pid)
	wantNoList(t, files, err, ErrNotPermitted)
	h.answers(t)
}

// Descriptors listed before a process's /proc was closed to its user are no
// list of files: that none can be read any more isn't that none is open.
func TestOpenFilesOfAProcessTurnedPrivateMidway(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may read every process")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fds, err := descriptors(startHelper(t, self, "wait").pid)
	if err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, self, "private")
	files, err := openAmong(h.pid, fds)
	wantNoList(t, files, err, ErrNotPermitted)
	h.answers(t)
}

// Beside the name of a file since deleted, Linux's " (deleted)" can make one
// longer than any there can be.
func TestOpenFilesOfADeletedLongName(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kept := make([]*os.File, 0, 2)
	for _, name := range []string{strings.Repeat("n", 255), "kept"} {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		kept = append(kept, f)
	}
	if err := os.Remove(kept[0].Name()); err != nil {
		t.Fatal(err)
	}
	files, err := OpenFiles(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		if filepath.Dir(f.Path) == dir {
			got = append(got, filepath.Base(f.Path))
		}
	}
	if !slices.Equal(got, []string{"kept"}) {
		t.Errorf("listed %d files of the folder, want the one not deleted", len(got))
	}
}
