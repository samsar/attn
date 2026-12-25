package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

func newUsageCmd(d deps) *cobra.Command {
	var asJSON, refresh bool
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Show your usage limits, such as Claude's 5-hour and 7-day windows",
		Long: `Show how much of your usage limits is used, window by window, when each
window resets, and how old the numbers are: what the board's header shows,
and every limit of a harness that has several. A window attn has no number
for shows as –.
Claude's 5-hour and 7-day windows come from Claude Code's own cache of
them, in its global config (~/.claude.json), which Claude writes each time
it fetches them, as for /usage, on Pro and Max plans. While a board is
open, attn has Claude fetch them every 10 minutes (claude -p /usage).
Codex's come with a ChatGPT plan: those it writes down as its agents work,
and those it asks OpenAI for when attn has it do so, every 10 minutes at most
while a board is open (codex app-server).
Antigravity's are those agy asks Google for, on a Mac: attn has it do so every
10 minutes at most while a board is open, counted anew once the daemon starts
(agy usage --json), in a folder of attn's own. Where that fails or is slow,
macOS may be asking you to let agy read the Keychain, so attn may then ask no
more for 6 hours. On Linux it doesn't ask for them yet.
--refresh has the harnesses fetch their limits first, board or none, also
one attn has stopped asking after a failure. Codex is still asked every 10
minutes at most. It waits for them, a minute or two at most, says on stderr
which failed and why, and then exits with status 1. That goes for one attn
can't ask too, such as Antigravity on Linux.
--json prints them as the API serves them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			_, c, err := d.connect(ctx)
			if err != nil {
				return err
			}
			var fetched model.UsageRefresh
			if refresh {
				if fetched, err = c.RefreshUsage(ctx); err != nil {
					return refreshError(err)
				}
			}
			if err := showUsage(ctx, c, d, asJSON); err != nil {
				return err
			}
			return unfetched(d.stderr, fetched)
		},
	}
	cmd.Flags().BoolVar(&refresh, "refresh", false, "have the harnesses fetch their limits first")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the usage as JSON")
	return cmd
}

// showUsage prints the usage as the daemon has it.
func showUsage(ctx context.Context, c *client.Client, d deps, asJSON bool) error {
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
	return printUsage(d.stdout, u, st, d.now())
}

// unfetched says on w which harnesses fetched no limits, and why; it is an
// error where one failed to.
func unfetched(w io.Writer, r model.UsageRefresh) error {
	var err error
	for _, f := range r.Harnesses {
		name := model.HarnessWord(f.Harness)
		if f.TooSoon {
			fmt.Fprintf(w, "attn: %s was asked for its limits a moment ago, and isn't again within %.0f s: this is what came of that\n", name, model.UsageAgainAfter.Seconds())
		}
		switch {
		case f.Error != "":
			fmt.Fprintf(w, "attn: %s's limits weren't fetched: %s\n", name, f.Error)
			err = exitCode(exitFailure)
		case f.TooSoon:
		case !f.Fetched:
			fmt.Fprintf(w, "attn: %s wasn't asked for its limits: it has none to fetch, or was asked in the last 10 minutes\n", name)
		}
	}
	return err
}

// refreshError explains a refused refresh; an older daemon has no route for it.
func refreshError(err error) error {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && strings.HasPrefix(apiErr.Problem.Detail, "no route") {
		return errors.New("the running attn daemon is older than this attn and can't refresh the usage: restart it with attn daemon restart")
	}
	return err
}

// printUsage prints each account's limits: their windows, their age, and why
// a window has no number.
func printUsage(w io.Writer, u model.Usage, st model.Status, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for i, a := range u.Accounts {
		if i > 0 {
			fmt.Fprintln(tw)
		}
		fmt.Fprintf(tw, "%s\t%s\n", a.Harness, a.ConfigDir)
		whole := len(a.Limits) > 0
		for _, l := range a.Limits {
			if len(a.Limits) > 1 {
				fmt.Fprintln(tw, cmp.Or(l.Name, l.ID))
			}
			whole = printLimit(tw, l, now) && whole
		}
		if len(a.Limits) == 0 {
			printLimit(tw, model.UsageLimit{}, now)
		}
		src, why := usageSource(a.Harness, st, now)
		switch {
		case !whole:
			fmt.Fprintln(tw, why)
		case src.RefreshError != "":
			fmt.Fprintf(tw, "refresh\tfailed %s ago: %s\n", model.FormatSince(now.Sub(src.RefreshedAt)), src.RefreshError)
		}
	}
	return tw.Flush()
}

// printLimit prints a line for each of l's windows, a dash alone for a limit
// of none, and how old the numbers are. It reports whether every window has
// a number.
func printLimit(w io.Writer, l model.UsageLimit, now time.Time) (whole bool) {
	windows := l.Windows
	if len(windows) == 0 {
		windows = []model.LimitWindow{{}}
	}
	whole = true
	for _, win := range windows {
		_, ok := win.Used()
		whole = whole && ok
		fmt.Fprintf(w, "%s\t%s\n", win.Label(), windowLine(win, now))
	}
	if at := l.AsOf(); !at.IsZero() {
		fmt.Fprintf(w, "as of\t%s ago\n", model.FormatSince(now.Sub(at)))
	}
	return whole
}

func windowLine(win model.LimitWindow, now time.Time) string {
	pct, ok := win.Percent()
	if !ok {
		return "–"
	}
	line := fmt.Sprintf("%d%% used", pct)
	if !win.ResetsAt.IsZero() {
		line += " · resets " + model.FormatUntil(win.ResetsAt, now)
	}
	return line
}

// usageSource is where id's usage numbers come from, and why a window of its
// has none: as the status's own usage says for Claude, or as the harness's
// entry there does.
func usageSource(id string, st model.Status, now time.Time) (src model.UsageSource, why string) {
	if id == model.HarnessClaude {
		return st.Usage, whyNoUsage(st.Usage, now)
	}
	for _, hs := range st.Harnesses {
		if hs.ID == id && hs.Usage != nil {
			src = *hs.Usage
		}
	}
	return src, whyNone(model.HarnessWord(id), src, now)
}

// whyNone says why a window of the harness called name has no number, from
// what it held at the daemon's last read and attn's last refresh.
func whyNone(name string, src model.UsageSource, now time.Time) string {
	var why string
	switch src.Cache {
	case model.UsageCached:
		why = fmt.Sprintf("%s's numbers are from %s ago: a window without one has reset since, or wasn't among them", name, model.FormatSince(now.Sub(src.FetchedAt)))
	case model.UsageNotCached:
		why = name + " has reported no usage yet"
	case model.UsageOtherAccount:
		why = "the usage " + name + " holds is another account's"
	case model.UsageNoAccount:
		why = name + " has no account with usage limits signed in"
		if src.FetchedAt.IsZero() {
			return why // a file says so, whatever came of a refresh before
		}
	default:
		why = "the daemon hasn't read " + name + "'s usage yet"
		if src.Error != "" {
			why = "can't read " + name + "'s usage: " + src.Error
		}
	}
	return why + refreshFailure(src, now)
}

// refreshFailure is why attn's last refresh failed, to end a sentence with;
// "" when it didn't.
func refreshFailure(src model.UsageSource, now time.Time) string {
	if src.RefreshError == "" {
		return ""
	}
	return fmt.Sprintf("; attn's last refresh, %s ago, failed: %s", model.FormatSince(now.Sub(src.RefreshedAt)), src.RefreshError)
}

// whyNoUsage says why a window of Claude's has no number, from its cache at
// the daemon's last read and attn's last refresh.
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
	return why + refreshFailure(src, now)
}
