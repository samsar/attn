package antigravity

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The first agy to open a conversation holds its lock. A second one never gets
// it, and marks the first's unfinished steps canceled as it opens it, though
// the first goes on with them.

const (
	saysUnheld = "unknown | " + unknownUnheld
	saysLeft   = "unknown | " + unknownLeft
)

// approval is a command's step that waits for your yes since t: as it is, or as a
// second agy marks it.
func approval(t time.Time, marked bool) written {
	if marked {
		return at(t, 1, stepTool, statusCanceled, 1, 2, 9).calls("run_command")
	}
	return at(t, 1, stepTool, statusWaiting, 1, 2, 9).calls("run_command")
}

func wantSaying(t *testing.T, w *world, when string, want map[int]string) {
	t.Helper()
	if got := w.saying(); !maps.Equal(got, want) {
		t.Errorf("%s: %v, want %v", when, got, want)
	}
}

// While a second agy has the conversation neither is known to do anything. Once it
// has gone the first still waits, but nothing says that the step isn't the second's:
// so that isn't known either until the first has replied, though attn saw it wait.
func TestASecondAgyWhileTheFirstWaits(t *testing.T) {
	for _, tt := range []struct {
		name string
		// second starts it, after the first unless it began already.
		second func(w *world) *proc
		early  bool
		shown  bool
	}{
		{"told which on its command line", func(w *world) *proc { return w.agy(200, "--conversation", convA).opens(convA).shows(convA) }, false, true},
		{"the same, its log in other words", func(w *world) *proc { return w.agy(200, "--conversation="+convA).opens(convA) }, false, true},
		{"opened from within", func(w *world) *proc { return w.agy(200).opens(convA).shows(convA) }, false, true},
		{"the same, its log in other words", func(w *world) *proc { return w.agy(200).opens(convA) }, false, true},
		{"opened from within, in a terminal open before", func(w *world) *proc { return w.agy(200) }, true, true},
		{"for one prompt", func(w *world) *proc {
			p := w.agy(200, "-p", "go on", "--conversation", convA).opens(convA)
			p.TTY = ""
			return p
		}, false, false},
		{"for one prompt, by the first agy's own agent", func(w *world) *proc {
			p := w.agy(200, "-p", "go on", "--conversation", convA).opens(convA)
			p.PPID, p.TTY = 100, ""
			return p
		}, false, false},
	} {
		for _, restarts := range []bool{false, true} {
			name := tt.name
			if restarts {
				name += ", the daemon restarted between looks"
			}
			t.Run(name, func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					between := func() {
						if restarts {
							w.restart()
						}
					}
					var second *proc
					if tt.early {
						second = tt.second(w)
						w.pass(time.Minute)
					}
					waits := w.now.Add(time.Minute)
					first := onTurn(w, approval(waits, false))
					w.look()
					w.pass(time.Minute)
					if tt.early {
						second.opens(convA).shows(convA)
					} else {
						second = tt.second(w)
					}
					w.steps(convA, at(waits.Add(-time.Minute), 0, stepPrompt, statusDone), approval(waits, true))
					w.summary(convA, row{status: summaryIdle})
					both := map[int]string{100: saysShared}
					if tt.shown {
						both[200] = saysShared
					}
					between()
					wantSaying(t, w, "with both there", both)
					second.closes(convA + stepsEnd) // half a minute later
					w.pass(time.Minute)
					// Only its log tells a new daemon.
					if !restarts || second.shown() == convA {
						between()
						wantSaying(t, w, "once its database is closed", both)
					}
					w.end(200)
					if !restarts {
						both[100] = saysLeft // the second itself is believed gone at the next
						wantSaying(t, w, "at the first look without it", both)
					}
					between()
					wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
					w.pass(time.Minute)
					between()
					wantSaying(t, w, "later", map[int]string{100: saysLeft})
					w.look()

					// You say yes.
					w.steps(convA, at(w.now, 1, stepTool, statusDone, 1, 2, 9, 2, 3).calls("run_command"), at(w.now, 2, stepReply, statusGenerating))
					w.summary(convA, row{status: summaryRunning})
					wantSaying(t, w, "once answered", map[int]string{100: saysBusy})
					if id := w.look().Runs[0].Conversation.SessionID; id != convA {
						t.Errorf("on %q", id)
					}
					_ = first
				})
			})
		}
	}
}

// shown is the conversation p's log says it shows.
func (p *proc) shown() string {
	r, err := logRead{}.on(p.log, time.Time{}, always)
	if err != nil {
		p.w.t.Fatal(err)
	}
	return r.shows
}

// Whether a reply or a tool the second marked canceled still runs in the first
// isn't told until that has replied.
func TestASecondAgyWhileTheFirstWorks(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		began := w.now
		onTurn(w, at(began, 1, stepReply, statusGenerating))
		w.look()
		w.agy(200, "--conversation", convA).opens(convA)
		w.steps(convA, at(began, 1, stepReply, statusCanceled, 8))
		w.summary(convA, row{status: summaryIdle})
		wantSaying(t, w, "with both there", map[int]string{100: saysShared, 200: saysShared})
		w.end(200)
		w.look()
		for range 2 {
			wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
		}
		w.pass(time.Minute)
		w.steps(convA, at(w.now, 1, stepReply, statusDone, 8, 3))
		wantSaying(t, w, "once the first is done", map[int]string{100: saysDone})
	})
}

// A command the agent left running runs on, though the second agy marked it
// canceled, and agy's list no longer calls it busy. Once the agent has replied
// again its turn is done. The command isn't told any more: it can be the second's.
func TestACommandLeftRunning(t *testing.T) {
	const left = saysDone + ", a command left"
	saying := func(w *world) string {
		r := w.look().Runs[0]
		if r.ShellLeft {
			return said(r) + ", a command left"
		}
		return said(r)
	}
	for _, theirs := range []int{0, 1} { // turns finished while both are there
		for then, want := range map[string]string{
			"it ends": saysLeft, "a turn": saysDone, "a turn that waits": saysApproval,
			"a restart": saysLeft, "a restart and a turn": saysDone, "another agy in its place": saysDone,
		} {
			t.Run(fmt.Sprintf("%d turns since, then %s", theirs, then), func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					began := w.now.Add(time.Minute)
					var turns []written
					write := func(command written) {
						reply := at(began, 2, stepReply, statusDone)
						w.steps(convA, append([]written{at(began, 0, stepPrompt, statusDone), command.calls("run_command"), reply}, turns...)...)
					}
					turn := func() {
						idx := 3 + len(turns)
						turns = append(turns, at(w.now, idx, stepPrompt, statusDone), at(w.now, idx+1, stepReply, statusDone))
					}
					onTurn(w)
					write(at(began, 1, stepTool, statusRunning, 1, 2))
					w.summary(convA, row{busy: true})
					w.pass(10 * time.Second)
					if got := saying(w); got != left {
						t.Fatalf("before the second: %q", got)
					}
					w.agy(200, "--conversation", convA).opens(convA)
					w.pass(time.Second)
					marked := at(began, 1, stepTool, statusCanceled, 1, 2)
					for range theirs {
						turn()
					}
					write(marked)
					w.summary(convA, row{})
					wantSaying(t, w, "with both there", map[int]string{100: saysShared, 200: saysShared})
					w.end(200)
					w.look()
					for range 2 {
						w.pass(time.Second)
						if got := saying(w); got != saysLeft {
							t.Errorf("once it has gone: %q", got)
						}
					}
					w.pass(time.Second)
					if strings.HasPrefix(then, "a restart") {
						w.restart()
					}
					switch then {
					case "it ends":
						write(at(began, 1, stepTool, statusDone, 1, 2, 3))
					case "a turn":
						turn()
						write(marked)
					case "a turn that waits":
						turn()
						waits := approval(w.now, false)
						waits.idx = 3 + len(turns)
						turns = append(turns, waits)
						write(marked)
					case "a restart and a turn":
						w.look()
						w.look()
						w.pass(time.Second)
						turn()
						write(marked)
					case "another agy in its place":
						w.end(100)
						w.pass(time.Minute)
						w.agy(100).holds(convA)
					}
					if got := saying(w); got != want {
						t.Errorf("then: %q, want %q", got, want)
					}
				})
			})
		}
	}
}

