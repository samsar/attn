package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// node runs a node beside w, both by the test's own clock. It looks at the harnesses
// before ahead of Codex.
func (w *world) node(before ...harness.Harness) *local.Node {
	w.a.cfg.Now, w.a.read.now = time.Now, time.Now
	n := local.New(harness.NewRegistry(append(before, w.a)...), local.Options{Host: "test-mac", Log: w.read.log})
	ctx, cancel := context.WithCancel(w.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.Run(ctx)
	}()
	w.t.Cleanup(func() {
		cancel()
		<-done
	})
	synctest.Wait()
	return n
}

// The end of a turn that asked you something without waiting shows what it left,
// and ends it on the card whatever attn can't see of it by then.
func TestATurnsEndOnTheBoard(t *testing.T) {
	const asked = "question: tea?"
	for _, tt := range []struct {
		name string
		lose func(*world, *fakeProc)
		// soon is what the card says once the end should be recorded, and later an
		// hour on, where attn lost sight of the session after its last look; known
		// is what it says all along where a look had found that before the end.
		soon, later, known string
	}{
		{"all is seen", func(*world, *fakeProc) {}, asked, asked, asked},
		{"what it runs can't be listed", func(_ *world, p *fakeProc) { p.fails = errors.New("not now") }, asked, detailUnseen, detailTurnDone},
		{"what it runs hangs", func(w *world, p *fakeProc) {
			hangs := make(chan struct{})
			p.hangs = hangs
			w.t.Cleanup(func() { close(hangs) })
		}, asked, detailUnseen, detailTurnDone},
		{"its rollout can't be read", func(w *world, _ *fakeProc) {
			if err := os.Chmod(w.path(threadN(1)), 0); err != nil {
				w.t.Fatal(err)
			}
		}, detailBusy, detailUnread, detailTurnDone},
		{"its rollout is gone", func(w *world, _ *fakeProc) { w.remove(w.path(threadN(1))) }, detailTurnDone, detailTurnDone, detailTurnDone},
	} {
		for _, before := range []bool{false, true} {
			name := tt.name
			if before {
				name += ", as a look found before the end"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					w := newWorld(t)
					w.now = time.Now()
					p := w.run(100, "codex", "--no-daemon")
					w.opens(p, threadN(1))
					th := w.thread(threadN(1), "/p").turn("one")
					th.line("event_msg", `{"type":"item_completed","turn_id":"t","item":{"type":"AgentMessage","id":"tea","questions":[{"title":"tea?"}]}}`)
					n := w.node()
					detail := func() string {
						synctest.Wait()
						runs := n.Snapshot().Runs
						if len(runs) != 1 {
							t.Fatalf("runs: %+v", runs)
						}
						return runs[0].Detail
					}
					hook := func(event string) {
						n.Ingest(model.HookEvent{V: model.HookEventVersion, ID: event, Harness: ID, Event: event, SessionID: threadN(1), At: time.Now()})
					}
					if before {
						w.now = time.Now()
						th.line("event_msg", `{"type":"item_completed","turn_id":"t","item":{"type":"Reasoning","id":"r"}}`)
						tt.lose(w, p)
						detail() // the looks from here on have what was lost
						time.Sleep(time.Minute)
					}
					time.Sleep(5 * time.Second)
					synctest.Wait()
					hook(HookPreModelRequest)
					if got := detail(); got != detailBusy {
						t.Errorf("as it goes on: %q", got)
					}
					time.Sleep(time.Second)
					synctest.Wait()
					w.now = time.Now()
					if _, err := os.Stat(w.path(threadN(1))); err == nil {
						_ = os.Chmod(w.path(threadN(1)), 0o600)
						th.done()
					}
					if !before || tt.name == "its rollout can't be read" {
						tt.lose(w, p)
					}
					hook(HookStop)
					time.Sleep(2 * time.Second) // one look, that one call may hold up
					soon, later := tt.soon, tt.later
					if before {
						soon, later = tt.known, tt.known
					}
					if got := detail(); got != soon {
						t.Errorf("a look after its end: %q, want %q", got, soon)
					}
					time.Sleep(time.Hour)
					if got := detail(); got != later {
						t.Errorf("an hour after: %q, want %q", got, later)
					}
				})
			})
		}
	}
}

