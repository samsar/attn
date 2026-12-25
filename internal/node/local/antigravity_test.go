package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/terminal/locate"
)

// The end of any harness's sign-in has the node ask every harness anew, and says so as if
// each had been asked for. agy's keyring there, which doesn't answer, is asked no more for
// that: each question would cost every agy on that host its keyring for an hour.
func TestAnothersSignInLeavesAgysKeyringAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		home, work, began := t.TempDir(), t.TempDir(), time.Now()
		env := []string{"HOME=" + home, "PATH=/bin", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"}
		var mu sync.Mutex
		var file, keyring []time.Duration // when agy looked there
		agy := antigravity.New(antigravity.Config{
			Bin: "/opt/agy", OS: "linux", OnHost: true, WorkDir: work, Home: filepath.Join(home, ".gemini"),
			LookPath:  func(string) (string, error) { return "", errors.New("none") },
			Processes: func() ([]platform.Proc, error) { return nil, nil },
			Run: func(_ context.Context, c procutil.Cmd) ([]byte, error) {
				if !slices.Equal(c.Args, []string{"login", "--status"}) {
					return nil, errors.New("not asked here")
				}
				looks, takes := &keyring, 5200*time.Millisecond
				if slices.Contains(c.Env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1") {
					looks, takes = &file, 200*time.Millisecond
				}
				mu.Lock()
				*looks = append(*looks, time.Since(began).Round(time.Minute))
				mu.Unlock()
				time.Sleep(takes)
				return nil, &procutil.ExitError{Code: 1, Stdout: []byte("Error: not signed in; run 'agy login' to sign in\n")}
			},
		})
		n := startBeside(t, &fakeObserver{auths: []harness.Auth{{SignedIn: true}}}, agy, Options{
			Runtime: &fakeRuntime{},
			Served:  &Served{LoginEnv: func(context.Context) ([]string, error) { return env, nil }},
		})
		time.Sleep(10 * time.Second)
		for range 4 {
			time.Sleep(75 * time.Minute)
			n.LookAtSignIn()
			time.Sleep(10 * time.Second)
			synctest.Wait()
			if in := signedIn(n, antigravity.ID); in != nil {
				t.Errorf("signed in %t, want unknown", *in)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(keyring, []time.Duration{0}) || !slices.Contains(file, 75*time.Minute) {
			t.Errorf("the keyring was asked at %v, want once in 5 hours, as the node starts; the file at %v", keyring, file)
		}
	})
}

