package cmd

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/safefile"
	"github.com/samsar/attn/internal/version"
)

func newHostCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "host",
		Short: "The hosts attn holds beside this Mac",
		Long: `The hosts attn holds beside this Mac, each named in config.yaml's hosts:,
either with where ssh reaches it, for a Linux host attn puts itself on
(attn host add writes it), or with the command whose stdin and stdout
reach attn node dial-stdio there, written by hand:

  hosts:
    box:
      ssh: dev@box.exe.xyz
    lab:
      exec: [/usr/local/bin/docker, exec, -i, attn-lab, /opt/attn/attn, node, dial-stdio]

The daemon reads hosts: as it starts: attn daemon restart reads it again.`,
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newHostListCmd(d), newHostAddCmd(d), newHostRemoveCmd(d), newHostTakeCmd(d), newHostSignInCmd(d))
	return cmd
}

func newHostSignInCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "signin <name>",
		Short: "Sign Claude in on an ssh host, in this terminal",
		Long: `Sign Claude in on an ssh host: this terminal becomes ssh -t there, running
Claude's own sign-in (claude auth login), the claude attn starts agents
with there, in your login shell's environment; your browser opens the
link it prints, and you paste the code back. Once it exits, the host's
node asks Claude again, so attn host list says signed in at once. attn
never reads or copies a credential. ctrl+c leaves it.`,
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return signIn(d, args[0])
		},
	}
}

// signIn replaces this process with ssh -t to host name, running attn node
// sign-in claude there.
func signIn(d deps, name string) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	dest, err := sshHost(h, name)
	if err != nil {
		return err
	}
	if !d.isTerminal() {
		return fmt.Errorf("attn host signin %s signs Claude in in this terminal, and this isn't one: run it in a terminal", name)
	}
	side, err := d.host(h, name, dest)
	if err != nil {
		return err
	}
	argv, err := side.Terminal("node", "sign-in", "claude")
	if err != nil {
		return err
	}
	if err := d.exec(argv[0], argv, d.environ()); err != nil {
		return fmt.Errorf("run %s: %w", argv[0], err)
	}
	return nil
}

// errExecHost means a host config.yaml names is an exec host, reached by
// its command alone.
var errExecHost = errors.New("an exec host, which attn reaches by its command alone")

// sshHost is host name's ssh destination in h's config.yaml; an error for
// a host it doesn't name, or an exec host (errExecHost).
func sshHost(h home.Home, name string) (string, error) {
	f, err := safefile.Read(h.Config(), 0o600)
	if err != nil {
		return "", fmt.Errorf("read config.yaml: %w", err)
	}
	file, problems := config.Parse(f.Data)
	if len(problems) > 0 {
		return "", fmt.Errorf("config.yaml: line %d: %s", problems[0].Line, problems[0].Message)
	}
	i := slices.IndexFunc(file.Hosts, func(x config.Host) bool { return x.Name == name })
	switch {
	case i < 0:
		return "", fmt.Errorf("config.yaml names no host %s: attn host list lists them", name)
	case file.Hosts[i].SSH == "":
		return "", fmt.Errorf("%s is %w: run what you need in its home", name, errExecHost)
	}
	return file.Hosts[i].SSH, nil
}

