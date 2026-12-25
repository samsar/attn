package local

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// thirdCLI is the third harness's executable, answering whether it is signed
// in as the test says, after took, and naming the account whatever it answers.
type thirdCLI struct {
	mu   sync.Mutex
	exit int // 0 signed in, 1 out, any other says nothing of it
	took time.Duration
	// garbled has it answer in a way its check can't read, and quotes.
	garbled bool
	envs    [][]string
	cut     int // how many were cut short
}

func (c *thirdCLI) run(ctx context.Context, cmd procutil.Cmd) ([]byte, error) {
	c.mu.Lock()
	c.envs = append(c.envs, cmd.Env)
	took := c.took
	c.mu.Unlock()
	select {
	case <-time.After(took):
	case <-ctx.Done():
		c.mu.Lock()
		defer c.mu.Unlock()
		c.cut++
		return nil, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []byte(adaptertest.Account)
	if c.garbled {
		return append(out, adaptertest.Garbled...), nil
	}
	if c.exit != 0 {
		return nil, &procutil.ExitError{Code: c.exit, Stderr: adaptertest.Account, Stdout: out}
	}
	return out, nil
}

func (c *thirdCLI) set(change func(*thirdCLI)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

// thirdBeside is a host's node running Claude, signed in, and the third
// harness by cli, which its Kind says needs a variable that its adapter says
// not to set; and what the node logs.
func thirdBeside(t *testing.T, cli *thirdCLI, rt *fakeRuntime) (*Node, *adaptertest.Adapter, func() string) {
	t.Helper()
	adaptertest.Add(t)
	third := &adaptertest.Adapter{Asked: harness.Asking{Run: cli.run, Path: "/usr/local/bin/third-cli"}}
	var mu sync.Mutex
	var log bytes.Buffer
	n := startBeside(t, &fakeObserver{auths: []harness.Auth{{SignedIn: true, Method: "claude.ai"}}, runs: []node.Run{idleRun}}, third, Options{
		Runtime: rt, Served: served(nil), Log: slog.New(slog.NewTextHandler(lockedWriter{&mu, &log}, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Complete: func(id string, env []string) []string {
			k, _ := adapter.Kinds.Get(id)
			return k.Env.Complete(env, true)
		},
	})
	return n, third, func() string {
		mu.Lock()
		defer mu.Unlock()
		return log.String()
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	to *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.to.Write(p)
}

func signedIn(n *Node, id string) *bool { return n.Snapshot().Health.Harness(id).SignedIn }

// AskSignIn returns with what the harness says now in its health, from a check
// begun since it was asked, one cut short by a sign-in that ended meanwhile begun
// again; or once its caller gives up.
func TestAskSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli := &thirdCLI{exit: 1, took: time.Second}
		n, _, _ := thirdBeside(t, cli, &fakeRuntime{})
		n.SetTakes([]string{adaptertest.ID})
		time.Sleep(2 * time.Second)
		synctest.Wait()
		ask := func(within time.Duration) error {
			ctx, cancel := context.WithTimeout(t.Context(), within)
			defer cancel()
			return n.AskSignIn(ctx, adaptertest.ID)
		}
		if in := signedIn(n, adaptertest.ID); in == nil || *in {
			t.Fatalf("signed in %v before", in)
		}
		cli.set(func(c *thirdCLI) { c.exit = 0 })
		if err := ask(8 * time.Second); err != nil || signedIn(n, adaptertest.ID) == nil || !*signedIn(n, adaptertest.ID) {
			t.Errorf("signed in since: %v, said %v", err, signedIn(n, adaptertest.ID))
		}

		cli.set(func(c *thirdCLI) { c.exit = 1 })
		go func() {
			time.Sleep(500 * time.Millisecond)
			n.LookAtSignIn()
		}()
		if err := ask(8 * time.Second); err != nil || signedIn(n, adaptertest.ID) == nil || *signedIn(n, adaptertest.ID) {
			t.Errorf("cut short by a sign-in's end: %v, said %v", err, signedIn(n, adaptertest.ID))
		}

		cli.set(func(c *thirdCLI) { c.exit = 3 })
		if err := ask(8 * time.Second); err != nil || signedIn(n, adaptertest.ID) != nil {
			t.Errorf("unreadable: %v, said %v", err, signedIn(n, adaptertest.ID))
		}
		cli.set(func(c *thirdCLI) { c.took = time.Minute })
		if err := ask(8 * time.Second); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("too slow: %v", err)
		}
		if err := n.AskSignIn(t.Context(), "nosuch"); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("no such harness: %v", err)
		}
	})
}

