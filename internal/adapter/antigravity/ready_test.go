package antigravity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/terminal/locate"
)

// kept makes the conversations of ids, as agy keeps them.
func (w *world) kept(ids ...string) {
	w.t.Helper()
	for _, id := range ids {
		w.makeDB(stepsDir+"/"+id+stepsEnd, "conversation-1.6.4.sql")
	}
}

// ready is how long a resume of convA took to be told something, and what. A wait without
// an end is cut short, for its test to say so.
func (w *world) ready(ctx context.Context) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	began := time.Now()
	err := w.a.Ready(ctx, node.RunSpec{ID: "r-1", Harness: ID, Resume: convA})
	return time.Since(began), err
}

// inOrder lists the processes by their numbers, for what goes by the first of them.
func (w *world) inOrder() ([]platform.Proc, error) {
	listed, err := w.processes()
	slices.SortFunc(listed, func(a, b platform.Proc) int { return cmp.Compare(a.PID, b.PID) })
	return listed, err
}

const (
	inUse   = "its conversation is open in another process: "
	maybeIn = "its conversation may be open in another process: "
)

// A conversation is resumed only while no agy of yours has it, whatever kind that is and
// whichever sign of it there is. The refusal says where it is, and nothing by which you
// could open it a second time.
func TestReady(t *testing.T) {
	for _, tt := range []struct {
		name string
		has  func(w *world)
		want string // "" where it can be resumed
	}{
		{"nothing runs", func(*world) {}, ""},
		{"an agy on another", func(w *world) { w.agy(100).holds(convB) }, ""},
		{"an agy on none", func(w *world) { w.agy(100) }, ""},
		{"one with its lock", func(w *world) { w.agy(100).holds(convA) }, inUse + "in Ghostty (ttys100), in /work"},
		{"one with its database alone", func(w *world) { w.agy(100).opens(convA) }, inUse + "in Ghostty (ttys100), in /work"},
		{"one that says it shows it", func(w *world) { w.agy(100).shows(convA) }, inUse + "in Ghostty (ttys100), in /work"},
		{"one told to open it, which it hasn't yet", func(w *world) { w.agy(100, "--conversation", convA) }, inUse + "in Ghostty (ttys100), in /work"},
		{"one told to open it that is on another since", func(w *world) { w.agy(100, "--conversation", convA).holds(convB) }, ""},
		{"one that left it", func(w *world) { w.agy(100).holds(convA).holds(convB) }, ""},
		{"one on it as a subagent's", func(w *world) { w.agy(100).holds(convB).opens(convA) }, inUse + "in Ghostty (ttys100), in /work"},
		{"one that answers one prompt", func(w *world) { w.agy(100, "-p", "go on", "--conversation", convA).opens(convA).TTY = "" }, inUse + "in an agy that answers one prompt (process 100), in /work"},
		{"the shared server", func(w *world) { w.agy(100, "server", "run").holds(convA).TTY = "" }, inUse + "in Antigravity's shared server"},
		{"one with no terminal", func(w *world) { w.agy(100).holds(convA).TTY = "" }, inUse + "in an agy with no terminal, perhaps Antigravity's shared server (process 100), in /work"},
		{"a window on the shared server", func(w *world) { w.agy(100, "--server", "--conversation", convA) }, inUse + "in Ghostty (ttys100), in /work"},
		{"one under another name", func(w *world) { p := w.agy(100).holds(convA); p.Comm = "node" }, inUse + "in Ghostty (ttys100), in /work"},
		{"one whose program can't be told", func(w *world) {
			p := w.agy(100).holds(convA)
			p.Comm, p.exeErr = "node", errors.New("no such luck")
		}, inUse + "in Ghostty (ttys100), in /work"},
		{"another program that has it open", func(w *world) {
			p := w.agy(100).holds(convA)
			p.Comm, p.exe, p.argv = "less", "/usr/bin/less", []string{"less"}
		}, ""},
		{"another user's", func(w *world) { w.agy(100).holds(convA).UID++ }, ""},
		{"one that has ended and isn't collected", func(w *world) { w.agy(100).holds(convA).Dead = true }, ""},
		{"one that says its version", func(w *world) { w.agy(100, "--version").holds(convA) }, ""},
		{"a command of agy's", func(w *world) { w.agy(100, "mcp", "--conversation", convA) }, ""},
		{"a command of agy's with its lock", func(w *world) { w.agy(100, "remote-control").holds(convA) }, inUse + "in Ghostty (ttys100), in /work"},
		{"a command of agy's with its database, and no terminal", func(w *world) { w.agy(100, "acp").opens(convA).TTY = "" }, inUse + "in an agy with no terminal (process 100), in /work"},
		{"a command of agy's on another", func(w *world) { w.agy(100, "agent", "--conversation", convA).holds(convB) }, ""},
		{"a command of agy's that goes on with the last one", func(w *world) { w.agy(100, "-c", "mic-serve") }, ""},
		{"one of another home", func(w *world) { w.agy(100, "--gemini_dir", w.t.TempDir(), "--conversation", convA) }, ""},
		{"one that goes on with the last one, just started", func(w *world) { w.agy(100, "-c") }, maybeIn + "an agy told to go on with its last one has just started in Ghostty (ttys100), in /work"},
		{"one that went on with another", func(w *world) { w.agy(100, "-c").holds(convB) }, ""},
		{"one that goes on with the last one, and hasn't for long", func(w *world) { w.agy(100, "-c"); w.pass(opensWithin) }, ""},
		{"one that is ending and still has its lock", func(w *world) { w.agy(100).holds(convA).ends() }, maybeIn + "an agy that has it is ending in Ghostty (ttys100), in /work"},
		{"one that is ending and let it go", func(w *world) { w.agy(100).holds(convA).ends().closes(convA) }, ""},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			w.kept(convA, convB)
			tt.has(w)
			took, err := w.ready(t.Context())
			if got := reason(err); got != tt.want || took != 0 {
				t.Errorf("%s: %q after %s, want %q at once", tt.name, got, took, tt.want)
			}
			if tt.want != "" && errors.Is(err, node.ErrInUse) == errors.Is(err, node.ErrMayBeInUse) || errors.Is(err, node.ErrCantStart) {
				t.Errorf("%s: the wrong error: %v", tt.name, err)
			}
			if strings.Contains(reason(err)+w.log.String(), convA) || strings.Contains(reason(err), "--") {
				t.Errorf("%s: it names the conversation or an option: %v\n%s", tt.name, err, w.log.String())
			}
			// It leaves what the looks at the agys that run go by as it was.
			if len(w.a.agys)+len(w.a.ran)+len(w.a.logs)+len(w.a.passing) != 0 {
				t.Errorf("%s: it left something behind: %d agys, %d programs", tt.name, len(w.a.agys), len(w.a.ran))
			}
		})
	}
}

