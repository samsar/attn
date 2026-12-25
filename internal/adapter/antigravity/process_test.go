package antigravity

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/platform"
)

func TestMatches(t *testing.T) {
	for _, tt := range []struct {
		argv []string
		want bool
	}{
		{[]string{"agy"}, true},
		{[]string{"/Users/you/.local/bin/agy"}, true},
		{[]string{"/Users/you/.local/bin/agy.1798086561585268000.old"}, true},
		{[]string{"agy", "--model", "server"}, true},
		{[]string{"agy", "--conversation", convA}, true},
		{[]string{"agy", "-i", "fix the server"}, true},
		{[]string{"agy", "--prompt-interactive=mcp"}, true},
		{[]string{"agy", "-c", "--sandbox"}, true},
		{[]string{"agy", "--", "server"}, true},

		{nil, false},
		{[]string{"agy", "server", "run"}, false},
		{[]string{"agy", "--sandbox", "mcp", "list"}, false},
		{[]string{"agy", "agentview"}, false},
		{[]string{"agy", "update"}, false},
		{[]string{"agy", "version"}, false},
		{[]string{"agy", "--version"}, false},
		{[]string{"agy", "-v"}, true}, // not in agy's help, so what it does isn't known
		{[]string{"agy", "-v=2"}, true},
		{[]string{"agy", "-v", "2"}, true},
		{[]string{"agy", "--model", "m", "--help"}, false},
		{[]string{"agy", "-h"}, false},
		{[]string{"agy", "-p", "say hi"}, false},
		{[]string{"agy", "--print=say hi"}, false},
		{[]string{"agy", "--model", "m", "--prompt", "say hi"}, false},
		{[]string{"agy.old"}, false},
		{[]string{"agy.sh"}, false},
		{[]string{"agy.12x.old"}, false},
		{[]string{"agyx"}, false},
		{[]string{"imagy"}, false},
		{[]string{"vim", "agy"}, false},
	} {
		if got := New(Config{}).Matches(tt.argv); got != tt.want {
			t.Errorf("Matches(%q) = %v, want %v", tt.argv, got, tt.want)
		}
	}
}

// Its shared server is no run's own, and nothing else of agy's is one.
func TestShares(t *testing.T) {
	for argv, want := range map[string]bool{
		"/Users/you/.local/bin/agy server run":                     true,
		"agy --sandbox server start":                               true,
		"/Users/you/.local/bin/agy.1798086561585268000.old server": true,
		"agy":              false,
		"agy --server":     false, // a session on it
		"agy -i server":    false,
		"agy -p hi":        false,
		"python server.py": false,
		"opencode server":  false,
		"":                 false,
	} {
		if got := Shares(strings.Fields(argv)); got != want {
			t.Errorf("Shares(%q) = %v, want %v", argv, got, want)
		}
	}
}

func TestReadArgs(t *testing.T) {
	for _, tt := range []struct {
		argv []string
		want start
	}{
		{[]string{"agy", "--conversation", convA}, start{conversation: convA, names: 1}},
		{[]string{"agy", "--conversation=" + convA, "--model", "m"}, start{conversation: convA, names: 1}},
		{[]string{"agy", "-r", convA}, start{conversation: convA, names: 1}},
		{[]string{"agy", "--resume"}, start{names: 1}},
		{[]string{"agy", "--resume", "--sandbox"}, start{names: 1}},
		{[]string{"agy", "--conversation", "../../etc"}, start{names: 1}},
		{[]string{"agy", "-p", "hi", "--conversation", convA}, start{use: usePrint, conversation: convA, names: 1}},
		{[]string{"agy", "--continue"}, start{goesOn: true}},
		{[]string{"agy", "--server"}, start{onServer: true}},
		{[]string{"agy", "--no-server"}, start{noServer: true}},
		{[]string{"agy", "--conversation", convA, "--no-server"}, start{conversation: convA, names: 1, noServer: true}},
		{[]string{"agy", "--no-server=false"}, start{}},
		{[]string{"agy", "server", "--conversation", convA}, start{use: useServer}},
		{[]string{"agy", "-i", "server", "mcp"}, start{use: useOther}},
		{[]string{"agy", "--gemini_dir=/h", "usage", "--json"}, start{use: useOther, home: "/h"}},
		{[]string{"agy", "--gemini_dir", "/h/"}, start{home: "/h/"}},
		{[]string{"agy", "--gemini_dir"}, start{}},
		{[]string{"agy", "--gemini_dir="}, start{}},
		{[]string{"agy", "--gemini_dir=h"}, start{}},
		{[]string{"agy", "--gemini_dir=~/h"}, start{}},
		{[]string{"agy", "--gemini_dir=/h", "--gemini_dir=/i"}, start{}},
		{[]string{"agy", "-p", "--gemini_dir=/h"}, start{use: usePrint}},
		{[]string{"agy", "usage", "--gemini_dir=/h"}, start{use: useOther}},
		{[]string{"agy", "--", "--gemini_dir=/h"}, start{}},
		{[]string{"agy", "--version"}, start{use: useOther}},
		{[]string{"agy", "--conversation", convA, "-h"}, start{use: useOther, conversation: convA, names: 1}},
	} {
		if got := readArgs(tt.argv); got != tt.want {
			t.Errorf("readArgs(%q) = %+v, want %+v", tt.argv, got, tt.want)
		}
	}
}