// A thread has no rollout before its first prompt, and where attn's hooks aren't in Codex
// nothing but the rollout tells of its first turn. The look that attn takes right before it
// ends a session finds one that has come since the last look, however short a time ago
// that was. The reviewer's thread that comes with each, which gets none, keeps no look.
func TestTheLookBeforeAnEndFindsAFirstTurn(t *testing.T) {
	for _, tt := range []struct {
		name string
		// left is what the thread shown before a /new does as the new one's first turn
		// begins, "" for no /new.
		left, want string
	}{
		{"of the thread it opened", "", "t1 busy, 0 others"},
		{"after a /new", "done", "t2 busy, 0 others"},
		{"after a /new, the one left at work", "at work", "t2 busy, 1 others"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.now = time.Now()
				p := w.run(100, "codex", "--no-daemon")
				opens := func(id, reviewers string) {
					w.opens(p, id)
					w.pass(time.Second)
					w.opens(p, reviewers)
					time.Sleep(time.Until(w.now))
				}
				opens(threadN(1), threadN(11))
				n := w.node()
				look := func() string {
					if err := n.Look(t.Context(), ID); err != nil {
						t.Fatal(err)
					}
					runs := n.Snapshot().Runs
					if len(runs) != 1 {
						t.Fatalf("runs: %+v", runs)
					}
					r := runs[0]
					if r.Unsure {
						t.Errorf("unsure: %+v", r)
					}
					return fmt.Sprintf("%s %s, %d others", shortThread(r.Conversation.SessionID), r.Detail, r.Work.Sessions)
				}
				first := threadN(1)
				if tt.left != "" {
					th := w.thread(threadN(1), p.dir).turn("one")
					if tt.left == "done" {
						th.done()
					}
					time.Sleep(time.Minute)
					synctest.Wait()
					w.now = time.Now()
					opens(threadN(2), threadN(12))
					first = threadN(2)
				}
				before := look()
				if want := map[string]string{"": "t1 turn done", "done": "t1 turn done", "at work": "t1 busy"}[tt.left]; !strings.HasPrefix(before, want) {
					t.Errorf("before its first prompt: %s, want %s", before, want)
				}
				w.now = time.Now()
				w.thread(first, p.dir).turn("two")
				if got := look(); got != tt.want {
					t.Errorf("in its first turn: %s, want %s", got, tt.want)
				}
			})
		})
	}
}

// held is a harness without sessions, each look at which waits for the test.
type held struct{ look chan struct{} }

func (held) ID() string            { return "held" }
func (held) Name() string          { return "Held" }
func (held) Matches([]string) bool { return false }
func (held) Launch(node.RunSpec) (harness.Command, error) {
	return harness.Command{}, node.ErrCantStart
}

func (h held) Observe(ctx context.Context) (harness.Observation, error) {
	select {
	case <-h.look:
	case <-ctx.Done():
	}
	return harness.Observation{}, ctx.Err()
}

// The look before an end may be asked for as another is under way that hasn't come to
// Codex yet. That one lists the rollouts, and a first turn begun after it is still found
// by the look that attn then ends the session by.
func TestTheLookBeforeAnEndFollowsOneUnderWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.now = time.Now()
		p := w.run(100, "codex", "--no-daemon")
		w.opens(p, threadN(1))
		first := held{make(chan struct{})}
		n := w.node(first)
		first.look <- struct{}{}
		time.Sleep(time.Minute) // the next look is under way, held
		synctest.Wait()

		looked := make(chan error)
		go func() { looked <- n.Look(t.Context(), ID) }()
		synctest.Wait()
		time.Sleep(time.Second)
		first.look <- struct{}{}
		synctest.Wait() // it has ended, and the one asked for is held
		if d := n.Snapshot().Runs[0].Detail; d != detailTurnDone {
			t.Errorf("before its first prompt: %q", d)
		}
		time.Sleep(time.Second)
		w.now = time.Now()
		w.thread(threadN(1), p.dir).turn("one")
		first.look <- struct{}{}
		if err := <-looked; err != nil {
			t.Fatal(err)
		}
		if d := n.Snapshot().Runs[0].Detail; d != detailBusy {
			t.Errorf("in its first turn: %q, want %q", d, detailBusy)
		}
	})
}

// Attn started anew, a Codex session at work is so at the first look, or, where
// that can't see or read it, unknown until one can.
func TestAcrossAStart(t *testing.T) {
	for _, tt := range []struct {
		name       string
		lose, back func(*world, *fakeProc)
	}{
		{
			"what it runs can't be listed",
			func(_ *world, p *fakeProc) { p.fails = errors.New("not now") },
			func(_ *world, p *fakeProc) { p.fails = nil },
		},
		{
			"its rollout can't be read",
			func(w *world, _ *fakeProc) { w.chmod(threadN(1), 0) },
			func(w *world, _ *fakeProc) { w.chmod(threadN(1), 0o600) },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld(t)
				w.now = time.Now()
				p := w.run(100, "codex", "--no-daemon")
				w.opens(p, threadN(1))
				w.thread(threadN(1), "/p").turn("one")
				cfg := w.a.cfg
				cfg.Now = time.Now
				statetest.AcrossAStart(t, statetest.Harness{
					Node: func() statetest.Node {
						return local.New(harness.NewRegistry(New(cfg)), local.Options{Host: "test-mac", Log: w.read.log})
					},
					Lose: func() { tt.lose(w, p) },
					Back: func() { tt.back(w, p) },
				})
			})
		})
	}
}

// chmod sets the mode of the rollout of thread id.
func (w *world) chmod(id string, mode os.FileMode) {
	w.t.Helper()
	if err := os.Chmod(w.path(id), mode); err != nil {
		w.t.Fatal(err)
	}
}