func reason(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// A conversation that is gone isn't resumed: agy would begin another without a word. And
// a start with none to resume looks at nothing.
func TestReadyWithNoConversation(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100).holds(convB)
		if _, err := w.ready(t.Context()); !errors.Is(err, node.ErrNoConversation) || strings.Contains(err.Error(), convA) {
			t.Errorf("one that is gone: %v", err)
		}
		w.listErr = errors.New("asked")
		if err := w.a.Ready(t.Context(), node.RunSpec{ID: "r-1", Harness: ID}); err != nil {
			t.Errorf("a start afresh: %v", err)
		}
	})
}

// What says a conversation is open can be far into a log.
func TestReadyReadsALogToItsEnd(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.kept(convA)
		p := w.agy(100, "--conversation", convB)
		w.write(p.log, strings.Repeat(strings.Repeat("x", 1023)+"\n", 2*maxLogRead>>10))
		p.shows(convA)
		if _, err := w.ready(t.Context()); !errors.Is(err, node.ErrInUse) {
			t.Errorf("shown after %d MB: %v", 2*maxLogRead>>20, err)
		}
	})
}

// A look that failed isn't one that found nobody: it is made once more, or on for a while
// where nothing answered, and then the resume is refused in words of its own, which say so. An agy that was found counts
// whatever else couldn't be looked at, and one that has ended meanwhile is none. The
// words name the agy that couldn't be, as far as attn knows it, for you to end where it
// never can be.
func TestReadyWhereItCantLook(t *testing.T) {
	const (
		cant    = maybeIn + "attn couldn't look at the agy in Ghostty (ttys100), which you can end if this goes on"
		nowhere = maybeIn + "attn couldn't look at an agy (process 100), which you can end if this goes on"
		cantAny = maybeIn + "attn couldn't read which processes run"
	)
	failed := errors.New("no such luck")
	for _, tt := range []struct {
		name  string
		does  func(w *world, p *proc)
		mends bool // before the second look
		want  string
	}{
		{"its open files", func(_ *world, p *proc) { p.openErr = failed }, false, cant},
		{"its log", func(w *world, p *proc) {
			if err := os.Chmod(p.log, 0); err != nil {
				w.t.Fatal(err)
			}
		}, false, cant},
		{"its open files, once", func(_ *world, p *proc) { p.openErr = failed }, true, ""},
		{"its command line", func(_ *world, p *proc) { p.argsErr = failed }, false, cant},
		{"its command line, and it has no terminal", func(_ *world, p *proc) { p.argsErr, p.TTY = failed, "" }, false, nowhere},
		{"its command line, and its terminal", func(_ *world, p *proc) { p.argsErr, p.placeErr = failed, failed }, false, nowhere},
		{"two of them", func(w *world, p *proc) { p.argsErr, w.agy(200).argsErr = failed, failed }, false, cant},
		{"the list of processes", func(w *world, _ *proc) { w.listErr = failed }, false, cantAny},
		{"the list of processes, once", func(w *world, _ *proc) { w.listErr = failed }, true, ""},
		{"files that don't answer", func(_ *world, p *proc) {
			p.hang = make(chan struct{})
			time.AfterFunc(time.Hour, func() { close(p.hang) })
		}, false, cant},
		{"agy's folder", func(w *world, _ *proc) { w.statErr = failed }, false, maybeIn + "attn couldn't look at what Antigravity keeps of it"},
		{"one, and another has it", func(w *world, p *proc) { p.openErr = failed; w.agy(200).holds(convA) }, false, inUse + "in Ghostty (ttys200), in /work"},
		{"a command of agy's", func(_ *world, p *proc) { p.argv, p.openErr = []string{"agy", "acp"}, failed }, false, ""},
		{"one whose first thread has ended, on Linux", func(_ *world, p *proc) {
			p.argv, p.openErr, p.exeErr = nil, platform.ErrNoProcess, platform.ErrNoProcess
		}, false, cant},
		{"another program, which keeps itself private", func(_ *world, p *proc) {
			p.Comm, p.argv, p.openErr, p.exeErr = "ssh-agent", []string{"ssh-agent"}, platform.ErrNotPermitted, platform.ErrNotPermitted
		}, false, ""},
		{"its command line, which reads as empty", func(_ *world, p *proc) { p.argv = nil }, false, cant},
		{"one that ends as it looks", func(w *world, _ *proc) { w.onListed = func() { w.end(100) } }, false, ""},
		{"one whose pid is another's as it looks", func(w *world, p *proc) {
			w.onListed = func() { p.openErr, p.Start = failed, p.Start.Add(time.Hour) }
		}, false, ""},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			w.kept(convA)
			w.cfg.Processes = w.inOrder
			w.restart()
			p := w.agy(100).holds(convB)
			tt.does(w, p)
			if tt.mends {
				looks := 0
				w.cfg.Processes = func() ([]platform.Proc, error) {
					if looks++; looks == 2 {
						w.listErr, p.openErr = nil, nil
					}
					return w.inOrder()
				}
				w.restart()
			}
			took, err := w.ready(t.Context())
			most := 2 * readyPace
			if p.hang != nil || p.argv == nil {
				most += readyWithin + lookLimit
			}
			if got := reason(err); got != tt.want || took > most {
				t.Errorf("%s: %q after %s, want %q within %s", tt.name, got, took, tt.want, most)
			}
			if (tt.want == cant || tt.want == nowhere || tt.want == cantAny) && (!errors.Is(err, node.ErrMayBeInUse) || !strings.Contains(w.log.String(), "can't tell whether another agy has it")) {
				t.Errorf("%s: %v; the log:\n%s", tt.name, err, w.log.String())
			}
			if strings.Contains(w.log.String(), convA) || strings.Contains(w.log.String(), w.home) {
				t.Errorf("%s: the log names a file:\n%s", tt.name, w.log.String())
			}
			time.Sleep(time.Hour) // so that no call is left out
		})
	}
}

