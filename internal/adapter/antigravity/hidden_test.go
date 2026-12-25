package antigravity

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/platform"
)

// scene is agent 100 on conversation A, attn, and what another agy does to it.
type scene struct {
	*testing.T
	*world
	rest []written // A's steps without what 100 did last
}

// asks has 100 wait on A, seen by attn.
func (s *scene) asks() *proc {
	p := onTurn(s.world)
	began := s.now
	s.rest = []written{at(began, 0, stepPrompt, statusDone), at(began, 1, stepReply, statusDone)}
	s.pass(10 * time.Second)
	s.turn(statusWaiting)
	wantSaying(s.T, s.world, "as it asks", map[int]string{100: saysApproval})
	return p
}

// turn has a turn on A come to a tool's step at status, or with statusDone to its reply.
func (s *scene) turn(status int) {
	last, is := at(s.now, 3, stepTool, status).calls("run_command"), row{status: summaryRunning, busy: true}
	if status == statusDone {
		last, is = at(s.now, 3, stepReply, statusDone), row{}
	}
	s.steps(convA, s.and(at(s.now, 2, stepPrompt, statusDone), last)...)
	s.summary(convA, is)
	s.pass(time.Second)
}

// and is what A had before 100's last turn, and more after it.
func (s *scene) and(more ...written) []written { return slices.Concat(s.rest[:2], more) }

// asksToo has p, on A without its lock, ask there itself, after what 100 did.
func (s *scene) asksToo(p *proc) {
	p.reopens()
	p.opens(convA).shows(convA)
	s.pass(2 * time.Second)
	s.turn(statusWaiting)
}

// rested has 100 rest on A.
func (s *scene) rested() *proc {
	p := s.asks()
	s.steps(convA, s.rest...)
	s.summary(convA, row{})
	s.look()
	s.pass(time.Second)
	return p
}

// goesBack has p, on A without its lock, go back over what 100 asks.
func (s *scene) goesBack(p *proc) {
	p.reopens()
	p.opens(convA).shows(convA)
	s.pass(time.Second)
	s.steps(convA, s.rest...)
	s.summary(convA, row{})
	s.pass(time.Second)
}

// onB is 200, at rest on B, where attn has seen it.
func (s *scene) onB() *proc {
	p := s.agy(200, "--conversation", convB).holds(convB)
	s.steps(convB, at(s.now, 0, stepPrompt, statusDone), at(s.now, 1, stepReply, statusDone))
	s.summary(convB, row{})
	s.look()
	s.pass(time.Second)
	return p
}

// visits has 200 go from B to A, back over what 100 asks, and to B again, all between
// two looks.
func (s *scene) visits() *proc {
	p := s.onB()
	s.goesBack(p)
	return p.holds(convB)
}

// The logs that attn can't tell a conversation from.
func (*scene) elsewhere(p *proc) { p.saysNothing(true) }
func (*scene) reworded(p *proc)  { p.saysNothing(false) }
func (s *scene) long(p *proc) { // it names A past what one read brings
	s.newLog(p.log, "1.6.4")
	s.fills(p)
	p.shows(convA)
}

// fills has p write more in its log than one read brings.
func (s *scene) fills(p *proc) {
	s.write(p.log, strings.Repeat(logLine(s.now.Local(), "server.go:1", strings.Repeat("x", 1000)), maxLogRead/1000))
}

