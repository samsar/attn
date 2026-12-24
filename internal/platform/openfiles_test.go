//go:build darwin || linux

package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// OpenFiles lists what a process holds open now, as it is open, by the path
// each file has now: neither a folder, a pipe nor a file since deleted.
func TestOpenFiles(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	open := func(name string, flag int) *os.File {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(dir, name), flag, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	written := open("written", os.O_RDWR|os.O_CREATE)
	appended := open("appended", os.O_WRONLY|os.O_APPEND|os.O_CREATE)
	read := open("written", os.O_RDONLY)
	moved := open("before", os.O_RDWR|os.O_CREATE)
	deleted := open("deleted", os.O_RDWR|os.O_CREATE)
	closed := open("closed", os.O_RDWR|os.O_CREATE)
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	folder := open("folder", os.O_RDONLY)
	for _, err := range []error{
		os.Rename(moved.Name(), filepath.Join(dir, "after")), os.Remove(deleted.Name()), closed.Close(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// A child holds them, and nothing else of this folder.
	child := exec.Command("/bin/sleep", "30")
	child.ExtraFiles = []*os.File{written, appended, read, moved, deleted, folder}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	files, err := OpenFiles(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	files = slices.DeleteFunc(files, func(f OpenFile) bool { return filepath.Dir(f.Path) != dir })
	want := []OpenFile{
		{Path: filepath.Join(dir, "written"), Write: true},
		{Path: filepath.Join(dir, "appended"), Write: true},
		{Path: filepath.Join(dir, "written")},
		{Path: filepath.Join(dir, "after"), Write: true},
	}
	if !slices.Equal(files, want) {
		t.Errorf("open files %+v\nwant %+v", files, want)
	}
}

// Each file comes by a path that leads to it now, resolved, or not at all: of
// one with a second name left, either is right.
func TestOpenFilesByTheirPathsNow(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := func(name string) string { return filepath.Join(dir, name) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(t *testing.T, name string) {
		t.Helper()
		f, err := os.OpenFile(in(name), os.O_RDWR|os.O_CREATE, 0o600)
		must(err)
		t.Cleanup(func() { _ = f.Close() })
	}
	must(os.Mkdir(in("real"), 0o700))
	must(os.Symlink(in("real"), in("linked")))
	for _, tt := range []struct {
		name string
		do   func(t *testing.T)
		want []string
		or   []string
	}{
		{"through a linked folder", func(t *testing.T) { open(t, "linked/a") }, []string{"real/a"}, nil},
		{"a name that ends as /proc marks a deleted file", func(t *testing.T) { open(t, "b (deleted)") }, []string{"b (deleted)"}, nil},
		{"deleted, another file named as /proc marks it", func(t *testing.T) {
			open(t, "c")
			must(os.Remove(in("c")))
			must(os.WriteFile(in("c (deleted)"), nil, 0o600))
		}, nil, nil},
		{"deleted and made again, neither new one held", func(t *testing.T) {
			open(t, "d")
			must(os.Remove(in("d")))
			must(os.WriteFile(in("d"), nil, 0o600))
		}, nil, nil},
		{"deleted and made again, both held", func(t *testing.T) {
			open(t, "e")
			must(os.Remove(in("e")))
			open(t, "e")
		}, []string{"e"}, nil},
		{"another renamed over it", func(t *testing.T) {
			open(t, "f")
			must(os.WriteFile(in("f.new"), nil, 0o600))
			must(os.Rename(in("f.new"), in("f")))
		}, nil, nil},
		{"two names, the one it was opened by removed", func(t *testing.T) {
			open(t, "g")
			must(os.Link(in("g"), in("g2")))
			must(os.Remove(in("g")))
		}, nil, []string{"g2"}},
		{"two names, the one it was opened by made again", func(t *testing.T) {
			open(t, "h")
			must(os.Link(in("h"), in("h2")))
			must(os.Remove(in("h")))
			must(os.WriteFile(in("h"), nil, 0o600))
		}, nil, []string{"h2"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.do(t)
			files, err := OpenFiles(os.Getpid())
			must(err)
			var got []string
			for _, f := range files {
				if _, err := os.Lstat(f.Path); err != nil {
					t.Errorf("listed a path that leads nowhere: %v", err)
				}
				if name, ok := strings.CutPrefix(f.Path, dir+"/"); ok {
					got = append(got, name)
				}
			}
			if !slices.Equal(got, tt.want) && (tt.or == nil || !slices.Equal(got, tt.or)) {
				t.Errorf("listed %q, want %q", got, tt.want)
			}
		})
	}
}

// A file is listed once for each descriptor it is held by, however many.
func TestOpenFilesOfAProcessWithMany(t *testing.T) {
	path := filepath.Join(t.TempDir(), "many")
	const many = 200
	for range many {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
	}
	files, err := OpenFiles(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if n := len(slices.DeleteFunc(files, func(f OpenFile) bool { return filepath.Base(f.Path) != "many" })); n != many {
		t.Errorf("listed %d of %d", n, many)
	}
}

// A file whose path is longer than the system gives is left out, and no other.
func TestOpenFilesAtAPathTooLong(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Openat(deepFolder(t, dir, longestPath()), "deep", unix.O_RDWR|unix.O_CREAT, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	f, err := os.Create(filepath.Join(dir, "kept"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	files, err := OpenFiles(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	files = slices.DeleteFunc(files, func(f OpenFile) bool { return !strings.HasPrefix(f.Path, dir) })
	if want := []OpenFile{{Path: f.Name(), Write: true}}; !slices.Equal(files, want) {
		t.Errorf("listed %d files, want the one with a path", len(files))
	}
}

// A process with no file open is an empty list and no error, which is why
// nothing else may be.
func TestOpenFilesOfAProcessWithNone(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	own, err := OpenFiles(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, self, "wait")
	files, err := OpenFiles(h.pid)
	// The helper holds what this process does: what it was itself given open,
	// the file Go's runtime reads its limits from on Linux, and the program
	// itself where one is emulated (Rosetta).
	files = slices.DeleteFunc(files, func(f OpenFile) bool { return slices.Contains(own, f) })
	if err != nil || len(files) != 0 {
		t.Errorf("OpenFiles = %+v, %v; want none", files, err)
	}
	h.answers(t)
}

// wantNoList fails unless a look gave no files and err is want alone: what
// couldn't be looked at must never read as a process with nothing open.
func wantNoList(t *testing.T, files []OpenFile, err, want error) {
	t.Helper()
	if len(files) > 0 {
		t.Errorf("%d files beside the error %v", len(files), err)
	}
	for _, e := range []error{ErrNoProcess, ErrNotPermitted} {
		if is := errors.Is(err, e); is != errors.Is(want, e) {
			t.Errorf("err = %v: is it %q? %v", err, e, is)
		}
	}
}

// A process that has ended is gone, whether or not its parent has noticed.
func TestOpenFilesOfAnEndedProcess(t *testing.T) {
	child := exec.Command("/usr/bin/true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	waitUntilEnded(t, pid)
	files, err := OpenFiles(pid)
	wantNoList(t, files, err, ErrNoProcess)
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	files, err = OpenFiles(pid)
	wantNoList(t, files, err, ErrNoProcess)
}

// Its descriptors listed, a process that ends before they are looked at is
// gone: none of them being there any more is no sign of its having closed them.
func TestOpenFilesOfAProcessEndedMidway(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	child := exec.Command("/bin/sleep", "30")
	child.ExtraFiles = []*os.File{f}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	fds, err := descriptors(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitUntilEnded(t, pid)
	files, err := openAmong(pid, fds)
	wantNoList(t, files, err, ErrNoProcess)
	_ = child.Wait() // it was killed
	files, err = openAmong(pid, fds)
	wantNoList(t, files, err, ErrNoProcess)
}

// A process that ends while it is looked at is listed whole or not at all.
func TestOpenFilesOfAProcessBeingKilled(t *testing.T) {
	const processes, held = 40, 60
	f, err := os.Create(filepath.Join(t.TempDir(), "held"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for range processes {
		child := exec.Command("/bin/sleep", "30")
		child.ExtraFiles = slices.Repeat([]*os.File{f}, held)
		lookWhileKilled(t, child, func(pid int) error {
			files, err := OpenFiles(pid)
			if err != nil {
				return err
			}
			n := 0
			for _, f := range files {
				if filepath.Base(f.Path) == "held" {
					n++
				}
			}
			if n != held {
				t.Errorf("listed %d of the %d files it held", n, held)
			}
			return nil
		})
	}
}

func TestOpenFilesOfAnotherUsersProcess(t *testing.T) {
	init, err := ProcInfo(1)
	if err != nil {
		t.Fatal(err)
	}
	if uid := os.Getuid(); uid == 0 || uid == init.UID {
		t.Skip("init is a process this user may read")
	}
	files, err := OpenFiles(1)
	wantNoList(t, files, err, ErrNotPermitted)
}

func BenchmarkOpenFiles(b *testing.B) {
	for b.Loop() {
		if _, err := OpenFiles(os.Getpid()); err != nil {
			b.Fatal(err)
		}
	}
}
