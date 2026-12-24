package adaptertest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

const (
	// Account is whom the third harness says is signed in, on both its outputs,
	// whatever it is asked. Its check is careless with it: the word for how it
	// signed in and the error of an answer it can't read both hold it. Nothing
	// attn shows, logs or sends may.
	Account = "example-person@example.com"
	// KeyringEnv is a variable its Kind adds to each command of it on a host,
	// and that its adapter, and its sign-in, say must not be set there.
	KeyringEnv = "THIRD_KEYRING"
)

// The third harness's own sign-in, and what it answers by its exit code
// alone: signed in, 0, or out, 1.
var (
	SignInArgs = []string{"login", "--device"}
	StatusArgs = []string{"login", "status"}
)

// Facts are what attn's words go by for it.
var Facts = model.HarnessFacts{SignIn: Command + " login --device", SignInHow: "Enter the code it shows on its page.", Install: "install third"}

var signIn = harness.SignIn{
	Args:  SignInArgs,
	Env:   func(_ context.Context, q harness.Asking) []string { return withoutKeyring(q.Env) },
	Check: check,
}

func addKeyring(_ []string, onHost bool) []string {
	if !onHost {
		return nil
	}
	return []string{KeyringEnv + "=file"}
}

func withoutKeyring(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, KeyringEnv+"=") })
}

func check(ctx context.Context, q harness.Asking) (harness.Auth, error) {
	out, err := q.Run(ctx, procutil.Cmd{Path: q.Path, Args: StatusArgs, Env: q.Env, Dir: q.Dir, Timeout: 20 * time.Second, MaxStdout: 4 << 10, MaxStderr: 4 << 10})
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok && exit.Code == 1 {
		return harness.Auth{}, nil
	}
	if err != nil {
		return harness.Auth{}, fmt.Errorf("third-cli login status: %w", err)
	}
	if strings.Contains(string(out), Garbled) {
		return harness.Auth{}, fmt.Errorf("third-cli login status says %q, which attn can't read", out)
	}
	return harness.Auth{SignedIn: true, Method: strings.TrimSpace(string(out))}, nil
}

// Adapter is the third harness as a node runs it, with the last word on its
// commands' environment, and no session to show.
type Adapter struct {
	// Asked is how its executable is asked; its Env is what the node gives.
	Asked harness.Asking

	mu     sync.Mutex
	whys   []harness.Reason
	forgot int
}

func (*Adapter) ID() string            { return ID }
func (*Adapter) Name() string          { return "Third" }
func (*Adapter) Matches([]string) bool { return false }

func (a *Adapter) Observe(context.Context) (harness.Observation, error) {
	return harness.Observation{Path: a.Asked.Path}, nil
}

func (a *Adapter) Launch(spec node.RunSpec) (harness.Command, error) {
	return harness.Command{Argv: []string{a.Asked.Path}, Env: spec.Env}, nil
}

func (a *Adapter) Auth(ctx context.Context, env []string, why harness.Reason) (harness.Auth, error) {
	a.mu.Lock()
	a.whys = append(a.whys, why)
	a.mu.Unlock()
	q := a.Asked
	q.Env = env
	return check(ctx, q)
}

func (*Adapter) Complete(env []string) []string { return withoutKeyring(env) }

func (a *Adapter) Forget() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forgot++
}

// Heard is why it was asked whether it is signed in, each time, and how often
// it was told to forget a sign-in.
func (a *Adapter) Heard() (whys []harness.Reason, forgot int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.whys), a.forgot
}

var (
	_ harness.Authed    = (*Adapter)(nil)
	_ harness.Completes = (*Adapter)(nil)
	_ harness.Remembers = (*Adapter)(nil)
)

// How the executable CLI writes answers: files in its home. Its sign-in makes
// SignedIn, unless Leaves is there, which ends it as a ctrl+c does; Broken has
// it say nothing of whether it is signed in, Garbled print that word, which
// its check can't read, and Waits, a FIFO, say it only once something is
// written there.
const (
	SignedIn = "signed-in"
	Leaves   = "leaves"
	Broken   = "broken"
	Garbled  = "garbled"
	Waits    = "waits"
	// Ran is a line for each command it ran: its arguments, then KeyringEnv's
	// value, unset for none.
	Ran = "ran"
)

// CLI writes the third harness's executable into dir, and returns its path.
// Its home is THIRD_HOME, which must be set.
func CLI(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, Command)
	script := `#!/bin/sh
echo "$* ${` + KeyringEnv + `-unset}" >>"$` + HomeEnv + `/` + Ran + `"
echo "` + Account + `"
echo "` + Account + `" >&2
case "$*" in
"` + strings.Join(SignInArgs, " ") + `")
	[ ! -e "$` + HomeEnv + `/` + Leaves + `" ] || exit 130
	: >"$` + HomeEnv + `/` + SignedIn + `" ;;
"` + strings.Join(StatusArgs, " ") + `")
	[ ! -p "$` + HomeEnv + `/` + Waits + `" ] || read -r _ <"$` + HomeEnv + `/` + Waits + `"
	[ ! -e "$` + HomeEnv + `/` + Broken + `" ] || exit 3
	[ ! -e "$` + HomeEnv + `/` + Garbled + `" ] || { echo ` + Garbled + `; exit 0; }
	[ -e "$` + HomeEnv + `/` + SignedIn + `" ] ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // G306: a test's executable
		t.Fatal(err)
	}
	return path
}
