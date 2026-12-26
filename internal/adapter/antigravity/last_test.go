package antigravity

import (
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// An agent you have marked seen, as another agy is told to go on with its last conversation
// (-c), which can be the agent's: at a look before that one has a log, and at those after.
// The agent stays seen only where it does the very same.
func TestAnotherGoesOnWithTheLast(t *testing.T) {
	const (
		approval, done, works = "needs_you | approval", "needs_you | turn_done", "running | "
		unread                = ", unread"
		unknown               = "unknown | " + unread
	)
	busy, idle := row{status: summaryRunning, busy: true}, row{}
	asks := func(w *world, idx int) written {
		return at(w.now, idx, stepTool, statusWaiting, 1, 2, 9).calls("run_command")
	}
	ran := func(w *world, idx int) written {
		return at(w.now, idx, stepTool, statusDone).calls("run_command")
	}
	// since is s, a step that has waited before, as was has it.
	since := func(s written, was []written) written {
		s.waited = was[1].at
		return s
	}
	reply := func(w *world, idx int) written { return at(w.now, idx, stepReply, statusDone) }
	for _, tt := range []struct {
		name  string
		row   row
		first func(w *world) written // the step after its prompt
		// then is what it has done by the first look at the other, in place of first or
		// after it, nil for nothing.
		then                func(w *world, was []written) []written
		joins               bool // the other goes on with the agent's conversation
		before, once, after string
	}{
		{"it waits for the same approval", busy, func(w *world) written { return asks(w, 1) }, nil, false, approval, approval, approval},
		{"its turn is over", idle, func(w *world) written { return reply(w, 1) }, nil, false, done, done, done},
		{"it works", busy, func(w *world) written { return at(w.now, 1, stepTool, statusRunning, 1, 2) }, nil, false, works, works, works},
		{"it worked, and asks", busy, func(w *world) written { return ran(w, 1) }, func(w *world, was []written) []written {
			return append(was, asks(w, 2))
		}, false, works, unknown, approval + unread},
		{"it asks for another approval of the same tool", busy, func(w *world) written { return asks(w, 1) }, func(w *world, was []written) []written {
			return []written{was[0], since(ran(w, 1), was), asks(w, 2)}
		}, false, approval, unknown, approval + unread},
		{"the same step asks anew", busy, func(w *world) written { return asks(w, 1) }, func(w *world, was []written) []written {
			return []written{was[0], since(asks(w, 1), was)}
		}, false, approval, unknown, approval + unread},
		{"another turn of its is over", idle, func(w *world) written { return reply(w, 1) }, func(w *world, was []written) []written {
			return append(was, at(w.now, 2, stepPrompt, statusDone), reply(w, 3))
		}, false, done, unknown, done + unread},
		{"the other goes on with the agent's", busy, func(w *world) written { return asks(w, 1) }, nil, true, approval, approval, unknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inNodesWorld(t, func(t *testing.T, w *world) {
				p := w.agy(100).holds(convA)
				w.wait(time.Minute)
				steps := []written{at(w.now.Add(-10*time.Second), 0, stepPrompt, statusDone), tt.first(w)}
				w.steps(convA, steps...)
				w.summary(convA, tt.row)
				d := w.daemonOn(sqlitetest.Open(t))
				defer d.stop()
				d.n.SetWatched(true)
				ids := map[string]int{state.AgentID("local", node.ProcessKey(100, p.Start)): 100}
				seen := d.look(w, ids)[100]
				if _, err := d.s.Act(seen.ID, model.ActionSeen, model.ActionRequest{}, "seen", time.Now()); err != nil {
					t.Fatal(err)
				}
				looks := func(when, want string) {
					t.Helper()
					a := d.look(w, ids)[100]
					got := string(a.State) + " | " + string(a.Because)
					if a.Unread {
						got += unread
					}
					if got != want {
						t.Errorf("%s: %q, want %q", when, got, want)
					}
					if same := a.Since.Equal(seen.Since); same != (want == tt.before) {
						t.Errorf("%s: since %v, and %v before", when, a.Since, seen.Since)
					}
				}
				looks("before", tt.before)

				other := w.agy(200, "-c")
				other.logsLate()
				if tt.then != nil {
					w.steps(convA, tt.then(w, steps)...)
				}
				looks("as the other starts", tt.once)
				if other.logComes(); tt.joins {
					other.opens(convA).shows(convA)
				} else {
					other.holds(convB)
				}
				looks("once it is on a conversation", tt.after)
				looks("a look later", tt.after)
			})
		})
	}
}

// Where attn starts again just then, there is no last look to go by, and it says that it
// can't tell. The approval shows at the next look.
func TestAttnRestartsAsAnotherGoesOnWithTheLast(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, approval(w.now, false))
		w.look()
		other := w.agy(200, "-c")
		other.logsLate()
		w.restart()
		if got := w.saying()[100]; got != "unknown | "+unknownLast {
			t.Errorf("as attn starts again: %q", got)
		}
		other.logComes()
		other.holds(convB)
		if got := w.saying()[100]; got != saysApproval {
			t.Errorf("then: %q, want %q", got, saysApproval)
		}
	})
}
