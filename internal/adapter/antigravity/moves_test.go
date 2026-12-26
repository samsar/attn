package antigravity

import (
	"context"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// A session of yours is moved where a resume gives it back all it was started with. Why
// not names the option, and nothing else of its command line.
func TestMoves(t *testing.T) {
	const loses = "it was started with %, which attn starts no Antigravity with, so moving it would lose that"
	for _, tt := range []struct {
		name string
		argv []string
		want string
	}{
		{"none", []string{"agy"}, ""},
		{"those a resume gives back", []string{"agy", "--sandbox", "--model", "m", "--add-dir=/x", "--dangerously-skip-permissions"}, ""},
		{"a first prompt, which it had", []string{"agy", "-i", "PLANTED words", "--new-project"}, ""},
		{"a prompt of no option's", []string{"agy", "PLANTED words"}, ""},
		{"the conversation it opened", []string{"agy", "--conversation", convA, "--no-server"}, ""},
		{"the last one", []string{"agy", "-c"}, ""},
		{"a server", []string{"agy", "--server"}, "--server"},
		{"another home", []string{"agy", "--gemini_dir", "/PLANTED"}, "--gemini_dir"},
		{"one attn doesn't know", []string{"agy", "--sandbox", "--new-thing=PLANTED"}, "--new-thing"},
		{"one without its value", []string{"agy", "--add-dir"}, "--add-dir"},
		{"what is no option's name", []string{"agy", "- PLANTED words"}, "an option attn can't read"},
	} {
		want := tt.want
		if want != "" {
			want = strings.Replace(loses, "%", want, 1)
		}
		if got := (*Adapter)(nil).Moves(tt.argv); got != want {
			t.Errorf("%s: %q, want %q", tt.name, got, want)
		}
	}
	if got := (*Adapter)(nil).Moves(nil); got != "attn can't tell how its Antigravity was started" {
		t.Errorf("a command line that can't be read: %q", got)
	}
	if sig, wait := (*Adapter)(nil).End(); sig != syscall.SIGTERM || wait <= 0 {
		t.Errorf("ended by %v, waited for %v", sig, wait)
	}
}

// A restart passes over the agy it ends, which has the conversation, and over no other. It
// needs an agy to start in its place.
func TestReplace(t *testing.T) {
	for _, tt := range []struct {
		name   string
		beside func(w *world)
		want   string
	}{
		{"its own alone", func(*world) {}, ""},
		{"another on another", func(w *world) { w.agy(200).holds(convB) }, ""},
		{"another that has it too", func(w *world) { w.agy(200).opens(convA) }, inUse + "in Ghostty (ttys200), in /work"},
		{"another that attn can't look at", func(w *world) { w.agy(200).openErr = errors.New("no such luck") }, maybeIn + "attn couldn't look at the agy in Ghostty (ttys200), which you can end if this goes on"},
		{"no agy to start", func(w *world) { w.installed = "" }, node.ErrCantStart.Error() + ": attn can't find agy at /opt/agy: " + howToFind},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			w.installed, _ = standIn(t)
			w.cfg.Run = func(context.Context, procutil.Cmd) ([]byte, error) { return []byte("1.6.4\n"), nil }
			w.restart()
			w.kept(convA, convB)
			w.agy(100, "--conversation", convA, noServer).holds(convA)
			tt.beside(w)
			if got := reason(w.a.Replace(t.Context(), node.RunSpec{ID: "r-1", Harness: ID, Resume: convA}, 100)); got != tt.want {
				t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
			}
		})
	}
}

// What a look keeps of an earlier one, or can't be sure is over, says so: nothing is ended
// by it.
func TestAKeptAnswerIsUnsure(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(w *world, p *proc) (undo func())
	}{
		{"its files can't be looked at", func(_ *world, p *proc) func() {
			p.openErr = errors.New("no such luck")
			return func() { p.openErr = nil }
		}},
		{"its lock isn't seen", func(_ *world, p *proc) func() {
			open := p.open
			p.closes(lockEnd)
			return func() { p.open = open }
		}},
		{"its database gives no answer", func(w *world, _ *proc) func() {
			quick, hang := w.a.reads, make(chan struct{})
			w.a.reads = looks.New(nil, lookLimit, maxStuck)
			if _, err := looks.Do(w.t.Context(), w.a.reads, convA, func() (int, error) { <-hang; return 0, nil }); err == nil {
				w.t.Fatal("it didn't hang")
			}
			return func() {
				w.a.reads = quick
				close(hang)
				synctest.Wait()
			}
		}},
		{"its process isn't listed", func(w *world, p *proc) func() {
			w.end(100)
			return func() { w.procs[100] = p }
		}},
		{"agy's list says that something runs", func(w *world, _ *proc) func() {
			w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
			w.summary(convA, row{busy: true})
			return func() { w.summary(convA, row{}) }
		}},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			p := onTurn(w, at(w.now, 1, stepReply, statusDone))
			w.summary(convA, row{})
			w.pass(time.Minute)
			look := func(when string, unsure bool) {
				t.Helper()
				w.pass(time.Second)
				runs := w.look().Runs
				if len(runs) != 1 || said(runs[0]) != saysDone || runs[0].Unsure != unsure {
					t.Errorf("%s, %s: %+v; want its turn done, unsure %t", tt.name, when, runs, unsure)
				}
			}
			look("at first", false)
			undo := tt.do(w, p)
			look("then", true)
			undo()
			look("after", false)
		})
	}
}

// An agy that attn has ended is gone at the first look that misses it, so that it never
// shows beside the one that goes on with its conversation.
func TestAnAgyAttnEndedIsGoneAtOnce(t *testing.T) {
	for _, ended := range []bool{true, false} {
		inWorld(t, func(t *testing.T, w *world) {
			w.agy(100).holds(convA)
			if runs := w.look().Runs; len(runs) != 1 {
				t.Fatalf("at first: %+v", runs)
			}
			if ended {
				w.a.Ends(100)
			}
			w.end(100)
			w.agy(200, "--conversation", convA, noServer).holds(convA)
			if runs := w.look().Runs; slices.ContainsFunc(runs, func(r node.Run) bool { return r.PID == 100 }) == ended {
				t.Errorf("ended by attn %t: %+v", ended, runs)
			}
		})
	}
}
