package antigravity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/platform"
)

// question has an agy, as attn starts one to ask for the usage, run in home.
func (w *world) question(pid int, home string) *proc {
	w.t.Helper()
	p := w.agy(pid, "--gemini_dir="+home, "--log-file=/dev/null", "usage", "--json")
	p.TTY, p.open = "", nil
	return p
}

// An agy that comes and goes keeps the others in doubt a while longer, since it
// can have been on their conversation. Not one that plainly runs in another home:
// attn's own question never holds up what an agent is known to do.
func TestAnAgyOfAnotherHomeIsNoSecondOne(t *testing.T) {
	link := func(t *testing.T, to string) string {
		path := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(to, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	within := func(t *testing.T, dirs ...string) string {
		path := filepath.Join(append([]string{t.TempDir()}, dirs...)...)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, tt := range []struct {
		name  string
		home  func(t *testing.T, w *world) string
		other bool
	}{
		{"one agy hasn't filled yet", func(t *testing.T, _ *world) string { return within(t) }, true},
		{"one it has", func(t *testing.T, _ *world) string {
			return filepath.Dir(filepath.Dir(within(t, stateDir, stepsDir)))
		}, true},
		{"one that is a link to another", func(t *testing.T, _ *world) string { return link(t, within(t)) }, true},

		{"this one", func(_ *testing.T, w *world) string { return w.home }, false},
		{"this one, with a slash", func(_ *testing.T, w *world) string { return w.home + "/" }, false},
		{"this one, in more words", func(_ *testing.T, w *world) string { return w.home + "/" + stateDir + "/.." }, false},
		{"this one, through a link", func(t *testing.T, w *world) string { return link(t, w.home) }, false},
		{"this one, through a link and a slash", func(t *testing.T, w *world) string { return link(t, w.home) + "/" }, false},
		{"one that keeps this one's things", func(t *testing.T, w *world) string {
			home := within(t)
			if err := os.Symlink(w.path(), filepath.Join(home, stateDir)); err != nil {
				t.Fatal(err)
			}
			return home
		}, false},
		{"one that keeps this one's conversations", func(t *testing.T, w *world) string {
			dir := within(t, stateDir)
			if err := os.Symlink(w.path(stepsDir), filepath.Join(dir, stepsDir)); err != nil {
				t.Fatal(err)
			}
			return filepath.Dir(dir)
		}, false},
		{"one that isn't there", func(*testing.T, *world) string { return "/nowhere/at/all" }, false},
		{"one by a path that says too little", func(*testing.T, *world) string { return "own" }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				home := tt.home(t, w)
				began := w.now
				onTurn(w, at(began, 1, stepReply, statusGenerating))
				w.look()
				w.agy(200, "--conversation", convA).opens(convA)
				w.steps(convA, at(began, 1, stepReply, statusCanceled, 8))
				w.summary(convA, row{status: summaryIdle})
				w.look()
				w.end(200)
				w.look()
				wantSaying(t, w, "once the second has gone", map[int]string{100: saysLeft})

				w.question(300, home)
				obs := w.look()
				if counted := obs.Ignored == 1; counted == tt.other || len(obs.Runs) != 1 || obs.Skipped != 0 {
					t.Errorf("%d ignored, %d runs, %d skipped", obs.Ignored, len(obs.Runs), obs.Skipped)
				}
				w.end(300)
				w.steps(convA, at(w.now, 1, stepReply, statusDone, 8, 3))
				want := saysDone
				if !tt.other {
					want = saysLeft
				}
				wantSaying(t, w, "once the first has replied", map[int]string{100: want})
			})
		})
	}
}

