package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// A host's node starts each run in its login shell's environment, read
// anew for each start, never the one the spec carries (the Mac's), in a
// folder it checks is there: one that isn't, or a login shell it can't
// read, starts nothing.
func TestAHostRunsLoginEnvironment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43})
		reads := 0
		var loginErr error
		served := &Served{LoginEnv: func(context.Context) ([]string, error) {
			reads++
			return []string{"HOME=/home/dev", "PATH=/home/dev/.local/bin:/usr/bin", "CLAUDECODE=1"}, loginErr
		}}
		obs := &fakeObserver{auths: []harness.Auth{{}}}
		n := startWith(t, obs, Options{Runtime: rt, Served: served})
		if want := []string{"HOME=/home/dev", "PATH=/home/dev/.local/bin:/usr/bin", "CLAUDECODE=1"}; !slices.Equal(obs.authEnv, want) {
			t.Errorf("asked about its sign-in in %q, want the login shell's %q", obs.authEnv, want)
		}
		reads = 0
		dir := t.TempDir()
		spec := node.RunSpec{ID: "r-1", Harness: "claude", Dir: dir, Env: []string{"MAC_ONLY=1", "PATH=/opt/homebrew/bin"}}
		start := func(spec node.RunSpec) error {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err := n.Start(ctx, spec)
			return err
		}
		for _, id := range []string{"r-1", "r-2"} {
			spec.ID = id
			if err := start(spec); err != nil {
				t.Fatal(err)
			}
		}
		want := []string{"HOME=/home/dev", "PATH=/home/dev/.local/bin:/usr/bin"}
		if reads != 2 || len(rt.created) != 2 || !slices.Equal(rt.created[0].Env, want) || !slices.Equal(rt.created[1].Env, want) {
			t.Errorf("read the login shell %d times; started %+v; want each in %q", reads, rt.created, want)
		}

		file := filepath.Join(dir, "notes.txt")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, folder := range []string{filepath.Join(dir, "gone"), file} {
			spec.Dir = folder
			if err := start(spec); !errors.Is(err, node.ErrNoFolder) {
				t.Errorf("in %s: %v; want ErrNoFolder", folder, err)
			}
		}
		made := filepath.Join(dir, "new", "app")
		spec.ID, spec.Dir, spec.Create = "r-1", made, true
		if err := start(spec); err != nil || len(rt.created) != 3 || rt.created[2].Dir != made {
			t.Errorf("in a folder to make: %v; started %+v", err, rt.created)
		}
		if info, err := os.Stat(made); err != nil || !info.IsDir() {
			t.Errorf("the folder made: %v, %v", info, err)
		}
		spec.Dir = filepath.Join(file, "app")
		if err := start(spec); !errors.Is(err, node.ErrNoFolder) || !strings.Contains(err.Error(), "attn can't make it") {
			t.Errorf("one it can't make: %v; want ErrNoFolder", err)
		}
		spec.Create = false
		spec.Dir, loginErr = dir, errors.New("bash timed out")
		if err := start(spec); !errors.Is(err, node.ErrCantStart) {
			t.Errorf("no login shell: %v; want ErrCantStart", err)
		}
		if len(rt.created) != 3 {
			t.Errorf("started %d runs; want none after the first three", len(rt.created))
		}
	})
}

// A run starts with what its harness needs beside the environment it would
// have, worked out from that: a host's, from its login shell's, and this
// Mac's, from the one its spec carries.
func TestARunGetsWhatItsHarnessNeeds(t *testing.T) {
	complete := func(id string, env []string) []string {
		if slices.Contains(env, "KEYRING=system") {
			return env
		}
		return append(slices.Clip(env), "KEYRING=file-for-"+id)
	}
	for _, tt := range []struct {
		name        string
		login, spec []string
		want        []string
	}{
		{"on a host", []string{"HOME=/home/dev"}, []string{"KEYRING=system"}, []string{"HOME=/home/dev", "KEYRING=file-for-claude"}},
		{"on a host that has it", []string{"KEYRING=system"}, nil, []string{"KEYRING=system"}},
		{"on this machine", nil, []string{"HOME=/Users/test"}, []string{"HOME=/Users/test", "KEYRING=file-for-claude"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &fakeRuntime{}
				rt.host(tmux.Session{ID: "r-1", PID: 42})
				opts := Options{Runtime: rt, Complete: complete}
				if tt.login != nil {
					opts.Served = &Served{LoginEnv: func(context.Context) ([]string, error) { return tt.login, nil }}
				}
				n := startWith(t, &fakeObserver{auths: []harness.Auth{{}}}, opts)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if _, err := n.Start(ctx, node.RunSpec{ID: "r-1", Harness: "claude", Dir: t.TempDir(), Env: tt.spec}); err != nil {
					t.Fatal(err)
				}
				if len(rt.created) != 1 || !slices.Equal(rt.created[0].Env, tt.want) {
					t.Errorf("started %+v, want it in %q", rt.created, tt.want)
				}
			})
		})
	}
}

