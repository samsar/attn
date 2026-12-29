package antigravity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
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
				wantSaying(t, w, "once the first has replied", map[int]string{100: saysDone})

				// A window that shows nothing of where it is.
				w.agy(400, "--gemini_dir="+home).open = nil
				w.pass(opensWithin)
				want := saysDone
				if _, err := os.Stat(home); filepath.IsAbs(home) && err != nil {
					want = "unknown | " + unknownHome
				} else if !tt.other {
					want = "unknown | " + unknownWindow
				}
				wantSaying(t, w, "beside a window there", map[int]string{100: want, 400: "unknown | " + unknownLog})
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
		if away, err := w.a.elsewhere(t.Context(), w.a.homes, t.TempDir()); away || err == nil {
			t.Errorf("a home that hangs is another: %t, %v", away, err)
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
		w.pass(time.Second)
		w.steps(convA, at(w.now, 1, stepReply, statusDone, 8, 3))
		if got := w.saying()[100]; got != saysDone {
			t.Errorf("once the first has replied, as the other ends: %q", got)
		}
	})
}

// The conversation such a session names is that home's, though this one has one of
// the same id, as after a copy: its card has nothing of this one's until it is seen
// to hold it, even where it writes its log here.
func TestASessionThatNamesAConversationOfAnotherHome(t *testing.T) {
	for _, tt := range []struct {
		name string
		set  func(w *world, p *proc, home string)
	}{
		{"its files are there", func(_ *world, p *proc, home string) { p.inHome(home) }},
		{"its log is here", func(*world, *proc, string) {}},
		{"its log here names one", func(_ *world, p *proc, _ string) { p.shows(convA) }},
		{"beside this one's shared server", func(w *world, p *proc, home string) {
			p.inHome(home)
			w.agy(200, "server", "run").TTY = ""
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.steps(convA, at(w.now, 1, stepReply, statusDone))
				w.summary(convA, row{title: "Fix the tests"})
				w.transcript(convA, reply(1, "m1", 10))
				home := otherHome(t)
				p := w.agy(300, "--gemini_dir", home, "--conversation", convA)
				tt.set(w, p, home)
				has := func() string {
					r := w.look().Runs[0]
					return fmt.Sprintf("%q, %q, %s", r.Conversation.SessionID, r.Conversation.Title, uses(r))
				}
				wantSaying(t, w, "in the other home", map[int]string{300: "unknown | " + unknownLog})
				if got, want := has(), `"", "", , 0 of 0, spent not known`; got != want {
					t.Errorf("in the other home it has %s, want %s", got, want)
				}
				p.holds(convA)
				if got, want := has(), fmt.Sprintf("%q, %q, %s", convA, "Fix the tests", "m1, 10 of 0, spent 11"); got != want {
					t.Errorf("once it holds this one's it has %s, want %s", got, want)
				}
			})
		})
	}
}

// It is so for as long as it runs: once it has let go of a conversation of this one's,
// and where it starts itself anew, its home in other words.
func TestWhatAnAgyOfAnotherHomeNamesStaysThere(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		home := otherHome(t)
		p := w.agy(300, "--gemini_dir", home, "--conversation", convA).inHome(home)
		want := func(when, id string, away bool) {
			t.Helper()
			w.look()
			if got := w.look().Runs[0].Conversation.SessionID; got != id {
				t.Errorf("%s it is on %q, want %q", when, got, id)
			}
			if got := w.a.agys[node.ProcessKey(300, p.Start)].away; got != away {
				t.Errorf("%s that it can be on none here is %t", when, got)
			}
		}
		want("at first", "", true)
		p.argv = []string{"agy", "--gemini_dir", home + "/", "--conversation", convA}
		want("started anew", "", true)
		p.holds(convB)
		want("holding one", convB, false)
		p.inHome(home)
		want("once it has let go", "", false)
		p.argv[2] = home
		want("started anew after that", "", false)
	})
}

