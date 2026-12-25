package codex

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// Bounds on codex login status, which answers from Codex's own files.
const (
	authTimeout   = 10 * time.Second
	maxAuthAnswer = 64 << 10
)

// signedOut is all codex login status says of a home with no sign-in, where it
// exits 1, as it also does where it can't read its config.
const signedOut = "Not logged in"

// How Codex is signed in, in words of attn's own: Codex's may hold part of a
// key.
const (
	byChatGPT = "chatgpt"
	byKey     = "api-key"
)

var _ harness.Authed = (*Adapter)(nil)

// Auth asks Codex whether it is signed in, and how (AuthOf), in env as a Codex
// attn starts there gets it.
func (a *Adapter) Auth(ctx context.Context, env []string, _ harness.Reason) (harness.Auth, error) {
	path := a.Path()
	if path == "" {
		return harness.Auth{}, node.ErrNotInstalled
	}
	return AuthOf(ctx, harness.Asking{Run: a.cfg.Run, Path: path, Env: LaunchEnv(env), Dir: a.cfg.WorkDir})
}

// AuthOf asks the Codex at q whether it is signed in, and how: codex login
// status, and, where that says it isn't, whether it needs to be. One that
// doesn't counts as signed in, since it can run. An answer attn doesn't know is
// an error, which quotes nothing of it.
func AuthOf(ctx context.Context, q harness.Asking) (harness.Auth, error) {
	out, err := q.Run(ctx, procutil.Cmd{
		Path: q.Path, Args: []string{"login", "status"}, Env: q.Env, Dir: q.Dir,
		Timeout: authTimeout, MaxStdout: maxAuthAnswer, Joined: true,
	})
	if err == nil {
		return harness.Auth{SignedIn: true, Method: methodOf(lastLine(out))}, nil
	}
	exit, ok := errors.AsType[*procutil.ExitError](err)
	switch {
	case !ok:
		return harness.Auth{}, &harness.NoAnswer{Err: fmt.Errorf("codex login status: %w", err)}
	case exit.Code != 1 || lastLine(exit.Stdout) != signedOut:
		return harness.Auth{}, &harness.NoAnswer{Err: fmt.Errorf("codex login status exited with status %d", exit.Code)}
	}
	needs, err := needsSignIn(ctx, q)
	switch {
	case err != nil:
		return harness.Auth{}, &harness.NoAnswer{Err: fmt.Errorf("codex login status says it isn't, and attn couldn't ask whether it needs to be: %w", err)}
	case needs:
		return harness.Auth{}, nil
	}
	return harness.Auth{SignedIn: true, Method: harness.NoNeed}, nil
}

// needsSignIn asks the Codex at q whether the provider its config names takes an
// OpenAI account. Its answer holds the account's own beside that, which is never
// decoded.
func needsSignIn(ctx context.Context, q harness.Asking) (bool, error) {
	var account struct {
		Needs *bool `json:"requiresOpenaiAuth"`
	}
	if err := askServer(ctx, q, request{method: "account/read", params: `{}`}, &account); err != nil {
		return false, err
	}
	if account.Needs == nil {
		return false, errForm
	}
	return *account.Needs, nil
}

// methodOf is the word for how Codex says it is signed in, "" for a way attn has
// none for.
func methodOf(said string) string {
	switch {
	case said == "Logged in using ChatGPT":
		return byChatGPT
	case strings.HasPrefix(said, "Logged in using an API key"):
		return byKey
	}
	return ""
}

// lastLine is out's last line that says anything: Codex may warn of something
// else before it answers.
func lastLine(out []byte) string {
	said := strings.TrimSpace(string(out))
	return strings.TrimSpace(said[strings.LastIndexByte(said, '\n')+1:])
}