var errFileGone = errors.New("the file it runs is gone")

// An agy is known by its process's name, cut as the kernel cuts it, or by the
// file it runs. Others whose names are only like it aren't agys.
func TestWhichProcessesAreAgys(t *testing.T) {
	for _, tt := range []struct {
		name, comm, exe string
		exeErr          error
		want            bool
	}{
		{name: "agy", comm: "agy", exe: "/opt/agy", want: true},
		{name: "one an update moved aside", comm: "agy", exe: "/opt/agy.1798086561585268000.old", want: true},
		{name: "the same, its file gone since", comm: "agy", exeErr: errFileGone, want: true},
		{name: "one started from the file moved aside, on a Mac", comm: "agy.179808656158", exe: "/opt/agy.1798086561585268000.old", want: true},
		{name: "the same on Linux", comm: "agy.17980865615", exe: "/opt/agy.1798086561585268000.old", want: true},
		{name: "a symlink of another name", comm: "gravity", exe: "/opt/agy", want: true},
		{name: "a symlink to one moved aside", comm: "gravity", exe: "/opt/agy.1798086561585268000.old", want: true},

		{name: "a copy under another name", comm: "gravity", exe: "/opt/gravity"},
		{name: "a wrapper's shell", comm: "zsh", exe: "/bin/zsh"},
		{name: "a name that begins so", comm: "agy.12", exe: "/opt/agy.12"},
		{name: "a backup of it", comm: "agy.bak", exe: "/opt/agy.bak"},
		{name: "a file of another's", comm: "x", exe: "/opt/agy.d/x"},
		{name: "one whose file is gone", comm: "x", exeErr: errFileGone},
		{name: "one that can't be looked at", comm: "x", exeErr: platform.ErrNotPermitted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p := w.agy(100)
				p.Comm, p.exe, p.exeErr = tt.comm, tt.exe, tt.exeErr
				for range 2 {
					if got := len(w.look().Runs) == 1; got != tt.want {
						t.Errorf("shown = %v, want %v", got, tt.want)
					}
				}
			})
		})
	}
}

// A look at a process's program can fail only because it was starting another,
// so it is asked again, a few times, and a known agy hasn't ended for it.
func TestAProgramThatCantBeTold(t *testing.T) {
	for _, tt := range []struct{ fails, asked, runs int }{{2, 3, 1}, {6, programLooks, 0}} {
		inWorld(t, func(t *testing.T, w *world) {
			asked := 0
			w.cfg.ProcExe = func(int) (string, error) {
				if asked++; asked <= tt.fails {
					return "", errFileGone
				}
				return "/opt/agy", nil
			}
			w.restart()
			w.agy(100).Comm = "gravity"
			for range 5 {
				w.look()
			}
			if n := len(w.look().Runs); n != tt.runs || asked != tt.asked {
				t.Errorf("failing %d times: %d runs after asking %d times, want %d after %d", tt.fails, n, asked, tt.runs, tt.asked)
			}
		})
	}
	// One that is gone at the look, or answers late, is no program that can't be
	// told.
	inWorld(t, func(t *testing.T, w *world) {
		var err error
		slow := time.Duration(0)
		w.cfg.ProcExe = func(int) (string, error) {
			answer := err
			time.Sleep(slow)
			return "/opt/agy", answer
		}
		w.restart()
		w.agy(100).Comm = "gravity"
		for range 2 * programLooks {
			err = platform.ErrNoProcess
			w.look()
			err, slow = nil, 2*lookLimit
			w.look()
			slow = 0
			time.Sleep(2 * lookLimit)
		}
		if n := len(w.look().Runs); n != 1 {
			t.Errorf("%d runs once it can be told, want 1", n)
		}
	})
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.look()
		p.Comm, p.exeErr = "gravity", errFileGone
		for range 2 * programLooks {
			if n := len(w.look().Runs); n != 1 {
				t.Fatal("a known agy ended because its program couldn't be told")
			}
		}
	})
}

