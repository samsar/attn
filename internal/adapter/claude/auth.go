package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/procutil"
)

// Bounds on claude auth status, which answers from Claude's own files.
const (
	authTimeout   = 10 * time.Second
	maxAuthStdout = 64 << 10
	maxAuthStderr = 4 << 10
)

// authArgs asks Claude whether it is signed in.
var authArgs = []string{"auth", "status", "--json"}

// authMethod is the shape of the word Claude says it signed in with.
var authMethod = regexp.MustCompile(`^[a-z0-9._-]{1,32}$`)

// authStatus is what attn reads of claude auth status --json: its other
// keys (the account's email, its organization) are never decoded.
type authStatus struct {
	LoggedIn   *bool  `json:"loggedIn"`
	AuthMethod string `json:"authMethod"`
}

// Auth runs claude auth status --json and reads whether Claude is signed in,
// and how (AuthOf).
func (a *Adapter) Auth(ctx context.Context) (harness.Auth, error) {
	path, err := a.ClaudePath()
	if err != nil {
		return harness.Auth{}, err
	}
	return AuthOf(ctx, a.cfg.Run, path, a.env, a.cfg.WorkDir)
}

// AuthOf runs claude auth status --json, the claude at path in env and dir,
// and reads whether Claude is signed in, and how. Signed out, Claude exits 1
// and still says so. An error says only how it failed, never what Claude
// printed.
func AuthOf(ctx context.Context, run func(context.Context, procutil.Cmd) ([]byte, error), path string, env []string, dir string) (harness.Auth, error) {
	out, err := run(ctx, procutil.Cmd{
		Path:      path,
		Args:      authArgs,
		Env:       append(slices.Clone(env), "ATTN_INTERNAL=1"),
		Dir:       dir,
		Timeout:   authTimeout,
		MaxStdout: maxAuthStdout,
		MaxStderr: maxAuthStderr,
	})
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok && exit.Code == 1 {
		out, err = exit.Stdout, nil
	}
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		return harness.Auth{}, fmt.Errorf("claude auth status exited with status %d", exit.Code)
	}
	if err != nil {
		return harness.Auth{}, fmt.Errorf("claude auth status: %w", err)
	}
	return readAuth(out)
}

// readAuth reads claude auth status --json's two keys attn uses.
func readAuth(out []byte) (harness.Auth, error) {
	var st authStatus
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&st); err != nil || st.LoggedIn == nil {
		return harness.Auth{}, errors.New("claude auth status says nothing attn reads of the sign-in")
	}
	auth := harness.Auth{SignedIn: *st.LoggedIn}
	if authMethod.MatchString(st.AuthMethod) && st.AuthMethod != "none" {
		auth.Method = st.AuthMethod
	}
	return auth, nil
}

var _ harness.Authed = (*Adapter)(nil)
