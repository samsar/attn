package cmd

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/model"
)

func newHostCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "host",
		Short: "The hosts attn holds beside this Mac",
		Long: `The hosts attn holds beside this Mac, each named in config.yaml's hosts:,
with the command whose stdin and stdout reach attn node dial-stdio there:

  hosts:
    box:
      exec: [/usr/local/bin/docker, exec, -i, attn-box, /opt/attn/attn, node, dial-stdio]

The daemon reads hosts: as it starts: attn daemon restart reads it again.`,
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newHostListCmd(d))
	return cmd
}

func newHostListCmd(d deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the hosts attn holds, and how each is answering",
		Long: `List every host attn holds, this Mac (local) first: how attn reaches it,
whether its node answers (connecting, connected, offline since when,
refused), and its node as its handshake says: the machine, its system,
its build, and how far its clock is from this Mac's; then why each host
that isn't connected isn't, and the last gap in what attn read of each
host's log (what its node logged that attn couldn't have, and took the
view after).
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

// printHosts prints a table of hosts, then, after a blank line, why each
// disconnected host is down and each host's last gap. Those lines sit
// outside the table so they don't break its columns.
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
		if h.Why != "" {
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
	}
	return string(h.State)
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