// A step that began while both were there can be the one that has gone's, left
// as it went. That stays so until the step changes or the agent has spoken since.
func TestAStepOfEitherAgy(t *testing.T) {
	for _, spoken := range []bool{false, true} {
		inWorld(t, func(t *testing.T, w *world) {
			first := onTurn(w, at(w.now, 1, stepReply, statusDone))
			w.look()
			w.pass(time.Second)
			w.agy(200, "--conversation", convA).opens(convA)
			w.pass(time.Second)
			prompt, either := at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepTool, statusWaiting).calls("run_command")
			w.steps(convA, prompt, either)
			w.summary(convA, row{status: summaryRunning})
			wantSaying(t, w, "with both there", map[int]string{100: saysShared, 200: saysShared})
			w.end(200)
			w.pass(time.Second)
			w.look()
			w.pass(time.Second)
			wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
			w.pass(time.Minute)
			wantSaying(t, w, "later", map[int]string{100: saysLeft})
			// Its own agy's hook can fire while that agy still waits for the step.
			w.a.Recheck(node.ProcessKey(100, first.Start))
			wantSaying(t, w, "after its own hook", map[int]string{100: saysLeft})
			if spoken {
				w.steps(convA, prompt, either, at(w.now, 4, stepReply, statusDone))
				w.summary(convA, row{})
				wantSaying(t, w, "once it has spoken since", map[int]string{100: saysDone})
				waits := approval(w.now, false)
				waits.idx = 5
				w.steps(convA, waits)
				wantSaying(t, w, "at its next approval", map[int]string{100: saysApproval})
				return
			}
			w.steps(convA, at(w.now, 3, stepTool, statusRunning, 1, 2, 9, 2).calls("run_command"))
			wantSaying(t, w, "once the step changes", map[int]string{100: saysLeft})
		})
	}
}

// The first agy waits for you while the second has a turn of its own, whose
// reply comes after the step the first waits at. It waits until you answer, which
// neither the reply says nor attn knows.
func TestAWaitBehindTheOtherAgysTurn(t *testing.T) {
	for _, restarts := range []bool{false, true} {
		inWorld(t, func(t *testing.T, w *world) {
			onTurn(w, approval(w.now.Add(time.Minute), false))
			waits := w.now
			w.look()
			w.pass(time.Second)
			w.agy(200, "--conversation", convA).opens(convA)
			w.pass(time.Second)
			prompt, reply := at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone)
			w.steps(convA, approval(waits, true), prompt, reply)
			w.summary(convA, row{})
			wantSaying(t, w, "with both there", map[int]string{100: saysShared, 200: saysShared})
			w.end(200)
			w.look()
			w.pass(time.Minute)
			if restarts {
				w.restart()
			}
			for range 3 {
				wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
				w.pass(time.Minute)
			}
			w.steps(convA, at(w.now, 1, stepTool, statusDone, 1, 2, 9, 3), prompt, reply, at(w.now, 4, stepReply, statusDone))
			wantSaying(t, w, "once answered", map[int]string{100: saysDone})
		})
	}
}

// A second agy comes, has a turn and goes, all between two looks. What it marked
// tells that it was there, where the first was at something.
func TestAVisitNoLookSaw(t *testing.T) {
	for _, tt := range []struct {
		name string
		at   []written // the step the first is at, and as the second marks it
		want string
	}{
		{"it waits", []written{approval(time.Time{}, false), approval(time.Time{}, true)}, saysLeft},
		{"it works", []written{at(time.Time{}, 1, stepTool, statusRunning, 1, 2), at(time.Time{}, 1, stepTool, statusCanceled, 1, 2)}, saysLeft},
		{"it is done", []written{at(time.Time{}, 1, stepReply, statusDone), at(time.Time{}, 1, stepReply, statusDone)}, saysDone},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			began := w.now
			for i := range tt.at {
				tt.at[i].at = began
			}
			onTurn(w, tt.at[0])
			w.look()
			w.pass(time.Second)
			theirs := []written{at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone)}
			w.steps(convA, append([]written{at(began, 0, stepPrompt, statusDone), tt.at[1]}, theirs...)...)
			w.summary(convA, row{})
			for range 3 {
				w.pass(time.Minute)
				wantSaying(t, w, tt.name, map[int]string{100: tt.want})
			}
			w.steps(convA, slices.Concat([]written{at(began, 0, stepPrompt, statusDone), at(w.now, 1, stepTool, statusDone, 1, 2, 3)}, theirs, []written{at(w.now, 4, stepReply, statusDone)})...)
			wantSaying(t, w, tt.name+", and goes on", map[int]string{100: saysDone})
		})
	}
}

// What the first agy comes to while the second is there isn't marked, and the
// second may reply after it. It may be the second's as well.
func TestAStepBeforeTheOthersReply(t *testing.T) {
	for _, status := range []int{statusWaiting, statusRunning} {
		inWorld(t, func(t *testing.T, w *world) {
			onTurn(w, at(w.now, 1, stepReply, statusDone))
			w.look()
			w.pass(time.Second)
			w.agy(200, "--conversation", convA).opens(convA)
			w.look()
			w.pass(time.Second)
			ours := at(w.now, 3, stepTool, status, 1, 2, status).calls("run_command")
			w.pass(time.Second)
			theirs := []written{at(w.now, 4, stepPrompt, statusDone), at(w.now, 5, stepReply, statusDone)}
			w.steps(convA, append([]written{at(ours.at, 2, stepPrompt, statusDone), ours}, theirs...)...)
			w.look()
			w.end(200)
			w.look()
			for range 3 {
				w.pass(time.Second)
				wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
			}
			w.steps(convA, append([]written{at(ours.at, 2, stepPrompt, statusDone), at(w.now, 3, stepTool, statusRunning, 1, 2, 9, 2)}, theirs...)...)
			wantSaying(t, w, "once the step changes", map[int]string{100: saysLeft})
		})
	}
}

