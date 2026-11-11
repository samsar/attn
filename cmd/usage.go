package cmd

import (
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/model"
)

func newUsageCmd(d deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Show your Claude usage limits: the 5-hour and 7-day windows",
		Long: `Show how much of your 5-hour and 7-day Claude usage windows is used, when
each resets, and how old the numbers are: what the board's header shows.
They come from Claude Code's own cache of them, in its global config
(~/.claude.json), which Claude writes each time it fetches them, as for
/usage, on Pro and Max plans. While a board is open, attn has Claude
fetch them every 10 minutes (claude -p /usage). A window attn has no
number for shows as –.
--json prints them as the API serves them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			_, c, err := d.connect(ctx)
			if err != nil {
				return err
			}
			u, err := c.Usage(ctx)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(d.stdout, u)
			}
			st, err := c.Status(ctx)
			if err != nil {
				return err
			}
			return printUsage(d.stdout, u, st.Usage, d.now())
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the usage as JSON")
	return cmd
}

// printUsage prints each account's windows, their age, and why one has
// no number.
func printUsage(w io.Writer, u model.Usage, src model.UsageSource, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, a := range u.Accounts {
		fmt.Fprintf(tw, "%s\t%s\n", a.Harness, a.ConfigDir)
		fmt.Fprintf(tw, "5h\t%s\n", windowLine(a.FiveHour, now))
		fmt.Fprintf(tw, "7d\t%s\n", windowLine(a.SevenDay, now))
		if at := a.ReportedAt(); !at.IsZero() {
			fmt.Fprintf(tw, "as of\t%s ago\n", model.FormatSince(now.Sub(at)))
		}
		switch {
		case a.FiveHour == nil || a.SevenDay == nil:
			fmt.Fprintln(tw, whyNoUsage(src, now))
		case src.RefreshError != "":
			fmt.Fprintf(tw, "refresh\tfailed %s ago: %s\n", model.FormatSince(now.Sub(src.RefreshedAt)), src.RefreshError)
		}
	}
	return tw.Flush()
}

func windowLine(win *model.UsageWindow, now time.Time) string {
	if win == nil {
		return "–"
	}
	return fmt.Sprintf("%d%% used · resets %s", win.Percent(), model.FormatUntil(win.ResetsAt, now))
}

// whyNoUsage says why a window has no number, from Claude's cache at the
// daemon's last read and attn's last refresh.
func whyNoUsage(src model.UsageSource, now time.Time) string {
	const fetches = "as /usage in a session does, and as attn has it do every 10 minutes while a board is open"
	var why string
	switch src.Cache {
	case model.UsageCached:
		why = fmt.Sprintf("Claude fetched these %s ago: a window that has reset since, or that it didn't report, has none until it fetches them again, %s",
			model.FormatSince(now.Sub(src.FetchedAt)), fetches)
	case model.UsageNotCached:
		why = fmt.Sprintf("Claude Code has cached no usage in %s yet: it does each time it fetches it, %s", src.File, fetches)
	case model.UsageOtherAccount:
		why = fmt.Sprintf("the usage cached in %s is another account's: Claude caches yours the next time it fetches it, %s", src.File, fetches)
	case model.UsageNoAccount:
		return fmt.Sprintf("Claude Code isn't signed in to a Claude account (%s names none): usage limits come with a Pro or Max plan, and an API key has none", src.File)
	default:
		if src.Error != "" {
			return fmt.Sprintf("can't read %s: %s", src.File, src.Error)
		}
		return "the daemon hasn't read Claude's usage cache yet"
	}
	if src.RefreshError != "" {
		why += fmt.Sprintf("; attn's last refresh, %s ago, failed: %s", model.FormatSince(now.Sub(src.RefreshedAt)), src.RefreshError)
	}
	return why
}
