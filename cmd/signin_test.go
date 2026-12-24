package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/procutil"
)

// loginShellIn sets up a login shell whose PATH is a new folder, bin, and the
// third harness in it, its home a folder of its own.
func loginShellIn(t *testing.T) (bin, thirdHome string) {
	t.Helper()
	bin, thirdHome = t.TempDir(), t.TempDir()
	shell := filepath.Join(bin, "fakesh")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\nexec /bin/sh -c \"$4\"\n"), 0o700); err != nil { // after -l -i -c
		t.Fatal(err)
	}
	adaptertest.CLI(t, bin)
	for name, value := range map[string]string{"HOME": t.TempDir(), "SHELL": shell, "PATH": bin, "CLAUDE_CONFIG_DIR": "", adaptertest.HomeEnv: thirdHome} {
		t.Setenv(name, value)
	}
	return bin, thirdHome
}

// log is what a node logs, written and read at once.
type log struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// hostNodeOf serves a node that runs the third harness alone in a home of its
// own until t ends.
func hostNodeOf(t *testing.T, third *adaptertest.Adapter) (home.Home, *local.Node, *log) {
	t.Helper()
	dir, err := os.MkdirTemp("", "attn") // short: a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Chdir(t.TempDir()) // ServeNode moves into the home; put the test back after
	h, said, made := home.Home{Path: dir}, &log{}, make(chan *local.Node, 1)
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() {
		served <- daemon.ServeNode(ctx, daemon.NodeOptions{
			Home: h, Executable: os.Args[0], Log: slog.New(slog.NewTextHandler(said, &slog.HandlerOptions{Level: slog.LevelDebug})),
			NewNode: func(log *slog.Logger, _ model.HostKept) node.Node {
				n := local.New(harness.NewRegistry(third), local.Options{
					Host: "box", Log: log, Complete: completing(true), Served: &local.Served{LoginEnv: daemon.HostLoginEnv},
				})
				n.SetTakes([]string{adaptertest.ID})
				made <- n
				return n
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	select {
	case n := <-made:
		return h, n, said
	case <-time.After(10 * time.Second):
		t.Fatalf("no node after 10s: %s", said)
		return home.Home{}, nil, nil
	}
}

// awaits waits until ok holds, 10 seconds at most.
func awaits(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not %s after 10s", what)
		}
	}
}

// attn node sign-in runs the third harness's own sign-in, and the node there
// asks it again as it ends, however it ended: signed in at once, asked anew
// when left with ctrl+c, and unknown where it won't say. No command of it, a
// check or the sign-in, has the variable its adapter says not to set, though
// its Kind adds it, and nothing attn says or keeps names the account it
// prints.
func TestSignInHere(t *testing.T) {
	k := adaptertest.Add(t)
	bin, thirdHome := loginShellIn(t)
	third := &adaptertest.Adapter{Asked: harness.Asking{Run: procutil.Run, Path: filepath.Join(bin, adaptertest.Command), Dir: bin}}
	h, n, said := hostNodeOf(t, third)
	health := func() node.HarnessHealth { return n.Snapshot().Health.Harness(adaptertest.ID) }
	asks := func() int { whys, _ := third.Heard(); return len(whys) }
	awaits(t, "signed out at first", func() bool { return health().SignedIn != nil && !*health().SignedIn })

	var answers []string
	signIn := func(want int) {
		t.Helper()
		var out, errs bytes.Buffer
		if got := codeOf(signInHere(t.Context(), deps{stdin: strings.NewReader(""), stdout: &out, stderr: &errs}, h, k)); got != want {
			t.Errorf("exit %d, want %d: %s", got, want, errs.String())
		}
		if out.String() != adaptertest.Account+"\n" {
			t.Errorf("its terminal shows %q, want what the sign-in prints", out.String())
		}
		answer, err := json.Marshal(n.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, string(answer))
	}

	put(t, thirdHome, adaptertest.Leaves)
	before := asks()
	signIn(exitInterrupted)
	awaits(t, "asked again after one left", func() bool { return asks() > before && health().SignedIn != nil && !*health().SignedIn })

	if err := os.Remove(filepath.Join(thirdHome, adaptertest.Leaves)); err != nil {
		t.Fatal(err)
	}
	signIn(0)
	awaits(t, "signed in", func() bool { return health().SignedIn != nil && *health().SignedIn })

	put(t, thirdHome, adaptertest.Broken)
	signIn(0)
	awaits(t, "unknown", func() bool { return health().SignedIn == nil })
	signIn(0)

	ran, err := os.ReadFile(filepath.Join(thirdHome, adaptertest.Ran))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(ran)), "\n")
	for _, l := range lines {
		if !strings.HasSuffix(l, " unset") {
			t.Errorf("ran %q, with the variable its adapter says not to set", l)
		}
	}
	if !slices.Contains(lines, "login --device unset") || !slices.Contains(lines, "login status unset") {
		t.Errorf("ran %q", lines)
	}
	for _, kept := range append(answers, said.String()) {
		if strings.Contains(kept, adaptertest.Account) {
			t.Errorf("it names the account: %s", kept)
		}
	}
}