func newHostListCmd(d deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the hosts attn holds, and how each is answering",
		Long: `List every host attn holds, this Mac (local) first: how attn reaches it,
whether its node answers (connecting, connected, offline since when,
refused), and its node as its handshake says: the machine, its system,
its build, and how far its clock is from this Mac's; then how each ssh
host runs, each harness there with its version and whether it is signed
in, why each host that isn't connected isn't, and the last gap in what
attn read of each host's log (what its node logged that attn couldn't
have, and took the view after).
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
			return printHosts(d.stdout, hosts.Hosts)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the hosts as JSON")
	return cmd
}

// printHosts prints a table of hosts, then, after a blank line, how each
// ssh host runs, why each disconnected host is down, and each host's last
// gap. Those lines sit outside the table so they don't break its columns.
func printHosts(w io.Writer, hosts []model.Host) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HOST\tKIND\tSTATE\tMACHINE\tSYSTEM\tBUILD\tCLOCK")
	for _, h := range hosts {
		machine, system, build, clock := "–", "–", "–", "–"
		if n := h.Node; n != nil {
			machine, system = n.Machine, n.OS+"/"+n.Arch
			build = fmt.Sprintf("%s (%s)", n.Version, shortCommit(n.Commit))
			if h.Kind != model.HostKindLocal {
				clock = skewWords(time.Duration(n.SkewMS) * time.Millisecond)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", h.Name, h.Kind, hostStateWords(h), machine, system, build, clock)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	var whys []string
	for _, h := range hosts {
		if h.SSH != "" {
			whys = append(whys, h.Name+": "+sshWords(h))
		}
		for _, hh := range h.Harnesses {
			whys = append(whys, h.Name+": "+harnessWords(h.Name, hh))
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
			whys = append(whys, h.Name+": "+gapWords(*h.Gap))
		}
	}
	if len(whys) == 0 {
		return nil
	}
	_, err := fmt.Fprintf(w, "\n%s\n", strings.Join(whys, "\n"))
	return err
}

func hostStateWords(h model.Host) string {
	switch h.State {
	case model.HostConnected:
		return "connected"
	case model.HostConnecting:
		return "connecting"
	case model.HostOffline:
		return "offline since " + h.Since.Local().Format(time.TimeOnly)
	case model.HostRefused:
		return "refused"
	case model.HostUpgrading:
		return "upgrading"
	}
	return string(h.State)
}

// sshWords says how an ssh host is reached and its node runs: ssh
// dev@box · kept by systemd (attn-node.service) · tmux 3.4 there is too
// old for attn to start agents (3.5 or later).
func sshWords(h model.Host) string {
	words := []string{"ssh " + h.SSH}
	if h.Kept != nil {
		words = append(words, keptWords(*h.Kept))
	}
	if h.Tmux != nil {
		words = append(words, tmuxWords(*h.Tmux))
	}
	return strings.Join(words, " · ")
}

// harnessWords says a host's harness's version and sign-in: Claude Code
// 2.1.322 · signed in (claude.ai), or not, with the command that signs it
// in. A sign-in the node couldn't read goes unsaid.
func harnessWords(host string, hh model.HostHarness) string {
	words := strings.TrimSpace(hh.Name + " " + hh.Version)
	switch {
	case hh.SignedIn == nil:
	case *hh.SignedIn && hh.Method != "":
		words += " · signed in (" + hh.Method + ")"
	case *hh.SignedIn:
		words += " · signed in"
	default:
		words += " · not signed in: attn host signin " + host
	}
	return words
}

// reachFindings is how attn reaches host from this Mac: its connection,
// its node's build, how it is kept, and the last gap in its log.
func reachFindings(host model.Host) []finding {
	reach := finding{fail, "connection", fmt.Sprintf("%s %s%s: %s", host.Name, hostStateWords(host), reachedBy(host), host.Why)}
	switch host.State {
	case model.HostConnected:
		reach = finding{pass, "connection", host.Name + " connected" + reachedBy(host)}
	case model.HostConnecting, model.HostUpgrading:
		reach.verdict = warn
	case model.HostOffline, model.HostRefused:
	}
	out := []finding{reach}
	if n := host.Node; n != nil {
		build := fmt.Sprintf("attn %s (%s) there, sha256 %.16s", n.Version, shortCommit(n.Commit), n.Hash)
		if n.Version == version.Version && n.Commit == version.Commit {
			out = append(out, finding{pass, "build", build + ", this Mac's build"})
		} else {
			out = append(out, finding{warn, "build", fmt.Sprintf("%s, not this Mac's %s (%s)", build, version.Version, shortCommit(version.Commit))})
		}
	}
	if host.Kept != nil {
		out = append(out, finding{pass, "kept", keptWords(*host.Kept)})
	}
	if host.Gap != nil {
		out = append(out, finding{warn, "gap", gapWords(*host.Gap)})
	}
	return out
}

// reachedBy says how attn reaches host: (ssh dev@box).
func reachedBy(host model.Host) string {
	if host.SSH != "" {
		return " (ssh " + host.SSH + ")"
	}
	return " (" + string(host.Kind) + ")"
}

func keptWords(k model.HostKept) string {
	if k.By == model.KeptBySystemd {
		return "kept by systemd (" + k.Unit + ")"
	}
	return "kept " + k.By
}

// tmuxWords says what the node makes of the tmux there.
func tmuxWords(t model.HostTmux) string {
	switch {
	case t.Starts:
		return "tmux " + t.Version + " there"
	case t.Version != "":
		return "tmux " + t.Version + " there is " + t.Why
	}
	return "tmux there: " + t.Why
}

// gapWords describes a gap in what attn read of a host's log.
func gapWords(g model.HostGap) string {
	words := "a gap"
	switch {
	case !g.From.IsZero() && !g.To.IsZero():
		words += " from " + g.From.Local().Format(time.TimeOnly) + " to " + g.To.Local().Format(time.TimeOnly)
	case !g.To.IsZero():
		words += " until " + g.To.Local().Format(time.TimeOnly)
	}
	if g.Records > 0 {
		words += fmt.Sprintf(", %d records", g.Records)
	}
	return words + ": " + g.Why
}

func skewWords(skew time.Duration) string {
	if skew.Abs() < 100*time.Millisecond {
		return "in step"
	}
	words := skew.Abs().Round(100 * time.Millisecond).String()
	if skew > 0 {
		return words + " ahead"
	}
	return words + " behind"
}

func shortCommit(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}