// Another agy that has been in the agent's conversation can have begun its
// subagents too, those attn couldn't read at first among them. Nor does one say
// more that attn saw wait before.
func TestASubagentsStepAfterAVisit(t *testing.T) {
	notBegun := func(w *world) {
		w.exec(summaries, "DELETE FROM conversation_summaries WHERE conversation_id = ?", convB)
	}
	waiting := func(w *world) { w.steps(convB, at(w.now, 0, stepPrompt, statusDone), approval(w.now, false)) }
	for _, tt := range []struct {
		name string
		// after comes once the agent's step was marked canceled, first before.
		first, after func(w *world)
	}{
		{"at once", nil, waiting},
		{"its database made later", nil, func(w *world) { w.look(); w.pass(time.Second); waiting(w) }},
		{"agy's list read later", notBegun, func(w *world) {
			w.dropDB(summaries)
			w.look()
			w.pass(time.Second)
			w.makeDB(summaries, "summaries-1.6.4.sql")
			w.summary(convA, row{status: summaryRunning, busy: true})
			w.summary(convB, row{parent: convA, status: summaryRunning})
			waiting(w)
		}},
		{"agy's list not read for once", nil, func(w *world) {
			waiting(w)
			w.look()
			w.exec(summaries, "ALTER TABLE conversation_summaries RENAME TO other")
			w.look()
			w.exec(summaries, "ALTER TABLE other RENAME TO conversation_summaries")
		}},
		{"begun with agy's list not read since", notBegun, func(w *world) {
			w.exec(summaries, "ALTER TABLE conversation_summaries RENAME TO other")
			w.look()
			w.look()
			w.exec(summaries, "ALTER TABLE other RENAME TO conversation_summaries")
			w.summary(convB, row{parent: convA, status: summaryRunning})
			waiting(w)
		}},
		{"begun by the next look", notBegun, func(w *world) {
			w.look()
			w.pass(time.Second)
			w.summary(convB, row{parent: convA, status: summaryRunning})
			waiting(w)
		}},
		{"begun later", notBegun, func(w *world) {
			w.look()
			w.look()
			w.pass(time.Second)
			w.summary(convB, row{parent: convA, status: summaryRunning})
			waiting(w)
		}},
		{"not at work for a while", waiting, func(w *world) {
			w.summary(convB, row{parent: convA})
			w.look()
			w.pass(time.Second)
			w.summary(convB, row{parent: convA, status: summaryRunning})
			next := approval(w.now, false)
			next.idx = 2
			w.steps(convB, at(w.now, 1, stepTool, statusDone, 1, 2, 9, 3), next)
		}},
		{"waiting before", waiting, func(*world) {}},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			began := w.now
			onTurn(w, at(began, 1, stepTool, statusRunning, 1, 2))
			w.summary(convB, row{parent: convA, status: summaryRunning})
			if tt.first != nil {
				tt.first(w)
			}
			w.look()
			w.pass(time.Second)
			w.steps(convA, at(began, 1, stepTool, statusCanceled, 1, 2))
			tt.after(w)
			for range 2 {
				wantSaying(t, w, tt.name, map[int]string{100: saysLeft})
				w.pass(time.Second)
			}
			w.steps(convB, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepTool, statusRunning, 1, 2, 9, 2))
			wantSaying(t, w, tt.name+", once it goes on", map[int]string{100: saysLeft})
		})
	}
}

// One that opened only the subagent's conversation marked nothing of the agent's.
func TestAVisitToASubagents(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		began := w.now
		onTurn(w, at(began, 1, stepTool, statusRunning, 1, 2))
		w.steps(convB, at(began, 1, stepTool, statusRunning, 1, 2))
		w.summary(convB, row{parent: convA, status: summaryRunning})
		wantSaying(t, w, "before", map[int]string{100: saysBusy})
		w.pass(time.Second)
		waits := approval(w.now, false)
		waits.idx = 2
		w.steps(convB, at(began, 1, stepTool, statusCanceled, 1, 2), waits)
		wantSaying(t, w, "after", map[int]string{100: saysLeft})
	})
}

// An agy that comes back to a conversation marks the command it left running
// there itself: that isn't another's visit.
func TestAnAgyThatMarksItsOwnCommand(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100).holds(convA)
		w.pass(time.Minute)
		began := w.now
		w.pass(time.Minute)
		p.holds(convB)
		w.pass(time.Minute)
		w.steps(convA, at(began, 0, stepPrompt, statusDone), at(began, 1, stepTool, statusCanceled, 1, 2), at(began, 2, stepReply, statusDone),
			at(began, 3, stepPrompt, statusDone), at(began, 4, stepReply, statusDone))
		w.summary(convA, row{})
		p.holds(convA)
		wantSaying(t, w, "back", map[int]string{100: saysDone})
	})
}

// The agent's reply counts by its own date: one written down late is still from after
// the other had gone, and one from a clock set back only once that is past the visit.
func TestAReplyByItsDate(t *testing.T) {
	for _, tt := range []struct {
		name        string
		back        time.Duration // by how much the clock is set back before it replies
		first, next string
	}{
		{"written down late", 0, saysDone, saysDone},
		{"the clock set back", 10 * time.Second, saysLeft, saysLeft},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			turn := func(when time.Time, idx int) []written {
				return []written{at(when, idx, stepPrompt, statusDone), at(when, idx+1, stepReply, statusDone)}
			}
			onTurn(w, at(w.now, 1, stepReply, statusDone))
			w.pass(time.Hour)
			w.summary(convA, row{})
			w.look()
			w.agy(200, "--conversation", convA).opens(convA).shows(convA)
			w.look()
			old := turn(w.now.Add(-time.Hour), 0)
			w.steps(convA, append(slices.Clone(old), turn(w.now, 2)...)...)
			w.pass(time.Second)
			w.end(200)
			for range 3 {
				w.look()
				w.pass(2 * time.Second)
			}
			w.pass(-tt.back)
			// In the place of the other's, which it went back over.
			w.steps(convA, append(slices.Clone(old), turn(w.now.Add(-2*time.Second-time.Millisecond), 2)...)...)
			wantSaying(t, w, tt.name+": after the first reply", map[int]string{100: tt.first})
			w.pass(2 * time.Second)
			w.steps(convA, append(slices.Clone(old), turn(w.now, 2)...)...)
			w.pass(time.Second)
			wantSaying(t, w, tt.name+": after the next", map[int]string{100: tt.next})
			w.pass(time.Minute)
			w.steps(convA, append(slices.Clone(old), turn(w.now, 2)...)...)
			w.pass(time.Second)
			wantSaying(t, w, tt.name+": after one from past the visit", map[int]string{100: saysDone})
		})
	}
}

// A clock set back, as after a wrong one is put right, hides no visit.
func TestAVisitOnceTheClockIsSetBack(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, approval(w.now.Add(time.Minute), false))
		wantSaying(t, w, "before", map[int]string{100: saysApproval})
		w.pass(-24 * time.Hour)
		w.agy(200, "--conversation", convA).opens(convA).shows(convA)
		w.look()
		if got, want := w.saying()[p.PID], "unknown | "+unknownShared; got != want {
			t.Errorf("says %q, want %q", got, want)
		}
		w.end(200)
		w.look()
		wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
	})
}

// Once agy goes back in a conversation, new steps take the places of old ones: one
// that waits there isn't over by a reply from before.
func TestAConversationGoneBackIn(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		began := w.now
		onTurn(w)
		w.steps(convA, at(began, 0, stepPrompt, statusDone), at(began, 1, stepReply, statusDone), at(began, 2, stepPrompt, statusDone),
			at(began, 3, stepTool, statusDone), at(w.now, 8, stepReply, statusDone))
		w.summary(convA, row{})
		wantSaying(t, w, "before", map[int]string{100: saysDone})
		w.pass(time.Second)
		waits := approval(w.now, false)
		waits.idx = 3
		first := []written{at(began, 0, stepPrompt, statusDone), at(began, 1, stepReply, statusDone), at(w.now, 2, stepPrompt, statusDone)}
		w.steps(convA, append(slices.Clone(first), waits)...)
		wantSaying(t, w, "a step that waits", map[int]string{100: saysApproval})
		w.pass(time.Second)
		w.steps(convA, append(slices.Clone(first), at(waits.at, 3, stepTool, statusRunning, 1, 2, 9, 2), at(w.now, 4, stepReply, statusDone))...)
		w.pass(time.Second)
		wantSaying(t, w, "a command left running", map[int]string{100: saysDone})
	})
}

