//go:build darwin || linux

package platform

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// skipEmulated skips t where Linux runs self in an emulator (Rosetta, in an
// amd64 container on Apple silicon), whose own file /proc then names.
func skipEmulated(t *testing.T, self string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		return
	}
	h := startHelper(t, self, "wait")
	if link, err := os.Readlink("/proc/" + strconv.Itoa(h.pid) + "/exe"); err != nil || link != self {
		t.Skipf("this Linux runs programs in an emulator: /proc names %q, %v", link, err)
	}
}

// A process is named by the file it runs, where that file is now: resolved,
// and never by the path of another that has taken its place.
func TestProcExe(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	skipEmulated(t, self)
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name string
		file string // the program's own name, "agent" if none
		run  string // the name it is started by, its own if none
		then func(in func(string) string)
		// want is the path the process then has, none for ErrExeGone; or is
		// another that is as right.
		want, or string
	}{
		{name: "as it was started", want: "agent"},
		{name: "started through a symlink", run: "link", want: "agent"},
		{name: "a name that ends as /proc marks a deleted file", file: "agent (deleted)", want: "agent (deleted)"},
		{name: "renamed", then: func(in func(string) string) {
			must(os.Rename(in("agent"), in("agent.old")))
		}, want: "agent.old"},
		{name: "renamed, another put in its place", then: func(in func(string) string) {
			must(os.Rename(in("agent"), in("agent.old")))
			must(os.WriteFile(in("agent"), program, 0o700))
		}, want: "agent.old"},
		{name: "deleted", then: func(in func(string) string) {
			must(os.Remove(in("agent")))
		}},
		{name: "deleted, another file named as /proc marks it", then: func(in func(string) string) {
			must(os.Remove(in("agent")))
			must(os.WriteFile(in("agent (deleted)"), program, 0o700))
		}},
		{name: "deleted and made again", then: func(in func(string) string) {
			must(os.Remove(in("agent")))
			must(os.WriteFile(in("agent"), program, 0o700))
		}},
		{name: "another renamed over it", then: func(in func(string) string) {
			must(os.WriteFile(in("agent.new"), program, 0o700))
			must(os.Rename(in("agent.new"), in("agent")))
		}},
		{name: "its folder replaced by a file", file: "bin/agent", then: func(in func(string) string) {
			must(os.RemoveAll(in("bin")))
			must(os.WriteFile(in("bin"), nil, 0o600))
		}},
		{name: "a long name deleted", file: strings.Repeat("n", 255), then: func(in func(string) string) {
			must(os.Remove(in(strings.Repeat("n", 255))))
		}},
		// macOS finds the name left, Linux only the one it was started by.
		{name: "one of its two names removed", then: func(in func(string) string) {
			must(os.Link(in("agent"), in("second")))
			must(os.Remove(in("agent")))
		}, or: "second"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			must(err)
			in := func(name string) string { return filepath.Join(dir, name) }
			file := tt.file
			if file == "" {
				file = "agent"
			}
			must(os.MkdirAll(filepath.Dir(in(file)), 0o700))
			must(os.WriteFile(in(file), program, 0o700))
			run := file
			if tt.run != "" {
				run = tt.run
				must(os.Symlink(in(file), in(run)))
			}
			agent := startHelper(t, in(run), "wait")
			if tt.then != nil {
				tt.then(in)
			}
			got, err := ProcExe(agent.pid)
			if tt.or != "" && err == nil && got == in(tt.or) {
				return
			}
			if tt.want == "" {
				wantOnly(t, got, err, ErrExeGone)
				agent.answers(t)
				return
			}
			if err != nil || got != in(tt.want) {
				t.Errorf("ProcExe = %q, %v; want %q", got, err, in(tt.want))
			}
		})
	}
}

func init() {
	// The helper is updated as it runs: another file is renamed over its own,
	// which it then reads by mapping it, as a program does to print a trace of
	// its calls.
	helperSetup["updated"] = func() error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		program, err := os.ReadFile(self)
		if err != nil {
			return err
		}
		if err := os.WriteFile(self+".new", program, 0o700); err != nil {
			return err
		}
		if err := os.Rename(self+".new", self); err != nil {
			return err
		}
		f, err := os.Open(self)
		if err != nil {
			return err
		}
		_, err = unix.Mmap(int(f.Fd()), 0, len(program), unix.PROT_READ, unix.MAP_PRIVATE)
		return errors.Join(err, f.Close())
	}
}

// A process that maps the file put in its own one's place, to read it, still
// doesn't run it.
func TestProcExeOfOneThatReadsWhatReplacedIt(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	skipEmulated(t, self)
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(agent, program, 0o700); err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, agent, "updated")
	path, err := ProcExe(h.pid)
	wantOnly(t, path, err, ErrExeGone)
	h.answers(t)
}