// Orders in which a second agy takes away what an agent asks, or asks itself, and attn
// has a sign of it, though no look at it or no date. The agent is unknown then: anything
// else hides that it waits, or shows a wait that isn't its own.
func TestAWaitThatASecondAgyHides(t *testing.T) {
	// rests has 300, started with A, go back over what 100 asks and rest there, till it
	// closes the database. Then attn restarts, with 300's log as unread leaves it.
	rests := func(unread func(*scene, *proc)) func(*scene) {
		return func(s *scene) {
			s.asks()
			p := s.agy(300, "--conversation", convA)
			s.goesBack(p)
			s.look()
			s.pass(time.Minute)
			p.closes(stepsEnd)
			unread(s, p)
			s.restart()
		}
	}
	// waits has 200, told to go on with its last conversation, ask on A, where 100
	// rests, till it closes the database, and attn restart then.
	waits := func(unread func(*scene, *proc)) func(*scene) {
		return func(s *scene) {
			s.rested()
			p := s.agy(200, "-c")
			s.asksToo(p)
			s.look()
			s.pass(time.Minute)
			p.closes(stepsEnd)
			unread(s, p)
			s.restart()
		}
	}
	// blind has 200 be on A only while no look at 100 works, which one does again after
	// so long.
	blind := func(after time.Duration) func(*scene) {
		return func(s *scene) {
			first := s.asks()
			p := s.onB()
			first.openErr = errors.New("no such luck")
			s.look()
			s.goesBack(p)
			s.look()
			p.holds(convB)
			for range int(after / (10 * time.Minute)) {
				s.pass(10 * time.Minute)
				s.look()
			}
			first.openErr = nil
		}
	}
	for _, tt := range []struct {
		name string
		play func(s *scene)
	}{
		{"a visit between two looks", func(s *scene) {
			s.asks()
			s.visits()
		}},
		{"a visit whose time its log doesn't say", func(s *scene) {
			s.asks()
			p := s.visits()
			s.pass(zoneSlack + time.Second)
			s.write(p.log, "words with no time of their own\n")
		}},
		{"one that rests there, its log elsewhere, attn restarted", rests((*scene).elsewhere)},
		{"one that rests there, its log in other words, attn restarted", rests((*scene).reworded)},
		{"one that rests there, its log too long for one look, attn restarted", rests((*scene).long)},
		{"a visit before hours of sleep", func(s *scene) {
			s.asks()
			s.visits()
			s.pass(2 * time.Hour)
		}},
		{"a visit while it can't be looked at, for 50 minutes", blind(50 * time.Minute)},
		{"a visit while it can't be looked at, for 70 minutes", blind(70 * time.Minute)},
		{"a visit, and then its own log names the conversation again", func(s *scene) {
			p := s.asks()
			s.visits()
			s.pass(time.Second)
			p.shows(convA)
		}},
		{"one that a look found there, gone back over what it asks, attn restarted", func(s *scene) {
			s.asks()
			p := s.agy(200, "--conversation", convA).opens(convA).shows(convA)
			s.look()
			s.goesBack(p)
			s.look()
			p.holds(convB)
			s.look()
			s.restart()
		}},
		{"one that a look found there, killed as it waits, attn restarted", func(s *scene) {
			s.rested()
			s.asksToo(s.agy(200, "--conversation", convA))
			s.look()
			s.end(200)
			s.look()
			s.look()
			s.restart()
		}},
		{"one that a look found elsewhere, gone back over what it asks, that ends before the next", func(s *scene) {
			s.asks()
			p := s.onB()
			s.goesBack(p)
			p.ends()
			s.end(200)
		}},
		{"one that began and ended between two looks, gone back over what it asks", func(s *scene) {
			s.asks()
			p := s.agy(200, "--conversation", convA)
			s.goesBack(p)
			p.ends()
			s.end(200)
		}},
		{"one that a look found elsewhere, killed as it waits there before the next", func(s *scene) {
			s.rested()
			s.asksToo(s.onB())
			s.end(200)
		}},
		{"one that a look found before it opened it, killed as it waits there before the next", func(s *scene) {
			s.rested()
			p := s.agy(200, "--conversation", convA)
			s.look()
			s.asksToo(p)
			s.end(200)
		}},
		{"it comes, asks and is visited, all between two looks, its own log elsewhere", func(s *scene) {
			p := s.agy(100).holds(convC)
			s.elsewhere(p)
			q := s.onB()
			lock := s.path(locksDir, convA+lockEnd)
			s.write(lock, "")
			p.closes(convC).opens(convA)
			p.open = append(p.open, platform.OpenFile{Path: lock, Write: true})
			s.rest = []written{at(s.now, 0, stepPrompt, statusDone), at(s.now, 1, stepReply, statusDone)}
			s.pass(time.Second)
			s.goesBack(q)
			q.holds(convB)
		}},
		{"a visit while it can't be looked at, by one that is killed as it waits, for 70 minutes", func(s *scene) {
			first := s.rested()
			first.openErr = errors.New("no such luck")
			s.asksToo(s.agy(200, "--conversation", convA))
			s.look()
			s.end(200)
			for range 7 {
				s.pass(10 * time.Minute)
				s.look()
			}
			first.openErr = nil
		}},
		{"a visit as the clock is set back to before it came", func(s *scene) {
			s.asks()
			p := s.onB()
			s.pass(-10 * time.Minute)
			s.goesBack(p)
		}},
		{"another's reply while no process can be listed, and it was in doubt", func(s *scene) {
			s.asks()
			s.goesBack(s.agy(200, "--conversation", convA))
			s.look()
			s.end(200)
			for range 3 {
				s.look()
				s.pass(time.Second)
			}
			s.listErr = errors.New("no such luck")
			s.agy(300, "--conversation", convA).opens(convA).shows(convA)
			for range 20 {
				s.pass(15 * time.Second)
				if _, err := s.a.Observe(s.Context()); err == nil {
					s.Fatal("no error")
				}
			}
			s.steps(convA, s.and(at(s.now, 2, stepPrompt, statusDone), at(s.now, 3, stepReply, statusDone))...)
			s.pass(time.Second)
			s.end(300)
			s.pass(time.Second)
			s.listErr = nil
			s.look()
			s.look()
		}},
		{"it goes to another conversation and asks there, as it can't be looked at", func(s *scene) {
			p := s.rested()
			p.holds(convB)
			s.steps(convB, at(s.now, 0, stepPrompt, statusDone), approval(s.now, false))
			s.summary(convB, row{status: summaryRunning, busy: true})
			s.pass(time.Second)
			p.openErr = errors.New("no such luck")
		}},
		{"one that opened it before this one was resumed, gone back over what it asks, attn restarted", func(s *scene) {
			first := s.agy(50).holds(convA)
			p := s.agy(200, "--conversation", convA).opens(convA).shows(convA)
			s.pass(5 * time.Second)
			first.ends()
			s.end(50)
			s.pass(5 * time.Second)
			onTurn(s.world)
			s.rest = []written{at(s.now, 0, stepPrompt, statusDone), at(s.now, 1, stepReply, statusDone)}
			s.turn(statusWaiting)
			s.look()
			s.goesBack(p)
			p.ends()
			s.end(200)
			s.look()
			s.restart()
		}},
		{"a visit over what it asked since the last look", func(s *scene) {
			s.rested()
			s.turn(statusWaiting)
			p := s.agy(200, "--conversation", convA)
			s.goesBack(p)
			p.ends()
			s.end(200)
		}},
		{"one that marks a wait too long to read, and replies", func(s *scene) {
			s.asks()
			long := at(s.now, 3, stepTool, statusWaiting).calls("write_file")
			long.raw = append(long.payload(), message(200, make([]byte, maxPayload))...)
			prompt := at(s.now, 2, stepPrompt, statusDone)
			s.steps(convA, s.and(prompt, long)...)
			s.look()
			p := s.agy(200, "--conversation", convA)
			p.opens(convA).shows(convA)
			s.pass(time.Second)
			long.status = statusCanceled
			s.steps(convA, s.and(prompt, long, at(s.now, 4, stepPrompt, statusDone), at(s.now, 5, stepReply, statusDone))...)
			s.summary(convA, row{})
			p.ends()
			s.end(200)
		}},
		{"one whose log says that it ends, and that goes on, and asks there", func(s *scene) {
			s.rested()
			p := s.agy(200)
			p.ends()
			s.look()
			s.asksToo(p)
		}},
		{"one that waits there, its log elsewhere, attn restarted", waits((*scene).elsewhere)},
		{"one that waits there, its log in other words, attn restarted", waits((*scene).reworded)},
		{"one that waits there, its log too long for one look, attn restarted", waits((*scene).long)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			inWorld(t, func(t *testing.T, w *world) {
				tt.play(&scene{T: t, world: w})
				got = w.saying()[100]
			})
			if !strings.HasPrefix(got, "unknown | ") {
				t.Errorf("says %q, want unknown", got)
			}
		})
	}
}