// A reply from after the other has gone is the agent's own, as the logs tell of no other,
// however few looks found its turn: so it no longer waits at the step before.
func TestAReplyAfterAStepInDoubt(t *testing.T) {
	for turns := range 3 { // looks that found the turn before its reply
		inWorld(t, func(t *testing.T, w *world) {
			waits := approval(w.now.Add(time.Minute), true)
			onTurn(w, waits)
			w.agy(200, "--conversation", convA).opens(convA)
			w.look()
			w.end(200)
			for range 3 {
				w.look()
			}
			prompt := at(w.now, 2, stepPrompt, statusDone)
			for range turns {
				w.pass(time.Second)
				w.steps(convA, at(waits.at, 0, stepPrompt, statusDone), waits, prompt)
				w.look()
			}
			w.pass(time.Second)
			w.steps(convA, at(waits.at, 0, stepPrompt, statusDone), waits, prompt, at(w.now, 3, stepReply, statusDone))
			w.summary(convA, row{})
			for range 3 {
				wantSaying(t, w, fmt.Sprintf("after %d looks at its turn", turns), map[int]string{100: saysDone})
			}
		})
	}
}

// The second agy goes back in the conversation to before the step the first waits
// at, which takes that away, and has a turn. The first still waits.
func TestTheOtherGoesBackOverAWait(t *testing.T) {
	for _, turns := range []int{0, 1} {
		inWorld(t, func(t *testing.T, w *world) {
			began := w.now
			waits := approval(w.now.Add(time.Minute), false)
			waits.idx = 3
			before := []written{at(began, 0, stepPrompt, statusDone), at(began, 1, stepReply, statusDone)}
			onTurn(w)
			w.steps(convA, append(slices.Clone(before), at(waits.at, 2, stepPrompt, statusDone), waits)...)
			wantSaying(t, w, "alone", map[int]string{100: saysApproval})
			w.agy(200, "--conversation", convA).opens(convA)
			w.look()
			w.pass(time.Second)
			for i := range turns {
				before = append(before, at(w.now, 2+2*i, stepPrompt, statusDone), at(w.now, 3+2*i, stepReply, statusDone))
			}
			w.steps(convA, before...)
			w.summary(convA, row{})
			w.end(200)
			w.look()
			for range 3 {
				w.pass(time.Minute)
				wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
			}
			// You answer.
			w.steps(convA, append(before, at(w.now, len(before), stepReply, statusDone))...)
			wantSaying(t, w, "once answered", map[int]string{100: saysDone})
		})
	}
}

// A second agy comes once a look has found who is there, before it reads the
// steps, and has a turn that ends before the next.
func TestAVisitDuringALook(t *testing.T) {
	for _, marked := range []bool{false, true} { // by one before it, so that nothing shows it came
		inWorld(t, func(t *testing.T, w *world) {
			waits := approval(w.now.Add(time.Minute), marked)
			onTurn(w, waits)
			waits.status = statusCanceled
			for range 3 {
				w.look()
			}
			w.pass(time.Second)
			theirs := []written{at(waits.at, 0, stepPrompt, statusDone), waits, at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone)}
			w.onRead = func() {
				w.agy(200, "--conversation", convA).opens(convA).shows(convA)
				w.steps(convA, theirs[:3]...)
			}
			w.look()
			if w.onRead != nil {
				t.Fatal("nothing was read")
			}
			w.end(200)
			w.steps(convA, theirs...)
			w.summary(convA, row{})
			for range 3 {
				w.pass(time.Minute)
				wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
			}
		})
	}
}

// A step that another agy marked is found among however many the agent canceled
// since.
func TestManyCanceledSteps(t *testing.T) {
	for _, n := range []int{canceledAtOnce - 1, canceledAtOnce, 3 * canceledAtOnce} {
		for _, looked := range []bool{false, true} {
			inWorld(t, func(t *testing.T, w *world) {
				waits := approval(w.now.Add(time.Minute), false)
				onTurn(w, waits)
				if looked {
					w.look()
				}
				w.pass(time.Second)
				steps := []written{at(waits.at, 0, stepPrompt, statusDone), approval(waits.at, true)}
				for i := range n {
					steps = append(steps, at(w.now, 2+i, stepTool, statusCanceled, 1, 6))
				}
				w.steps(convA, steps...)
				w.summary(convA, row{})
				for range 3 {
					w.pass(time.Minute)
					wantSaying(t, w, fmt.Sprintf("%d canceled since, looked at before: %v", n, looked), map[int]string{100: saysLeft})
				}
				prompt := at(w.now, len(steps), stepPrompt, statusDone)
				w.steps(convA, append(steps, prompt, at(w.now, prompt.idx+1, stepReply, statusDone))...)
				w.pass(time.Minute)
				for range 3 {
					wantSaying(t, w, "after a turn", map[int]string{100: saysDone})
				}
			})
		}
	}
}

// An approval that attn saw it come to alone isn't told either, once another has
// been there.
func TestItsOwnWaitBesideAStepInDoubt(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		waits := approval(w.now.Add(time.Minute), false)
		onTurn(w, waits)
		w.look()
		w.agy(200, "--conversation", convA).opens(convA)
		w.look()
		w.pass(time.Second)
		w.steps(convA, at(waits.at, 0, stepPrompt, statusDone), approval(waits.at, true), at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepTool, statusRunning, 1, 2))
		w.end(200)
		w.look()
		for range 3 {
			w.pass(time.Minute)
			wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
		}
	})
}

// A conversation resumed after a quit or a kill, by you or by attn, has had one
// agy at a time: it is never in doubt, however the looks fall between the end of
// the one and the first steps of the other, which names the conversation as it
// starts and takes the lock a moment later.
func TestAConversationResumed(t *testing.T) {
	const tick = 250 * time.Millisecond
	try := func(name string, was written, every, first time.Duration, letsGo bool) {
		inWorld(t, func(t *testing.T, w *world) {
			prompt := at(w.now, 0, stepPrompt, statusDone)
			was.idx, was.kind, was.at = 1, stepTool, w.now
			w.agy(100).holds(convA)
			w.steps(convA, prompt, was)
			w.summary(convA, row{})
			w.look()
			if was.status != statusDone {
				was.status = statusCanceled // as the next one marks it
			}
			asks, looks := false, 0
			for i := range int(3 * every / tick) {
				w.pass(tick)
				t0 := time.Duration(i) * tick
				switch i {
				case 1:
					if letsGo { // of the conversation, before it ends
						w.procs[100].reopens()
						w.procs[100].ends()
					} else {
						w.end(100)
					}
				case 2: // attn starts the next as soon as the one has ended
					w.agy(200, "--conversation", convA)
				case 4:
					w.procs[200].holds(convA)
					w.steps(convA, prompt, was)
				case 5:
					w.end(100)
				case 6:
					waits := approval(w.now, false)
					waits.idx, asks = 3, true
					w.steps(convA, prompt, was, at(w.now, 2, stepPrompt, statusDone), waits)
					w.summary(convA, row{status: summaryRunning})
				}
				if (t0-first)%every != 0 {
					continue
				}
				says := w.saying()
				if letsGo {
					delete(says, 100)
				}
				for pid, says := range says {
					if says == saysLeft || says == saysShared || asks && pid == 200 && says != saysApproval {
						t.Errorf("%s, a look every %v from %v, lets go: %v: at %v %d says %q", name, every, first, letsGo, t0, pid, says)
					}
				}
				if asks {
					looks++
				}
			}
			if log := w.log.String(); looks < 2 || strings.Contains(log, "pid=200") || !letsGo && strings.Contains(log, "another agy") {
				t.Errorf("%d looks, and the log: %s", looks, log)
			}
		})
	}
	for name, was := range map[string]written{
		"at rest":        {status: statusDone, hist: []int{1, 2, 3}},
		"at an approval": {status: statusWaiting, hist: []int{1, 2, 9}},
		"at work":        {status: statusRunning, hist: []int{1, 2}},
	} {
		for _, every := range []time.Duration{2 * time.Second, 15 * time.Second} {
			for first := time.Duration(0); first < 2*time.Second; first += tick {
				for _, letsGo := range []bool{false, true} {
					try(name, was, every, first, letsGo)
				}
			}
		}
	}
}