// A path longer than the system gives is an error, but the file is there, and
// its process lives. Past 4095 bytes macOS says that there is no such process.
func TestProcExeAtAPathTooLong(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	skipEmulated(t, self)
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, longest := range []int{longestPath(), 4095} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		agent := filepath.Join(dir, "bin", "agent")
		if err := os.WriteFile(agent, program, 0o700); err != nil {
			t.Fatal(err)
		}
		h := startHelper(t, agent, "wait")
		if err := unix.Renameat(unix.AT_FDCWD, filepath.Join(dir, "bin"), deepFolder(t, dir, longest), "bin"); err != nil {
			t.Fatal(err)
		}
		path, err := ProcExe(h.pid)
		wantOnly(t, path, err, nil)
		if err == nil {
			t.Errorf("past %d bytes: no error", longest)
		}
		h.answers(t)
	}
}

// A live process that runs one program after another always runs one of them,
// each in its place: never none, and never one whose file is gone.
func TestProcExeOfAProcessThatRunsOthers(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	skipEmulated(t, self)
	last, err := filepath.EvalSymlinks("/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	for range 40 {
		child := exec.Command("/bin/sh", "-c", "exec /usr/bin/env /usr/bin/env /usr/bin/env "+last+" 30")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		var again patience
		for path := ""; path != last && err == nil; {
			path, err = ProcExe(child.Process.Pid)
			err = again.with(err)
		}
		_ = child.Process.Kill()
		_ = child.Wait() // it was killed
		if err != nil {
			t.Fatalf("of a live process: %v", err)
		}
	}
}

// kindOf is which of ProcExe's kinds of error err is, nil for none: a caller
// tells a file that is gone from a process that is, and both from one it may
// not look at.
func kindOf(err error) error {
	for _, kind := range []error{ErrExeGone, ErrNoProcess, ErrNotPermitted} {
		if errors.Is(err, kind) {
			return kind
		}
	}
	return nil
}

// patience is how often ProcExe has said that it couldn't tell, which it may on
// a busy machine while a process changes.
type patience int

// with is err, or nil where it is only that and ProcExe can be asked again.
func (p *patience) with(err error) error {
	if err == nil || kindOf(err) != nil || *p >= 100 {
		return err
	}
	*p++
	return nil
}

// wantOnly fails unless a look found no path and err is want, and neither of
// the other two kinds, or none of the three for a nil want.
func wantOnly(t *testing.T, path string, err, want error) {
	t.Helper()
	if path != "" {
		t.Errorf("path %q beside the error %v", path, err)
	}
	for _, e := range []error{ErrExeGone, ErrNoProcess, ErrNotPermitted} {
		if is := errors.Is(err, e); is != errors.Is(want, e) {
			t.Errorf("err = %v: is it %q? %v", err, e, is)
		}
	}
}

// A process that has ended is gone, whether or not its parent has noticed.
func TestProcExeOfAnEndedProcess(t *testing.T) {
	child := exec.Command("/usr/bin/true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	waitUntilEnded(t, pid)
	path, err := ProcExe(pid)
	wantOnly(t, path, err, ErrNoProcess)
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	path, err = ProcExe(pid)
	wantOnly(t, path, err, ErrNoProcess)
}

// A process killed while it is looked at, its file in place, is gone: never one
// whose file is.
func TestProcExeOfAProcessBeingKilled(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	skipEmulated(t, self)
	const processes = 40
	want, err := filepath.EvalSymlinks("/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	for range processes {
		var again patience
		lookWhileKilled(t, exec.Command(want, "30"), func(pid int) error {
			path, err := ProcExe(pid)
			if err == nil && path != want {
				t.Errorf("ProcExe = %q, want %q", path, want)
			}
			return again.with(err)
		})
	}
}

// Another user's process is just that, wherever its program is: in a folder
// this user may not enter, or deleted since.
func TestProcExeOfAnotherUsersProcess(t *testing.T) {
	uid := os.Getuid()
	if uid == 0 {
		t.Skip("root may read every process")
	}
	all, err := Processes()
	if err != nil {
		t.Fatal(err)
	}
	others := 0
	for _, p := range all {
		if p.UID == uid {
			continue
		}
		others++
		path, err := ProcExe(p.PID)
		if errors.Is(err, ErrNoProcess) {
			continue // ended since
		}
		wantOnly(t, path, err, ErrNotPermitted)
	}
	if others == 0 {
		t.Skip("every process is this user's")
	}
}

func BenchmarkProcExe(b *testing.B) {
	for b.Loop() {
		if _, err := ProcExe(os.Getpid()); err != nil {
			b.Fatal(err)
		}
	}
}
