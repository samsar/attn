package local

import (
	"context"
	"errors"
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
		n := startWith(t, &fakeObserver{auths: []harness.Auth{{}}}, Options{Runtime: rt, Served: served})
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
	accounts  harness.Accounts
	err       error
	gate      chan struct{}
	asked     [][]string // the environment of each ask
}

func (*connecting) ID() string            { return model.HarnessOpenCode }
func (*connecting) Name() string          { return "OpenCode" }
func (*connecting) Matches([]string) bool { return false }

func (c *connecting) Launch(node.RunSpec) (harness.Command, error) {
	if !c.HooksInstalled() {
		return harness.Command{}, node.ErrNoHooks
	}
	return harness.Command{Argv: []string{"/usr/local/bin/opencode"}}, nil
}

func (c *connecting) Observe(context.Context) (harness.Observation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.installed {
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
)

// loginEnv is what the served nodes of these tests read of the login shell.
var loginEnv = []string{"HOME=/home/dev", "PATH=/usr/local/bin:/usr/bin"}

func served(put func(ctx context.Context, harness string, env []string) error) *Served {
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

// A run told to put attn's hooks in its harness first does, where they
// aren't, in the environment it starts in; any other start of a harness
// without them is refused, as is one whose hooks can't be put there.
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
		for _, id := range []string{"r-1", "r-2"} {
			if err := start(id, true); err != nil {
				t.Errorf("start %s: %v", id, err)
			}
		}
		if !slices.Equal(puts, []string{model.HarnessOpenCode, model.HarnessOpenCode}) || len(rt.created) != 2 {
			t.Errorf("put in %q, started %d; want once more, for the first alone", puts, len(rt.created))
		}
	})
}