// This Mac's node starts a run in the environment its spec carries, in
// any folder (the daemon checked it), and never asks whether a harness is
// signed in.
func TestThisMacsNodeStartsAsAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		obs := &fakeObserver{auths: []harness.Auth{{}}}
		n := startWith(t, obs, Options{Runtime: rt})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := n.Start(ctx, node.RunSpec{ID: "r-1", Harness: "claude", Dir: "/Users/test/gone", Env: []string{"MAC=1"}}); err != nil {
			t.Fatal(err)
		}
		if len(rt.created) != 1 || !slices.Equal(rt.created[0].Env, []string{"MAC=1"}) || obs.asked != 0 {
			t.Errorf("started %+v, asked about the sign-in %d times", rt.created, obs.asked)
		}
	})
}

// A host's node asks each harness whether it is signed in as it starts,
// again when a sign-in ends there, and every 10 minutes; an answer it
// can't read is unknown.
func TestAHostAsksAboutTheSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{auths: []harness.Auth{{}, {SignedIn: true, Method: "claude.ai"}}}
		n := startWith(t, obs, Options{Runtime: &fakeRuntime{}, Served: &Served{LoginEnv: func(context.Context) ([]string, error) { return nil, nil }}})
		signedIn := func() (*bool, string) {
			h := n.Snapshot().Health.Harness("claude")
			return h.SignedIn, h.Method
		}
		if in, how := signedIn(); in == nil || *in || how != "" {
			t.Errorf("at start: %v, %q; want signed out", in, how)
		}
		n.LookAtSignIn()
		synctest.Wait()
		if in, how := signedIn(); in == nil || !*in || how != "claude.ai" {
			t.Errorf("after a sign-in: %v, %q", in, how)
		}
		obs.mu.Lock()
		obs.authErr = errors.New("claude auth status exited with status 2")
		obs.mu.Unlock()
		time.Sleep(signInEvery)
		synctest.Wait()
		if in, how := signedIn(); in != nil || how != "" || obs.asked != 3 {
			t.Errorf("10 minutes on, unreadable: %v, %q, asked %d times", in, how, obs.asked)
		}
	})
}

// connecting is a harness that works through any accounts you connect to it:
// installed or not, answering for its accounts as the test says, after gate
// if one is set. Its hooks are in once put says so.
type connecting struct {
	mu        sync.Mutex
	installed bool
	hooks     bool
	refuses   error // what Launch refuses for, before it looks at the hooks
	accounts  harness.Accounts
	err       error
	gate      chan struct{}
	asked     [][]string    // the environment of each ask
	unseen    bool          // no observation says it is installed
	login     []string      // the login shell's environment as last told
	slow      time.Duration // how long Ready takes, unless its context ends first
}

func (*connecting) ID() string            { return model.HarnessOpenCode }
func (*connecting) Name() string          { return "OpenCode" }
func (*connecting) Matches([]string) bool { return false }

func (c *connecting) Launch(node.RunSpec) (harness.Command, error) {
	switch {
	case c.refuses != nil:
		return harness.Command{}, c.refuses
	case !c.HooksInstalled():
		return harness.Command{}, node.ErrNoHooks
	}
	return harness.Command{Argv: []string{"/usr/local/bin/opencode"}}, nil
}

func (c *connecting) Observe(context.Context) (harness.Observation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.installed || c.unseen {
		return harness.Observation{}, nil
	}
	return harness.Observation{Path: "/usr/local/bin/opencode"}, nil
}

func (c *connecting) Accounts(ctx context.Context, env []string) (harness.Accounts, error) {
	c.mu.Lock()
	c.asked = append(c.asked, env)
	gate := c.gate
	c.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return harness.Accounts{}, ctx.Err()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.installed {
		return harness.Accounts{}, node.ErrNotInstalled
	}
	return c.accounts, c.err
}