// An approval that was shown is taken back without a word that it was answered: the
// run is unknown, with neither a reason it needs you nor what it asked, and says that
// it may still wait.
func TestAnApprovalTakenBack(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, approval(w.now.Add(time.Minute), false))
		if r := w.look().Runs[0]; r.Pending.Tool != "run_command" || r.ChangedAt.IsZero() {
			t.Fatalf("before: %+v", r)
		}
		w.agy(200, "-p", "go on", "--conversation", convA).opens(convA).TTY = ""
		for _, when := range []string{"with both there", "once it has gone"} {
			r := w.look().Runs[0]
			if r.PID != 100 || r.Activity != model.ActivityUnknown || r.Because != "" || r.Pending != (model.Pending{}) || !r.ChangedAt.IsZero() ||
				!strings.HasPrefix(r.Detail, "unknown: it may be waiting for you in its window; ") {
				t.Errorf("%s: %+v", when, r)
			}
			w.end(200)
			w.look()
		}
	})
}

// Why it is unknown is told where you look: on its card and in attn agent show.
func TestTheWordsForTwoAgys(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusDone))
		w.look()
		w.agy(200, "--conversation", convA).opens(convA).shows(convA)
		wantSaying(t, w, "both there", map[int]string{
			100: "unknown | unknown: it may be waiting for you in its window; another agy has this conversation, or a subagent's, open too",
			200: "unknown | unknown: it may be waiting for you in its window; another agy has this conversation, or a subagent's, open too",
		})
		w.end(200)
		w.look()
		wantSaying(t, w, "once it has gone", map[int]string{100: "unknown | unknown: it may be waiting for you in its window; another agy used this conversation, or a subagent's"})

		// Of one that no look at worked attn knows only what it was started with.
		w.steps(convA, at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone))
		w.summary(convA, row{})
		wantSaying(t, w, "after a reply", map[int]string{100: saysDone})
		third := w.agy(300, "--conversation", convA)
		third.openErr = errors.New("no such luck")
		if got := w.saying()[100]; got != "unknown | unknown: it may be waiting for you in its window; another agy may have this conversation, or a subagent's, open too, and attn can't tell" {
			t.Errorf("with one that can't be looked at: %q", got)
		}
		w.end(300)
		w.look()
		wantSaying(t, w, "once that has gone", map[int]string{100: "unknown | unknown: it may be waiting for you in its window; another agy may have used this conversation, or a subagent's"})

		// Until attn does know.
		w.agy(400, "--conversation", convA).opens(convA)
		w.look()
		w.end(400)
		w.look()
		wantSaying(t, w, "after one that a look found there", map[int]string{100: saysLeft})
	})
}

// The doubt that one leaves of which attn knows only what it was started with is as
// any other: it is over at the agent's next reply, and hides an approval till then.
func TestADoubtWithNobodyThere(t *testing.T) {
	const maybe = "unknown | " + unknownMaybe
	for _, looks := range []int{0, 2} { // at the turn that ends it
		inWorld(t, func(t *testing.T, w *world) {
			onTurn(w, at(w.now, 1, stepReply, statusDone))
			w.summary(convA, row{})
			w.look()
			visits := func(pid int) {
				w.agy(pid, "--conversation", convA).openErr = errors.New("no such luck")
				w.look()
				w.end(pid)
				w.look()
			}
			visits(200)
			for range 3 {
				w.pass(time.Minute)
				wantSaying(t, w, "at rest", map[int]string{100: maybe})
			}
			prompt := at(w.now, 2, stepPrompt, statusDone)
			w.steps(convA, prompt)
			for range looks {
				wantSaying(t, w, "at work", map[int]string{100: maybe})
			}
			w.pass(time.Second)
			w.steps(convA, prompt, at(w.now, 3, stepReply, statusDone))
			for range 3 {
				wantSaying(t, w, "after its next reply", map[int]string{100: saysDone})
				w.pass(time.Minute)
			}
			waits := approval(w.now, false)
			waits.idx = 5
			w.steps(convA, at(w.now, 4, stepPrompt, statusDone), waits)
			w.look()
			visits(300)
			wantSaying(t, w, "at an approval", map[int]string{100: maybe})
		})
	}
}

// The log says once that an agent has come into doubt and why, and once that it is
// out of it, never with the conversation's id.
func TestDoubtIsLogged(t *testing.T) {
	const doubt = `another agy has been on an agy's conversation, so attn can't tell what that one does" pid=100 why=`
	const maybe = `another agy may have been on an agy's conversation, so attn can't tell what that one does" pid=100 why=`
	const over = `attn can tell again what an agy does" pid=100 why=`
	for _, tt := range []struct {
		name                string
		seen, moves, unread bool
		doubted, trusts     string
	}{
		{"seen by its steps", false, false, false, doubt + `"a step of its is marked canceled"`, over + `"it has replied since"`},
		{"started with it, and never looked at", true, false, true, maybe + `"it was started with it, and no look at it worked" other=200`, over + `"it has replied since"`},
		{"seen by a look", true, false, false, doubt + `"a look found it there" other=200`, over + `"it has replied since"`},
		{"and on another conversation", true, true, false, doubt + `"a look found it there" other=200`, over + `"it is on another conversation"`},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			wantLines := func(when string, want ...string) {
				t.Helper()
				var got []string
				for line := range strings.Lines(w.log.String()) {
					if _, text, ok := strings.Cut(line, ` level=INFO msg="`); ok {
						got = append(got, strings.TrimSpace(text))
					}
				}
				if !slices.Equal(got, want) || strings.Contains(w.log.String(), convA) {
					t.Errorf("%s, %s: %q, want %q", tt.name, when, got, want)
				}
			}
			waits := approval(w.now.Add(time.Minute), false)
			first := onTurn(w, waits)
			w.look()
			wantLines("alone")
			if tt.seen {
				second := w.agy(200, "-p", "go on", "--conversation", convA).opens(convA)
				second.TTY = ""
				if tt.unread {
					second.openErr = errors.New("no such luck")
				}
				w.look()
				w.end(200)
				w.look()
			}
			w.steps(convA, at(waits.at, 0, stepPrompt, statusDone), approval(waits.at, true))
			for range 3 {
				w.look()
			}
			wantLines("in doubt", tt.doubted)
			w.pass(time.Second)
			if w.steps(convA, at(waits.at, 0, stepPrompt, statusDone), at(w.now, 1, stepTool, statusDone, 1, 2, 9, 3), at(w.now, 2, stepReply, statusDone)); tt.moves {
				first.holds(convB)
			}
			for range 3 {
				w.look()
			}
			wantLines("out of it", tt.doubted, tt.trusts)
		})
	}
}