// Only an agy with a session in a terminal of the user's is a run.
func TestWhichAgysAreRuns(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100)
		w.agy(101, "--model", "m", "-i", "go on")
		w.agy(102, "-p", "say hi")
		w.agy(103, "mcp", "list")
		w.agy(104).UID = testUID + 1
		w.agy(105, "acp").TTY = ""
		obs := w.look()
		pids := make([]int, 0, len(obs.Runs))
		for _, r := range obs.Runs {
			pids = append(pids, r.PID)
		}
		if slices.Sort(pids); !slices.Equal(pids, []int{100, 101}) || obs.Ignored != 3 || obs.Skipped != 0 {
			t.Errorf("runs %v, %d ignored and %d skipped, want 100 and 101, 3 and 0", pids, obs.Ignored, obs.Skipped)
		}
		if obs.Path != "/opt/agy" {
			t.Errorf("path %q", obs.Path)
		}
	})
}

// A process is asked once which file it runs, for as long as it keeps its name.
func TestAProgramIsAskedOnce(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		asked := 0
		w.cfg.ProcExe = func(pid int) (string, error) { asked++; return w.exeOf(pid) }
		w.restart()
		p := w.agy(100)
		p.Comm, p.exe = "zsh", "/bin/zsh"
		w.look()
		w.look()
		if asked != 1 {
			t.Errorf("asked %d times, want once", asked)
		}
		// The shell runs agy in its own place.
		p.Comm, p.exe = "gravity", "/opt/agy"
		if n := len(w.look().Runs); n != 1 || asked != 2 {
			t.Errorf("%d runs after asking %d times, want 1 after 2", n, asked)
		}
	})
}

// Before a command of agy's runs, its process is a copy of agy. One that stays
// is an agy of its own.
func TestAnAgyOfAnAgys(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100, "--conversation", convA)
		itself := w.agy(103)
		itself.PPID = 100
		if n := len(w.look().Runs); n != 1 {
			t.Fatalf("%d runs with one it runs as it starts, want 1", n)
		}
		w.end(103)
		copied := w.agy(101, "--conversation", convA)
		copied.PPID = 100
		if n := len(w.look().Runs); n != 1 {
			t.Fatalf("%d runs with a copy, want 1", n)
		}
		copied.Comm, copied.argv, copied.exe = "sh", []string{"sh", "-c", "sleep 9"}, "/bin/sh"
		if n := len(w.look().Runs); n != 1 {
			t.Fatalf("%d runs once it runs a command, want 1", n)
		}
		stays := w.agy(102, "--conversation", convA)
		stays.PPID = 100
		w.look()
		if n := len(w.look().Runs); n != 2 {
			t.Errorf("%d runs with one that stays, want 2", n)
		}
	})
}

// An agy whose command line can't be read is counted, and shown once it can.
func TestAnUnreadableCommandLine(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100)
		p.argsErr = errors.New("no such luck")
		for range 3 {
			if obs := w.look(); len(obs.Runs) != 0 || obs.Skipped != 1 {
				t.Fatalf("%d runs, %d skipped; want 0 and 1", len(obs.Runs), obs.Skipped)
			}
		}
		if log := w.log.String(); strings.Count(log, "level=WARN") != 1 || !strings.Contains(log, `msg="attn can't look at every agy that runs" err="no such luck" pid=100`) {
			t.Errorf("the log doesn't say why, once:\n%s", log)
		}
		p.argsErr = nil
		if n := len(w.look().Runs); n != 1 {
			t.Fatalf("%d runs once it can be read, want 1", n)
		}
		p.argsErr = errors.New("no such luck")
		if n := len(w.look().Runs); n != 1 {
			t.Errorf("%d runs where it can't be read again, want 1", n)
		}
	})
}