// On Linux the command line of an agy that is only starting reads as empty for a moment,
// before it has opened anything. The look is made again, and tells then which
// conversation that one was told to open. One whose is empty as it has ended is none,
// and needs no other look.
func TestReadyBesideAnEmptyCommandLine(t *testing.T) {
	for _, tt := range []struct {
		name, opens string
		ended       bool
		looks       int
		want        string
	}{
		{"one that starts on this conversation", convA, false, 2, inUse + "in Ghostty (ttys100), in /work"},
		{"one that starts on another", convB, false, 2, ""},
		{"one that has ended since it was listed", convA, true, 1, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.kept(convA, convB)
				p := w.agy(100, "--conversation", tt.opens)
				looks, argv := 0, p.argv
				p.argv = nil
				w.onListed = func() { p.Dead = tt.ended }
				w.cfg.Processes = func() ([]platform.Proc, error) {
					if looks++; looks == 2 {
						p.argv = argv
					}
					return w.processes()
				}
				w.restart()
				if took, err := w.ready(t.Context()); reason(err) != tt.want || looks != tt.looks {
					t.Errorf("%q after %s and %d looks, want %q after %d", reason(err), took, looks, tt.want, tt.looks)
				}
			})
		})
	}
}

// An empty command line that passes costs a resume time, and nothing else, however slowly
// an agy starts or ends, and though another's is empty by then. One that stays empty
// refuses it.
func TestReadyWaitsForACommandLine(t *testing.T) {
	const cant = maybeIn + "attn couldn't look at the agy in Ghostty (ttys100), which you can end if this goes on"
	for _, tt := range []struct {
		name  string
		opens string
		until []time.Duration // when each agy in turn has one, the next empty from then on
		want  string
	}{
		{"for 0.7 s", convB, []time.Duration{700 * time.Millisecond}, ""},
		{"for 1.7 s", convB, []time.Duration{1700 * time.Millisecond}, ""},
		{"one after another", convB, []time.Duration{600 * time.Millisecond, 1200 * time.Millisecond, 1800 * time.Millisecond}, ""},
		{"for 1.7 s, on this conversation", convA, []time.Duration{1700 * time.Millisecond}, inUse + "in Ghostty (ttys100), in /work"},
		{"for good", convB, []time.Duration{time.Hour}, cant},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.kept(convA, convB)
				began, agys, argv := time.Now(), make([]*proc, len(tt.until)), []string(nil)
				for i := range agys {
					agys[i] = w.agy(100+i, "--conversation", tt.opens)
					argv = agys[i].argv
				}
				w.cfg.Processes = func() ([]platform.Proc, error) {
					from := time.Duration(0)
					for i, until := range tt.until {
						agys[i].argv = argv
						if now := time.Since(began); now >= from && now < until {
							agys[i].argv = nil
						}
						from = until
					}
					return w.processes()
				}
				w.restart()
				last := min(tt.until[len(tt.until)-1], readyWithin)
				if took, err := w.ready(t.Context()); reason(err) != tt.want || took < last || took > last+2*readyPace {
					t.Errorf("%q after %s, want %q after %s", reason(err), took, tt.want, last)
				}
			})
		})
	}
}

