package antigravity

import (
	"maps"
	"os"
	"slices"
	"testing"
	"time"
)

// setBackSeen reports whether attn has taken a log as from an agy whose clock was set back.
func (w *world) setBackSeen() bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(w.a.logs)), func(r logRead) bool { return !r.back.IsZero() })
}

// onItsOwn is an agy alone on its conversation, 20 s after it came there and had a turn.
func onItsOwn(w *world) *proc {
	w.pass(time.Minute)
	p := w.agy(100).holds(convA)
	w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
	w.summary(convA, row{})
	w.look()
	w.pass(20 * time.Second)
	p.logs("step.go:1", "a step")
	w.look()
	w.pass(time.Second)
	return p
}

// What an agent alone in its conversation does next, each as agy writes it.
var itsNext = map[string]func(w *world){
	"it waits": func(w *world) {
		s := approval(w.now, false)
		s.idx = 3
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone), at(w.now, 2, stepPrompt, statusDone), s)
		w.summary(convA, row{status: summaryRunning, busy: true})
	},
	"its subagent waits": func(w *world) { itsSubagent(w, statusWaiting) },
	"its subagent works": func(w *world) { itsSubagent(w, statusRunning) },
	"its reply fails": func(w *world) {
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone), at(w.now, 2, stepPrompt, statusDone), blocked(w.now, 3), at(w.now, 4, stepError, statusDone))
		w.summary(convA, row{status: summaryRunning, busy: true})
	},
	"it replies": func(w *world) {
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone), at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone))
		w.summary(convA, row{})
	},
}

func itsSubagent(w *world, status int) {
	w.steps(convB, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepTool, status, 1, 2, status).calls("run_command"))
	w.summary(convB, row{parent: convA, status: summaryRunning, busy: true})
	w.summary(convA, row{busy: true})
}

// Once the clock is set back to before an agy came to its conversation, its steps are dated
// from before that. attn sees by the agy's log, written to at an earlier time than before,
// that they can be its own all the same: so none of them reads as done, nor as an error.
func TestItsOwnStepsOnceTheClockIsSetBack(t *testing.T) {
	const minutes = 10 * time.Minute
	normal := map[string]string{
		"it waits": saysApproval, "its subagent waits": saysApproval, "its subagent works": "running | " + detailBackground,
		"its reply fails": saysBusy, "it replies": saysDone,
	}
	unknowns := map[string]string{
		"it waits": "unknown | " + unknownWhose, "its subagent waits": "unknown | " + unknownAgent, "its subagent works": "unknown | " + unknownAgent,
		"its reply fails": "unknown | " + unknownWhose, "it replies": saysDone,
	}
	for _, tt := range []struct {
		name string
		// clock is what becomes of the clock before what the agent does.
		clock func(w *world, p *proc)
		want  map[string]string
		seen  bool
		// quiet is for how long the agent writes nothing to its log after that.
		quiet time.Duration
	}{
		{"set back", func(w *world, _ *proc) { w.setBack(minutes) }, unknowns, true, 0},
		{"set back, half a minute before its next line", func(w *world, _ *proc) { w.setBack(minutes) }, unknowns, true, 30 * time.Second},
		{"set back twice", func(w *world, p *proc) {
			w.setBack(minutes)
			p.logs("step.go:1", "a step")
			w.look()
			w.pass(time.Minute)
			w.setBack(minutes)
		}, unknowns, true, 0},
		{"set back, and forward by less", func(w *world, p *proc) {
			w.setBack(minutes)
			p.logs("step.go:1", "a step")
			w.look()
			w.pass(minutes / 2)
		}, unknowns, true, 0},
		{"set back, and forward again", func(w *world, p *proc) {
			w.setBack(minutes)
			p.logs("step.go:1", "a step")
			w.look()
			w.setBack(-minutes)
		}, normal, true, 0},
		// The log's times from before that are then a year old to a new attn, as they name none.
		{"set back, and attn started since", func(w *world, p *proc) {
			w.setBack(minutes)
			p.logs("step.go:1", "a step")
			w.restart()
		}, normal, false, 0},
		{"set back to less than a second before its last line", func(w *world, _ *proc) { w.setBack(1900 * time.Millisecond) }, normal, false, 0},
		{"set forward", func(w *world, _ *proc) { w.setBack(-minutes) }, normal, false, 0},
		{"a sleep", func(w *world, _ *proc) { w.pass(9 * time.Hour) }, normal, false, 0},
	} {
		for does, next := range itsNext {
			t.Run(tt.name+", and "+does, func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					p := onItsOwn(w)
					tt.clock(w, p)
					next(w)
					w.pass(tt.quiet)
					p.logs("step.go:1", "a step")
					for range 3 {
						w.pass(time.Second)
						wantSaying(t, w, "after it", map[int]string{100: tt.want[does]})
					}
					if got := w.setBackSeen(); got != tt.seen {
						t.Errorf("takes the clock to have been set back %t, want %t", got, tt.seen)
					}
				})
			})
		}
	}
}

// What an agy that was killed left at work or waiting before the agent came still says
// nothing of the agent, though the clock is set back; and the next conversation the agent
// goes to begins anew.
func TestWhatIsForgottenOnceTheClockIsSetBack(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		itsSubagent(w, statusWaiting)
		w.pass(time.Hour)
		p := onItsOwn(w)
		wantSaying(t, w, "before", map[int]string{100: saysDone})
		w.setBack(10 * time.Minute)
		p.logs("step.go:1", "a step")
		w.pass(time.Second)
		wantSaying(t, w, "beside an older subagent", map[int]string{100: saysDone})
		if !w.setBackSeen() {
			t.Error("doesn't see that the clock was set back")
		}
		w.steps(convB, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
		w.summary(convB, row{})
		w.pass(time.Second)
		p.holds(convB)
		w.pass(time.Second)
		wantSaying(t, w, "elsewhere", map[int]string{100: saysDone})
		if w.setBackSeen() {
			t.Error("still takes the clock to have been set back since it came to its next conversation")
		}
	})
}