// A command line that comes back empty, as Linux gives that of a process whose
// first thread has ended, doesn't replace the one read before.
func TestAnEmptyCommandLine(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100, "--conversation", convA)
		for range 2 {
			wantSaying(t, w, "its conversation named", map[int]string{100: saysUnheld})
			p.argv = nil
		}
	})
}

// An agy that starts or ends has an empty command line for a moment on Linux, as each
// `agy --version` of attn's does. It is counted only if it still has at the next look,
// by which the log says why. One that can be read by then is shown at once.
func TestAnEmptyCommandLineThatPasses(t *testing.T) {
	const stays = "its command line reads as empty"
	empty := func(p *proc) { p.argv = nil }
	ends := func(p *proc) { p.w.end(p.PID) }
	starts := func(p *proc) { p.argv = []string{"agy"} }
	fails := func(p *proc) { p.argsErr = errors.New("no such luck") }
	for _, tt := range []struct {
		name  string
		looks []func(p *proc) // what comes of it before each
		want  string          // runs and skipped at each
		why   string          // in the log from the second look on
	}{
		{"one that ends", []func(*proc){empty, ends, nil}, "0+0 0+0 0+0", ""},
		{"one that starts", []func(*proc){empty, starts, nil}, "0+0 1+0 1+0", ""},
		{"one that another starts", []func(*proc){func(p *proc) { p.PPID, p.argv = 200, nil }, starts, nil}, "0+0 1+0 1+0", ""},
		{"one of another's that ends", []func(*proc){func(p *proc) { p.PPID = 200 }, empty, ends}, "0+0 0+0 0+0", ""},
		{"one that stays so", []func(*proc){empty, nil, nil}, "0+0 0+1 0+1", stays},
		{"one that stays so, and starts", []func(*proc){empty, nil, starts}, "0+0 0+1 1+0", stays},
		{"one that can't be read then", []func(*proc){empty, fails, nil}, "0+0 0+1 0+1", "no such luck"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.agy(200)
				w.look()
				p := w.agy(100)
				var got []string
				for i, comes := range tt.looks {
					if comes != nil {
						comes(p)
					}
					obs := w.look()
					got = append(got, fmt.Sprintf("%d+%d", len(obs.Runs)-1, obs.Skipped))
					said := strings.Contains(w.log.String(), fmt.Sprintf(`msg="attn can't look at every agy that runs" err=%q pid=100`, tt.why))
					if warned := strings.Contains(w.log.String(), "every agy that runs"); said != (tt.why != "" && i > 0) || warned != said {
						t.Errorf("look %d: the log says why: %t, and warns: %t", i+1, said, warned)
					}
				}
				if got := strings.Join(got, " "); got != tt.want {
					t.Errorf("runs and skipped are %s, want %s", got, tt.want)
				}
			})
		})
	}
}

// Several that start or end one after another, each empty at one look alone, are nothing
// to count or to log, and the one after them that stays so is logged by its own pid.
func TestEmptyCommandLinesOneAfterAnother(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		for i, pid := range []int{100, 200, 300} {
			w.agy(pid).argv = nil
			if obs := w.look(); obs.Skipped != 0 || strings.Contains(w.log.String(), "level=WARN") {
				t.Errorf("look %d: %d skipped, want none and no warning:\n%s", i+1, obs.Skipped, &w.log)
			}
			if pid != 300 {
				w.end(pid)
			}
		}
		for range 2 {
			if n := w.look().Skipped; n != 1 {
				t.Errorf("%d skipped once one stays so, want 1", n)
			}
		}
		if log := w.log.String(); strings.Count(log, "level=WARN") != 1 || !strings.Contains(log, `err="its command line reads as empty" pid=300`) {
			t.Errorf("the log doesn't name that one, once:\n%s", log)
		}
	})
}

// One whose command line reads as empty can be on any conversation, at its first look
// too. So once a second agy has been on an agent's, a reply beside such a one can be that
// one's, and the agent's steps say what it does only from its next reply on.
func TestAReplyBesideAnEmptyCommandLine(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w)
		var turns []written
		replies := func() {
			w.pass(time.Second)
			n := len(turns)
			turns = append(turns, at(w.now, n, stepPrompt, statusDone), at(w.now, n+1, stepReply, statusDone))
			w.steps(convA, turns...)
		}
		replies()
		w.summary(convA, row{status: summaryIdle})
		w.agy(200, "--conversation", convA).holds(convA)
		wantSaying(t, w, "with a second", map[int]string{100: saysShared, 200: saysShared})
		w.end(200)
		w.look()
		wantSaying(t, w, "once that has gone", map[int]string{100: saysLeft})
		replies()
		w.agy(300).argv = nil
		wantSaying(t, w, "a reply as another starts or ends", map[int]string{100: saysLeft})
		w.end(300)
		wantSaying(t, w, "once that has gone too", map[int]string{100: saysLeft})
		replies()
		wantSaying(t, w, "after the next reply", map[int]string{100: saysDone})
	})
}