// Once the agent has replied again, what its subagent does is told as before,
// though that has written nothing since the second agy went.
func TestASubagentAtWorkAfterAVisit(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		began := w.now
		onTurn(w, at(began, 1, stepReply, statusDone))
		w.summary(convA, row{busy: true})
		w.steps(convB, at(began, 0, stepPrompt, statusDone), at(w.now, 1, stepTool, statusDone, 1, 2, 3))
		w.summary(convB, row{parent: convA, status: summaryRunning})
		working := map[int]string{100: "running | " + detailBackground}
		w.pass(time.Minute)
		wantSaying(t, w, "before", working)
		w.agy(200, "--conversation", convA).opens(convA)
		w.look()
		w.end(200)
		w.look()
		wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
		w.pass(time.Second)
		w.steps(convA, at(began, 1, stepReply, statusDone), at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone))
		w.pass(time.Minute)
		wantSaying(t, w, "after a turn", working)
	})
}

// The second's turn took more steps than the first's next ones, so its last step stays in the
// last place. Once the first has replied since, what the first does is told by its own newest.
func TestTheOthersLongerTurn(t *testing.T) {
	const failed = "needs_you | error | error"
	theirs := map[string]func(time.Time, int) written{
		"reply": func(at time.Time, idx int) written {
			return written{idx: idx, kind: stepReply, status: statusDone, at: at}
		},
		"error": func(at time.Time, idx int) written {
			return final(written{idx: idx, kind: stepError, status: statusDone, at: at})
		},
		"reply that failed": blocked,
		"approval":          func(at time.Time, idx int) written { s := approval(at, false); s.idx = idx; return s },
	}
	working := row{status: summaryRunning, busy: true}
	for _, tt := range []struct {
		name string
		// does is the first's next turn after its reply, from place 4 at now.
		does func(now time.Time) []written
		list row
		// want is what it says a minute later, and late what it says after 3 more.
		want, late string
	}{
		{"nothing more", nil, row{}, saysDone, saysDone},
		{"it replies again", func(now time.Time) []written {
			return []written{at(now, 4, stepPrompt, statusDone), at(now, 5, stepReply, statusDone)}
		}, row{}, saysDone, saysDone},
		{"its reply fails, and is to be tried again", func(now time.Time) []written {
			return []written{at(now, 4, stepPrompt, statusDone), blocked(now, 5), at(now, 6, stepError, statusDone)}
		}, working, saysBusy, "unknown | " + unknownRetry},
		{"its reply fails, and agy gives up", func(now time.Time) []written {
			return []written{at(now, 4, stepPrompt, statusDone), blocked(now, 5), at(now, 6, stepError, statusDone)}
		}, row{}, failed, failed},
		{"it waits", func(now time.Time) []written {
			s := approval(now, false)
			s.idx = 5
			return []written{at(now, 4, stepPrompt, statusDone), s}
		}, working, saysApproval, saysApproval},
		{"its command runs", func(now time.Time) []written {
			return []written{at(now, 4, stepPrompt, statusDone), at(now, 5, stepTool, statusRunning, 1, 2)}
		}, working, saysBusy, saysBusy},
		{"it left a command, and runs the next one", func(now time.Time) []written {
			return []written{at(now, 4, stepTool, statusRunning, 1, 2), at(now.Add(5*time.Second), 5, stepReply, statusDone), at(now.Add(6*time.Second), 6, stepTool, statusRunning, 1, 2)}
		}, working, saysBusy, saysBusy},
		{"it left a command, and writes its reply", func(now time.Time) []written {
			return []written{at(now, 4, stepPrompt, statusDone), at(now, 5, stepTool, statusRunning, 1, 2), at(now.Add(5*time.Second), 6, stepReply, statusGenerating)}
		}, working, saysBusy, saysBusy},
		{"a command it left ends after its reply", func(now time.Time) []written {
			return []written{at(now, 4, stepPrompt, statusDone), at(now.Add(5*time.Second), 5, stepTool, statusDone, 1, 2, 3), at(now, 6, stepReply, statusDone)}
		}, row{}, saysDone, saysDone},
	} {
		for ends, last := range theirs {
			t.Run("the other's ends in: "+ends+". "+tt.name, func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					w.agy(100).holds(convA)
					w.pass(time.Minute)
					rows := []written{at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone)}
					w.steps(convA, rows...)
					w.summary(convA, row{})
					w.look()
					w.agy(200, "--conversation", convA).opens(convA).shows(convA)
					w.pass(time.Second)
					w.look()
					rows = append(rows, at(w.now, 2, stepPrompt, statusDone))
					for idx := 3; idx < 9; idx++ {
						rows = append(rows, at(w.now, idx, stepTool, statusDone, 1, 2, 3))
					}
					rows = append(rows, last(w.now, 9))
					w.steps(convA, rows...)
					w.pass(time.Second)
					w.end(200)
					for range 3 {
						w.look()
						w.pass(2 * time.Second)
					}
					wantSaying(t, w, "once the other has gone", map[int]string{100: saysLeft})
					w.pass(time.Minute)
					rows[2], rows[3] = at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone)
					w.steps(convA, rows...)
					w.pass(time.Second)
					wantSaying(t, w, "once it has replied", map[int]string{100: saysDone})
					w.pass(time.Minute)
					if tt.does != nil {
						more := tt.does(w.now)
						copy(rows[4:], more)
					}
					w.steps(convA, rows...)
					w.summary(convA, tt.list)
					w.pass(time.Minute)
					wantSaying(t, w, "a minute later", map[int]string{100: tt.want})
					w.pass(retryLag)
					wantSaying(t, w, "3 more minutes later", map[int]string{100: tt.late})
				})
			})
		}
	}
}

// What the first left unfinished before its reply is judged by that reply too, though the
// last one by place is the second's: a command is over the turn that began it, and its card
// says that one was left, for as many turns as it runs on. What waits for you still shows,
// and a status attn doesn't know is still told as that.
func TestWhatTheFirstLeftBeforeItsReply(t *testing.T) {
	type left struct {
		step     written
		subagent bool
		turns    int
		want     string
		shell    bool
	}
	for name, tt := range map[string]left{
		"a command":                       {written{kind: stepTool, status: statusRunning, hist: []int{1, 2}}, false, 5, saysDone, true},
		"a command, and a subagent":       {written{kind: stepTool, status: statusRunning, hist: []int{1, 2}}, true, 5, "running | " + detailBackground, false},
		"a question":                      {approval(time.Time{}, false), false, 1, saysApproval, false},
		"a status that attn doesn't know": {written{kind: stepTool, status: 42, hist: []int{42}}, false, 1, "unknown | " + mayWait + "a step with status 42, which attn doesn't know", false},
	} {
		for _, theirs := range []int{5, 13} {
			t.Run(fmt.Sprintf("%s, and the other's turn took %d steps", name, theirs), func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					w.agy(100).holds(convA)
					rows := []written{at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone)}
					next := len(rows)
					w.steps(convA, rows...)
					w.summary(convA, row{})
					w.look()
					w.agy(200, "--conversation", convA).opens(convA).shows(convA)
					w.pass(time.Second)
					rows = append(rows, at(w.now, 2, stepPrompt, statusDone))
					for range theirs - 2 {
						rows = append(rows, at(w.now, len(rows), stepTool, statusDone, 1, 2, 3))
					}
					rows = append(rows, at(w.now, len(rows), stepReply, statusDone))
					w.steps(convA, rows...)
					w.pass(time.Second)
					w.look()
					w.end(200)
					for range 3 {
						w.pass(2 * time.Second)
						w.look()
					}
					// does writes the first's next step, over the other's while there is one there.
					does := func(s written) {
						s.idx, s.at = next, w.now
						rows = append(rows[:next], append([]written{s}, rows[min(next+1, len(rows)):]...)...)
						next++
						w.steps(convA, rows...)
						w.summary(convA, row{busy: true})
					}
					w.pass(time.Minute)
					does(at(w.now, 0, stepPrompt, statusDone))
					does(tt.step)
					if tt.subagent {
						w.steps(convB, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepTool, statusRunning, 1, 2))
						w.summary(convB, row{parent: convA, status: summaryRunning, busy: true})
					}
					for turn := range tt.turns {
						if turn > 0 {
							w.pass(time.Minute)
							does(at(w.now, 0, stepPrompt, statusDone))
						}
						w.pass(3 * time.Second)
						does(at(w.now, 0, stepReply, statusDone))
						w.pass(5 * time.Second)
						if r := w.look().Runs[0]; said(r) != tt.want || r.ShellLeft != tt.shell {
							t.Errorf("after turn %d it says %q, a command left: %t; want %q and %t", turn+1, said(r), r.ShellLeft, tt.want, tt.shell)
						}
					}
				})
			})
		}
	}
}

