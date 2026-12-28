package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/version"
)

func newHostCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "host",
		Short: "The hosts attn holds beside this machine",
		Long: `The hosts attn holds beside this machine, each named in config.yaml's hosts:,
either with where ssh reaches it, for a Linux host attn puts itself on
(attn host add writes it), with the command whose stdin and stdout reach
attn node dial-stdio there, written by hand, or as a provider's machine
(attn host add <name> exe <machine> and attn host new write them), beside
which ssh: may stand for the provider's way in:

  hosts:
    box:
      ssh: dev@box.exe.xyz
    lab:
      exec: [/usr/local/bin/docker, exec, -i, attn-lab, /opt/attn/attn, node, dial-stdio]
    sb1:
      provider: exe
      machine: sb1-3fa9c2

attn dials a provider's machine only while its provider says it runs, so
it never wakes one by itself; attn host start, pause, stop, destroy and
forget act on one when you say. The daemon reads hosts: as it starts: attn
daemon restart reads it again.`,
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newHostListCmd(d), newHostAddCmd(d), newHostRemoveCmd(d), newHostTakeCmd(d), newHostLoginCmd(d), newHostKeyCmd(d), newHostSignInCmd(d), newHostNewCmd(d))
	cmd.AddCommand(newHostLifeCmds(d)...)
	return cmd
}

func newHostSignInCmd(d deps) *cobra.Command {
	var o signInOptions
	var harness string
	cmd := &cobra.Command{
		Use:   "signin <name>",
		Short: "Sign Claude, Codex or Antigravity in on an ssh host, or connect an account in OpenCode there, in this terminal",
		Long: `Sign Claude in on an ssh host: this terminal becomes ssh -t there, running
Claude's own sign-in (claude auth login), the claude attn starts agents
with there, in your login shell's environment; your browser opens the
link it prints, and you paste the code back. Once it exits, the host's
node asks Claude again, so attn host list says signed in at once.
--harness opencode runs OpenCode's own there instead (opencode auth
login), which connects an account in it: which one, it asks. --harness
codex runs Codex's (codex login --device-auth): you open its link on any
machine and type the code it shows, good for 15 minutes. --harness
antigravity runs its own (agy login --no-browser), which goes as Claude's
does, and has agy keep the sign-in in a file there, not in a keyring. Codex
ends the sign-in it has as it begins another, and Antigravity may, so where
either is signed in there, or attn can't tell, attn asks first. attn never
reads or copies a credential. ctrl+c leaves it. N in the board's Hosts does
this first for a harness there that isn't signed in, or an OpenCode with no
model to run; signed in there meanwhile, any but OpenCode is left as it is,
as --if-needed has it.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if ids := adapter.Kinds.SignIns().IDs(); !slices.Contains(ids, harness) {
				return fmt.Errorf("--harness takes %s, not %q", anyOf(ids), harness)
			}
			return signIn(cmd.Context(), d, args[0], harness, o)
		},
	}
	cmd.Flags().StringVar(&harness, "harness", model.SignInDefault, "the harness to sign in: "+anyOf(adapter.Kinds.SignIns().IDs()))
	cmd.Flags().BoolVar(&o.board, "board", false, "run by the board in its own terminal, which it hands over until the sign-in ends")
	cmd.Flags().BoolVar(&o.ifNeeded, ifNeededFlag, false, "begin no sign-in where the harness there says it is signed in, or needs none, and exit with status 5")
	return cmd
}

// signInOptions say how attn host signin was asked for: by the board, and only
// where the harness doesn't say that it needs none.
type signInOptions struct{ board, ifNeeded bool }

// signIn replaces this process with ssh -t to host name, running attn node
// sign-in harness there. The board (o.board) gives it the terminal as stdin
// alone, showing what it prints there itself. An attn there that doesn't know
// the harness is said to be another build first, as one from before the
// harness refuses to sign it in; and only one of this build is told that a
// sign-in may not be needed, as an older one refuses the flag, and signs in
// without it.
func signIn(ctx context.Context, d deps, name, harness string, o signInOptions) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	r, err := d.hostReach(ctx, h, name)
	if err != nil {
		return err
	}
	dest, err := r.destination()
	if err != nil {
		return err
	}
	if (o.board && !d.inTerminal()) || (!o.board && !d.isTerminal()) {
		return fmt.Errorf("%s signs %s in in this terminal, and this isn't one: run it in a terminal", model.SignInCommand(name, harness), model.HarnessWord(harness))
	}
	side, err := d.host(h, name, target{dest: dest, shown: r.shown()})
	if err != nil {
		return err
	}
	args := []string{"node", "sign-in"}
	if early := !slices.Contains(hostinstall.OwnFields, harness); early || o.ifNeeded {
		switch hello, err := side.Hello(ctx); {
		case ctx.Err() != nil:
			return exitCode(exitInterrupted) // left while the node was asked
		case err != nil: // ssh is left to say why
		case early && !slices.Contains(hello.Info.HarnessIDs(), harness):
			return errors.New(hostinstall.KnowsNothingOf(name, harness))
		case o.ifNeeded && hello.Version == version.Version && hello.Commit == version.Commit:
			args = append(args, "--"+ifNeededFlag)
		}
	}
	argv, err := side.Terminal(append(args, harness)...)
	if err != nil {
		return err
	}
	if err := d.exec(argv[0], argv, d.environ()); err != nil {
		return fmt.Errorf("run %s: %w", argv[0], err)
	}
	return nil
}

func newHostListCmd(d deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the hosts attn holds, and how each is answering",
		Long: `List every host attn holds, this machine (local) first: how attn reaches it,
whether its node answers (connecting, connected, offline since when,
refused), and its node as its handshake says: the machine, its system,
its build, and how far its clock is from this machine's; then how each ssh
host runs, each harness there with its version and whether it is signed
in, why each host that isn't connected isn't, and the last gap in what
attn read of each host's log (what its node logged that attn couldn't
have, and took the view after). Last, each machine attn made with a
provider that no host holds, and both ways on.
--json prints them as the API serves them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			_, c, err := d.connect(ctx)
			if err != nil {
				return err
			}
			hosts, err := c.Hosts(ctx)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(d.stdout, hosts)
			}
			return printHosts(d.stdout, hosts, d.now())
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the hosts as JSON")
	return cmd
}