// Nor one that only says its version, as attn asks an agy to, which may take it long.
func TestAnAgyThatSaysItsVersionIsNoSecondOne(t *testing.T) {
	for name, ends := range map[string]bool{"as it runs": false, "as it has just ended": true} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				began := w.now
				onTurn(w, at(began, 1, stepReply, statusGenerating))
				w.look()
				w.agy(200, "--conversation", convA).opens(convA)
				w.steps(convA, at(began, 1, stepReply, statusCanceled, 8))
				w.summary(convA, row{status: summaryIdle})
				w.look()
				w.end(200)
				w.look()
				wantSaying(t, w, "once the second has gone", map[int]string{100: saysLeft})

				p := w.agy(300, "--version")
				p.TTY, p.open = "", nil
				if obs := w.look(); obs.Ignored != 0 || obs.Skipped != 0 || len(obs.Runs) != 1 {
					t.Errorf("%d ignored, %d skipped, %d runs, want the one run alone", obs.Ignored, obs.Skipped, len(obs.Runs))
				}
				if ends {
					w.end(300)
				}
				w.steps(convA, at(w.now, 1, stepReply, statusDone, 8, 3))
				wantSaying(t, w, "once the first has replied", map[int]string{100: saysDone})
			})
		})
	}
}

// One whose home can't be looked at counts, as does one whose command line can't
// be read.
func TestAnAgyWhoseHomeCantBeTold(t *testing.T) {
	for name, fail := range map[string]func(w *world, p *proc){
		"its home can't be looked at": func(w *world, _ *proc) { w.statErr = errors.New("no answer") },
		"its arguments can't be read": func(_ *world, p *proc) { p.argsErr = errors.New("not yours") },
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				home := t.TempDir()
				fail(w, w.question(300, home))
				if obs := w.look(); obs.Ignored+obs.Skipped+len(obs.Runs) == 0 {
					t.Errorf("it isn't counted: %+v", obs)
				}
			})
		})
	}
	inWorld(t, func(t *testing.T, w *world) {
		hang := make(chan struct{})
		w.statHang = hang
		if w.a.elsewhere(t.Context(), t.TempDir()) {
			t.Error("a home that hangs is another")
		}
		close(hang)
	})
}

// Which terminal attn's own is in, or that it can't be said, matters to nobody: it
// is neither counted nor logged as one that attn can't look at, as yours is.
func TestAnAgyOfAnotherHomeInNoKnownTerminal(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		const unread = "attn can't look at every agy that runs"
		for i := range 3 { // one that fails once alone is never logged
			w.question(300+i, t.TempDir()).placeErr = errors.New("no answer")
			if obs := w.look(); obs.Skipped != 0 || obs.Ignored != 0 || len(obs.Runs) != 0 {
				t.Errorf("it counts: %+v", obs)
			}
		}
		if log := w.log.String(); strings.Contains(log, unread) {
			t.Errorf("it is logged:\n%s", log)
		}
		w.agy(400, "--gemini_dir", t.TempDir()).placeErr = errors.New("no answer")
		for range 2 {
			if obs := w.look(); obs.Skipped != 1 {
				t.Errorf("a session of yours doesn't: %+v", obs)
			}
		}
		if log := w.log.String(); strings.Count(log, unread) != 1 || !strings.Contains(log, unread+`" err="no answer" pid=400`) {
			t.Errorf("a session of yours isn't logged, once:\n%s", log)
		}
	})
}

// Nor does it that attn can't see what its own holds open, as where that one ends
// meanwhile. A session of yours it can't see into is logged, in whichever home.
func TestWhatAnAgyOfAnotherHomeHoldsOpen(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		const unread = "attn can't look at what an agy holds open"
		w.question(300, t.TempDir()).openErr = errors.New("no answer")
		for range 3 { // one that fails once alone is never logged
			w.look()
		}
		if log := w.log.String(); strings.Contains(log, unread) {
			t.Errorf("it is logged:\n%s", log)
		}
		w.agy(400, "--gemini_dir", t.TempDir()).openErr = errors.New("no answer")
		w.agy(500).openErr = errors.New("no answer")
		for range 3 {
			w.look()
		}
		log := w.log.String()
		for _, pid := range []string{"400", "500"} {
			if strings.Count(log, unread+`" err="no answer" pid=`+pid) != 1 {
				t.Errorf("%s isn't logged, once:\n%s", pid, log)
			}
		}
		if strings.Count(log, unread) != 2 {
			t.Errorf("another is logged:\n%s", log)
		}
	})
}