// The hour that comes twice as the clocks go back: a visit in either is one.
func TestAVisitInTheHourThatComesTwice(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	was := time.Local
	time.Local = berlin
	defer func() { time.Local = was }()
	for _, begins := range []time.Time{time.Date(2026, 10, 25, 0, 20, 0, 0, time.UTC), time.Date(2026, 10, 25, 1, 20, 0, 0, time.UTC)} {
		inWorld(t, func(t *testing.T, w *world) {
			w.now = begins
			w.restart()
			onTurn(w, approval(w.now, false))
			p := w.agy(200, "--conversation", convB).holds(convB)
			if got := w.saying()[100]; got != saysApproval {
				t.Fatalf("from %v says %q before the visit", begins, got)
			}
			w.pass(time.Second)
			p.reopens()
			p.opens(convA).shows(convA)
			w.steps(convA, at(begins, 0, stepPrompt, statusDone))
			w.pass(time.Second)
			p.holds(convB)
			if got := w.saying()[100]; got != saysLeft {
				t.Errorf("from %v says %q, want %q", begins, got, saysLeft)
			}
		})
	}
}

// A second agy whose command line or terminal attn can't read is on no card. It counts
// all the same, by its log: here it went back past what the first waits on you for.
func TestASecondAgyLeftOut(t *testing.T) {
	for name, fail := range map[string]func(p *proc, err error){
		"its command line": func(p *proc, err error) { p.argsErr = err },
		"its command line, empty": func(p *proc, err error) {
			if p.argv = nil; err == nil {
				p.argv = []string{"agy", "--conversation", convA}
			}
		},
		"its terminal": func(p *proc, err error) { p.placeErr = err },
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				onTurn(w, approval(w.now.Add(time.Minute), false))
				wantSaying(t, w, "alone", map[int]string{100: saysApproval})
				second := w.agy(200, "--conversation", convA).opens(convA).shows(convA)
				fail(second, errors.New("made up"))
				w.pass(time.Second)
				w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
				w.summary(convA, row{status: summaryIdle})
				for i := range 3 {
					w.pass(2 * time.Second)
					wantSaying(t, w, fmt.Sprintf("look %d, the second left out", i), map[int]string{100: saysLeft})
				}
				fail(second, nil)
				wantSaying(t, w, "once it is read", map[int]string{100: saysShared, 200: saysShared})
			})
		})
	}
}