// agyOnHost is a host's node in work, with an agy on its login PATH that is never run,
// where one agy runs, as pid 100, started with args; none for nil. It has nothing open, and
// its command line reads as empty for as long as it starts. A start that has hooks put in
// fails.
func agyOnHost(t *testing.T, rt *fakeRuntime, starts time.Duration, args []string) (_ *Node, work string) {
	t.Helper()
	began := time.Now()
	home, bin := t.TempDir(), t.TempDir()
	work = t.TempDir()
	exe, kept := filepath.Join(bin, "agy"), filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := errors.Join(os.WriteFile(exe, nil, 0o700), os.MkdirAll(kept, 0o700), os.WriteFile(filepath.Join(kept, agyConv+".db"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	var runs []platform.Proc
	if args != nil {
		runs = []platform.Proc{{PID: 100, PPID: 7, UID: 501, TTY: "/dev/pts/3", Comm: "agy", Start: time.Now()}}
	}
	env := []string{"HOME=" + home, "PATH=" + bin}
	agy := antigravity.New(antigravity.Config{
		OS: "linux", OnHost: true, WorkDir: t.TempDir(), Home: filepath.Join(home, ".gemini"), UID: 501,
		LookPath:  func(string) (string, error) { return "", errors.New("none") },
		Processes: func() ([]platform.Proc, error) { return runs, nil },
		ProcInfo:  func(int) (platform.Proc, error) { return runs[0], nil },
		ProcArgs: func(int) ([]string, error) {
			if time.Since(began) < starts {
				return nil, nil
			}
			return append([]string{exe}, args...), nil
		},
		ProcExe:   func(int) (string, error) { return exe, nil },
		ProcDir:   func(int) (string, error) { return work, nil },
		OpenFiles: func(int) ([]platform.OpenFile, error) { return nil, nil },
		Locate:    func(int) (locate.Place, error) { return locate.Place{TTY: "/dev/pts/3", App: model.TerminalTmux}, nil },
		Run: func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			if slices.Equal(c.Args, []string{"--version"}) {
				return []byte("1.6.4\n"), nil
			}
			return []byte("Signed in as someone\n"), nil
		},
	})
	return startBeside(t, &fakeObserver{auths: []harness.Auth{{SignedIn: true}}}, agy, Options{Runtime: rt, Served: &Served{
		LoginEnv: func(context.Context) ([]string, error) { return env, nil },
		PutHooks: func(_ context.Context, id string, _ []string) error { return errors.New(model.HooksHeldWords(id)) },
	}}), work
}

const agyConv = "11111111-2222-4333-8444-555555555555"

// A Mac whose stream dropped before the answer asks for a resume once more, under the same
// run id. The agy that then has the conversation is that run's own: the answer is the run,
// and nothing is started. So it is while that agy still starts: the ask waits for it to
// show, and says that it hasn't yet as the time is up (no Key), or that it exited. Any
// other agy that has the conversation is still why it is refused.
func TestAResumeAskedForTwice(t *testing.T) {
	for _, tt := range []struct {
		name   string
		hosts  string // the run whose process that agy is
		starts time.Duration
		ends   time.Duration // when its session goes, 0 for never
		hasErr error
		shows  bool
		want   error
	}{
		{"its own agy has it", "r-00000000beef", 0, 0, nil, true, nil},
		{"its own agy still starts", "r-00000000beef", 4 * time.Second, 0, nil, true, nil},
		{"its own agy starts for longer than the ask", "r-00000000beef", time.Minute, 0, nil, false, nil},
		{"its own agy exits as it starts", "r-00000000beef", time.Minute, 4 * time.Second, nil, false, node.ErrExited},
		{"another run's has it", "r-00000000cafe", 0, 0, nil, false, node.ErrInUse},
		{"another run's still starts", "r-00000000cafe", time.Minute, 0, nil, false, node.ErrMayBeInUse},
		{"its tmux doesn't say", "r-00000000beef", 0, 0, tmux.ErrNoServer, false, node.ErrInUse},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &fakeRuntime{hasErr: tt.hasErr}
				rt.host(tmux.Session{ID: tt.hosts, PID: 100})
				n, work := agyOnHost(t, rt, tt.starts, []string{"--conversation", agyConv, "--no-server"})
				if tt.ends > 0 {
					time.AfterFunc(tt.ends, func() { rt.host() })
				}
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
				defer cancel()
				// A model that agy could take for an option isn't given it, and its card says so.
				got, err := n.Start(ctx, node.RunSpec{ID: "r-00000000beef", Harness: antigravity.ID, Dir: work, Resume: agyConv, Args: []string{"--model=-odd"}})
				if !errors.Is(err, tt.want) || (got.Key != "") != tt.shows || (got.Server == serverName(fakeServer)) != (tt.want == nil) {
					t.Errorf("%+v, %v; want shown %t, %v", got, err, tt.shows, tt.want)
				}
				if says := "check its model"; (got.Says == says) != (tt.want == nil) {
					t.Errorf("its card says %q, want %q only beside a run", got.Says, says)
				}
				if len(rt.created) != 0 {
					t.Errorf("started %+v", rt.created)
				}
			})
		})
	}
}

// attn new --hooks starts an agy all the same: attn holds its plugin back, and puts none in.
func TestAnAgyStartsWithoutTheHooksAskedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-00000000beef", PID: 42})
		n, work := agyOnHost(t, rt, 0, nil)
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		if _, err := n.Start(ctx, node.RunSpec{ID: "r-00000000beef", Harness: antigravity.ID, Dir: work, Hooks: true}); err != nil || len(rt.created) != 1 {
			t.Errorf("%v, %d started; want one", err, len(rt.created))
		}
	})
}
