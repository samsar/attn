package platform

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

func TestIsExiting(t *testing.T) {
	for _, tt := range []struct {
		name, stat string
		want       bool
	}{
		{"running", "412 (agent) S 1 412 412 34816 412 4194304 0 0", false},
		{"ended, not yet reaped", "412 (agent) Z 1 412 412 34816 412 4227084 0 0", true},
		{"ending, still marked running", "412 (agent) R 1 412 412 34816 412 4194308 0 0", true},
		{"a name like the end of its own", "412 (a) Z 1 (b) c) S 1 412 412 34816 412 4194304 0 0", false},
		{"such a name, ending", "412 (a) S 1 (b) c) R 1 412 412 34816 412 4194308 0 0", true},
		{"cut short", "412 (agent) Z 1 412", false},
		{"nothing", "", false},
	} {
		if got := isExiting([]byte(tt.stat)); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

// What can't be read of a live process says nothing of its having ended.
func TestLookErrOfALiveProcess(t *testing.T) {
	for _, tt := range []struct{ err, want error }{
		{fs.ErrPermission, ErrNotPermitted},
		{fs.ErrNotExist, fs.ErrNotExist},
	} {
		got := lookErr(os.Getpid(), tt.err)
		if !errors.Is(got, tt.want) || errors.Is(got, ErrNoProcess) {
			t.Errorf("%v: %v, want %v", tt.err, got, tt.want)
		}
	}
}
