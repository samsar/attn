package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// authStatus is what attn reads of claude auth status --json: its other
// keys (the account's email, its organization) are never decoded.
type authStatus struct {
	LoggedIn   *bool  `json:"loggedIn"`
	AuthMethod string `json:"authMethod"`
}

// Auth asks Claude whether it is signed in, and how (AuthOf), in env as a
// Claude attn starts there gets it. One quick question of Claude's own files
// is the same whatever it is for.
func (a *Adapter) Auth(ctx context.Context, env []string, _ harness.Reason) (harness.Auth, error) {
	path, err := a.ClaudePath()
	if err != nil {
		return harness.Auth{}, &harness.NoAnswer{Err: err}
	}
	return AuthOf(ctx, harness.Asking{Run: a.cfg.Run, Path: path, Env: LaunchEnv(env), Dir: a.cfg.WorkDir})
}

// AuthOf runs claude auth status --json, the claude at q, and reads whether
// Claude is signed in, and how. Signed out, Claude exits 1 and still says so.
// An error says only how it failed, never what Claude printed.
func AuthOf(ctx context.Context, q harness.Asking) (harness.Auth, error) {
	out, err := q.Run(ctx, procutil.Cmd{
		Path:      q.Path,
		Args:      authArgs,
		Env:       append(slices.Clone(q.Env), "ATTN_INTERNAL=1"),
		Dir:       q.Dir,
		Timeout:   authTimeout,
		MaxStdout: maxAuthStdout,
		MaxStderr: maxAuthStderr,
	})
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok && exit.Code == 1 {
		out, err = exit.Stdout, nil
	}
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		return harness.Auth{}, &harness.NoAnswer{Err: fmt.Errorf("claude auth status exited with status %d", exit.Code)}
	}
	if err != nil {
		return harness.Auth{}, &harness.NoAnswer{Err: fmt.Errorf("claude auth status: %w", err)}
	}
	return readAuth(out)
}

// readAuth reads claude auth status --json's two keys attn uses.
func readAuth(out []byte) (harness.Auth, error) {
	var st authStatus
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&st); err != nil || st.LoggedIn == nil {
		return harness.Auth{}, &harness.NoAnswer{Err: errors.New("claude auth status says nothing attn reads of the sign-in")}
	}
	auth := harness.Auth{SignedIn: *st.LoggedIn}
	if st.AuthMethod != "none" {
		auth.Method = st.AuthMethod
	}
	return auth, nil
}

var _ harness.Authed = (*Adapter)(nil)