// A session of yours in another home is still shown, and holds up no other.
func TestASessionInAnotherHome(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		home := t.TempDir()
		w.agy(300, "--gemini_dir", home).open = []platform.OpenFile{{Path: filepath.Join(home, stateDir, logDir, "cli-20261224_1.log"), Write: true}}
		began := w.now
		onTurn(w, at(began, 1, stepReply, statusGenerating))
		w.procs[300].PPID = 100 // from the first's own terminal, so it may be its copy
		w.look()
		wantSaying(t, w, "both", map[int]string{100: saysBusy, 300: "unknown | " + unknownLog})
		w.agy(200, "--conversation", convA).opens(convA)
		w.steps(convA, at(began, 1, stepReply, statusCanceled, 8))
		w.summary(convA, row{status: summaryIdle})
		w.look()
		w.end(200)
		w.look()
		w.look()
		w.end(300)
		w.steps(convA, at(w.now, 1, stepReply, statusDone, 8, 3))
		if got := w.saying()[100]; got != saysDone {
			t.Errorf("once the first has replied, as the other ends: %q", got)
		}
	})
}

// Nor is one with no terminal, in another home, the server that this one's
// sessions could be on.
func TestAServerInAnotherHome(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100)
		w.agy(300, "--gemini_dir", t.TempDir()).TTY = ""
		wantSaying(t, w, "both", map[int]string{100: saysDone})
	})
}

// One in another home is on no conversation of this one, though it names the same,
// as in a copy of this home. Nor is it once it has ended and no look at it worked.
func TestAnAgyOnTheSameConversationInAnotherHome(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.look()
		p := w.agy(300, "--gemini_dir", t.TempDir(), "--conversation", convA)
		p.openErr = errors.New("not yours")
		w.look()
		if got := w.saying()[100]; got != saysBusy {
			t.Errorf("beside it: %q", got)
		}
		w.end(300)
		wantSaying(t, w, "once it has ended, unseen", map[int]string{100: saysBusy, 300: "unknown | " + unknownFiles})
		wantSaying(t, w, "after that", map[int]string{100: saysBusy})
	})
}

// One that starts itself anew without naming another home counts from then on.
func TestAnAgyThatComesToThisHome(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		p := w.agy(300, "--gemini_dir", t.TempDir())
		w.look()
		if got := w.saying()[100]; got != saysBusy {
			t.Errorf("beside one of another home: %q", got)
		}
		p.argv = []string{"agy", "--conversation", convA}
		p.opens(convA)
		w.look()
		if got := w.saying()[100]; got != "unknown | "+unknownShared {
			t.Errorf("once it is on the same conversation here: %q", got)
		}
	})
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		p := w.agy(300, "--gemini_dir", t.TempDir())
		w.look()
		p.argv, p.openErr = []string{"agy", "--conversation", convA}, errors.New("not yours")
		w.look()
		if got := w.saying()[100]; got != "unknown | "+unknownSecond {
			t.Errorf("once it is to open the same conversation here, unseen: %q", got)
		}
	})
}

// otherHome is a home of its own for an agy, with a folder for its log.
func otherHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, stateDir, logDir), 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

// inHome has p's log be in home.
func (p *proc) inHome(home string) *proc {
	p.open = []platform.OpenFile{{Path: "/dev/null"}, {Path: filepath.Join(home, stateDir, logDir, "cli-20261224_1.log"), Write: true}}
	return p
}