// While a session's home can't be told from this one, its run is held back, as one
// whose command line can't be read is: it would be an agent of its own, or another's.
func TestAnAgyWhoseHomeCantBeToldYet(t *testing.T) {
	here, other := linkedHome, func(t *testing.T, _ *world) string { return otherHome(t) }
	fails := func(chan struct{}) error { return errors.New("not yours") }
	hangs := func(hang chan struct{}) error { <-hang; return nil }
	slow := func(chan struct{}) error { time.Sleep(lookLimit * 3 / 2); return nil }
	for _, tt := range []struct {
		name string
		home func(t *testing.T, w *world) string
		stat func(hang chan struct{}) error
		// looks is how many go wrong, held in how many of them it is held back, and
		// asked how often its home is asked about meanwhile; id is the one it has after.
		looks, held, asked int
		id                 string
	}{
		{"another, that fails at first", other, fails, 2, 2, 2, ""},
		{"another, that hangs at first", other, hangs, homeLooks - 1, homeLooks - 1, 1, ""},
		{"another, that hangs", other, hangs, 8, homeLooks, 1, ""},
		{"another, that is slow at first", other, slow, 2, 2, 2, ""},
		{"another, that fails", other, fails, 8, homeLooks, homeLooks, ""},
		{"this one, that fails at first", here, fails, 2, 2, 2, convB},
		{"this one, that hangs at first", here, hangs, homeLooks - 1, homeLooks - 1, 1, convB},
		{"this one, that hangs", here, hangs, 8, homeLooks, 1, ""},
		{"this one, that is slow", here, slow, 8, homeLooks, homeLooks, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				onTurn(w, at(w.now, 1, stepReply, statusGenerating))
				w.look()
				home, asked, hang := tt.home(t, w), 0, make(chan struct{})
				w.onStat = func(path string) error {
					if path != home {
						return nil
					}
					asked++
					return tt.stat(hang)
				}
				p := w.agy(300, "--gemini_dir", home, "--conversation", convB)
				for look := range tt.looks {
					want := 1
					if look < tt.held {
						want = 0
					}
					obs := w.look()
					if got := idsOf(obs); len(got)-1 != want || got[300] != "" || obs.Skipped != 1-want {
						t.Errorf("look %d: on %v, %d skipped", look, got, obs.Skipped)
					}
					for _, r := range obs.Runs {
						if got := said(r); r.PID == 100 && got != saysBusy || r.PID == 300 && !strings.HasPrefix(got, "unknown | ") {
							t.Errorf("look %d: %d says %q", look, r.PID, got)
						}
					}
					time.Sleep(2 * lookLimit)
				}
				if asked != tt.asked {
					t.Errorf("its home was asked about %d times, want %d", asked, tt.asked)
				}
				close(hang)
				synctest.Wait()
				w.onStat = nil
				obs := w.look()
				if got, there := idsOf(obs)[300]; !there || got != tt.id || obs.Skipped != 0 {
					t.Errorf("after that it is there: %t, on %q, want %q; %d skipped", there, got, tt.id, obs.Skipped)
				}
				p.holds(convB)
				if got := idsOf(w.look())[300]; got != convB {
					t.Errorf("holding one here it is on %q", got)
				}
			})
		})
	}
}

// A run that is on the board, or seen on a conversation here, isn't held back.
func TestAnAgyThatIsNotHeldBack(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.onStat = func(path string) error {
			if strings.HasPrefix(path, w.home) {
				return nil
			}
			return errors.New("not yours")
		}
		w.agy(300, "--gemini_dir", otherHome(t)).holds(convB)
		p := w.agy(400)
		if got := idsOf(w.look()); len(got) != 2 || got[300] != convB {
			t.Errorf("at first: %v", got)
		}
		p.argv = []string{"agy", "--gemini_dir", otherHome(t), "--conversation", convA}
		if got := idsOf(w.look()); len(got) != 2 || got[400] != "" {
			t.Errorf("one that started itself anew: %v", got)
		}
	})
}