// An agy that was killed just before the agent came left a subagent waiting. Once the clock
// is set back that can be the agent's, also after a line that names the conversation again.
func TestASubagentOfTheOneBeforeOnceTheClockIsSetBack(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.pass(50 * time.Second)
		itsSubagent(w, statusWaiting)
		p := onItsOwn(w)
		wantSaying(t, w, "before", map[int]string{100: saysDone})
		w.setBack(2 * time.Minute)
		p.shows(convA)
		for range 3 {
			w.pass(time.Second)
			wantSaying(t, w, "after it", map[int]string{100: "unknown | " + unknownAgent})
		}
	})
}

// The clock is put right, and then set back by less: what the agent did at the earliest of
// those times is still its own.
func TestTheClockSetBackAgainByLess(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onItsOwn(w)
		w.setBack(10 * time.Minute)
		itsSubagent(w, statusWaiting)
		for _, by := range []time.Duration{0, -10 * time.Minute, 5 * time.Second, 0} {
			w.setBack(by)
			p.logs("step.go:1", "a step")
			w.pass(time.Second)
			wantSaying(t, w, "once set back by "+by.String(), map[int]string{100: "unknown | " + unknownAgent})
		}
	})
}

// Whatever else moves a log's times, what the agent does is told as ever: another time zone,
// with attn started since or not, the hour that comes twice, and a disk with a clock of its own.
func TestTimesThatAreNoClockSetBack(t *testing.T) {
	zone := func(name string) *time.Location {
		z, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		return z
	}
	newYork, berlin, tokyo := zone("America/New_York"), zone("Europe/Berlin"), zone("Asia/Tokyo")
	noon := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name string
		from time.Time
		// agys is the zone in which the agy writes for as long as it runs, and attns the
		// one that an attn started since has.
		agys, attns *time.Location
		disk        func(p *proc)
	}{
		{"travel west", noon, berlin, newYork, nil},
		{"travel east", noon, berlin, tokyo, nil},
		{"travel over a day's end", time.Date(2026, 12, 31, 23, 58, 50, 0, tokyo), tokyo, newYork, nil},
		{"the hour that comes twice", time.Date(2026, 11, 1, 5, 58, 50, 0, time.UTC), newYork, newYork, nil},
		{"the hour that is left out", time.Date(2026, 3, 8, 6, 58, 50, 0, time.UTC), newYork, newYork, nil},
		{"a disk that is 3 s behind, and counts in twos", noon, berlin, berlin, func(p *proc) { chtime(p, p.w.now.Add(-3*time.Second).Truncate(2*time.Second)) }},
		{"a disk that is a minute ahead", noon, berlin, berlin, func(p *proc) { chtime(p, p.w.now.Add(time.Minute)) }},
	} {
		for _, restarted := range []bool{false, true} {
			for does, want := range map[string]string{"it waits": saysApproval, "its subagent waits": saysApproval, "its subagent works": "running | " + detailBackground, "its reply fails": saysBusy, "it replies": saysDone} {
				t.Run(tt.name+", and "+does+map[bool]string{true: ", to an attn started since"}[restarted], func(t *testing.T) {
					was := time.Local
					defer func() { time.Local = was }()
					time.Local = tt.agys
					inWorld(t, func(t *testing.T, w *world) {
						w.now = tt.from
						w.restart()
						disk := func(p *proc) {
							if tt.disk != nil {
								tt.disk(p)
							}
						}
						w.pass(time.Minute)
						p := w.agy(100).holds(convA)
						disk(p)
						w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
						w.summary(convA, row{})
						w.look()
						if restarted {
							time.Local = tt.attns
							w.restart()
						}
						for range 3 {
							w.pass(20 * time.Second)
							w.write(p.log, logLine(w.now.In(tt.agys), "step.go:1", "a step"))
							disk(p)
							w.look()
						}
						itsNext[does](w)
						w.write(p.log, logLine(w.now.In(tt.agys), "step.go:1", "a step"))
						disk(p)
						for range 3 {
							w.pass(500 * time.Millisecond)
							wantSaying(t, w, "after it", map[int]string{100: want})
						}
						if w.setBackSeen() {
							t.Error("takes the clock to have been set back")
						}
					})
				})
			}
		}
	}
}

func chtime(p *proc, at time.Time) {
	p.w.t.Helper()
	if err := os.Chtimes(p.log, at, at); err != nil {
		p.w.t.Fatal(err)
	}
}

// A log put back from a copy, or on a disk whose own clock is set back, looks as if agy's
// clock had been. What the agent does since is dated after it came, so nothing changes.
func TestALogWithAnOlderTime(t *testing.T) {
	for does, want := range map[string]string{"it waits": saysApproval, "its subagent waits": saysApproval, "its reply fails": saysBusy, "it replies": saysDone} {
		t.Run(does, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				p := onItsOwn(w)
				chtime(p, w.now.Add(-time.Hour))
				w.look()
				itsNext[does](w)
				w.pass(time.Second)
				wantSaying(t, w, "after it", map[int]string{100: want})
			})
		})
	}
}