func (c *connecting) HooksInstalled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hooks
}

func (c *connecting) Login(env []string) { c.set(func(c *connecting) { c.login = env }) }

func (c *connecting) Ready(ctx context.Context, _ node.RunSpec) error {
	select {
	case <-time.After(c.slow):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: its words: %w", node.ErrCantStart, ctx.Err())
	}
}

func (*connecting) Interpret(model.HookEvent) harness.Signal { return harness.Signal{} }
func (*connecting) Recheck(string)                           {}
func (*connecting) Rules() harness.Rules                     { return harness.Rules{} }

func (c *connecting) set(change func(*connecting)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

var (
	_ harness.Connected = (*connecting)(nil)
	_ harness.Hooked    = (*connecting)(nil)
	_ harness.InLogin   = (*connecting)(nil)
	_ harness.Readies   = (*connecting)(nil)
)

// loginEnv is what the served nodes of these tests read of the login shell.
var loginEnv = []string{"HOME=/home/dev", "PATH=/usr/local/bin:/usr/bin"}

func served(put func(ctx context.Context, id string, env []string) error) *Served {
	return &Served{LoginEnv: func(context.Context) ([]string, error) { return loginEnv, nil }, PutHooks: put}
}

// A host's node says which accounts OpenCode has connected, asked in the
// environment its agents start in: none is no trouble while it has a model to
// run. One that isn't installed isn't asked about, and is asked once it is;
// an answer it can't read is unknown.
func TestAHostsAccounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		oc := &connecting{}
		n := startBeside(t, &fakeObserver{auths: []harness.Auth{{SignedIn: true}}}, oc, Options{Runtime: &fakeRuntime{}, Served: served(nil)})
		said := func() (*bool, *model.HostAccounts) {
			h := n.Snapshot().Health.Harness(model.HarnessOpenCode)
			return h.SignedIn, h.Accounts
		}
		if in, accounts := said(); in != nil || accounts != nil || !n.Snapshot().Health.Harness(model.HarnessOpenCode).Missing() {
			t.Errorf("not installed: %v, %+v", in, accounts)
		}
		asks := 0
		for _, c := range []struct {
			name   string
			change func(*connecting)
			models *bool
			want   *model.HostAccounts
		}{
			{"installed, none connected", func(c *connecting) { c.installed, c.accounts.Models = true, true }, new(true), &model.HostAccounts{}},
			{"nothing to run", func(c *connecting) { c.accounts.Models = false }, new(false), &model.HostAccounts{}},
			{"one connected", func(c *connecting) { c.accounts = harness.Accounts{Count: 1, To: []string{"anthropic"}, Models: true} }, new(true), &model.HostAccounts{Count: 1, To: []string{"anthropic"}}},
			{"unreadable", func(c *connecting) { c.err = errors.New("opencode exited with status 1") }, nil, nil},
		} {
			oc.set(c.change)
			if asks > 0 {
				n.LookAtSignIn()
			}
			poll(t, n)
			if in, accounts := said(); !reflect.DeepEqual(in, c.models) || !reflect.DeepEqual(accounts, c.want) {
				t.Errorf("%s: %v, %+v; want %v, %+v", c.name, in, accounts, c.models, c.want)
			}
			asks++
		}
		oc.mu.Lock()
		defer oc.mu.Unlock()
		for _, env := range oc.asked {
			if !slices.Equal(env, loginEnv) {
				t.Errorf("asked in %q", env)
			}
		}
	})
}

// A harness that isn't there is looked for every minute, one that is asked
// every 10, so an install that puts its folder on the login shell's PATH is
// seen without a word to the node.
func TestAHarnessInstalledSince(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		oc := &connecting{accounts: harness.Accounts{Models: true}}
		n := startBeside(t, &fakeObserver{auths: []harness.Auth{{SignedIn: true}}}, oc, Options{Runtime: &fakeRuntime{}, Served: served(nil)})
		asked := func() int {
			oc.mu.Lock()
			defer oc.mu.Unlock()
			return len(oc.asked)
		}
		time.Sleep(missingEvery)
		synctest.Wait()
		if got := asked(); got != 2 {
			t.Errorf("missing, asked %d times in a minute, want 2", got)
		}
		oc.set(func(c *connecting) { c.installed, c.unseen = true, true })
		time.Sleep(missingEvery)
		synctest.Wait()
		if h := n.Snapshot().Health.Harness(model.HarnessOpenCode); h.SignedIn == nil || !*h.SignedIn {
			t.Errorf("a minute after its install: %+v", h)
		}
		time.Sleep(signInEvery - time.Second)
		synctest.Wait()
		if got := asked(); got != 3 {
			t.Errorf("there, asked %d times, want 3", got)
		}
	})
}

