package platform

import (
	"os"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// A process is its user's whatever Linux says of the files in its /proc: root's,
// for one that keeps itself private, for one whose first thread has ended while
// others run on, and for one that has ended and isn't collected. It reads the same
// alone and in the list.
func TestWhoseAProcessIs(t *testing.T) {
	uid := os.Getuid()
	if uid == 0 {
		t.Skip("root's are root's either way")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, how string
		kill      bool
		files     int // whose the files in its /proc are
		dead      bool
		args      bool // its command line can be read
	}{
		{name: "one like any other", how: "wait", files: uid, args: true},
		{name: "a private one", how: "private", args: true},
		{name: "one whose first thread has ended", how: "headless"},
		{name: "one that has ended", how: "wait", kill: true, dead: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := startHelper(t, self, tt.how)
			if tt.kill {
				if err := unix.Kill(h.pid, unix.SIGKILL); err != nil {
					t.Fatal(err)
				}
				waitUntilEnded(t, h.pid)
			}
			file, err := os.Stat(procPath(h.pid, "stat"))
			if err != nil {
				t.Fatal(err)
			}
			if st, ok := file.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != tt.files {
				t.Fatalf("the files in its /proc: %+v, want user %d's: this is no such process", file.Sys(), tt.files)
			}
			p, err := ProcInfo(h.pid)
			if err != nil || p.UID != uid || p.Dead != tt.dead || p.PPID != os.Getpid() {
				t.Errorf("%+v, %v; want user %d's, dead %v", p, err, uid, tt.dead)
			}
			all, err := Processes()
			if err != nil {
				t.Fatal(err)
			}
			p.TTY = "" // which the list leaves out
			if !slices.Contains(all, p) {
				t.Errorf("the list doesn't have it as %+v", p)
			}
			if argv, err := ProcArgs(h.pid); err != nil || len(argv) > 0 != tt.args {
				t.Errorf("%d arguments, %v; want any: %v", len(argv), err, tt.args)
			}
			if !tt.kill {
				h.answers(t)
			}
		})
	}
}