// codeOf is what attn exits with for err, -1 for a failure with words of its
// own.
func codeOf(err error) int {
	if err == nil {
		return 0
	}
	if code, ok := errors.AsType[exitCode](err); ok {
		return int(code)
	}
	return -1
}

// A harness that isn't on the login PATH signs nothing in, saying where to get
// it, and one asked what its sign-in needs is left there by a ctrl+c, never
// starting it.
func TestSignInHereRunsNothing(t *testing.T) {
	k := adaptertest.Add(t)
	bin, thirdHome := loginShellIn(t)
	d, h := deps{stdin: strings.NewReader(""), stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}, home.Home{Path: t.TempDir()}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	left := k
	left.SignIn.Env = func(_ context.Context, q harness.Asking) []string { cancel(); return q.Env }
	if got := codeOf(signInHere(ctx, d, h, left)); got != exitInterrupted {
		t.Errorf("left as it was asked: exit %d", got)
	}
	if err := os.Remove(filepath.Join(bin, adaptertest.Command)); err != nil {
		t.Fatal(err)
	}
	const missing = "third-cli isn't on the login PATH here: install third"
	if err := signInHere(t.Context(), d, h, k); err == nil || err.Error() != missing {
		t.Errorf("not there: %v, want %q", err, missing)
	}
	if ran, err := os.ReadFile(filepath.Join(thirdHome, adaptertest.Ran)); err == nil {
		t.Errorf("ran %q", ran)
	}
}

// Neither doctor has one harness wait for another's sign-in: on this Mac each
// is being asked while the others are, and one that doesn't answer in time
// costs its own line alone; on a host too, where the third waits for Claude to
// be asked.
func TestTheDoctorsAskEachOnItsOwn(t *testing.T) {
	adaptertest.Add(t)
	bin, thirdHome := loginShellIn(t)
	c, _ := harnessCLI(t, "harnesses:\n  third:\n    enabled: true\n")
	c.onPath[adaptertest.Command] = filepath.Join(bin, adaptertest.Command)
	asked := map[string]chan struct{}{model.HarnessClaude: make(chan struct{}), adaptertest.ID: make(chan struct{})}
	other := map[string]string{model.HarnessClaude: adaptertest.ID, adaptertest.ID: model.HarnessClaude}
	c.asked = func(ctx context.Context, id string) error {
		close(asked[id])
		select {
		case <-asked[other[id]]:
		case <-ctx.Done():
			t.Errorf("%s was asked alone", id)
		}
		if id == adaptertest.ID {
			return context.DeadlineExceeded
		}
		return nil
	}
	c.run("doctor")
	out := c.stdout.String()
	if !strings.Contains(out, "✓ signin       signed in (claude.ai)\n") || !strings.Contains(out, "; attn can't tell whether it is signed in: it didn't answer in time\n") {
		t.Errorf("attn doctor says\n%s", out)
	}

	waits := filepath.Join(thirdHome, adaptertest.Waits)
	if err := syscall.Mkfifo(waits, 0o600); err != nil {
		t.Fatal(err)
	}
	claude := "#!/bin/sh\necho asked >" + waits + "\necho '{\"loggedIn\": true}'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(claude), 0o700); err != nil {
		t.Fatal(err)
	}
	l := lookAtHost(t.Context(), home.Home{Path: t.TempDir()}, "box", []string{adaptertest.ID})
	if l.authErr != nil || !l.auth.SignedIn || len(l.others) != 1 || !reflect.DeepEqual(l.others[0].SignedIn, new(false)) {
		t.Errorf("on a host: claude %+v (%v), others %+v", l.auth, l.authErr, l.others)
	}
}