// A harness is asked whether it is signed in because something waits on the
// answer, as the node starts and once a sign-in there ends, however it ended,
// having forgotten the last first; else as a matter of routine. Each time it
// is asked in the login shell's environment as its adapter says it should be,
// whatever its Kind adds. What it prints, the account among it, is nowhere in
// the node's health or log.
func TestAHarnessAskedForItsSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli := &thirdCLI{exit: 1}
		n, third, log := thirdBeside(t, cli, &fakeRuntime{})
		for _, c := range []struct {
			name   string
			change func()
			want   *bool
			whys   []harness.Reason
			forgot int
		}{
			{"at start", func() {}, new(false), []harness.Reason{harness.AskedFor}, 0},
			{"signed in", func() { cli.set(func(c *thirdCLI) { c.exit = 0 }); n.LookAtSignIn() }, new(true), []harness.Reason{harness.AskedFor}, 1},
			{"left, or failed", func() { n.LookAtSignIn() }, new(true), []harness.Reason{harness.AskedFor}, 1},
			{"by routine", func() { time.Sleep(2 * signInEvery) }, new(true), []harness.Reason{harness.Routine, harness.Routine}, 0},
			{"unreadable after a sign-in", func() { cli.set(func(c *thirdCLI) { c.exit = 3 }); n.LookAtSignIn() }, nil, []harness.Reason{harness.AskedFor}, 1},
			{"signed out, by routine", func() { cli.set(func(c *thirdCLI) { c.exit = 1 }); time.Sleep(signInEvery) }, new(false), []harness.Reason{harness.Routine}, 0},
			{"garbled after a sign-in", func() { cli.set(func(c *thirdCLI) { c.garbled = true }); n.LookAtSignIn() }, nil, []harness.Reason{harness.AskedFor}, 1},
		} {
			asked, forgot := third.Heard()
			if c.name == "at start" {
				asked, forgot = nil, 0
			}
			c.change()
			synctest.Wait()
			whys, now := third.Heard()
			if got := signedIn(n, adaptertest.ID); !reflect.DeepEqual(got, c.want) || !slices.Equal(whys[len(asked):], c.whys) || now-forgot != c.forgot {
				t.Errorf("%s: signed in %v, asked for %v, forgot %d times; want %v, %v, %d", c.name, got, whys[len(asked):], now-forgot, c.want, c.whys, c.forgot)
			}
			if h := n.Snapshot().Health.Harness(adaptertest.ID); h.Method != "" || strings.Contains(h.LastError, adaptertest.Account) {
				t.Errorf("%s: %+v names the account", c.name, h)
			}
		}
		for _, env := range cli.envs {
			if !slices.Equal(env, loginEnv) {
				t.Errorf("asked in %q, want %q", env, loginEnv)
			}
		}
		if said := log(); strings.Contains(said, adaptertest.Account) || !strings.Contains(said, `err="exit status 3"`) || !strings.Contains(said, `err="it gave no answer attn can read"`) {
			t.Errorf("the log:\n%s", said)
		}
	})
}

// A check that hangs holds up neither another harness's answer nor a start,
// which gets the environment its adapter says; and one a sign-in ends during
// is cut short, as it may have looked before.
func TestACheckThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		cli := &thirdCLI{took: time.Hour}
		n, third, _ := thirdBeside(t, cli, rt)
		if got := signedIn(n, "claude"); got == nil || !*got || signedIn(n, adaptertest.ID) != nil {
			t.Errorf("meanwhile claude signed in %v, third %v", got, signedIn(n, adaptertest.ID))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := n.Start(ctx, node.RunSpec{ID: "r-1", Harness: adaptertest.ID, Dir: t.TempDir()}); err != nil || len(rt.created) != 1 || !slices.Equal(rt.created[0].Env, loginEnv) {
			t.Errorf("a start meanwhile: %v, %+v; want it in %q", err, rt.created, loginEnv)
		}
		cli.set(func(c *thirdCLI) { c.took = 0 })
		n.LookAtSignIn()
		synctest.Wait()
		if got := signedIn(n, adaptertest.ID); got == nil || !*got || cli.cut != 1 {
			t.Errorf("after a sign-in: signed in %v, %d checks cut short", got, cli.cut)
		}
		if _, forgot := third.Heard(); forgot != 1 {
			t.Errorf("forgot %d times", forgot)
		}
	})
}

// A check a sign-in's end cut short is asked again at once, though the word to
// was taken as the check began: else the old answer would stand until the next
// routine look.
func TestACheckCutShortAsItBegan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli := &thirdCLI{took: time.Hour}
		n, third, _ := thirdBeside(t, cli, &fakeRuntime{})
		cli.set(func(c *thirdCLI) { c.took = 0 })
		w := n.watches[slices.IndexFunc(n.watches, func(w *watch) bool { return w.h.ID() == adaptertest.ID })]
		w.signInEnded.Store(true)
		(*w.cutCheck.Load())()
		synctest.Wait()
		whys, forgot := third.Heard()
		if got := signedIn(n, adaptertest.ID); got == nil || !*got || forgot != 1 || !slices.Equal(whys, []harness.Reason{harness.AskedFor, harness.AskedFor}) {
			t.Errorf("signed in %v, asked for %v, forgot %d times", got, whys, forgot)
		}
	})
}

// What a harness said before a sign-in there soon stands no more while it is
// slow to answer anew, which is unknown until it does.
func TestAnAnswerFromBeforeASignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cli := &thirdCLI{exit: 1}
		n, _, _ := thirdBeside(t, cli, &fakeRuntime{})
		cli.set(func(c *thirdCLI) { c.exit, c.took = 0, 18*time.Second })
		n.LookAtSignIn()
		for _, c := range []struct {
			after time.Duration
			want  *bool
		}{{4 * time.Second, new(false)}, {2 * time.Second, nil}, {13 * time.Second, new(true)}, {signInEvery, new(true)}} {
			time.Sleep(c.after)
			synctest.Wait()
			if got := signedIn(n, adaptertest.ID); !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s on: %v, want %v", c.after, got, c.want)
			}
		}
	})
}