// shareSteps has home's folder of conversations be this one's.
func (w *world) shareSteps(home string) {
	w.t.Helper()
	if err := os.Symlink(w.path(stepsDir), filepath.Join(home, stateDir, stepsDir)); err != nil {
		w.t.Fatal(err)
	}
}

// An agy of another home that gets at a conversation here all the same, as that
// home shares the folder of them or the database alone, is a second agy on it: what
// it does there never passes for the first having got its answer.
func TestAnAgyOfAnotherHomeOnAConversationHere(t *testing.T) {
	for _, shares := range []string{"the folder", "one database"} {
		for _, presence := range []bool{false, true} {
			for _, prompt := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, presence %t, one prompt %t", shares, presence, prompt), func(t *testing.T) {
					inWorld(t, func(t *testing.T, w *world) {
						home := otherHome(t)
						if presence {
							if err := os.Mkdir(filepath.Join(home, stateDir, locksDir), 0o700); err != nil {
								t.Fatal(err)
							}
						}
						if shares == "the folder" {
							w.shareSteps(home)
						}
						waits := w.now.Add(time.Minute)
						onTurn(w, approval(waits, false))
						wantSaying(t, w, "alone", map[int]string{100: saysApproval})
						args := []string{"--gemini_dir=" + home}
						if prompt {
							args = append(args, "-p", "go on")
						}
						second := w.agy(200, args...).inHome(home)
						if prompt {
							second.TTY = ""
						}
						w.look() // before it opens anything
						if got := w.saying()[100]; got != saysApproval {
							t.Errorf("before the second opens anything: %q", got)
						}
						w.pass(time.Minute)
						second.opens(convA)
						w.steps(convA, at(waits.Add(-time.Minute), 0, stepPrompt, statusDone), approval(waits, true))
						w.summary(convA, row{status: summaryIdle})
						w.look()
						if got := w.saying()[100]; got != saysShared {
							t.Errorf("with both there: %q, want %q", got, saysShared)
						}
						second.closes(convA)
						w.look()
						w.end(200)
						w.look()
						wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
					})
				})
			}
		}
	}
}

// An agy of another home cancels what the first waits on you for, has a whole turn
// of its own there, and goes. That turn never passes for the first's, whose wait it
// would hide, though a look comes too late.
func TestAnAgyOfAnotherHomeHasATurnWhereTheFirstWaits(t *testing.T) {
	yes := []bool{true, false}
	for _, folder := range yes {
		for _, prompt := range yes {
			for _, child := range yes {
				for _, named := range yes {
					t.Run(fmt.Sprintf("shares the folder %t, one prompt %t, a child %t, told which %t", folder, prompt, child, named), func(t *testing.T) {
						for missed := range 5 { // 0 for none
							inWorld(t, func(t *testing.T, w *world) { anotherTurn(t, w, folder, prompt, child, named, missed) })
						}
					})
				}
			}
		}
	}
}

func anotherTurn(t *testing.T, w *world, folder, prompt, child, named bool, missed int) {
	t.Helper()
	home := otherHome(t)
	if folder {
		w.shareSteps(home)
	}
	waits := w.now.Add(time.Minute)
	onTurn(w, approval(waits, false))
	wantSaying(t, w, "alone", map[int]string{100: saysApproval})

	looks := 0
	look := func(when string) {
		t.Helper()
		w.pass(2 * time.Second)
		if looks++; looks == missed {
			return
		}
		if got := w.saying()[100]; got != saysApproval && !strings.HasPrefix(got, "unknown | ") {
			t.Errorf("look %d missed: once %s, the first, which waits: %q", missed, when, got)
		}
	}
	args := []string{"--gemini_dir=" + home}
	if named {
		args = append(args, "--conversation", convA)
	}
	if prompt {
		args = append(args, "-p", "go on")
	}
	second := w.agy(200, args...).inHome(home)
	if prompt {
		second.TTY = ""
	}
	if child {
		second.PPID = 100
	}
	look("it is there")

	second.opens(convA)
	left := make([]written, 0, 4)
	left = append(left, at(waits.Add(-10*time.Second), 0, stepPrompt, statusDone), approval(waits, true))
	w.steps(convA, left...)
	w.summary(convA, row{status: summaryIdle})
	look("it has opened the conversation")

	w.steps(convA, append(left, at(w.now, 2, stepPrompt, statusDone), at(w.now.Add(time.Second), 3, stepReply, statusDone))...)
	look("it has replied there")

	w.end(200)
	look("it has gone")
	for range 3 {
		w.pass(time.Minute)
		look("it has long gone")
	}
}