// printHosts prints a table of hosts, then, after a blank line, how each
// ssh host runs, where each provider's machine is, why each disconnected
// host is down, each host's last gap, and the machines attn made that no
// host holds. Those lines sit outside the table so they don't break its
// columns. A provider host's STATE is its machine's, by now, while it isn't
// running.
func printHosts(w io.Writer, held model.Hosts, now time.Time) error {
	hosts := held.Hosts
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HOST\tKIND\tSTATE\tMACHINE\tSYSTEM\tBUILD\tCLOCK")
	for _, h := range hosts {
		state := h.StateWords()
		if h.MachineShown() {
			state = h.MachineStateWords(now)
		}
		machine, system, build, clock := "–", "–", "–", "–"
		if n := h.Node; n != nil {
			machine, system = n.Machine, n.OS+"/"+n.Arch
			build = n.Build()
			if h.Kind != model.HostKindLocal {
				clock = model.SkewWords(n.Skew())
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", h.Name, h.Kind, state, machine, system, build, clock)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	var whys []string
	for _, h := range hosts {
		if h.SSH != "" {
			whys = append(whys, h.Name+": "+sshWords(h))
		}
		if words := h.MachineWords(); words != "" {
			whys = append(whys, h.Name+": "+words)
		}
		if h.ProviderFailing != "" {
			whys = append(whys, h.Name+": "+h.Provider+" failing: "+h.ProviderFailing)
		}
		for _, hh := range h.Harnesses {
			whys = append(whys, h.Name+": "+hh.Words(h.Name))
		}
	}
	for _, h := range hosts {
		switch {
		case h.State == model.HostUpgrading && h.Upgrade != nil:
			whys = append(whys, fmt.Sprintf("%s: upgrading attn there to %s: %s", h.Name, h.Upgrade.To, h.Upgrade.Step))
		case h.Why != "":
			whys = append(whys, h.Name+": "+h.Why)
		}
	}
	for _, h := range hosts {
		if h.Gap != nil {
			whys = append(whys, h.Name+": "+h.Gap.Words())
		}
	}
	for _, k := range held.Kept {
		whys = append(whys, k.Words())
	}
	if len(whys) == 0 {
		return nil
	}
	_, err := fmt.Fprintf(w, "\n%s\n", strings.Join(whys, "\n"))
	return err
}

// sshWords says how an ssh host is reached and its node runs: ssh
// dev@box · kept by systemd (attn-node.service) · tmux 3.8a, attn's own:
// the system's 3.4 is too old.
func sshWords(h model.Host) string {
	words := []string{"ssh " + h.SSH}
	if h.Kept != nil {
		words = append(words, h.Kept.Words())
	}
	if h.Tmux != nil {
		words = append(words, h.Tmux.Words())
	}
	return strings.Join(words, " · ")
}

// machineFindings is a provider host's machine as attn doctor --host says
// it: whose it is and how, as its provider last said, and why its
// provider fails, where it does; none for any other host.
func machineFindings(h model.Host) []finding {
	if h.Provider == "" {
		return nil
	}
	v := fail
	switch h.MachineState {
	case model.MachineRunning:
		v = pass
	case model.MachineAsleep, model.MachineStopped, model.MachineStarting:
		v = warn
	case model.MachineMissing, model.MachineError, model.MachineUnknown:
	}
	out := []finding{{verdict: v, topic: "provider", text: fmt.Sprintf("%s's machine %s, %s", h.Provider, h.Machine, h.MachineSinceWords())}}
	if h.ProviderFailing != "" {
		out = append(out, finding{verdict: fail, topic: "provider", text: h.Provider + " failing: " + h.ProviderFailing})
	}
	return out
}

// reachFindings is how attn reaches host from this Mac, as its
// Host.ReachFindings says.
func reachFindings(host model.Host) []finding {
	found := host.ReachFindings(version.Version, version.Commit)
	out := make([]finding, 0, len(found))
	for _, f := range found {
		out = append(out, findingOf(f))
	}
	return out
}

func shortCommit(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}
