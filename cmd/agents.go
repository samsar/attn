package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

const maxTitleCells = 60

func newAgentsCmd(d deps) *cobra.Command {
	var (
		asJSON, plain, archived bool
		search                  string
	)
	cmd := &cobra.Command{
		Use:   "agents",
		Short: "List the agents on the board, or the archived ones",
		Long: `List the agents on the board, column by column, in attention order.
--plain prints one tab-separated line per agent for scripts: column, glyph,
id, activity, reason (- for none), since, folder, title, detail.
--json prints the board as the API serves it.

--archived lists the agents off the board instead, the most recent to
leave first: those you marked done or dropped, and those whose process
ended. --search narrows them to those whose title, folder, goal or
done-when holds each of its words, or a message of one of whose
conversations does (see attn search), its line below the agent found by it
alone. --plain prints one tab-separated line each: state, glyph, id, how it
left, how long ago, its process (live or ended), its session (- for none),
its folder in full, title. --json prints the view as the API serves it,
goals, done-whens and those lines included. Where conversations can't be
searched, or not all yet, it says why, --plain and --json on stderr.

When attn can't trust what it lists, it still lists it, then exits 3;
--plain and --json also say why on stderr.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if search != "" && !archived {
				return usageError{errors.New("--search goes with --archived")}
			}
			ctx := cmd.Context()
			_, c, err := d.connect(ctx)
			if err != nil {
				return err
			}
			var status model.Status
			if archived {
				status, err = listArchived(ctx, d, c, search, asJSON, plain)
			} else {
				status, err = listBoard(ctx, d, c, asJSON, plain)
			}
			if err != nil || status.Trust.Level == model.TrustOK {
				return err
			}
			// A script reads only stdout, where an empty list while claude is failing
			// would look like no agents at all. The default listing already ends with
			// the verdict.
			if asJSON || plain {
				fmt.Fprintf(d.stderr, "attn: ⚠ %s\n", status.Trust.Summary)
			}
			return exitCode(exitDegraded)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the board, or the archived agents, as JSON")
	cmd.Flags().BoolVar(&plain, "plain", false, "print one tab-separated line per agent")
	cmd.Flags().BoolVar(&archived, "archived", false, "list the agents off the board: done, dropped, or ended")
	cmd.Flags().StringVar(&search, "search", "", "with --archived: only those whose title, folder, goal, done-when or conversations hold each of these words")
	cmd.MarkFlagsMutuallyExclusive("json", "plain")
	return cmd
}

func listBoard(ctx context.Context, d deps, c *client.Client, asJSON, plain bool) (model.Status, error) {
	board, err := c.Board(ctx, "")
	if err != nil {
		return model.Status{}, err
	}
	status, err := c.Status(ctx)
	if err != nil {
		return model.Status{}, err
	}
	switch {
	case asJSON:
		err = printJSON(d.stdout, board)
	case plain:
		printPlain(d.stdout, board, d.now())
	default:
		err = printBoard(d.stdout, board, status, d.now())
	}
	return status, err
}

// listArchived prints the archived agents matching search. The poll, not
// the archive, says whether each one's process lives.
func listArchived(ctx context.Context, d deps, c *client.Client, search string, asJSON, plain bool) (model.Status, error) {
	v, err := c.Archived(ctx, search)
	if err != nil {
		return model.Status{}, err
	}
	status, err := c.Status(ctx)
	if err != nil {
		return model.Status{}, err
	}
	if v.Note != "" && (asJSON || plain) {
		fmt.Fprintf(d.stderr, "attn: %s\n", v.Note)
	}
	switch {
	case asJSON:
		err = printJSON(d.stdout, v)
	case plain:
		printArchivedPlain(d.stdout, v, d.now())
	default:
		err = printArchived(d.stdout, v, status, d.now(), d.toTerminal())
	}
	return status, err
}

// printBoard prints each column under its heading, then whether attn can
// trust it.
func printBoard(w io.Writer, b model.Board, s model.Status, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for i, c := range b.Columns {
		if i > 0 {
			fmt.Fprintln(tw)
		}
		fmt.Fprintf(tw, "%s  %d\n", strings.ToUpper(c.Label), c.Count)
		if len(c.Rows) == 0 {
			fmt.Fprintln(tw, "  (none)")
		}
		for _, a := range c.Rows {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", a.Display.Glyph, ansi.Truncate(a.Title, maxTitleCells, "…"), a.Folder, a.Detail,
				contextText(a.Context), model.FormatSince(now.Sub(a.Since)))
		}
	}
	fmt.Fprintf(tw, "\n%s %s\n", trustGlyph(s.Trust.Level), s.Trust.Summary)
	return tw.Flush()
}

// contextText labels how full an agent's context is: ctx 62%, or ctx –
// when attn can't tell.
func contextText(c *model.Context) string {
	if c == nil {
		return "ctx –"
	}
	return fmt.Sprintf("ctx %d%%", c.UsedPercent)
}

func trustGlyph(l model.TrustLevel) string {
	if l == model.TrustOK {
		return model.GlyphRunning
	}
	return "⚠"
}

// printPlain prints one tab-separated line per agent, in board order,
// untruncated.
func printPlain(w io.Writer, b model.Board, now time.Time) {
	for _, c := range b.Columns {
		for _, a := range c.Rows {
			because := string(a.Because)
			if because == "" {
				because = "-"
			}
			fmt.Fprintln(w, strings.Join([]string{
				string(c.ID), a.Display.Glyph, a.ID, string(a.Activity), because,
				model.FormatSince(now.Sub(a.Since)), a.Folder, a.Title, a.Detail,
			}, "\t"))
		}
	}
}

// printArchived prints the archived agents, under each found only by what was
// said, the line said, its words in bold on a terminal.
func printArchived(w io.Writer, v model.Archived, s model.Status, now time.Time, bold bool) error {
	fmt.Fprintf(w, "ARCHIVED  %s\n", archivedCount(v))
	if len(v.Agents) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	// The rows are laid out before the lines said go between them: a line with
	// no columns ends those above it.
	var rows bytes.Buffer
	tw := tabwriter.NewWriter(&rows, 0, 0, 2, ' ', 0)
	for _, a := range v.Agents {
		fmt.Fprintf(tw, "  %s ago\t%s\t%s\t%s\t%s\n", leftSince(a, now), a.Display.Glyph, ansi.Truncate(a.Title, maxTitleCells, "…"), a.Folder, a.LeftWords())
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, a := range v.Agents {
		row, err := rows.ReadString('\n')
		if err != nil {
			return err
		}
		fmt.Fprint(w, row)
		if said, ok := v.Said[a.ID]; ok {
			fmt.Fprintf(w, "    %s: %s\n", said.Who(a.Harness), markWords(said, bold))
		}
	}
	if v.Note != "" {
		fmt.Fprintf(w, "\n%s\n", v.Note)
	}
	_, err := fmt.Fprintf(w, "\n%s %s\n", trustGlyph(s.Trust.Level), s.Trust.Summary)
	return err
}

func archivedCount(v model.Archived) string {
	out := fmt.Sprintf("%d off the board, the most recent first", v.Total)
	if v.Search != "" {
		out = fmt.Sprintf("%d of %d off the board match %q", v.Matching, v.Total, v.Search)
	}
	if len(v.Agents) < v.Matching {
		out += fmt.Sprintf(", the %d most recent shown", len(v.Agents))
	}
	return out
}

// leftSince is how long ago a left the board (3d), or - when unknown.
func leftSince(a model.Agent, now time.Time) string {
	if a.Left == nil {
		return "-"
	}
	return model.FormatSince(now.Sub(a.Left.At))
}

// printArchivedPlain prints one tab-separated line per archived agent,
// newest first, untruncated.
func printArchivedPlain(w io.Writer, v model.Archived, now time.Time) {
	for _, a := range v.Agents {
		how, process, session := "-", "live", a.SessionID
		if a.Left != nil {
			how = string(a.Left.How)
		}
		if a.Activity == model.ActivityEnded {
			process = "ended"
		}
		if session == "" {
			session = "-"
		}
		fmt.Fprintln(w, strings.Join([]string{
			string(a.State), a.Display.Glyph, a.ID, how, leftSince(a, now), process, session, a.Cwd, a.Title,
		}, "\t"))
	}
}

func printJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
}
