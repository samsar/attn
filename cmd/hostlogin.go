package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
)

func newHostLoginCmd(d deps) *cobra.Command {
	var dest string
	var board bool
	cmd := &cobra.Command{
		Use:   "login <name>",
		Short: "Log ssh in to a host that asks for a password or a code, in this terminal",
		Long: `Log ssh in to a host that asks you for something: a password, your key's
passphrase, a one-time code. attn's own calls to a host never ask, so a
host that would needs you once: this runs ssh there in this terminal,
where ssh asks you itself. attn never reads, keeps or logs what you type.

The login is attn's for as long as the connection holds: every call of
attn's to the host rides it, and the daemon dials the host at once. A key
whose passphrase you type goes to your ssh agent, unless your ssh config
says otherwise (AddKeysToAgent), so attn logs in by itself from then on,
while your agent holds it. Once the connection to a host that takes a
password or a code drops, it needs you again.

--ssh <destination> logs in to a host attn doesn't hold yet, before attn
host add <name> ssh <destination>, which then asks for nothing. A host key
new to ssh isn't asked about here: attn host add shows it for you to
check. ctrl+c leaves it. On the board, N in Hosts does this on a host that
needs a login, and A on an add that failed for one.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return d.logIn(cmd.Context(), args[0], dest, board)
		},
	}
	cmd.Flags().StringVar(&dest, "ssh", "", "where ssh reaches a host attn doesn't hold yet")
	cmd.Flags().BoolVar(&board, "board", false, "run by the board in its own terminal, which it hands over until the login ends")
	return cmd
}

// How a login ended, as the daemon's log says it.
const (
	loginOK     = "ok"
	loginLeft   = "left"
	loginFailed = "failed"
)

// logIn runs ssh to host name in this terminal, able to ask for what it
// needs to log in, then has the daemon, where one answers and holds the
// host, dial it. ssh says itself why it couldn't: attn exits as it did. The
// daemon's log says that a login ran, on which host and how it ended, and
// nothing of what ssh asked or said.
func (d deps) logIn(ctx context.Context, name, dest string, board bool) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	to, err := d.loginTarget(ctx, h, name, dest)
	if err != nil {
		return err
	}
	if (board && !d.inTerminal()) || (!board && !d.isTerminal()) {
		return fmt.Errorf("attn host login %s has ssh ask you in this terminal, and this isn't one: run it in a terminal", name)
	}
	// attn's id is written into the home, which a first login may find unmade.
	if err := h.Ensure(slog.Default()); err != nil {
		return err
	}
	side, err := d.host(h, name, to)
	if err != nil {
		return err
	}
	log, closeLog := hostLog(h)
	defer closeLog()
	ended, err := loginEnded(ctx, name, side.LogIn(ctx, board))
	log.Info("host login", "host", name, "ended", ended)
	if err != nil {
		return err
	}
	if !board {
		fmt.Fprintf(d.stdout, "%s: logged in: attn asks for nothing there while the connection holds\n", name)
	}
	if to.unheld {
		return nil
	}
	c, up := d.daemonUp(ctx, h)
	if !up {
		return nil
	}
	if err := c.DialHost(ctx, name); err != nil {
		return fmt.Errorf("%s: logged in, but the daemon wasn't asked to dial it: %w", name, err)
	}
	return nil
}

// loginTarget is where a login of host name goes: where config.yaml says
// attn reaches it, or dest, for a host it doesn't name yet. A dest beside a
// host it names must be that host's.
func (d deps) loginTarget(ctx context.Context, h home.Home, name, dest string) (target, error) {
	switch {
	case !config.ValidHostName(name):
		return target{}, notAHostName(name)
	case dest != "" && !config.ValidDestination(dest):
		return target{}, notADestination(dest)
	}
	r, err := d.hostReach(ctx, h, name)
	if _, unheld := errors.AsType[*noHostError](err); unheld && dest != "" {
		return target{dest: dest, unheld: true}, nil
	}
	if err != nil {
		return target{}, err
	}
	at, err := r.destination()
	if err != nil {
		return target{}, err
	}
	if dest != "" && dest != at {
		return target{}, fmt.Errorf("config.yaml names %s already, reached elsewhere: attn host login %s logs in to it", name, name)
	}
	return target{dest: at, shown: r.shown()}, nil
}

// loginEnded is how a login of host name ended, by its err, and what the
// command says of it: nothing more where you left it or ssh said why.
func loginEnded(ctx context.Context, name string, err error) (string, error) {
	const sshFailed = 255 // ssh's own failure, rather than the host's
	exit, ran := errors.AsType[*exec.ExitError](err)
	switch {
	case err == nil:
		return loginOK, nil
	case ctx.Err() != nil, ran && interrupted(exit):
		return loginLeft, exitCode(exitInterrupted)
	case ran && exit.ExitCode() == sshFailed:
		return loginFailed, exitCode(sshFailed)
	case ran:
		return loginFailed, fmt.Errorf("%s: ssh logged in, but the host ran nothing for it (%w)", name, exit)
	}
	return loginFailed, fmt.Errorf("%s: %w", name, err)
}

// interrupted reports whether ctrl+c ended the command exit is of.
func interrupted(exit *exec.ExitError) bool {
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGINT
}
