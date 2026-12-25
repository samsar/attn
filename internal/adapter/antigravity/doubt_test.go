package antigravity

import (
	"os"
	"testing"
	"time"
)

// Orders in which attn knows what agent 100 does: it has shared its conversation with
// nobody, or has replied since. A status it doesn't give then is one it holds back for
// nothing, though it hides none.
//
// Each is played as it is, and with an attn that restarts before the last look.
func TestAnAgentThatIsInNoDoubt(t *testing.T) {
	// resumed has 100 end as ends says and another go on with A in its window at once.
	resumed := func(ends func(s *scene, old *proc)) func(*scene) {
		return func(s *scene) {
			old := s.rested()
			s.end(100)
			ends(s, old)
			s.pass(100 * time.Millisecond)
			s.agy(100, "--conversation", convA).holds(convA)
			s.pass(2 * time.Second)
		}
	}
	quits := func(_ *scene, old *proc) { old.ends() }
	killed := func(*scene, *proc) {}
	// late has what the agy before left behind write in its log once more.
	late := func(play func(*scene)) func(*scene) {
		return func(s *scene) {
			play(s)
			s.write(s.logs[0], logLine(s.now.Local(), "server.go:1", "the last of it"))
			s.pass(time.Second)
		}
	}
	// turns are the steps of so many, each a prompt and a reply, that 100 did a minute apart,
	// from place on.
	turns := func(s *scene, place, turns int) (out []written) {
		for i := range turns {
			s.pass(time.Minute)
			out = append(out, at(s.now, place+2*i, stepPrompt, statusDone), at(s.now, place+2*i+1, stepReply, statusDone))
		}
		return out
	}
	for _, tt := range []struct {
		name string
		want string
		play func(s *scene)
	}{
		{"quit and resumed in the same second", saysDone, resumed(quits)},
		{"killed and resumed in the same second", saysDone, resumed(killed)},
		{"the same after a quit, and a last line comes late in the old log", saysDone, late(resumed(quits))},
		{"the same after a kill", saysDone, late(resumed(killed))},
		{"another had it long before, and wrote much in its log since", saysBusy, func(s *scene) {
			p := s.agy(200).holds(convA)
			s.pass(time.Minute)
			for range 3 {
				s.fills(p)
			}
			p.holds(convB)
			s.pass(time.Hour)
			onTurn(s.world)
			s.restart()
		}},
		{"another had it before, and its log was cut short", saysBusy, func(s *scene) {
			p := s.agy(200).holds(convA)
			s.look()
			if err := os.Truncate(p.log, 0); err != nil {
				s.Fatal(err)
			}
			s.pass(time.Minute)
			p.holds(convB)
			s.look()
			s.pass(time.Minute)
			onTurn(s.world)
		}},
		{"another that names nothing in its log left it as this one came", saysBusy, func(s *scene) {
			p := s.agy(200)
			p.reopens(convA)
			s.steps(convA, at(s.now, 0, stepPrompt, statusDone))
			s.summary(convA, row{})
			s.look()
			s.pass(time.Second)
			p.closes(convA)
			s.pass(time.Second)
			onTurn(s.world)
			s.look()
			s.look()
		}},
		{"its log elsewhere, it left and came back, and marked its own command", saysDone, func(s *scene) {
			p := s.rested()
			s.elsewhere(p)
			s.restart()
			s.look()
			s.pass(3 * time.Second)
			runs, reply := at(s.now, 3, stepTool, statusRunning).calls("run_command"), at(s.now.Add(time.Second), 4, stepReply, statusDone)
			mine := s.and(at(s.now, 2, stepPrompt, statusDone))
			s.steps(convA, append(mine[:3:3], runs, reply)...)
			s.pass(2 * time.Second)
			s.look()
			s.pass(5 * time.Second)
			runs.status = statusCanceled
			s.steps(convA, append(mine[:3:3], runs, reply)...)
		}},
		{"its subagent waits, and a line with no time came in its log a quarter of an hour later", saysApproval, func(s *scene) {
			p := s.rested().opens(convB)
			s.steps(convB, at(s.now, 0, stepPrompt, statusDone), approval(s.now, false))
			s.summary(convB, row{parent: convA, status: summaryRunning, busy: true})
			p.logs("server.go:1", "something")
			s.look()
			s.pass(15*time.Minute + 2*time.Second)
			s.write(p.log, "words with no time of their own\n")
		}},
		{"it replied, past what another it never saw was killed at", saysDone, func(s *scene) {
			s.asks()
			s.rest = turns(s, 0, 3)
			s.steps(convA, s.rest...)
			s.summary(convA, row{})
			s.look()
			s.asksToo(s.onB())
			s.end(200)
			s.look()
			left := s.and(at(s.now, 2, stepPrompt, statusDone), at(s.now, 3, stepTool, statusWaiting).calls("run_command"))
			s.steps(convA, append(left, turns(s, 6, 1)...)...)
			s.summary(convA, row{})
			s.pass(time.Second)
			s.look()
		}},
		{"the same, its turns shorter than the time between two looks", saysDone, func(s *scene) {
			s.asks()
			s.rest = turns(s, 0, 3)
			s.steps(convA, s.rest...)
			s.summary(convA, row{})
			s.asksToo(s.agy(200, "--conversation", convA))
			s.look()
			s.end(200)
			s.look()
			s.look()
			steps := s.and(at(s.now, 2, stepPrompt, statusDone), at(s.now, 3, stepTool, statusWaiting).calls("run_command"))
			s.summary(convA, row{})
			for i := range 4 {
				s.pass(4 * time.Second)
				steps = append(steps, at(s.now, 6+2*i, stepPrompt, statusDone), at(s.now.Add(9*time.Second), 7+2*i, stepReply, statusDone))
				s.pass(11 * time.Second)
				s.steps(convA, steps...)
				s.look()
			}
		}},
		{"it replied, with another's steps in later places", saysDone, func(s *scene) {
			s.rested()
			p := s.agy(200, "--conversation", convA).opens(convA).shows(convA)
			s.look()
			steps := s.and(turns(s, 2, 10)...)
			s.steps(convA, steps...)
			p.ends()
			s.end(200)
			for range 3 {
				s.look()
			}
			copy(steps[2:], turns(s, 2, 1))
			s.steps(convA, steps...)
			s.look()
			copy(steps[4:], turns(s, 4, 1))
			s.steps(convA, steps...)
			s.pass(5 * time.Second)
			s.look()
		}},
		{"it replied, while the other's log can't be read any more", saysDone, func(s *scene) {
			s.rested()
			p := s.agy(200, "--conversation", convA).opens(convA).shows(convA)
			s.look()
			p.holds(convB)
			s.look()
			if err := os.Chmod(p.log, 0); err != nil {
				s.Fatal(err)
			}
			for range 2 {
				s.pass(time.Minute)
				s.look()
			}
			s.turn(statusDone)
			s.look()
		}},
		{"it replied once the other had gone", saysDone, func(s *scene) {
			s.asks()
			p := s.agy(200, "--conversation", convA)
			s.goesBack(p)
			s.look()
			p.ends()
			s.end(200)
			s.look()
			s.look()
			s.pass(time.Minute)
			s.turn(statusDone)
			s.look()
		}},
		{"it replied once one that had been there before it came had gone", saysDone, func(s *scene) {
			first := s.agy(50).holds(convA)
			p := s.agy(200, "--conversation", convA).opens(convA).shows(convA)
			s.pass(5 * time.Second)
			first.ends()
			s.end(50)
			s.pass(5 * time.Second)
			onTurn(s.world)
			s.rest = []written{at(s.now, 0, stepPrompt, statusDone), at(s.now, 1, stepReply, statusDone)}
			s.look()
			p.ends()
			s.end(200)
			s.look()
			s.look()
			s.pass(time.Minute)
			s.turn(statusDone)
			s.look()
		}},
		{"it replied, while one prompt after another runs elsewhere", saysDone, func(s *scene) {
			s.asks()
			p := s.agy(200, "--conversation", convA)
			s.goesBack(p)
			s.look()
			p.ends()
			s.end(200)
			for i := range 8 {
				once := s.agy(300+i, "-p", "go").holds(convC)
				once.TTY = ""
				if i == 4 {
					s.turn(statusDone)
				}
				s.pass(2 * time.Second)
				s.look()
				once.ends()
				s.end(300 + i)
			}
		}},
	} {
		for _, restarts := range []bool{false, true} {
			name := tt.name
			if restarts {
				name += ", attn restarted"
			}
			t.Run(name, func(t *testing.T) {
				var got string
				inWorld(t, func(t *testing.T, w *world) {
					tt.play(&scene{T: t, world: w})
					if restarts {
						w.restart()
					}
					got = w.saying()[100]
				})
				if got != tt.want {
					t.Errorf("says %q, want %q", got, tt.want)
				}
			})
		}
	}
}
