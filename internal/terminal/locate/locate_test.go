package locate

import (
	"errors"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// procs is a fake process table, keyed by pid.
type procs map[int]platform.Proc

func (ps procs) read(pid int) (platform.Proc, error) {
	p, ok := ps[pid]
	if !ok {
		return platform.Proc{}, platform.ErrNoProcess
	}
	return p, nil
}

// chain returns a process table where each process is the child of the
// next, the last a child of launchd; the first, pid 100, runs on tty.
func chain(tty string, comms ...string) procs {
	ps := procs{}
	for i, comm := range comms {
		pid, ppid := 100+i, 101+i
		if i == len(comms)-1 {
			ppid = 1
		}
		ps[pid] = platform.Proc{PID: pid, PPID: ppid, Comm: comm}
	}
	p := ps[100]
	p.TTY = tty
	ps[100] = p
	return ps
}

// The process trees below match what `ps` shows for Claude Code 2.1.288 on
// macOS, where Claude's executable is named for its version.
func TestProcess(t *testing.T) {
	const tty = "/dev/ttys003"
	tests := []struct {
		name  string
		procs procs
		want  Place
	}{
		{"iTerm2", chain(tty, "2.1.288", "zsh", "login", "iTermServer-3.7.", "iTerm2"), Place{TTY: tty, App: model.TerminalITerm2}},
		{"iTerm2, restarted", chain(tty, "2.1.288", "zsh", "login", "iTermServer-3.7."), Place{TTY: tty, App: model.TerminalITerm2}},
		{"Ghostty", chain(tty, "2.1.288", "zsh", "login", "ghostty"), Place{TTY: tty, App: model.TerminalGhostty}},
		{"Rex, its server a child of launchd", chain(tty, "2.1.288", "zsh", "login", "rex"), Place{TTY: tty, App: model.TerminalRex}},
		{"tmux, started in Rex", chain(tty, "2.1.288", "zsh", "tmux", "rex"), Place{TTY: tty, App: model.TerminalTmux}},
		{"kitty", chain("/dev/pts/3", "claude", "bash", "kitty"), Place{TTY: "/dev/pts/3", App: model.TerminalKitty}},
		{"WezTerm", chain("/dev/pts/3", "claude", "bash", "wezterm-gui"), Place{TTY: "/dev/pts/3", App: model.TerminalWezTerm}},
		{"Terminal", chain(tty, "2.1.288", "zsh", "login", "Terminal"), Place{TTY: tty, App: model.TerminalApple}},
		{"VS Code", chain(tty, "2.1.288", "zsh", "Code Helper (Plu", "Electron"), Place{TTY: tty, App: model.TerminalVSCode}},
		{"tmux, its client in iTerm2", chain(tty, "2.1.288", "zsh", "tmux"), Place{TTY: tty, App: model.TerminalTmux}},
		{"tmux on Linux, its server retitled", chain("/dev/pts/3", "claude", "bash", "tmux: server"), Place{TTY: "/dev/pts/3", App: model.TerminalTmux}},
		{"something else", chain(tty, "2.1.288", "zsh", "sshd-session", "sshd"), Place{TTY: tty}},
		{"a background job", chain("", "2.1.288", "claude"), Place{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Process(100, tt.procs.read)
			if err != nil || got != tt.want {
				t.Errorf("Process = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

// A parent exiting during the walk leaves the process launchd's, with no
// app. A gone process, or an unreadable table, is an error. A looping walk
// ends.
func TestProcessEdges(t *testing.T) {
	orphaned := chain("/dev/ttys004", "2.1.288", "zsh")
	delete(orphaned, 101)
	if got, err := Process(100, orphaned.read); err != nil || got != (Place{TTY: "/dev/ttys004"}) {
		t.Errorf("parent gone: %+v, %v", got, err)
	}
	if _, err := Process(7, procs{}.read); !errors.Is(err, platform.ErrNoProcess) {
		t.Errorf("process gone: %v", err)
	}
	private := func(readable procs) func(int) (platform.Proc, error) {
		return func(pid int) (platform.Proc, error) {
			p, err := readable.read(pid)
			if errors.Is(err, platform.ErrNoProcess) {
				err = platform.ErrNotPermitted
			}
			return p, err
		}
	}
	if got, err := Process(100, private(orphaned)); err != nil || got != (Place{TTY: "/dev/ttys004"}) {
		t.Errorf("another user's parent, kept private: %+v, %v", got, err)
	}
	below := chain("/dev/pts/3", "agy", "bash", "tmux: server", "sshd")
	delete(below, 103)
	if got, err := Process(100, private(below)); err != nil || got != (Place{TTY: "/dev/pts/3", App: model.TerminalTmux}) {
		t.Errorf("tmux below such a parent: %+v, %v", got, err)
	}
	if _, err := Process(100, private(procs{})); !errors.Is(err, platform.ErrNotPermitted) {
		t.Errorf("the process itself kept private: %v", err)
	}
	broken := errors.New("sysctl failed")
	failing := func(pid int) (platform.Proc, error) {
		if pid == 100 {
			return platform.Proc{PID: 100, PPID: 101}, nil
		}
		return platform.Proc{}, broken
	}
	if _, err := Process(100, failing); !errors.Is(err, broken) {
		t.Errorf("unreadable parent: %v", err)
	}
	loop := procs{100: {PID: 100, PPID: 101, Comm: "2.1.288"}, 101: {PID: 101, PPID: 100, Comm: "zsh"}}
	if got, err := Process(100, loop.read); err != nil || got != (Place{}) {
		t.Errorf("a loop: %+v, %v", got, err)
	}
}