// An agy that has ended and that its parent hasn't collected keeps its name and its
// terminal. One attn never saw is no run, nor the shared server for want of a terminal,
// which would leave unknown what each other agy does. One it knew has ended.
func TestADeadAgy(t *testing.T) {
	for _, tt := range []struct {
		name string
		args error // what its command line, which is gone, reads as
	}{{"on Linux", nil}, {"on macOS", platform.ErrNoProcess}} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				dies := func(p *proc) {
					p.Dead, p.argv, p.argsErr, p.openErr, p.exeErr = true, nil, tt.args, platform.ErrNoProcess, platform.ErrNoProcess
				}
				dies(w.agy(100))
				dies(w.agy(101))
				w.procs[101].TTY = ""
				w.agy(200)
				for range 3 {
					wantSaying(t, w, "beside two that attn never saw alive", map[int]string{200: saysDone})
					if obs := w.look(); obs.Ignored != 0 || obs.Skipped != 0 {
						t.Errorf("%d ignored and %d skipped, want none", obs.Ignored, obs.Skipped)
					}
				}
				dies(w.procs[200])
				for range 3 {
					if obs := w.look(); len(obs.Runs)+obs.Ignored+obs.Skipped != 0 {
						t.Errorf("dead itself: %d runs, %d ignored and %d skipped, want none", len(obs.Runs), obs.Ignored, obs.Skipped)
					}
				}
			})
		})
	}
}

// An agy that attn never saw, whose command line reads as empty, as Linux gives that of
// one that is ending or whose first thread has ended, is one that couldn't be read. It
// is counted, and no second agy for the others, nor the shared server for want of a
// terminal: what they do is known as before.
func TestAnEmptyCommandLineOfOneNeverSeen(t *testing.T) {
	for _, tty := range []string{"/dev/ttys300", ""} {
		t.Run("in "+cmp.Or(tty, "no terminal"), func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				onTurn(w, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
				w.agy(200)
				others := map[int]string{100: saysApproval, 200: saysDone}
				wantSaying(t, w, "alone", others)
				p := w.agy(300)
				p.TTY, p.argv, p.openErr, p.exeErr = tty, nil, platform.ErrNoProcess, platform.ErrNoProcess
				for range 3 {
					w.pass(opensWithin)
					wantSaying(t, w, "beside it", others)
					if obs := w.look(); obs.Skipped != 1 || obs.Ignored != 0 {
						t.Errorf("%d skipped and %d ignored, want 1 and 0", obs.Skipped, obs.Ignored)
					}
				}
				w.end(300)
				w.look()
				if wantSaying(t, w, "once it has gone", others); w.look().Skipped != 0 {
					t.Error("it is counted still")
				}
			})
		})
	}
}

// A process of yours that keeps itself private, as ssh-agent does, is asked a few times
// for its program, and is in no count and nobody's way.
func TestAPrivateProcess(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		asked := 0
		w.cfg.ProcExe = func(pid int) (string, error) {
			if pid == 300 {
				asked++
			}
			return w.exeOf(pid)
		}
		w.restart()
		onTurn(w, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
		w.agy(200)
		p := w.agy(300)
		p.Comm, p.argv, p.openErr, p.exeErr = "ssh-agent", []string{"ssh-agent"}, platform.ErrNotPermitted, platform.ErrNotPermitted
		for range 2 * programLooks {
			w.pass(opensWithin)
			wantSaying(t, w, "beside it", map[int]string{100: saysApproval, 200: saysDone})
			if obs := w.look(); obs.Skipped != 0 || obs.Ignored != 0 {
				t.Errorf("%d skipped and %d ignored, want none", obs.Skipped, obs.Ignored)
			}
		}
		if asked != programLooks {
			t.Errorf("asked %d times which program it is, want %d", asked, programLooks)
		}
	})
}
