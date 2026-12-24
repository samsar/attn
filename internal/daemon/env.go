package daemon

import (
	"context"
	"os"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/shellenv"
)

// spawnEnv is an auto-started daemon's environment: the client's, minus
// the variables tying a process to one harness's session (a client run from
// a session's Bash tool would hand them to a daemon outliving it) and the
// resume token of the terminal pane the client ran in (OSC7577_TOKEN, which
// the daemon, tmux and the agents it starts have no use for), with
// ATTN_HOME set to the home it must serve. Nothing calls os.Setenv.
func spawnEnv(environ []string, home string) []string {
	env := adapter.Kinds.Scrub(environ)
	out := env[:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "ATTN_HOME=") && !strings.HasPrefix(kv, ansi.ProgramResumeTokenEnv+"=") {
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

// sessionVars tie a process to the ssh session or the systemd unit that
// started it: a host's runs, which outlive both, start without them.
var sessionVars = []string{
	"SSH_CLIENT", "SSH_CONNECTION", "SSH_TTY", "SSH_AUTH_SOCK",
	"INVOCATION_ID", "JOURNAL_STREAM", "SYSTEMD_EXEC_PID", "MANAGERPID", "NOTIFY_SOCKET",
}

// HostLoginEnv is the login shell's environment on a host, which every run
// its node starts begins in, as a terminal's there would: the shell run as
// a login shell in the node's environment, less what ties the node to the
// ssh session or the unit that started it. Where SHELL is unset, as in a
// systemd unit, the shell is the account's.
func HostLoginEnv(ctx context.Context) ([]string, error) {
	base := slices.DeleteFunc(adapter.Kinds.Scrub(os.Environ()), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(sessionVars, name)
	})
	shell, err := shellenv.Shell(ctx, procutil.Run, base, shellenv.UserName())
	if err != nil {
		return nil, err
	}
	return shellenv.Login(ctx, procutil.Run, shell, base)
}