// Which step says what the agent does, by its place and by its time.
func TestTheAgentsLatestStep(t *testing.T) {
	over := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	dated := func(after time.Duration) *step { return &step{at: over.Add(after)} }
	for name, tt := range map[string]struct {
		last, newest *step
		newer        bool
	}{
		"the last is the other's, and the agent did more":   {dated(-time.Second), dated(time.Second), true},
		"the last is of the moment the other left":          {dated(0), dated(time.Second), true},
		"the last is the agent's own":                       {dated(time.Second), dated(2 * time.Second), false},
		"none is from after the other left":                 {dated(-2 * time.Second), dated(-time.Second), false},
		"the newest is dated ahead, as the clock went back": {dated(-time.Second), dated(2 * time.Minute), false},
		"there is no newest":                                {dated(-time.Second), nil, false},
		"there is none at all":                              {nil, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			want := tt.last
			if tt.newer {
				want = tt.newest
			}
			h := past{until: over, over: over}
			if got := h.latest(conversation{steps: steps{last: tt.last, newest: tt.newest}}, over.Add(time.Minute)).steps.last; got != want {
				t.Errorf("takes the one of %v, want %v", got, want)
			}
		})
	}
}

// Which open steps are over with the agent's last reply, where that is told by its time.
func TestWhatTheAgentsLatestReplyEnds(t *testing.T) {
	over := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	spoke := over.Add(time.Minute)
	for name, tt := range map[string]struct {
		o    step
		ends bool
	}{
		"it runs from before the reply":     {step{status: statusRunning, at: spoke.Add(-time.Second)}, true},
		"it runs since that moment":         {step{status: statusRunning, at: spoke}, false},
		"it began after the reply":          {step{status: statusRunning, at: spoke.Add(time.Second)}, false},
		"its time can't be read":            {step{status: statusRunning}, false},
		"it waits for you":                  {step{status: statusWaiting, at: spoke.Add(-time.Second)}, false},
		"it has a status attn doesn't know": {step{status: 42, at: spoke.Add(-time.Second)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := past{until: over, over: over}
			read := conversation{steps: steps{open: []step{tt.o}, last: &step{at: over}, newest: &step{at: spoke}, spoke: spoke}}
			got := h.latest(read, spoke.Add(time.Minute)).steps.open
			if ends := len(got) == 0; ends != tt.ends {
				t.Errorf("it is over: %t, want %t", ends, tt.ends)
			}
			if read.steps.open[0].status != tt.o.status {
				t.Error("it changed the steps as they were read")
			}
		})
	}
}

// With no other agy ever there the last step is the last by place, whatever its time.
func TestTheLastStepOfOneAgy(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100).holds(convA)
		w.pass(time.Minute)
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now.Add(30*time.Second), 1, stepReply, statusDone), blocked(w.now, 2))
		w.summary(convA, row{})
		w.pass(time.Minute)
		wantSaying(t, w, "its reply failed", map[int]string{100: "needs_you | error | error"})
		if got := w.a.agys[node.ProcessKey(100, p.Start)].past; !got.over.IsZero() || got.unsettled() {
			t.Errorf("another was there by %v, and it was over by %v", got.until, got.over)
		}
	})
}

// A reply that was being written when the second went is the first's once it is
// finished, and then the first is past all before it.
func TestAReplyBeingWrittenAsTheOtherGoes(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusDone))
		w.look()
		w.agy(200, "--conversation", convA).opens(convA).shows(convA)
		w.look()
		w.pass(time.Second)
		command := at(w.now, 3, stepTool, statusRunning, 1, 2)
		writes := func(status int) {
			w.steps(convA, at(command.at, 2, stepPrompt, statusDone), command, at(w.now, 4, stepReply, status))
		}
		writes(statusGenerating)
		w.end(200)
		w.look()
		w.pass(time.Second)
		wantSaying(t, w, "being written", map[int]string{100: saysLeft})
		writes(statusDone)
		w.summary(convA, row{busy: true})
		w.pass(time.Minute)
		wantSaying(t, w, "written", map[int]string{100: saysDone})
	})
}

// Where nothing says when an agy came to the conversation, a reply after a step
// that waits doesn't say either that the step is over.
func TestAWaitOfAnAgyWhoseLogIsInOtherWords(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, approval(w.now.Add(time.Minute), true), at(w.now.Add(time.Minute), 2, stepPrompt, statusDone), at(w.now.Add(time.Minute), 3, stepReply, statusDone))
		w.summary(convA, row{})
		w.newLog(p.log, "1.6.4")
		w.pass(time.Minute)
		for range 3 {
			wantSaying(t, w, "after another's reply", map[int]string{100: "unknown | " + unknownWhose})
			w.pass(time.Minute)
		}
	})
}

// A command that one agy started and was gone, and that the next marked
// canceled, isn't one the first has left running.
func TestACommandOfAnAgyThatHasGone(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusDone))
		w.summary(convA, row{})
		w.look()
		var began time.Time
		for i := range 2 {
			w.pass(time.Second)
			w.agy(200+i, "--conversation", convA).opens(convA)
			w.pass(time.Second)
			if i == 0 {
				began = w.now
				w.steps(convA, at(began, 2, stepPrompt, statusDone), at(began, 3, stepTool, statusRunning, 1, 2), at(began, 4, stepReply, statusDone))
			} else {
				w.steps(convA, at(began, 2, stepPrompt, statusDone), at(began, 3, stepTool, statusCanceled, 1, 2), at(began, 4, stepReply, statusDone))
			}
			w.look()
			w.end(200 + i)
			w.look()
			w.pass(time.Second)
			w.look()
		}
		w.pass(time.Second)
		turn := []written{at(began, 2, stepPrompt, statusDone), at(began, 3, stepTool, statusCanceled, 1, 2), at(w.now, 5, stepPrompt, statusDone), at(w.now, 6, stepReply, statusDone)}
		w.steps(convA, turn[:3]...)
		w.look()
		w.steps(convA, turn...)
		w.pass(time.Minute)
		if r := w.look().Runs[0]; said(r) != saysDone || r.ShellLeft {
			t.Errorf("says %q, a command left: %v", said(r), r.ShellLeft)
		}
	})
}

// What began after the last look without the second agy can be either's, though it
// is marked: a third can have come and gone before the second.
func TestAWaitJustBeforeTheSecondCame(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		second := w.agy(200)
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.look()
		w.pass(time.Second)
		waits := w.now
		w.pass(time.Second)
		second.opens(convA)
		w.steps(convA, approval(waits, true))
		w.summary(convA, row{})
		wantSaying(t, w, "with both there", map[int]string{100: saysShared, 200: saysShared})
		w.end(200)
		w.look()
		wantSaying(t, w, "once it has gone", map[int]string{100: saysLeft})
	})
}

