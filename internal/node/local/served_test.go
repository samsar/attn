package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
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