// What answers late, as on a Mac with much to do, is asked again for a while, whether
// that is an agy's files or the conversation's own. The while is counted from the call:
// resumes that wait behind one agy that never answers don't each take it anew.
func TestReadyAsksAgain(t *testing.T) {
	const (
		cant = maybeIn + "attn couldn't look at the agy in Ghostty (ttys100), which you can end if this goes on"
		gone = maybeIn + "attn couldn't look at what Antigravity keeps of it"
	)
	for _, tt := range []struct {
		name    string
		answers time.Duration // the first call
		file    bool          // it is the one about the conversation's file
		want    string
	}{
		{"an agy, after 0.7 s", 700 * time.Millisecond, false, ""},
		{"an agy, after 1.7 s", 1700 * time.Millisecond, false, ""},
		{"an agy, never", time.Hour, false, cant},
		{"the file, after 0.7 s", 700 * time.Millisecond, true, ""},
		{"the file, after 1.7 s", 1700 * time.Millisecond, true, ""},
		{"the file, never", time.Hour, true, gone},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			w.kept(convA)
			p, hang := w.agy(100).holds(convB), make(chan struct{})
			if tt.file {
				w.statHang = hang
			} else {
				p.hang = hang
			}
			time.AfterFunc(tt.answers, func() { close(hang) })
			var wg sync.WaitGroup
			for range 3 {
				wg.Go(func() {
					took, err := w.ready(t.Context())
					if most := readyWithin + lookLimit + 3*2*readyPace; reason(err) != tt.want || took > most || tt.want == "" && took < tt.answers {
						t.Errorf("%s: %q after %s, want %q within %s", tt.name, reason(err), took, tt.want, most)
					}
				})
			}
			wg.Wait()
			time.Sleep(time.Hour) // so that no call is left out
		})
	}
}

