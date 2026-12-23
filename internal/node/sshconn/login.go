package sshconn

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"

	"github.com/samsar/attn/internal/node/wire"
)

// A password, a key's passphrase or a one-time code is yours to give ssh,
// which every other call here keeps from asking: LogIn runs it once in your
// terminal, able to ask, and leaves attn's master up, which every later
// call rides. ssh reads what you type from the terminal itself: nothing of
// it passes through attn.

// needsLogin is a failure for a login ssh can't do by itself: its words,
// and wire.ErrLogin.
type needsLogin struct{ error }

func (e needsLogin) Unwrap() []error { return []error{e.error, wire.ErrLogin} }

// LogIn runs ssh to the host in this process's terminal, where it asks you
// what it must, and leaves attn's master for the host up. Its words go to
// terminal, whole and in order, attn reading none: it is given the file
// itself, as the prompts beside them go to the terminal, and a master that
// kept a pipe open would have attn wait for it. A failure of ssh's own is an
// *exec.ExitError. Without multiplexing it is refused, as the login would
// end with it.
func (c *Conn) LogIn(ctx context.Context, terminal *os.File) error {
	if ok, why := c.Multiplexed(); !ok {
		return fmt.Errorf("a login here would be lost at once: %s", why)
	}
	resolved, err := c.resolved(ctx)
	if err != nil {
		return err
	}
	if err := c.ensureControlDir(); err != nil {
		return err
	}
	argv := c.loginArgv(resolved)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: /usr/bin/ssh, its options and true
	cmd.Env, cmd.Stderr = c.opts.Env, terminal
	// SIGTERM has ssh put the terminal's echo back, which it turns off as it
	// reads a password.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = waitDelay
	return cmd.Run()
}

// loginArgv is ssh's argv for LogIn: every call's options, but that it may
// ask, and says what the server does as it logs you in (where to open a
// link, which code it wants). It asks you nothing of a host key, which attn
// has you check by its fingerprint: where your config, resolved for the
// host as ssh -G says, would have ssh ask, it refuses the key. A key whose
// passphrase you type goes to your agent, unless your config says what to
// do with it.
func (c *Conn) loginArgv(resolved string) []string {
	argv := c.Argv("true")
	for i, o := range argv {
		switch o {
		case "BatchMode=yes":
			argv[i] = "BatchMode=no"
		case "LogLevel=ERROR":
			argv[i] = "LogLevel=INFO"
		}
	}
	var also []string
	if option(resolved, "stricthostkeychecking") == "ask" {
		also = append(also, "-o", "StrictHostKeyChecking=yes")
	}
	if option(resolved, "addkeystoagent") == "false" {
		also = append(also, "-o", "AddKeysToAgent=yes")
	}
	return slices.Insert(argv, slices.Index(argv, "--"), also...)
}

// option is what ssh -G said key is, in resolved, "" where it named none.
func option(resolved, key string) string {
	for line := range strings.SplitSeq(resolved, "\n") {
		if value, ok := strings.CutPrefix(line, key+" "); ok {
			return value
		}
	}
	return ""
}