// An agy of another home moves on from the first's conversation to one of its own.
// attn sees that where the two homes share the folder of them, and trusts the first's
// steps again by its second reply. Where they share the one database it doesn't, so
// the first stays in doubt until the other ends.
func TestAnAgyOfAnotherHomeMovesOn(t *testing.T) {
	for _, folder := range []bool{true, false} {
		t.Run(fmt.Sprintf("shares the folder %t", folder), func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				home := otherHome(t)
				if folder {
					w.shareSteps(home)
				}
				said := []written{at(w.now, 1, stepReply, statusDone)}
				onTurn(w, said...)
				w.summary(convA, row{status: summaryIdle})
				wantSaying(t, w, "alone", map[int]string{100: saysDone})
				second := w.agy(200, "--gemini_dir", home).inHome(home).opens(convA)
				w.look()
				if got := w.saying()[100]; got != saysShared {
					t.Errorf("with both there: %q", got)
				}
				second.closes(convA)
				if folder {
					w.steps(convB)
					second.opens(convB)
				} else {
					second.open = append(second.open, platform.OpenFile{Path: filepath.Join(home, stateDir, stepsDir, convB+stepsEnd), Write: true})
				}
				w.look()
				replies := func(n int) string {
					t.Helper()
					for range n {
						w.pass(time.Minute)
						next := len(said) + 1
						said = append(said, at(w.now, next, stepPrompt, statusDone), at(w.now.Add(time.Second), next+1, stepReply, statusDone))
						w.steps(convA, said...)
						w.pass(2 * time.Second)
						w.look()
					}
					return w.saying()[100]
				}
				want := saysShared
				if folder {
					want = saysDone
				}
				if got := replies(2); got != want {
					t.Errorf("after two replies: %q, want %q", got, want)
				}
				if got := replies(2); got != want {
					t.Errorf("after four replies: %q, want %q", got, want)
				}
				w.end(200)
				w.look()
				if got := replies(2); got != saysDone {
					t.Errorf("once the second has ended: %q", got)
				}
			})
		})
	}
}

// An agy of another home that runs a command is for a moment two of itself: the
// copy is no session of its own, nor does it hold up another.
func TestTheCopyOfAnAgyOfAnotherHome(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		home := otherHome(t)
		w.agy(200, "--gemini_dir", home).inHome(home)
		w.look()
		began := w.now
		onTurn(w, at(began, 1, stepReply, statusGenerating))
		w.look()
		second := w.agy(400, "--conversation", convA).opens(convA)
		w.steps(convA, at(began, 1, stepReply, statusCanceled, 8))
		w.summary(convA, row{status: summaryIdle})
		w.look()
		w.end(second.PID)
		w.look()
		alone := map[int]string{100: saysLeft, 200: "unknown | " + unknownLog}
		wantSaying(t, w, "before", alone)
		w.agy(300, "--gemini_dir", home).inHome(home).PPID = 200
		wantSaying(t, w, "beside the copy", alone)
		w.end(300)
		w.steps(convA, at(w.now, 1, stepReply, statusDone, 8, 3))
		wantSaying(t, w, "once the first has replied", map[int]string{100: saysDone, 200: "unknown | " + unknownLog})
	})
}
