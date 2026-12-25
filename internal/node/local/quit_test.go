package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// halves is n times, half a second apart, from now on.
func halves(n int) []time.Duration {
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = time.Duration(i) * tmux.QuitEvery
	}
	return out
}

// Stop has a run whose harness quits on ctrl+c quit, and returns at once: one
// that doesn't quit gets a hangup after five seconds, and holds up no other.
// The rest get a hangup alone, as always.
func TestStopHasARunQuit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{quits: map[string]int{"r-slow": 0, "r-1": 3}}
		rt.host(tmux.Session{ID: "r-slow", PID: 41}, tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-plain", PID: 43})
		var logs syncBuffer
		obs := &fakeObserver{}
		n := startWith(t, obs, Options{Runtime: rt, Processes: &fakeProcesses{}, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
		looks := obs.callCount()
		began := time.Now()
		for _, run := range []string{"r-slow", "r-1", "r-plain", "r-slow", "r-gone"} {
			if err := n.Stop(t.Context(), run); err != nil {
				t.Errorf("Stop(%s) = %v", run, err)
			}
		}
		if took := time.Since(began); took != 0 {
			t.Errorf("the Stops took %v, want no wait", took)
		}
		if got := rt.hangups(); !slices.Equal(got, []string{"r-plain"}) {
			t.Errorf("hung up %q at once, want the plain one", got)
		}
		time.Sleep(3 * tmux.QuitEvery)
		synctest.Wait()
		if h, err := n.Hosting(t.Context()); err != nil || !slices.Equal(h.Runs, []string{"r-slow"}) {
			t.Errorf("a second and a half on: %+v, %v; want the slow one alone", h, err)
		}
		if got := obs.callCount(); got != looks+1 {
			t.Errorf("%d looks once one had quit, want one", got-looks)
		}
		if err := n.Stop(t.Context(), "r-slow"); err != nil {
			t.Errorf("Stop of one that is quitting: %v", err)
		}
		time.Sleep(tmux.QuitWithin - 3*tmux.QuitEvery - time.Millisecond)
		if got := rt.hangups(); len(got) != 1 {
			t.Errorf("hung up %q before the five seconds were out", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if got := rt.hangups(); !slices.Equal(got, []string{"r-plain", "r-slow"}) {
			t.Errorf("hung up %q, want the slow one after five seconds", got)
		}
		if got := rt.presses("r-1 0", began); !slices.Equal(got, halves(3)) {
			t.Errorf("ctrl+c for the one that quits on the third: at %v", got)
		}
		if got := rt.presses("r-slow 0", began); len(got) < 10 || !slices.Equal(got[:10], halves(10)) {
			t.Errorf("ctrl+c for the slow one: at %v", got)
		}
		if got := rt.presses("r-plain 0", began); len(got) != 0 {
			t.Errorf("ctrl+c for the plain one: at %v, want none", got)
		}
		if out := logs.String(); strings.Count(out, "didn't quit on ctrl+c") != 1 || !strings.Contains(out, `"run":"r-slow","after":"5s"}`) ||
			strings.Count(out, `"msg":"a run quit on ctrl+c"`) != 1 || !strings.Contains(out, `"run":"r-1","took":"1.5s"`) {
			t.Errorf("the log:\n%s", out)
		}
	})
}

// A tmux that can't say how a run ends is an error, and nothing is sent. One
// that answers no ctrl+c says nothing of the run while it runs, which gets a
// hangup in the end; where that fails too, the next Stop begins again.
func TestStopWhenTmuxFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refused := errors.New("exit status 1: lost server")
		rt := &fakeRuntime{quits: map[string]int{"r-1": 1}, endingErr: refused}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		procs := &fakeProcesses{procs: []platform.Proc{{PID: fakeServer.PID, Start: fakeServer.Started}}}
		var logs syncBuffer
		n := startWith(t, &fakeObserver{}, Options{Runtime: rt, Processes: procs, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
		if err := n.Stop(t.Context(), "r-1"); !errors.Is(err, refused) {
			t.Errorf("Stop = %v, want tmux's error", err)
		}
		rt.mu.Lock()
		rt.endingErr, rt.interruptErr, rt.killErr = nil, tmux.ErrNoServer, refused
		rt.mu.Unlock()
		if err := n.Stop(t.Context(), "r-1"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(tmux.QuitWithin)
		synctest.Wait()
		if got := rt.hangups(); !slices.Equal(got, []string{"r-1"}) {
			t.Errorf("hung up %q, want r-1", got)
		}
		if out := logs.String(); !strings.Contains(out, `"after":"5s","err":"attn's tmux server isn't running"`) || !strings.Contains(out, `"msg":"can't hang up a run attn ends","run":"r-1"`) {
			t.Errorf("the log:\n%s", out)
		}
		rt.mu.Lock()
		rt.interruptErr = nil
		rt.mu.Unlock()
		if err := n.Stop(t.Context(), "r-1"); err != nil {
			t.Errorf("Stop once tmux answers: %v", err)
		}
		synctest.Wait()
		if h, err := n.Hosting(t.Context()); err != nil || len(h.Runs) != 0 || len(rt.hangups()) != 1 {
			t.Errorf("after it: %+v, %v, hung up %q; want it quit", h, err, rt.hangups())
		}
	})
}

// A run that quits as the last on its server may take the server with it, which
// attn ends once it hosts nothing: that is a run that quit, and what it left on
// purpose stays. A server that goes by another way hangs up what it hosts, so that
// what this began is ended, as after attn's own hangup, and the log says it went.
func TestStopAsTheServerEnds(t *testing.T) {
	const went, quit = `"msg":"attn's tmux went as attn ended a run","run":"r-1"`, `"msg":"a run quit on ctrl+c","run":"r-1"`
	for _, tt := range []struct {
		name             string
		restart, byAttn  bool
		want             map[int][]syscall.Signal
		says, saysNoneOf string
	}{
		{"attn ends it, idle", false, true, nil, quit, went},
		{"it goes", false, false, map[int][]syscall.Signal{50: {syscall.SIGTERM}, 51: {syscall.SIGTERM}}, went, quit},
		{"it goes, in a restart", true, false, map[int][]syscall.Signal{50: {syscall.SIGTERM}, 51: {syscall.SIGTERM}}, went, "started a run again"},
	} {
		synctest.Test(t, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "hangups.json")
			f := startHungRun(t, file, &fakeProcesses{procs: []platform.Proc{{PID: 50, PPID: hungProgram, Start: hungBegan}, {PID: 51, PPID: 50, Start: hungBegan}}})
			go func() {
				time.Sleep(1200 * time.Millisecond) // after its third ctrl+c
				f.rt.host()
				f.rt.mu.Lock()
				f.rt.interruptErr, f.rt.killErr, f.rt.endingErr, f.rt.hasErr, f.rt.idle = tmux.ErrNoServer, tmux.ErrNoServer, tmux.ErrNoServer, tmux.ErrNoServer, true
				f.rt.mu.Unlock()
				if tt.byAttn {
					if ended, err := f.n.EndIdle(t.Context()); err != nil || !ended {
						t.Errorf("%s: EndIdle = %v, %v", tt.name, ended, err)
					}
				}
				f.procs.leave(fakeServer.PID)
				f.procs.leave(hungProgram)
			}()
			if tt.restart {
				if s, err := f.n.Restart(t.Context(), node.RestartSpec{ID: "r-1", Harness: "claude", Dir: "/p", Resume: "s-1", Replace: node.ProcessKey(hungProgram, hungBegan)}); err != nil || s.Key != "" || s.Server != serverName(fakeServer) {
					t.Errorf("%s: Restart = %+v, %v; want a run that is yet to show", tt.name, s, err)
				}
			} else {
				f.stop(t)
			}
			f.signalled(t, tt.want)
			if out := f.logs.String(); len(f.rt.hangups()) != 0 || !strings.Contains(out, tt.says) || strings.Contains(out, tt.saysNoneOf) || strings.Contains(out, "hanging up") {
				t.Errorf("%s: hung up %q; want %s in the log, and no %s:\n%s", tt.name, f.rt.hangups(), tt.says, tt.saysNoneOf, out)
			}
			if b, err := os.ReadFile(file); len(tt.want) > 0 && (err != nil || string(b) != "[]") {
				t.Errorf("%s: noted %q, %v, after it; want nothing left", tt.name, b, err)
			}
		})
	}
}