// daemon is a node over a world, and the state that goes by it.
type daemon struct {
	n    *local.Node
	s    *state.State
	stop func()
}

// daemonOn starts one on db over w, its adapter without memory.
func (w *world) daemonOn(db store.Store) *daemon {
	w.t.Helper()
	w.restart()
	d := &daemon{n: local.New(harness.NewRegistry(w.a), local.Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})}
	var err error
	if d.s, err = state.New(state.Options{Start: time.Now(), NodeID: "local", Harnesses: d.n.Info().Harnesses, Store: db, Log: slog.New(slog.DiscardHandler)}); err != nil {
		w.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.n.Run(ctx)
	}()
	d.stop = func() { cancel(); <-done }
	return d
}

// look waits for d's next look to end, and returns the agents on the board by pid,
// which ids has by agent.
func (d *daemon) look(w *world, ids map[string]int) map[int]model.Agent {
	w.t.Helper()
	last := func() time.Time { return d.n.Snapshot().Health.Harness(ID).LastAttempt }
	for was, waited := last(), 0; last().Equal(was); waited++ {
		if w.wait(100 * time.Millisecond); waited > 600 {
			w.t.Fatal("it looks no more")
		}
	}
	d.s.Apply(d.n.Snapshot(), time.Now())
	agents := map[int]model.Agent{}
	for _, a := range d.s.Agents().Agents {
		agents[ids[a.ID]] = a
	}
	return agents
}

// An agent whose run is held back as attn starts again was on the board, and hasn't
// ended by that: its card stays, also that of one that waited on you. So does that of
// any other agy no look has found since, which may be over, until the home is told or
// given up on.
func TestAnAgyHeldBackAsAttnStartsAgain(t *testing.T) {
	const seen, waits, over = 100, 300, 400
	for _, answers := range []bool{true, false} {
		t.Run(fmt.Sprintf("its home answers in the end %t", answers), func(t *testing.T) {
			inNodesWorld(t, func(t *testing.T, w *world) {
				home, hang, db := linkedHome(t, w), make(chan struct{}), sqlitetest.Open(t)
				w.agy(seen).holds(convA)
				w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusGenerating))
				w.summary(convA, row{status: summaryRunning, busy: true})
				first := w.agy(waits, "--gemini_dir", home).holds(convB)
				w.steps(convB, at(w.now, 0, stepPrompt, statusDone), approval(w.now, false))
				w.summary(convB, row{status: summaryRunning, busy: true, title: "Fix the tests"})
				w.agy(over)
				ids := map[string]int{}
				for pid, p := range w.procs {
					ids[state.AgentID("local", node.ProcessKey(pid, p.Start))] = pid
				}

				d := w.daemonOn(db)
				if _, err := d.s.Act(d.look(w, ids)[waits].ID, model.ActionSeen, model.ActionRequest{}, "seen", time.Now()); err != nil {
					t.Fatal(err)
				}
				before := d.look(w, ids)
				was := before[waits]
				if len(before) != 3 || was.Because != model.BecauseApproval || was.SessionID != convB || was.Unread {
					t.Fatalf("before: %+v", before)
				}
				d.stop()

				w.end(over)
				first.hang = hang
				w.onStat = func(path string) error {
					if path == home {
						<-hang
					}
					return nil
				}
				d = w.daemonOn(db)
				defer func() { d.stop() }()
				held := homeLooks
				if answers {
					held = 3
				}
				for look := range held {
					agents := d.look(w, ids)
					a, there := agents[waits]
					if !there || a.State != model.StateUnknown || a.SessionID != convB || a.Title != was.Title || a.Unread || !a.CreatedAt.Equal(was.CreatedAt) {
						t.Errorf("look %d: on the board %t, %+v", look, there, a)
					}
					if a, there := agents[over]; !there || a.State != model.StateUnknown {
						t.Errorf("look %d: one that is over, not known yet: on the board %t, %s", look, there, a.State)
					}
					if a := agents[seen]; look == 0 && a.Activity != model.ActivityRunning || look == 2 && a.Activity != model.ActivityEnded {
						t.Errorf("look %d: one seen since, that was killed after the first look: %s", look, a.Detail)
					}
					if look == 0 {
						w.end(seen)
					}
					// Others that are held back were never on the board, and keep none there.
					w.wait(2 * platform.StartSlack)
					w.agy(500+look, "--gemini_dir", home)
				}
				if answers {
					close(hang)
					w.wait(0)
				}
				agents := d.look(w, ids)
				if _, there := agents[over]; there {
					t.Error("one that is over stays after that")
				}
				a := agents[waits]
				if answers && (a.Because != model.BecauseApproval || a.SessionID != convB || !a.Since.Equal(was.Since)) {
					t.Errorf("once its home is told: %+v, was %+v", a, was)
				}
				if !answers {
					if a.State != model.StateUnknown || a.Unread {
						t.Errorf("given up on: %+v", a)
					}
					close(hang)
					w.wait(0)
				}
			})
		})
	}
}