// An agy with another home, told to open that home's conversation of the same id, keeps none
// from being resumed here, though a look of the board's asks which home it is just then.
func TestReadyAsTheBoardAsksWhichHome(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.kept(convA)
		home, asked, answer := w.t.TempDir(), 0, make(chan struct{})
		w.agy(100, "--gemini_dir", home, "--conversation", convA)
		w.onStat = func(path string) error {
			if path == home {
				if asked++; asked == 1 {
					<-answer
				}
			}
			return nil
		}
		looked := make(chan error, 1)
		go func() {
			_, err := w.a.Observe(t.Context())
			looked <- err
		}()
		synctest.Wait()
		if asked != 1 {
			t.Fatalf("the board's look asked %d times, want it to be asking", asked)
		}
		if took, err := w.ready(t.Context()); err != nil || took != 0 {
			t.Errorf("%v after %s, want it resumed at once", err, took)
		}
		close(answer)
		if err := <-looked; err != nil {
			t.Error(err)
		}
	})
}

// Agys that hang keep attn from asking about others, and a healthy one isn't named for it.
// Once they have ended nothing of theirs is in the way of a resume, though what attn asked
// about them is still out.
func TestReadyBesideManyThatHang(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.kept(convA)
		over := false // they have ended
		w.cfg.Processes = func() ([]platform.Proc, error) {
			if over {
				return nil, nil
			}
			return w.inOrder()
		}
		w.restart()
		hang := make(chan struct{})
		w.agy(50).holds(convB)
		for pid := 100; pid < 100+maxStuck; pid++ {
			w.agy(pid).hang = hang
		}
		w.agy(200).holds(convC)
		const want = maybeIn + "attn couldn't look at the agy in Ghostty (ttys100), which you can end if this goes on"
		for range 3 {
			if _, err := w.ready(t.Context()); reason(err) != want {
				t.Errorf("beside %d that hang: %q, want %q", maxStuck, reason(err), want)
			}
		}
		over = true
		if took, err := w.ready(t.Context()); err != nil || took != 0 {
			t.Errorf("once they have ended: %v after %s", err, took)
		}
		close(hang)
		time.Sleep(time.Hour) // so that no call is left out
	})
}