// A login shell that couldn't be read once, as while a machine boots, is read
// again in a minute, the log saying it was the shell that failed, and how, not
// what it printed.
func TestALoginShellReadAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		oc := &connecting{installed: true, accounts: harness.Accounts{Models: true}}
		srv, booted := served(nil), time.Now().Add(time.Second)
		srv.LoginEnv = func(context.Context) ([]string, error) {
			if time.Now().Before(booted) {
				return nil, fmt.Errorf("start your login shell, /bin/sh: %w", &procutil.ExitError{Code: 1, Stderr: "PLANTED"})
			}
			return loginEnv, nil
		}
		var mu sync.Mutex
		var log bytes.Buffer
		n := startBeside(t, &fakeObserver{auths: []harness.Auth{{SignedIn: true}}}, oc, Options{
			Runtime: &fakeRuntime{}, Served: srv, Log: slog.New(slog.NewTextHandler(lockedWriter{&mu, &log}, &slog.HandlerOptions{Level: slog.LevelDebug})),
		})
		mu.Lock()
		if said := log.String(); !strings.Contains(said, `err="read the login shell's environment: exit status 1"`) || strings.Contains(said, "PLANTED") {
			t.Errorf("the log:\n%s", said)
		}
		mu.Unlock()
		if h := n.Snapshot().Health.Harness(model.HarnessOpenCode); h.SignedIn != nil {
			t.Errorf("no login shell yet: %+v", h)
		}
		time.Sleep(missingEvery)
		synctest.Wait()
		if h := n.Snapshot().Health.Harness(model.HarnessOpenCode); h.SignedIn == nil || !*h.SignedIn {
			t.Errorf("a minute later: %+v", h)
		}
	})
}

// A served node asks for the sign-in only of the harnesses the Mac takes, at
// once of one taken anew, and tells each harness of its login shell first.
func TestOnlyWhatTheMacTakesIsAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		oc := &connecting{installed: true, accounts: harness.Accounts{Models: true}}
		obs := &fakeObserver{auths: []harness.Auth{{SignedIn: true}}}
		n := startBeside(t, obs, oc, Options{Runtime: &fakeRuntime{}, Served: served(nil)})
		n.SetTakes([]string{"claude"})
		oc.asked, oc.login = nil, nil
		n.LookAtSignIn()
		time.Sleep(signInEvery)
		synctest.Wait()
		if len(oc.asked) != 0 || obs.asked < 2 {
			t.Errorf("asked OpenCode, which isn't taken, %d times, and Claude %d", len(oc.asked), obs.asked)
		}
		n.SetTakes([]string{"claude", model.HarnessOpenCode})
		synctest.Wait()
		if len(oc.asked) != 1 || !slices.Equal(oc.login, loginEnv) {
			t.Errorf("taken anew, asked %d times, its login shell %q", len(oc.asked), oc.login)
		}
	})
}

// An OpenCode slow to answer for its accounts holds up neither Claude's
// answer nor any run's.
func TestASlowHarnessHoldsUpNoOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		oc := &connecting{installed: true, gate: gate, accounts: harness.Accounts{Models: true}}
		obs := &fakeObserver{auths: []harness.Auth{{}, {SignedIn: true}}, runs: []node.Run{idleRun}}
		n := startBeside(t, obs, oc, Options{Runtime: &fakeRuntime{}, Served: served(nil)})
		n.LookAtSignIn()
		poll(t, n)
		s := n.Snapshot()
		if claude, slow := s.Health.Harness("claude"), s.Health.Harness(model.HarnessOpenCode); claude.SignedIn == nil || !*claude.SignedIn || slow.SignedIn != nil || len(s.Runs) != 1 {
			t.Errorf("meanwhile: claude %+v, opencode %+v, %d runs", claude, slow, len(s.Runs))
		}
		close(gate)
		synctest.Wait()
		if h := n.Snapshot().Health.Harness(model.HarnessOpenCode); h.SignedIn == nil || h.Accounts == nil {
			t.Errorf("once it answers: %+v", h)
		}
	})
}