// Only an agy that may have run before attn started can be one that was on the board.
func TestARunHeldBackThatMayBeFromBefore(t *testing.T) {
	for _, tt := range []struct {
		name   string
		start  func(began time.Time) time.Time
		unseen bool
	}{
		{"before", func(began time.Time) time.Time { return began.Add(-time.Hour) }, true},
		{"at once", func(began time.Time) time.Time { return began }, true},
		{"at once, by the slack of two clocks", func(began time.Time) time.Time { return began.Add(platform.StartSlack) }, true},
		{"nobody knows when", func(time.Time) time.Time { return time.Time{} }, true},
		{"since", func(began time.Time) time.Time { return began.Add(platform.StartSlack + time.Millisecond) }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				home := otherHome(t)
				w.onStat = func(path string) error {
					if path == home {
						return errors.New("not yours")
					}
					return nil
				}
				w.agy(300, "--gemini_dir", home).Start = tt.start(w.a.began)
				w.pass(time.Minute)
				for look := range homeLooks + 1 {
					obs, held := w.look(), look < homeLooks
					if obs.Unseen != (held && tt.unseen) || (len(obs.Runs) == 0) != held {
						t.Errorf("look %d: unseen %t, %d runs", look, obs.Unseen, len(obs.Runs))
					}
				}
			})
		})
	}
}

// idsOf is the conversation of each run, by pid.
func idsOf(obs harness.Observation) map[int]string {
	ids := map[int]string{}
	for _, r := range obs.Runs {
		ids[r.PID] = r.Conversation.SessionID
	}
	return ids
}

// One whose home can't be told can be a second agy on a conversation here. It goes back
// past the first's approval, which leaves no mark of it, and replies: that never passes
// for the first's turn being done.
func TestAnUntoldAgyGoesBackPastAnApproval(t *testing.T) {
	for _, hangs := range []bool{true, false} {
		for _, named := range []bool{true, false} {
			t.Run(fmt.Sprintf("its home hangs %t, told which %t", hangs, named), func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					home, hang := otherHome(t), make(chan struct{})
					w.shareSteps(home)
					w.onStat = func(path string) error {
						if path != home {
							return nil
						}
						if hangs {
							<-hang
						}
						return errors.New("not yours")
					}
					onTurn(w, approval(w.now.Add(time.Minute), false))
					wantSaying(t, w, "alone", map[int]string{100: saysApproval})
					args := []string{"--gemini_dir", home}
					if named {
						args = append(args, "--conversation", convA)
					}
					second := w.agy(200, args...).inHome(home)
					// Told to open it, the second may be past the approval already, which nobody
					// can tell: the first is unknown from attn's first look at that one.
					says := saysApproval
					if named {
						says = "unknown | " + unknownSecond
					}
					wantSaying(t, w, "with the second there", map[int]string{100: says})
					second.opens(convA)
					w.look()
					w.pass(2 * time.Second)
					w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now.Add(time.Second), 1, stepReply, statusDone))
					w.summary(convA, row{status: summaryIdle})
					for look := range 2 * homeLooks {
						w.pass(2 * time.Second)
						if got := w.saying()[100]; !strings.HasPrefix(got, "unknown | ") {
							t.Errorf("look %d after it replied, the first says %q", look, got)
						}
					}
					close(hang)
					synctest.Wait()
				})
			})
		}
	}
}