// An agy that attn itself has ended can have its conversation a moment longer: a resume
// waits for it, as long as one may take to exit, and only then refuses. It waits for no
// other, not for one beside it either.
func TestReadyWaitsForAnAgyAttnEnded(t *testing.T) {
	const late = maybeIn + "the agy that attn ended there hasn't exited yet"
	for _, tt := range []struct {
		name   string
		ended  func(w *world)
		exits  time.Duration // when all that attn ended have; 0 for never
		within time.Duration // of the caller's own time
		want   string
		took   time.Duration
	}{
		{name: "it exits", exits: 2 * time.Second, took: 2 * time.Second},
		{name: "it doesn't", want: late, took: 5 * time.Second},
		{name: "the caller has less time", within: time.Second, want: maybeIn + "attn couldn't look at the agy in Ghostty (ttys100), which you can end if this goes on", took: time.Second},
		{name: "another has it too", ended: func(w *world) { w.agy(200).holds(convA) }, want: inUse + "in Ghostty (ttys200), in /work"},
		{name: "another has it too, listed first", ended: func(w *world) { w.agy(50).holds(convA) }, want: inUse + "in Ghostty (ttys050), in /work"},
		{name: "what it started has it", ended: func(w *world) {
			w.end(100)
			w.agy(101).holds(convA).PPID = 100
		}, exits: 2 * time.Second, took: 2 * time.Second},
		{name: "another has its pid since", ended: func(w *world) {
			w.pass(time.Second)
			w.agy(100).holds(convA)
		}, want: inUse + "in Ghostty (ttys100), in /work"},
		{name: "it is long past", ended: func(w *world) { w.pass(5 * time.Second) }, want: late},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			began := time.Now()
			w.kept(convA)
			w.agy(100, "--conversation", convA).holds(convA)
			w.cfg.Now = func() time.Time { return w.now.Add(time.Since(began)) }
			w.cfg.Processes = func() ([]platform.Proc, error) {
				if tt.exits > 0 && time.Since(began) >= tt.exits {
					w.end(100)
					w.end(101)
				}
				return w.inOrder()
			}
			w.restart()
			w.a.Ends(90, 100)
			if tt.ended != nil {
				tt.ended(w)
			}
			ctx := t.Context()
			if tt.within > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.within)
				defer cancel()
			}
			took, err := w.ready(ctx)
			if got := reason(err); got != tt.want || took < tt.took || took > tt.took+2*readyPace {
				t.Errorf("%s: %q after %s, want %q after %s", tt.name, got, took, tt.want, tt.took)
			}
		})
	}
}

// An agy of the kind attn starts with no terminal is on its way out, whoever ended it:
// Linux takes its terminal as its tmux goes, and a node begun since knows nothing of it.
// It is waited for from when the resume was asked for, and refused by its process where it stays. No
// other in no terminal is, the shared server above all.
func TestReadyWaitsForAnAgyThatLostItsTerminal(t *testing.T) {
	const stays = inUse + "in an agy with no terminal (process 100), in /work"
	for _, tt := range []struct {
		name  string
		args  []string
		does  func(w *world, p *proc)
		exits time.Duration // 0 for never
		want  string
		took  time.Duration
	}{
		{name: "it exits", args: []string{noServer}, exits: 2 * time.Second, took: 2 * time.Second},
		{name: "it has let the conversation go", args: []string{noServer}, does: func(_ *world, p *proc) { p.ends().closes(convA) }},
		{name: "it was resumed there", args: []string{"--conversation", convA, noServer}, exits: time.Second, took: time.Second},
		{name: "it stays", args: []string{noServer}, want: stays, took: 5 * time.Second},
		{name: "it stays, and says that it ends", args: []string{noServer}, does: func(_ *world, p *proc) { p.ends() },
			want: maybeIn + "an agy that has it is ending in an agy with no terminal (process 100), in /work", took: 5 * time.Second},
		{name: "another has it too", args: []string{noServer}, does: func(w *world, _ *proc) { w.agy(200).holds(convA) }, want: inUse + "in Ghostty (ttys200), in /work"},
		{name: "it has a terminal", args: []string{noServer}, does: func(_ *world, p *proc) { p.TTY = "/dev/pts/3" }, want: inUse + "in Ghostty (pts/3), in /work"},
		{name: "its terminal can't be told", args: []string{noServer}, does: func(_ *world, p *proc) { p.placeErr = errors.New("no such luck") }, want: stays},
		{name: "one that may be on the shared server", want: inUse + "in an agy with no terminal, perhaps Antigravity's shared server (process 100), in /work"},
		{name: "one that answers one prompt", args: []string{noServer, "-p", "go on"}, want: inUse + "in an agy that answers one prompt (process 100), in /work"},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			began := time.Now()
			w.kept(convA)
			p := w.agy(100, tt.args...).holds(convA)
			p.TTY = ""
			if tt.does != nil {
				tt.does(w, p)
			}
			w.cfg.Now = func() time.Time { return w.now.Add(time.Since(began)) }
			w.cfg.Processes = func() ([]platform.Proc, error) {
				if tt.exits > 0 && time.Since(began) >= tt.exits {
					w.end(100)
				}
				return w.inOrder()
			}
			w.restart()
			took, err := w.ready(t.Context())
			if got := reason(err); got != tt.want || took < tt.took || took > tt.took+2*readyPace {
				t.Errorf("%s: %q after %s, want %q after %s", tt.name, got, took, tt.want, tt.took)
			}
		})
	}
}

