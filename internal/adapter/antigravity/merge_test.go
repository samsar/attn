package antigravity

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/state/statetest"
)

// What the board shows comes of the looks and the hooks' events together, as
// the node merges them. In these tests a world's clock is the bubble's own.

// onNode runs a node over w, with a board open or not.
func (w *world) onNode(watched bool) *local.Node {
	w.t.Helper()
	n := local.New(harness.NewRegistry(w.a), local.Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})
	n.SetWatched(watched)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.Run(w.t.Context())
	}()
	w.t.Cleanup(func() { <-done })
	w.wait(0)
	return n
}

// wait lets d pass.
func (w *world) wait(d time.Duration) {
	w.settle()
	time.Sleep(d)
	synctest.Wait()
	w.now = time.Now()
}

// inNodesWorld is inWorld by the bubble's own clock.
func inNodesWorld(t *testing.T, test func(t *testing.T, w *world)) {
	t.Helper()
	inWorld(t, func(t *testing.T, w *world) {
		w.now, w.cfg.Now = time.Now(), time.Now
		w.restart()
		test(t, w)
	})
}

// hook has agy's hook event of pid's process reach n, its payload as agy
// writes one.
func (w *world) hook(n *local.Node, pid int, event, payload string) {
	w.t.Helper()
	e, ok := ReadHook(event, []byte(payload))
	if !ok {
		w.t.Fatalf("%s isn't taken", event)
	}
	e.At, e.Ancestry = w.now, []string{"pid:1:1", node.ProcessKey(pid, w.procs[pid].Start)}
	n.Ingest(e)
}

// shown is what n shows of its one run.
func (w *world) shown(n *local.Node) string {
	w.t.Helper()
	runs := n.Snapshot().Runs
	if len(runs) != 1 {
		w.t.Fatalf("%d runs, want 1", len(runs))
	}
	return said(runs[0])
}

// always checks what n shows now and for a while, look after look.
func (w *world) always(n *local.Node, when, want string) {
	w.t.Helper()
	for range 40 {
		if got := w.shown(n); got != want {
			w.t.Fatalf("%s: %q, want %q", when, got, want)
		}
		w.wait(500 * time.Millisecond)
	}
}

func payloadOf(conversation, root string, more ...string) string {
	return "{" + strings.Join(append([]string{`"conversationId":"` + conversation + `","rootConversationId":"` + root + `"`}, more...), ",") + "}"
}