// An agy whose home isn't told yet counts for the others from attn's first look at it:
// only its card waits. Told to be on the first's conversation, or seen there, it puts
// that one in doubt, also where it goes back past what that waits on you for.
func TestAnUntoldAgyCountsFromItsFirstLook(t *testing.T) {
	const second = "unknown | " + unknownSecond
	for _, tt := range []struct {
		name  string
		named bool // told to open the first's conversation
		opens bool // and seen there, once it has gone back and replied
		says  string
	}{
		{"seen there", false, true, saysShared},
		{"told to go there, and seen", true, true, saysShared},
		{"told to go there", true, false, second},
		{"in no conversation yet", false, false, saysApproval},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				home := otherHome(t)
				w.shareSteps(home)
				onTurn(w, approval(w.now.Add(time.Minute), false))
				wantSaying(t, w, "alone", map[int]string{100: saysApproval})
				w.onStat = func(path string) error {
					if path == home {
						return errors.New("made up")
					}
					return nil
				}
				args := []string{"--gemini_dir", home}
				if tt.named {
					args = append(args, "--conversation", convA)
				}
				p := w.agy(200, args...).inHome(home)
				if tt.opens {
					p.opens(convA)
					w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
					w.summary(convA, row{status: summaryIdle})
				}
				for look := range homeLooks - 1 {
					obs := w.look()
					if tt.opens { // seen on a conversation here, it is on a card at once
						wantSaying(t, w, fmt.Sprintf("look %d", look), map[int]string{100: tt.says, 200: saysShared})
						break
					}
					if len(obs.Runs) != 1 || said(obs.Runs[0]) != tt.says || obs.Skipped != 1 {
						t.Errorf("look %d: %d runs, the first says %q, %d skipped", look, len(obs.Runs), said(obs.Runs[0]), obs.Skipped)
					}
				}
			})
		})
	}
}

// An agent can be visited while attn can't tell its own home yet. The other goes back past
// its approval and leaves, and its log doesn't tell where it was: that still counts once the
// home is told to be this one.
func TestAVisitBeforeTheHomeIsTold(t *testing.T) {
	for name, before := range map[string]func(p *proc){
		"known by its log alone": func(*proc) {},
		"come from another that it had open": func(p *proc) {
			p.opens(convB).shows(convB)
			p.w.look()
			p.closes(convB)
		},
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				link, fails := linkedHome(t, w), true
				w.onStat = func(path string) error {
					if path == link && fails {
						return errors.New("made up")
					}
					return nil
				}
				second := w.agy(200)
				second.rewords(true, true, true)
				second.holds(convA)
				w.look()
				first := w.agy(100, "--gemini_dir", link)
				before(first)
				first.shows(convA)
				w.steps(convA, at(w.now, 0, stepPrompt, statusDone), approval(w.now.Add(time.Minute), false))
				w.summary(convA, row{status: summaryRunning, busy: true})
				w.look()
				w.pass(2 * time.Second)
				w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
				w.summary(convA, row{status: summaryIdle})
				w.look()
				w.end(200)
				w.look()
				fails = false
				first.holds(convA)
				for range 3 {
					w.pass(2 * time.Second)
					wantSaying(t, w, "once its home is told", map[int]string{100: saysLeft})
				}
			})
		})
	}
}