// A run whose login shell and harness take too long to get ready is refused,
// saying so, before its caller stops waiting and with nothing started; one
// that is ready in time starts. One that is there already, asked for again as
// after a stream that dropped, is refused neither for what its harness lacks now
// nor for a login shell that takes too long.
func TestASlowStartIsRefusedInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		oc := &connecting{installed: true, hooks: true, accounts: harness.Accounts{Models: true}}
		shell := 4 * time.Second
		slow := &Served{LoginEnv: func(ctx context.Context) ([]string, error) {
			select {
			case <-time.After(shell):
				return loginEnv, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		n := startBeside(t, &fakeObserver{auths: []harness.Auth{{}}}, oc, Options{Runtime: rt, Served: slow})
		start := func(ready time.Duration) (time.Duration, error) {
			oc.slow = ready
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			began := time.Now()
			_, err := n.Start(ctx, node.RunSpec{ID: "r-1", Harness: model.HarnessOpenCode, Dir: t.TempDir()})
			return time.Since(began), err
		}
		took, err := start(time.Minute)
		if !errors.Is(err, node.ErrCantStart) || !strings.HasSuffix(err.Error(), ": OpenCode wasn't ready to start after 9s: try again in a moment") || took != 9*time.Second || len(rt.created) != 0 {
			t.Errorf("too slow: %v after %s, started %d", err, took, len(rt.created))
		}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		if took, err := start(4 * time.Second); err != nil || took < 8*time.Second || len(rt.created) != 1 {
			t.Errorf("in time: %v after %s, started %d", err, took, len(rt.created))
		}
		if _, err := start(time.Minute); err != nil || len(rt.created) != 1 {
			t.Errorf("asked for again: %v, started %d", err, len(rt.created))
		}
		shell = time.Minute
		if _, err := start(0); err != nil || len(rt.created) != 1 {
			t.Errorf("asked for again, its login shell slow: %v, started %d", err, len(rt.created))
		}
	})
}

// A run told to put attn's hooks in its harness first does, where they
// aren't, in the environment it starts in; any other start of a harness
// without them is refused, as is one whose hooks can't be put there. One the
// harness refuses for another reason has none put in.
func TestTheHooksPutInForARun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43})
		oc := &connecting{installed: true, accounts: harness.Accounts{Models: true}}
		var (
			puts   []string
			putErr error
		)
		n := startBeside(t, &fakeObserver{auths: []harness.Auth{{}}}, oc, Options{Runtime: rt, Served: served(func(_ context.Context, id string, env []string) error {
			puts = append(puts, id)
			if !slices.Equal(env, loginEnv) {
				t.Errorf("put in with %q", env)
			}
			if putErr == nil {
				oc.set(func(c *connecting) { c.hooks = true })
			}
			return putErr
		})})
		start := func(id string, hooks bool) error {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err := n.Start(ctx, node.RunSpec{ID: id, Harness: model.HarnessOpenCode, Dir: t.TempDir(), Hooks: hooks})
			return err
		}
		if err := start("r-1", false); !errors.Is(err, node.ErrNoHooks) || len(puts) != 0 {
			t.Errorf("without asking: %v, put in %d times", err, len(puts))
		}
		putErr = errors.New("files there that attn didn't write")
		if err := start("r-1", true); !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), putErr.Error()) || len(rt.created) != 0 {
			t.Errorf("one that can't be put in: %v, started %d", err, len(rt.created))
		}
		putErr = nil
		oc.refuses, puts = fmt.Errorf("%w: its home moved", node.ErrCantStart), nil
		if err := start("r-1", true); !errors.Is(err, oc.refuses) || len(puts) != 0 {
			t.Errorf("refused all the same: %v, put in %d times", err, len(puts))
		}
		oc.refuses = nil
		for _, id := range []string{"r-1", "r-2"} {
			if err := start(id, true); err != nil {
				t.Errorf("start %s: %v", id, err)
			}
		}
		if !slices.Equal(puts, []string{model.HarnessOpenCode}) || len(rt.created) != 2 {
			t.Errorf("put in %q, started %d; want once, for the first alone", puts, len(rt.created))
		}
	})
}