// A node that stops as a run quits hangs nothing up, and the next one, asked
// again, has it quit.
func TestStopCutShort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{quits: map[string]int{"r-1": 5}}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		n := newNode(&fakeObserver{}, Options{Runtime: rt, Processes: &fakeProcesses{}, Log: slog.New(slog.DiscardHandler)})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = n.Run(ctx) // it ends with ctx
		}()
		if err := n.Stop(t.Context(), "r-1"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(700 * time.Millisecond)
		cancel()
		<-done
		if got := rt.presses("r-1 0", time.Now()); len(got) != 2 || len(rt.hangups()) != 0 {
			t.Errorf("before the node stopped: %d ctrl+c, hung up %q; want 2 and none", len(got), rt.hangups())
		}
		next := startWith(t, &fakeObserver{}, Options{Runtime: rt, Processes: &fakeProcesses{}})
		if err := next.Stop(t.Context(), "r-1"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * tmux.QuitEvery)
		synctest.Wait()
		if h, err := next.Hosting(t.Context()); err != nil || len(h.Runs) != 0 || len(rt.hangups()) != 0 {
			t.Errorf("under the next node: %+v, %v, hung up %q; want it quit", h, err, rt.hangups())
		}
	})
}

// Restart has a process that quits on ctrl+c quit before the next one shows,
// and presses nothing at that one. A process that doesn't quit gets a hangup,
// and where that fails, the restart does, saying whether it can come yet.
func TestRestartHasItQuit(t *testing.T) {
	refused, unanswered := errors.New("exit status 1: lost server"), fmt.Errorf("timed out after 5s: %w", context.DeadlineExceeded)
	for _, tt := range []struct {
		name    string
		quits   int
		killErr error
		want    error
		took    time.Duration
		hangups []string
	}{
		{"quits", 2, nil, nil, tmux.QuitEvery, nil},
		{"doesn't", 0, nil, nil, tmux.QuitWithin, []string{"r-1 42"}},
		{"nor on a hangup tmux refuses", 0, refused, refused, tmux.QuitWithin, []string{"r-1 42"}},
		{"nor on a hangup tmux doesn't answer", 0, unanswered, node.ErrMaybeHungUp, tmux.QuitWithin, []string{"r-1 42"}},
	} {
		synctest.Test(t, func(t *testing.T) {
			rt := &fakeRuntime{quits: map[string]int{"r-1": tt.quits}, killErr: tt.killErr}
			rt.host(tmux.Session{ID: "r-1", PID: 42})
			obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1000001", 42)}}
			procs := &fakeProcesses{procs: []platform.Proc{{PID: 42, PPID: fakeServer.PID, Start: time.UnixMicro(1000001)}}}
			rt.hungUp = func() { procs.exit(42) }
			n := New(harness.NewRegistry(quitter{fakeObserver: obs}), Options{Runtime: rt, Processes: procs, Log: slog.New(slog.DiscardHandler)})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = n.Run(ctx) // it ends with ctx
			}()
			defer func() { cancel(); <-done }()
			synctest.Wait()

			began := time.Now()
			if tt.want == nil {
				go func() {
					time.Sleep(tt.took + time.Second)
					obs.setRuns(inTmux("pid:43:2000002", 43))
				}()
			}
			s, err := n.Restart(t.Context(), node.RestartSpec{ID: "r-1", Harness: "claude", Dir: "/Users/test/projects/attn", Resume: "s-1", Replace: "pid:42:1000001"})
			took := time.Since(began)
			if !errors.Is(err, tt.want) || errors.Is(err, node.ErrMaybeHungUp) != errors.Is(tt.want, node.ErrMaybeHungUp) || tt.want == nil && (err != nil || s.Key != "pid:43:2000002" || took < tt.took+time.Second) ||
				tt.want != nil && took != tt.took {
				t.Errorf("%s: Restart = %+v, %v after %v", tt.name, s, err, took)
			}
			if len(rt.respawned) != 1 || !rt.respawned[0].Quits {
				t.Errorf("%s: respawned %+v, want one that says it quits", tt.name, rt.respawned)
			}
			if got := rt.hangups(); !slices.Equal(got, tt.hangups) {
				t.Errorf("%s: hung up %q, want %q", tt.name, got, tt.hangups)
			}
			if tt.quits > 0 && len(rt.presses("r-1 42", began)) != tt.quits || len(rt.presses("r-1 0", began)) != 0 {
				t.Errorf("%s: ctrl+c for %v", tt.name, rt.pressed)
			}
		})
	}
}