// agy makes the home it is told to keep its files in, where there is none, so attn can
// look a moment too soon. It asks again, so that the window leaves the others alone,
// but no more often than about any other home, also where none ever comes.
func TestAHomeThatIsNotThereYet(t *testing.T) {
	const window = "unknown | " + unknownHome
	for _, tt := range []struct {
		name  string
		made  int // the look before which it is there, 0 for never
		asked int
	}{
		{"there at the second look", 2, 2},
		{"there at the last look that asks", homeLooks, homeLooks},
		{"there after that", homeLooks + 1, homeLooks},
		{"never there", 0, homeLooks},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				home, asked := filepath.Join(t.TempDir(), "new"), 0
				w.onStat = func(path string) error {
					if path == home {
						asked++
					}
					return nil
				}
				onTurn(w, approval(w.now.Add(time.Minute), false))
				w.agy(200, "--gemini_dir", home).inHome(home)
				for look := 1; look <= 4*homeLooks; look++ {
					if look == tt.made {
						if err := os.MkdirAll(filepath.Join(home, stateDir, logDir), 0o700); err != nil {
							t.Fatal(err)
						}
					}
					says := saysApproval
					if told := tt.asked == tt.made && look >= tt.made; !told && w.now.Sub(w.procs[200].Start) >= opensWithin {
						says = window
					}
					// Its own card doesn't wait for its home.
					wantSaying(t, w, fmt.Sprintf("look %d", look), map[int]string{100: says, 200: "unknown | " + unknownLog})
					w.pass(2 * time.Second)
				}
				if asked != tt.asked {
					t.Errorf("its home was asked about %d times, want %d", asked, tt.asked)
				}
			})
		})
	}
}

// What a window opens in a home of its own attn doesn't see, so its first prompt tells
// nothing: the card says only to close it. It says both where a prompt helps, or can:
// beside a window of this home, or where attn can't tell which home it names.
func TestWhatToDoAboutAWindowOfAnotherHome(t *testing.T) {
	const window, home = "unknown | " + unknownWindow, "unknown | " + unknownHome
	for _, tt := range []struct {
		name   string
		fails  bool // attn can't look at its home
		shares bool // which keeps this one's conversations
		vague  bool // named by a path that doesn't say where it is
		ours   bool // a window of this home is there too, its log unreadable

		says, oursPrompted, prompted string
	}{
		{"it can't be looked at", true, false, false, false, home, "", home},
		{"it can't be looked at, beside one of this home", true, false, false, true, window, home, home},
		{"it keeps this one's conversations", false, true, false, false, window, "", saysApproval},
		{"it keeps this one's conversations, beside one of this home", false, true, false, true, window, window, saysApproval},
		{"its path says too little", false, false, true, false, window, "", window},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				dir := otherHome(t)
				if tt.shares {
					w.shareSteps(dir)
				}
				if tt.fails {
					w.onStat = func(path string) error {
						if path == dir {
							return errors.New("not yours")
						}
						return nil
					}
				}
				want := func(when, says string) {
					t.Helper()
					for look := range 40 { // the order it goes through them changes, most often a little
						w.pass(2 * time.Second)
						if got := w.saying()[100]; got != says {
							t.Errorf("%s, look %d: %q, want %q", when, look, got, says)
						}
					}
				}
				onTurn(w, approval(w.now.Add(time.Hour), false))
				w.look()
				named := dir
				if tt.vague {
					named = "own"
				}
				other, ours := w.agy(200, "--gemini_dir", named).inHome(dir), (*proc)(nil)
				if tt.ours {
					ours = w.agy(300)
					ours.rewords(true, true, true)
				}
				w.pass(opensWithin)
				want("with no conversation yet", tt.says)
				if tt.ours {
					ours.holds(convB)
					want("once the one of this home has its first prompt", tt.oursPrompted)
				}
				if tt.shares {
					w.steps(convC, at(w.now, 0, stepPrompt, statusDone))
					other.opens(convC)
				} else {
					other.open = append(other.open, platform.OpenFile{Path: filepath.Join(dir, stateDir, stepsDir, convC+stepsEnd), Write: true})
				}
				want("once it has its own", tt.prompted)
				w.end(200)
				w.look()
				want("once it has ended", saysApproval)
			})
		})
	}
}

