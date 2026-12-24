package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// Which file a process runs, by the memory it has mapped.
func TestExeInMemory(t *testing.T) {
	const path = "/opt/agent"
	const code, data = unix.PROT_READ | unix.PROT_EXEC, unix.PROT_READ
	mapped := func(name string, dev int32, ino uint64, protection uint32) regionWithPathInfo {
		r := regionWithPathInfo{Protection: [4]uint32{protection, unix.PROT_EXEC}, Size: 0x1000, Dev: dev, Ino: ino}
		copy(r.Path[:], name)
		return r
	}
	there := &unix.Stat_t{Dev: 1, Ino: 7}
	refused := errors.New("refused")
	for _, tt := range []struct {
		name    string
		regions []regionWithPathInfo
		there   *unix.Stat_t
		end     error
		want    error
	}{
		{"its own, first", []regionWithPathInfo{mapped(path, 1, 7, code), mapped("/lib/a", 1, 8, code)}, there, errNoRegion, nil},
		{"its own, further on", []regionWithPathInfo{mapped("/lib/a", 1, 8, code), mapped("", 0, 0, code), mapped(path, 1, 7, code)}, there, errNoRegion, nil},
		{"replaced", []regionWithPathInfo{mapped(path, 1, 6, code), mapped("/lib/a", 1, 8, code)}, there, errNoRegion, ErrExeGone},
		{"replaced, and what replaced it read", []regionWithPathInfo{mapped(path, 1, 6, code), mapped(path, 1, 7, data)}, there, errNoRegion, ErrExeGone},
		{"replaced by one of its number on another volume", []regionWithPathInfo{mapped(path, 2, 7, code)}, there, errNoRegion, ErrExeGone},
		{"nothing at its path", []regionWithPathInfo{mapped("", 0, 0, code), mapped(path, 1, 7, code)}, nil, errNoRegion, ErrExeGone},
		{"no memory yet", nil, there, errNoRegion, errUnsettled},
		{"another program's memory still", []regionWithPathInfo{mapped("/bin/sh", 1, 5, code), mapped(path, 1, 6, data)}, there, errNoRegion, errUnsettled},
		{"a look refused midway", []regionWithPathInfo{mapped(path, 1, 6, code)}, there, refused, refused},
	} {
		region := func(at uint64) (regionWithPathInfo, error) {
			i := int(at / 0x1000)
			if i >= len(tt.regions) {
				return regionWithPathInfo{}, tt.end
			}
			r := tt.regions[i]
			r.Address = at
			return r, nil
		}
		if err := exeInMemory(region, path, tt.there); !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}

	// A region that ends where it was asked about would be read for ever.
	reads := 0
	stuck := func(uint64) (regionWithPathInfo, error) {
		if reads++; reads > 2 {
			t.Fatal("read past the region that doesn't end")
		}
		r := mapped(path, 1, 6, code)
		r.Address, r.Size = 0x1000, 0
		return r, nil
	}
	if err := exeInMemory(stuck, path, there); err == nil || errors.Is(err, ErrExeGone) || errors.Is(err, errUnsettled) {
		t.Errorf("a region that doesn't end: %v, want an error of its own", err)
	}
}

// Looks that settle nothing go on for a while, not for a number of them: each
// can take long, and one that has begun is finished.
func TestSettled(t *testing.T) {
	for _, tt := range []struct {
		name  string
		takes time.Duration
		looks int
	}{
		{"quick looks", 100 * time.Microsecond, 50},
		{"slow looks", 6 * time.Millisecond, 3},
		{"one slower than all may take", 40 * time.Millisecond, 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			looks, began := 0, time.Now()
			_, err := settled(func() (string, error) {
				if looks++; looks > 1000 {
					t.Fatal("it goes on for ever")
				}
				time.Sleep(tt.takes)
				return "", errUnsettled
			})
			if took := time.Since(began); !errors.Is(err, errUnsettled) || looks != tt.looks || took >= exeSettles+tt.takes+exePause {
				t.Errorf("%s: %d in %v, %v; want %d", tt.name, looks, took, err, tt.looks)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		looks := 0
		path, err := settled(func() (string, error) {
			if looks++; looks < 3 {
				return "", errUnsettled
			}
			return "/opt/agent", nil
		})
		if path != "/opt/agent" || err != nil || looks != 3 {
			t.Errorf("settled at look %d: %q, %v", looks, path, err)
		}
	})
}

// A file that isn't there is asked for once more, whether the system names no
// path or one that nothing is at, and any other answer stands.
func TestExeNamedAgain(t *testing.T) {
	type answer struct {
		path  string
		there *unix.Stat_t
		err   error
	}
	refused := errors.New("refused")
	good := answer{"/opt/agent", &unix.Stat_t{Ino: 7}, nil}
	noPath, nothingAtIt := answer{err: ErrExeGone}, answer{path: "/opt/agent"}
	for _, tt := range []struct {
		name          string
		first, second answer
		want          answer
		times         int
	}{
		{"no path, then there", noPath, good, good, 2},
		{"nothing at its path, then there", nothingAtIt, good, good, 2},
		{"no path both times", noPath, noPath, noPath, 2},
		{"nothing at its path both times", nothingAtIt, nothingAtIt, nothingAtIt, 2},
		{"no path, then nothing at it", noPath, nothingAtIt, nothingAtIt, 2},
		{"no path, then the process is gone", noPath, answer{err: ErrNoProcess}, answer{err: ErrNoProcess}, 2},
		{"there", good, noPath, good, 1},
		{"refused", answer{err: refused}, good, answer{err: refused}, 1},
	} {
		times := 0
		path, there, err := exeNamedAgain(func() (string, *unix.Stat_t, error) {
			a := tt.first
			if times++; times > 1 {
				a = tt.second
			}
			return a.path, a.there, a.err
		})
		if got := (answer{path, there, err}); got != tt.want || times != tt.times {
			t.Errorf("%s: %+v, asked %d times; want %+v, %d", tt.name, got, times, tt.want, tt.times)
		}
	}
}

func init() {
	// The helper renames its own program, and the folder that is in, back and
	// forth for as long as it runs.
	helperSetup["renamed"] = func() error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		go func() {
			for dir := filepath.Dir(self); ; {
				for _, name := range [][2]string{{self, self + ".old"}, {dir, dir + ".old"}} {
					if err := errors.Join(os.Rename(name[0], name[1]), os.Rename(name[1], name[0])); err != nil {
						fmt.Fprintln(os.Stderr, "the helper can't rename itself:", err)
						os.Exit(1)
					}
				}
			}
		}()
		return nil
	}
}

// A program that is renamed over and over is found, if not at every look. How
// many looks may miss it can't be said more closely than half: ProcExe asks
// twice within microseconds (exeNamedAgain), and where the machine takes the
// test off its CPU between the two, each falls into a rename by chance.
func TestProcExeOfOneThatIsRenamed(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent"), program, 0o700); err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, filepath.Join(dir, "agent"), "renamed")
	const looks = 5000
	gone := 0
	for range looks {
		_, err := ProcExe(h.pid)
		if errors.Is(err, ErrExeGone) {
			gone++
		} else if kindOf(err) != nil { // with none, it couldn't tell: a busy machine
			t.Fatal(err)
		}
	}
	if gone >= looks/2 {
		t.Errorf("%d of %d looks took it for gone", gone, looks)
	}
	h.answers(t)
}