// What tmux says of the last ctrl+c is told as a run is hung up, but for one that
// the limit alone cut short.
func TestHangingUpSaysWhatTmuxSaid(t *testing.T) {
	for _, tt := range []struct {
		name  string
		takes time.Duration
		dials bool
		says  string
	}{
		{"slow, the last one cut short", 600 * time.Millisecond, false, `"after":"5s"}`},
		{"slow, the last one cut short as it dials", 600 * time.Millisecond, true, `"after":"5s"}`},
		{"no answer at all", time.Minute, false, `"after":"5s","err":"context deadline exceeded"}`},
	} {
		synctest.Test(t, func(t *testing.T) {
			rt := &fakeRuntime{quits: map[string]int{"r-1": 0}, pressTakes: tt.takes, dials: tt.dials}
			rt.host(tmux.Session{ID: "r-1", PID: 42})
			var logs syncBuffer
			procs := &fakeProcesses{procs: []platform.Proc{{PID: fakeServer.PID, Start: fakeServer.Started}}}
			n := startWith(t, &fakeObserver{}, Options{Runtime: rt, Processes: procs, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
			if err := n.Stop(t.Context(), "r-1"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(tmux.QuitWithin)
			synctest.Wait()
			if out := logs.String(); !strings.Contains(out, tt.says) {
				t.Errorf("%s: want %s in the log:\n%s", tt.name, tt.says, out)
			}
		})
	}
}