// Of three, one can have marked another's step canceled, and both be gone. What
// began before the last of them came can be the other's.
func TestAThirdAgy(t *testing.T) {
	for i := range 20 { // the agys are looked at in no order
		replaces := i%2 == 0 // the second, before a look finds both
		inWorld(t, func(t *testing.T, w *world) {
			onTurn(w, at(w.now, 1, stepReply, statusDone))
			w.look()
			w.pass(time.Second)
			w.agy(200, "--conversation", convA).opens(convA)
			w.pass(time.Second)
			w.steps(convA, at(w.now, 2, stepPrompt, statusDone), at(w.now, 3, stepTool, statusCanceled, 1, 2, 9).calls("run_command"))
			w.pass(time.Second)
			want := map[int]string{100: saysShared, 200: saysShared, 300: saysShared}
			if replaces {
				w.end(200)
				delete(want, 200)
			}
			w.agy(300, "--conversation", convA).opens(convA)
			wantSaying(t, w, "with all there", want)
			w.end(200)
			w.end(300)
			w.pass(time.Second)
			w.look()
			wantSaying(t, w, "with both gone", map[int]string{100: saysLeft})
		})
	}
}

// Left alone on a conversation whose lock the first held, the second is never
// idle or done.
func TestTheSecondAgyAlone(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusDone))
		w.agy(200, "--conversation", convA).opens(convA)
		wantSaying(t, w, "with both there", map[int]string{100: saysShared, 200: saysShared})
		w.end(100)
		w.look()
		wantSaying(t, w, "once the first has gone", map[int]string{200: saysUnheld})
		w.restart()
		wantSaying(t, w, "to a new daemon", map[int]string{200: saysUnheld})
		// It moves to a conversation of its own.
		w.procs[200].holds(convB)
		w.steps(convB)
		w.summary(convB, row{})
		wantSaying(t, w, "after a /clear", map[int]string{200: saysDone})
	})
}

// The first has just gone to a conversation of its own when a look at it fails, which finds a
// second there. What attn knows of that one holds once a look at the first works again, but
// until then the first's card stays with the conversation it was on.
func TestASecondFoundAsALookAtTheFirstFails(t *testing.T) {
	for name, log := range map[string]func(w *world, p *proc){
		"the second's log tells where it is": func(_ *world, p *proc) { p.shows(convB) },
		"its log is in other words":          func(w *world, p *proc) { w.newLog(p.log, "1.7.0") },
		"its log is elsewhere":               func(_ *world, p *proc) { p.hasNoLog() },
	} {
		for fails := range 3 {
			for _, takes := range []bool{true, false} { // the step the first waits at
				t.Run(fmt.Sprintf("%s, %d looks fail, takes it away %t", name, fails, takes), func(t *testing.T) {
					inWorld(t, func(t *testing.T, w *world) {
						p := w.agy(100).holds(convA)
						w.pass(time.Minute)
						rows := []written{at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone)}
						for _, id := range []string{convA, convB} {
							w.steps(id, rows...)
							w.summary(id, row{})
						}
						w.pass(time.Minute)
						w.look()
						p.holds(convB)
						w.pass(time.Second)
						waits := approval(w.now, false)
						waits.idx = 3
						w.steps(convB, slices.Concat(rows, []written{at(w.now, 2, stepPrompt, statusDone), waits})...)
						w.pass(time.Second)
						log(w, w.agy(200, "--conversation", convB).opens(convB))
						if takes {
							w.steps(convB, rows...)
						}
						look := func(when, on string) {
							t.Helper()
							w.pass(2 * time.Second)
							for _, r := range w.look().Runs {
								if r.PID == p.PID && (r.Conversation.SessionID != on || r.Activity != model.ActivityUnknown) {
									t.Errorf("%s: on %s, says %q; want it on %s, and unknown", when, r.Conversation.SessionID, said(r), on)
								}
							}
						}
						p.openErr = errors.New("made up")
						for range fails {
							look("while no look at it works", convA)
						}
						p.openErr = nil
						if fails == 0 {
							look("while the second is there", convB)
						}
						w.end(200)
						for range 3 {
							look("once the second has gone", convB)
						}
					})
				})
			}
		}
	}
}

// Either agy moving to another conversation leaves the other alone on theirs.
func TestOneOfTwoMovesOn(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		first := onTurn(w, approval(w.now.Add(time.Minute), false))
		w.look()
		second := w.agy(200, "--conversation", convA).opens(convA)
		w.look()
		w.steps(convB)
		w.summary(convB, row{})
		second.holds(convB)
		wantSaying(t, w, "the second moved", map[int]string{100: saysLeft, 200: saysDone})
		second.closes(convB).opens(convA).shows(convA)
		w.look()
		wantSaying(t, w, "and came back", map[int]string{100: saysShared, 200: saysShared})
		first.holds(convB)
		w.steps(convB, approval(w.now, false))
		wantSaying(t, w, "the first moved", map[int]string{100: saysApproval, 200: saysUnheld})
	})
}

// A second agy on a subagent's conversation makes its agent's unknown too.
func TestASecondAgyOnASubagents(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepTool, statusRunning)).opens(convB)
		w.steps(convB, at(w.now, 0, stepReply, statusGenerating))
		w.summary(convB, row{parent: convA, status: summaryRunning})
		wantSaying(t, w, "alone", map[int]string{100: saysBusy})
		w.agy(200, "--conversation", convB).holds(convB)
		wantSaying(t, w, "with a second", map[int]string{100: saysShared, 200: saysShared})
	})
}

// A look at the second that fails doesn't make it gone, nor say that it is there.
func TestASecondAgyThatCantBeLookedAt(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, approval(w.now.Add(time.Minute), false))
		second := w.agy(200).opens(convA)
		w.look()
		second.openErr = errors.New("no such luck")
		for range 3 {
			if got := w.saying()[100]; got != "unknown | "+unknownSecond {
				t.Errorf("the first says %q", got)
			}
		}
		second.openErr = nil
		second.closes(convA)
		if got := w.saying(); got[100] != saysShared || got[200] != saysShared {
			t.Errorf("once it can be looked at again: %v", got)
		}
	})
}

// A process with no lock whose command line names a conversation is never idle,
// whoever else is there.
func TestNoLockOnTheConversationItWasGiven(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.steps(convA, at(w.now, 0, stepReply, statusDone))
		w.summary(convA, row{title: "Fix the tests"})
		w.agy(200, "--conversation", convA)
		for range 3 {
			r := w.look().Runs[0]
			if said(r) != saysUnheld || r.Conversation.SessionID != convA || r.Conversation.Title != "Fix the tests" {
				t.Errorf("says %q on %q, titled %q", said(r), r.Conversation.SessionID, r.Conversation.Title)
			}
			w.pass(time.Minute)
		}
	})
}

// Two agys, each on its own conversation, have nothing to do with each other.
func TestTwoAgysApart(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(200).holds(convB)
		w.steps(convB, at(w.now, 0, stepReply, statusDone))
		w.summary(convB, row{})
		onTurn(w, approval(w.now.Add(time.Minute), false))
		w.agy(300)
		wantSaying(t, w, "apart", map[int]string{100: saysApproval, 200: saysDone, 300: saysDone})
		for _, p := range w.a.agys {
			if p.past.doubt != "" {
				t.Errorf("the agy %d is taken for one of two", p.proc.PID)
			}
		}
	})
}
