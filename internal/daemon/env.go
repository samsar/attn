package daemon

import (
	"context"
	"os"
	"strings"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/shellenv"
)

// spawnEnv is an auto-started daemon's environment: the client's, minus
// the variables tying a process to one Claude session (a client run from
// a session's Bash tool would hand them to a daemon outliving it), with
// ATTN_HOME set to the home it must serve. Nothing calls os.Setenv.
func spawnEnv(environ []string, home string) []string {
	env := claude.ScrubEnv(environ)
	out := env[:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "ATTN_HOME=") {
			out = append(out, kv)
		}
	}
	return append(out, "ATTN_HOME="+home)
}

// loginEnv is the user's login shell environment, which agents attn
// resumes start in: the shell (the daemon's SHELL, which launchd sets from
// the account, or else the account's) run as a login shell in the
// daemon's environment, which names its home (ATTN_HOME) and the claude
// it polls, as attn new's shell does.
func loginEnv(ctx context.Context) ([]string, error) {
	base := os.Environ()
	shell, err := shellenv.Shell(ctx, procutil.Run, base, shellenv.UserName())
	if err != nil {
		return nil, err
	}
	return shellenv.Login(ctx, procutil.Run, shell, base)
}