// So it is beside one whose home shares a single conversation's file with this one, once it
// has moved on from that conversation.
func TestWhatToDoAboutOneThatMovedOn(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		home := otherHome(t)
		onTurn(w, approval(w.now.Add(time.Hour), false))
		w.steps(convB, at(w.now, 0, stepPrompt, statusDone))
		other := w.agy(200, "--gemini_dir", home).inHome(home).opens(convB)
		w.pass(opensWithin)
		w.look()
		wantSaying(t, w, "while it is on that one", map[int]string{100: saysApproval, 200: "unknown | " + unknownUnheld})
		other.closes(convB)
		other.open = append(other.open, platform.OpenFile{Path: filepath.Join(home, stateDir, stepsDir, convC+stepsEnd), Write: true})
		for range 3 {
			w.pass(time.Minute)
			w.look()
			if got, want := w.saying()[100], "unknown | "+unknownHome; got != want {
				t.Errorf("once it has moved on: %q, want %q", got, want)
			}
		}
		w.end(200)
		w.look()
		wantSaying(t, w, "once it has ended", map[int]string{100: saysApproval})
	})
}

// linkedHome is a link to the home attn follows.
func linkedHome(t *testing.T, w *world) string {
	t.Helper()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(w.home, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// However many homes hang, what this one's agents do is still read, and the others are
// shown in the end, also one that was never asked about.
func TestHomesThatHangHoldUpNoOther(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		hung, hang := map[string]bool{}, make(chan struct{})
		for i := range maxStuck + 1 {
			home := t.TempDir()
			hung[home] = true
			w.agy(300+i, "--gemini_dir", home)
		}
		w.onStat = func(path string) error {
			if hung[path] {
				<-hang
			}
			return nil
		}
		for look := range 2 * homeLooks {
			got, want := w.saying(), 1
			if look >= homeLooks {
				want += len(hung)
			}
			if len(got) != want || got[100] != saysBusy {
				t.Errorf("look %d: %v", look, got)
			}
			delete(got, 100)
			for pid, says := range got {
				if !strings.HasPrefix(says, "unknown | ") {
					t.Errorf("look %d: %d says %q", look, pid, says)
				}
			}
			time.Sleep(2 * lookLimit)
		}
		close(hang)
		synctest.Wait()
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

// Nor once its home is there, where it wasn't at attn's first look. Until then, and for
// as long as attn can't tell, it can be this one's.
func TestAServerOfAHomeThatIsNotThereYet(t *testing.T) {
	for made, asked := range map[int]int{2: 2, homeLooks: homeLooks, homeLooks + 1: homeLooks} {
		t.Run(fmt.Sprintf("it is there at look %d", made), func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				home := filepath.Join(t.TempDir(), "new")
				w.agy(100)
				wantSaying(t, w, "alone", map[int]string{100: saysDone})
				w.agy(200, "--gemini_dir", home, "server", "run").TTY = ""
				for look := 1; look <= 2*homeLooks; look++ {
					if look == made {
						if err := os.Mkdir(home, 0o700); err != nil {
							t.Fatal(err)
						}
					}
					says := "unknown | " + unknownServer
					if asked == made && look >= made {
						says = saysDone
					}
					wantSaying(t, w, fmt.Sprintf("look %d", look), map[int]string{100: says})
					w.pass(2 * time.Second)
				}
				w.end(200)
				w.look()
				wantSaying(t, w, "once it has gone", map[int]string{100: saysDone})
			})
		})
	}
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
