package codex

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/state/statetest"
)

// node runs a node beside w, both by the test's own clock.
func (w *world) node() *local.Node {
	w.a.cfg.Now, w.a.read.now = time.Now, time.Now
	n := local.New(harness.NewRegistry(w.a), local.Options{Host: "test-mac", Log: w.read.log})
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
