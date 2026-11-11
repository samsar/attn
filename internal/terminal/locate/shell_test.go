package locate

import (
	"errors"
	"testing"
	"time"

	"github.com/samsar/attn/internal/platform"
)

// table is a process table keyed by pid.
type table map[int]platform.Proc

func (t table) proc(pid int) (platform.Proc, error) {
	p, ok := t[pid]
	if !ok {
		return platform.Proc{}, platform.ErrNoProcess
	}
	return p, nil
}

// A session the user's shell ran as its own job runs under that shell; one
// in a wrapper's group, or without a terminal, runs under none. The shell
// is at its prompt once its group is the terminal's foreground again, and
// not once it is gone or its pid reused.
func TestShells(t *testing.T) {
	began := time.Unix(1_800_000_000, 0)
	tty := "/dev/ttys004"
	tab := table{
		300: {PID: 300, PPID: 1, PGID: 300, TPGID: 400, TTY: tty, Start: began},   // the tab's shell, Claude in its foreground
		400: {PID: 400, PPID: 300, PGID: 400, TPGID: 400, TTY: tty},               // Claude, a job of its own
		500: {PID: 500, PPID: 300, PGID: 500, TPGID: 500, TTY: tty, Start: began}, // a wrapper script, a job of its own
		501: {PID: 501, PPID: 500, PGID: 500, TPGID: 500, TTY: tty},               // Claude in the wrapper's group
		600: {PID: 600, PPID: 1, PGID: 600},                                       // no terminal
		700: {PID: 700, PPID: 300, PGID: 700, TTY: "/dev/ttys009"},                // on another terminal
		800: {PID: 800, PPID: 800 + 1, PGID: 800, TTY: tty},                       // its parent gone
	}
	s := Shells{Proc: tab.proc}
	for _, tt := range []struct {
		pid  int
		want Shell
	}{
		{400, Shell{PID: 300, Start: began}},
		{501, Shell{}},
		{600, Shell{}},
		{700, Shell{}},
		{800, Shell{}},
	} {
		if got, err := s.Of(tt.pid); err != nil || got != tt.want {
			t.Errorf("Of(%d) = %+v, %v; want %+v", tt.pid, got, err, tt.want)
		}
	}
	if _, err := s.Of(999); !errors.Is(err, platform.ErrNoProcess) {
		t.Errorf("Of a pid none has: %v", err)
	}

	shell := Shell{PID: 300, Start: began}
	if at, err := s.AtPrompt(shell); err != nil || at {
		t.Errorf("Claude in its foreground: %v, %v", at, err)
	}
	back := tab[300]
	back.TPGID = 300
	tab[300] = back
	if at, err := s.AtPrompt(shell); err != nil || !at {
		t.Errorf("back at its prompt: %v, %v", at, err)
	}
	for _, other := range []Shell{{PID: 300, Start: began.Add(time.Second)}, {PID: 999, Start: began}, {}} {
		if at, err := s.AtPrompt(other); err != nil || at {
			t.Errorf("AtPrompt(%+v) = %v, %v; want not", other, at, err)
		}
	}
}