// A subagent waits for your approval, which only its steps say. Nothing its
// agent's hooks report meanwhile hides that.
func TestASubagentsApprovalStaysThroughItsAgentsHooks(t *testing.T) {
	calls := func(w *world, n *local.Node) {
		for i := range 5 {
			w.hook(n, 100, HookPreInvocation, payloadOf(convA, convA, `"lastUserInput":"go on"`, `"invocationNum":`+string(rune('1'+i))))
			w.wait(700 * time.Millisecond)
		}
	}
	for _, tt := range []struct {
		name string
		do   func(w *world, n *local.Node)
	}{
		{"model calls", calls},
		{"the subagent's own", func(w *world, n *local.Node) { w.hook(n, 100, HookPreInvocation, payloadOf(convB, convA)) }},
		{"the turn's end", func(w *world, n *local.Node) { w.hook(n, 100, HookStop, payloadOf(convA, convA, `"fullyIdle":false`)) }},
		{"the turn's end in an error", func(w *world, n *local.Node) {
			w.hook(n, 100, HookStop, payloadOf(convA, convA, `"fullyIdle":false`, `"error":"no more"`))
		}},
		{"an end that doesn't say whether work runs", func(w *world, n *local.Node) {
			w.hook(n, 100, HookStop, payloadOf(convA, convA, `"error":"no more"`))
		}},
		{"another subagent's end", func(w *world, n *local.Node) { w.hook(n, 100, HookStop, payloadOf(convC, convA, `"fullyIdle":true`)) }},
		{"a second prompt", func(w *world, n *local.Node) {
			w.steps(convA, at(w.now.Add(-time.Minute), 0, stepPrompt, statusDone), at(w.now.Add(-time.Second), 1, stepReply, statusDone), at(w.now, 2, stepPrompt, statusDone))
			w.hook(n, 100, HookPreInvocation, payloadOf(convA, convA, `"lastUserInput":"and this"`))
			w.wait(time.Second)
			w.steps(convA, at(w.now.Add(-time.Minute), 0, stepPrompt, statusDone), at(w.now.Add(-time.Second), 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusGenerating))
			calls(w, n)
		}},
	} {
		for _, first := range []string{"seen before", "seen after"} {
			t.Run(tt.name+", the wait "+first, func(t *testing.T) {
				inNodesWorld(t, func(t *testing.T, w *world) {
					w.agy(100).holds(convA)
					w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepTool, statusRunning))
					w.summary(convA, row{status: summaryRunning, busy: true})
					n := w.onNode(true)
					w.wait(5 * time.Second)
					if got := w.shown(n); got != saysBusy {
						t.Fatalf("at first: %q", got)
					}
					asks := at(w.now, 1, stepTool, statusWaiting, 1, 2, 9).calls("run_command")
					w.steps(convB, at(w.now, 0, stepSystem, statusDone), asks)
					w.summary(convB, row{parent: convA, status: summaryRunning})
					if first == "seen before" {
						w.wait(2 * time.Second)
						if got := w.shown(n); got != saysApproval {
							t.Fatalf("once it asks: %q", got)
						}
						tt.do(w, n)
					} else {
						tt.do(w, n)
						w.wait(2 * time.Second)
					}
					w.always(n, "while it waits", saysApproval)

					// You say no, and it goes on.
					w.steps(convB, at(w.now, 1, stepTool, statusDone, 1, 2, 9, 3).calls("run_command"), at(w.now, 2, stepReply, statusGenerating))
					w.steps(convA, at(w.now, 4, stepReply, statusGenerating))
					w.wait(2 * time.Second)
					w.always(n, "once answered", saysBusy)
				})
			})
		}
	}
}

// A turn's end that says all of it is over hides no approval of a subagent's that still
// waits: the next look shows it again, however old it is. agy isn't known to send one then.
func TestATurnsEndHidesNoApproval(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		w.agy(100).holds(convA)
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
		w.summary(convA, row{status: summaryRunning, busy: true})
		w.steps(convB, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepTool, statusWaiting, 1, 2, 9).calls("run_command"))
		w.summary(convB, row{parent: convA, status: summaryRunning})
		n := w.onNode(true)
		w.wait(time.Minute)
		if got := w.shown(n); got != saysApproval {
			t.Fatalf("once it asks: %q", got)
		}
		w.hook(n, 100, HookStop, payloadOf(convA, convA, `"fullyIdle":true`))
		w.wait(2 * time.Second)
		w.always(n, "after the turn's end", saysApproval)
	})
}

// With attn's plugin in agy and nothing coming from it, an agent goes by its steps: an
// approval stays on the board, and so does what it does after it.
func TestAPluginThatSendsNothing(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		files, err := PluginFiles(testAttn)
		if err != nil {
			t.Fatal(err)
		}
		w.plugin(string(files[hooksFile]))
		w.agy(100).holds(convA)
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
		w.summary(convA, row{})
		n := w.onNode(true)
		w.wait(time.Minute)
		began := w.now
		w.steps(convA, at(began, 2, stepPrompt, statusDone), at(began, 3, stepReply, statusGenerating))
		w.summary(convA, row{status: summaryRunning, busy: true})
		w.wait(5 * time.Second)
		w.steps(convA, at(began, 2, stepPrompt, statusDone), at(w.now, 3, stepTool, statusWaiting).calls("run_command"))
		w.wait(10 * time.Minute)
		w.always(n, "an approval nothing told of", saysApproval)
		if h := n.Snapshot().Health.Harness(ID).Hooks; !h.Installed || h.Quiet != 1 {
			t.Errorf("hooks %+v, want them installed, and one agent's quiet", h)
		}
		w.steps(convA, at(began, 2, stepPrompt, statusDone), at(w.now, 3, stepTool, statusDone), at(w.now, 4, stepReply, statusGenerating))
		w.wait(2 * time.Second)
		w.always(n, "once answered", saysBusy)
	})
}