// A resume that waits for its turn behind another counts that time as its own: each is
// refused in time, by the agy that has its conversation, and none is told of the other's.
func TestReadyBehindAnAgyThatStays(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		began := time.Now()
		w.kept(convA, convB)
		w.agy(100, noServer).holds(convA).TTY = ""
		w.agy(200, noServer).holds(convB).TTY = ""
		w.cfg.Now = func() time.Time { return w.now.Add(time.Since(began)) }
		w.restart()
		ctx, cancel := context.WithTimeout(t.Context(), exitWait()+time.Second)
		defer cancel()
		var both sync.WaitGroup
		for i, id := range []string{convA, convB} {
			both.Go(func() {
				time.Sleep(time.Duration(i) * 10 * time.Millisecond)
				err := w.a.Ready(ctx, node.RunSpec{ID: "r", Harness: ID, Resume: id})
				want := fmt.Sprintf(inUse+"in an agy with no terminal (process %d), in /work", 100*(i+1))
				if took := time.Since(began); reason(err) != want || took > exitWait()+2*readyPace {
					t.Errorf("%q after %s, want %q", reason(err), took, want)
				}
			})
		}
		both.Wait()
		if w.log.Len() > 0 {
			t.Errorf("the log:\n%s", w.log.String())
		}
	})
}

// An agy that exits as it is looked at has let the conversation go: what can't be told of
// it any more refuses nothing.
func TestReadyOfAnAgyThatExitsMeanwhile(t *testing.T) {
	for _, args := range [][]string{{noServer}, nil} {
		inWorld(t, func(t *testing.T, w *world) {
			w.kept(convA)
			w.agy(100, args...).holds(convA)
			w.cfg.Locate = func(int) (locate.Place, error) {
				w.end(100)
				return locate.Place{}, platform.ErrNoProcess
			}
			w.restart()
			if took, err := w.ready(t.Context()); err != nil || took > 2*readyPace {
				t.Errorf("%q: %v after %s", args, err, took)
			}
		})
	}
}

// Resumes that look at the same time take turns, so that none is refused for another's.
func TestReadyOfManyAtOnce(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		ids := []string{convA, convB, convC}
		w.kept(ids...)
		w.agy(100).holds(convD)
		w.agy(101)
		errs := make([]error, 3*len(ids))
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = w.a.Ready(t.Context(), node.RunSpec{ID: "r", Harness: ID, Resume: ids[i%len(ids)]}) })
		}
		wg.Wait()
		if slices.ContainsFunc(errs, func(err error) bool { return err != nil }) {
			t.Errorf("%v, want none refused", errs)
		}
	})
}