// An event that no agy of the board ran is counted only where its session is on the
// board: agy -p, and one in agy's shared server, have no agent there by design.
func TestEventsOfNoAgent(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		w.agy(100).holds(convA)
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone))
		w.summary(convA, row{status: summaryRunning, busy: true})
		n := w.onNode(true)
		for _, conversation := range []string{convA, convB} {
			e, _ := ReadHook(HookStop, []byte(payloadOf(conversation, conversation, `"fullyIdle":true`)))
			e.At, e.Ancestry = w.now, []string{"pid:1:1"}
			n.Ingest(e)
		}
		w.wait(time.Minute)
		if h := n.Snapshot().Health.Harness(ID).Hooks; h.Events != 2 || h.Unmatched != (model.UnmatchedHooks{NoProcess: 1}) {
			t.Errorf("%+v, want one of the two lost, for its process", h)
		}
		w.always(n, "after them", saysBusy)
	})
}

// With no hook heard, an agent whose turn is over is at work for as long as a
// subagent of its is, and not for a command it left.
func TestASubagentThatOutlivesItsAgentsTurn(t *testing.T) {
	inNodesWorld(t, func(_ *testing.T, w *world) {
		w.agy(100).holds(convA)
		prompt := at(w.now, 0, stepPrompt, statusDone)
		w.steps(convA, prompt, at(w.now, 1, stepReply, statusGenerating))
		w.summary(convA, row{status: summaryRunning, busy: true})
		n := w.onNode(true)
		w.wait(5 * time.Second)
		w.steps(convB, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepReply, statusGenerating))
		w.summary(convB, row{parent: convA, status: summaryRunning})
		w.steps(convA, prompt, at(w.now, 1, stepReply, statusDone, 8, 3))
		w.summary(convA, row{busy: true})
		w.wait(2 * time.Second)
		w.always(n, "while its subagent works", "running | 1 subagent")

		w.steps(convB, at(w.now, 0, stepSystem, statusDone), at(w.now, 1, stepReply, statusDone, 8, 3))
		w.summary(convB, row{parent: convA})
		w.wait(2 * time.Second)
		w.always(n, "while a command it left runs", saysDone+" · a shell running")
		w.summary(convA, row{})
		w.wait(2 * time.Second)
		w.always(n, "with nothing left", saysDone)
	})
}

// Agy's list can say that a turn still runs after its last reply: a hook of
// yours runs on, or agy goes on in a moment. So it is busy for as long as the
// list says so, and done as soon as either the list or a Stop says so.
func TestAReplyWhoseTurnAgysListKeepsRunning(t *testing.T) {
	for _, hooked := range []bool{false, true} {
		inNodesWorld(t, func(_ *testing.T, w *world) {
			w.agy(100).holds(convA)
			began := w.now
			w.steps(convA, at(began, 0, stepPrompt, statusDone), at(began, 1, stepReply, statusGenerating))
			w.summary(convA, row{status: summaryRunning, busy: true})
			n := w.onNode(true)
			w.wait(time.Minute)
			w.steps(convA, at(began, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone, 8, 3))
			w.always(n, "while the list says it runs", saysBusy)
			if hooked {
				w.hook(n, 100, HookStop, payloadOf(convA, convA, `"fullyIdle":true`))
			} else {
				w.summary(convA, row{})
				w.wait(2 * time.Second)
			}
			w.always(n, "once it has ended", saysDone) // hooked, the list never says so

			w.steps(convA, at(w.now, 2, stepPrompt, statusDone))
			w.summary(convA, row{status: summaryRunning, busy: true})
			w.hook(n, 100, HookPreInvocation, payloadOf(convA, convA, `"lastUserInput":"go on"`))
			w.wait(2 * time.Second)
			w.always(n, "at the next prompt", saysBusy)
		})
	}
}

// Esc has no hook. What the hooks said of the turn before it doesn't keep the
// run busy, on that conversation or on the next.
func TestEscAndAnotherConversation(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		p := w.agy(100).holds(convA)
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusGenerating))
		w.summary(convA, row{status: summaryRunning, busy: true})
		n := w.onNode(true)
		w.wait(10 * time.Second)
		w.hook(n, 100, HookPreInvocation, payloadOf(convA, convA, `"lastUserInput":"go on"`))
		w.wait(time.Second)
		w.steps(convA, at(w.now.Add(-time.Minute), 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusCanceled, 8, 6))
		w.summary(convA, row{})
		p.holds(convB)
		w.steps(convB)
		w.summary(convB, row{})
		w.wait(2 * time.Second)
		w.always(n, "on the next conversation", saysDone)
		if id := n.Snapshot().Runs[0].Conversation.SessionID; id != convB {
			t.Errorf("on %q", id)
		}
	})
}

// A new turn shows at the next look, 2 seconds on with a board open and 15
// without: the event that comes at once says only which conversation it is.
func TestHowSoonANewTurnShows(t *testing.T) {
	for _, tt := range []struct {
		watched bool
		within  time.Duration
	}{{true, 2 * time.Second}, {false, 15 * time.Second}} {
		inNodesWorld(t, func(t *testing.T, w *world) {
			w.agy(100).holds(convA)
			w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
			w.summary(convA, row{})
			n := w.onNode(tt.watched)
			w.wait(time.Minute + 100*time.Millisecond) // just after a look
			if got := w.shown(n); got != saysDone {
				t.Fatalf("before it: %q", got)
			}
			began := time.Now()
			w.steps(convA, at(w.now, 2, stepPrompt, statusDone))
			w.summary(convA, row{status: summaryRunning, busy: true})
			w.hook(n, 100, HookPreInvocation, payloadOf(convA, convA, `"lastUserInput":"go on"`))
			for w.shown(n) != saysBusy {
				if w.wait(100 * time.Millisecond); time.Since(began) > time.Minute {
					t.Fatal("it never shows")
				}
			}
			if took := time.Since(began); took > tt.within {
				t.Errorf("watched: %v, it shows after %v, want %v at most", tt.watched, took, tt.within)
			} else {
				t.Logf("watched: %v, it shows after %v", tt.watched, took)
			}
			if r := n.Snapshot().Runs[0]; !r.ChangedAt.Equal(began) {
				t.Errorf("since %v, want since the prompt", r.ChangedAt)
			}
		})
	}
}

// Attn started anew, an agy at work is so at the first look, or, where its files
// can't be told or its conversation can't be read, unknown until they can.
func TestAcrossAStart(t *testing.T) {
	for _, tt := range []struct {
		name       string
		lose, back func(*world, *proc)
	}{
		{"its open files", func(_ *world, p *proc) { p.openErr = errors.New("not now") }, func(_ *world, p *proc) { p.openErr = nil }},
		{
			"its database is locked",
			func(w *world, _ *proc) { w.lockDB(convA) },
			func(w *world, _ *proc) {
				w.exec(stepsName(convA), "PRAGMA locking_mode = normal")
				w.exec(stepsName(convA), "UPDATE steps SET status = status")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inNodesWorld(t, func(t *testing.T, w *world) {
				p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
				statetest.AcrossAStart(t, statetest.Harness{
					Node: func() statetest.Node {
						w.restart()
						return local.New(harness.NewRegistry(w.a), local.Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})
					},
					First: func() { time.Sleep(2 * lookLimit) }, // what a look may take
					Lose:  func() { tt.lose(w, p) },
					Back:  func() { tt.back(w, p) },
				})
			})
		})
	}
}
