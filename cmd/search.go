package cmd

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

const searchTopic = "search"

// searchOverdue is how long after the index was last up to date something is
// wrong: it looks every few seconds, and a long look reads as it goes.
const searchOverdue = 10 * time.Minute

func newSearchCmd(d deps) *cobra.Command {
	var asJSON, rebuild, yes bool
	cmd := &cobra.Command{
		Use:   "search <words>",
		Short: "Find conversations by what was said in them",
		Long: `Find conversations by what was said in them: your prompts, the agent's
replies, and the report of each subagent it ran. attn searches every
conversation Claude Code keeps, and Codex, OpenCode and Antigravity where they
are on, on this machine and on your hosts, whether or not attn ran it, and those
Claude deleted since attn read them; not claude -p's, codex exec's, nor the chief
of staff's. Tool calls and their output aren't searched. A host attn isn't
connected to is searched as attn last read it.

A conversation is found where one message holds every word, each by its
start, whatever the case and accents. The 50 last spoken in are listed, the
latest first, each with up to three of its messages and, below them, the
agent to open (attn agent log <id> --session <session>), or for one on this
machine that attn never knew, the commands that resume it, where attn knows
them. attn runs neither. One that was deleted, with no copy in attn's home, says
it can't be resumed.

--json prints what was found as the API serves it.

--rebuild deletes the index and builds it again in the background from the
transcripts there are, those on a host once attn is connected to it. What was
said in conversations with no transcript or copy left is lost with it, and so
are subagents' reports in those attn has only a copy of, so it says how many the
first are and asks first; --yes answers it.

search: off in config.yaml deletes the index and stops searching.`,
		Example: `  attn search token refresh
  attn search --json token refresh`,
		RunE: func(cmd *cobra.Command, args []string) error {
			words := strings.TrimSpace(strings.Join(args, " "))
			switch {
			case rebuild && (words != "" || asJSON):
				return usageError{errors.New("--rebuild goes without words and --json")}
			case yes && !rebuild:
				return usageError{errors.New("--yes goes with --rebuild")}
			case !rebuild && words == "":
				return usageError{errors.New("say what to search for: attn search <words>")}
			}
			ctx := cmd.Context()
			_, c, err := d.connect(ctx)
			if err != nil {
				return err
			}
			if rebuild {
				return rebuildSearch(cmd, d, c, yes)
			}
			found, err := c.Search(ctx, words, 0)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(d.stdout, found)
			}
			printFound(d.stdout, found, d.now(), d.toTerminal())
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print what was found as JSON")
	cmd.Flags().BoolVar(&rebuild, "rebuild", false, "delete the index and build it again from the transcripts there are")
	cmd.Flags().BoolVar(&yes, "yes", false, "with --rebuild: don't ask first")
	return cmd
}

func rebuildSearch(cmd *cobra.Command, d deps, c *client.Client, yes bool) error {
	ctx := cmd.Context()
	status, err := c.Status(ctx)
	if err != nil {
		return err
	}
	lost := "every conversation it holds has a transcript or a copy to read again, but a copy lacks its subagents' reports, which are lost"
	if s := status.Search; s != nil && s.Alone > 0 {
		lost = fmt.Sprintf("what was said in %s, which have no transcript or copy left, is lost", count(s.Alone, "conversation"))
		if s.Alone == 1 {
			lost = "what was said in 1 conversation, which has no transcript or copy left, is lost"
		}
		lost += ", and so are subagents' reports in those attn has only a copy of"
	}
	if s := status.Search; s != nil && len(s.Hosts) > 0 {
		lost += "; what was said on a host is read again once attn is connected to it"
	}
	if err := d.confirm("attn search --rebuild deletes the index and builds it again: "+lost+". Rebuild it?", yes, "attn search --rebuild"); err != nil {
		return err
	}
	if _, err := c.RebuildSearch(ctx); err != nil {
		return err
	}
	fmt.Fprintln(d.stdout, "building the index again, in the background; attn doctor says how far it is")
	return nil
}

// printFound prints each conversation, with where the words are in its
// messages in bold on a terminal.
func printFound(w io.Writer, f model.Found, now time.Time, bold bool) {
	fmt.Fprintln(w, foundCount(f))
	for _, c := range f.Conversations {
		ago := "-"
		if !c.LastAt.IsZero() {
			ago = model.FormatSince(now.Sub(c.LastAt)) + " ago"
		}
		folder := c.Folder
		if c.Host != "" {
			folder += " on " + c.Host
		}
		fmt.Fprintf(w, "\n%s  %s  %s\n", ansi.Truncate(c.Name(), maxTitleCells, "…"), folder, ago)
		for _, s := range c.Said {
			fmt.Fprintf(w, "  %s: %s\n", s.Who(c.Harness), markWords(s, bold))
		}
		if more := c.Matches - len(c.Said); more > 0 {
			fmt.Fprintf(w, "  and %s\n", count(more, "more message"))
		}
		for _, line := range goOn(c) {
			fmt.Fprintf(w, "    %s\n", line)
		}
	}
	if f.Note != "" {
		fmt.Fprintf(w, "\n⚠ %s\n", f.Note)
	}
}

func foundCount(f model.Found) string {
	if f.Matching == 0 {
		return fmt.Sprintf("no conversation has a message with %q", f.Search)
	}
	out := fmt.Sprintf("%s with %q, the last spoken in first", count(f.Matching, "conversation"), f.Search)
	if len(f.Conversations) < f.Matching {
		out += fmt.Sprintf(", %d shown", len(f.Conversations))
	}
	return out
}

// goOn says whose c is and how to read it, or how to go on with one attn never
// knew.
func goOn(c model.FoundConversation) []string {
	switch {
	case c.Agent != "" || c.Source == model.SaidInIndex:
	case c.Host != "":
		return []string{"no agent of attn's · the board's Search opens it"}
	default:
		return c.Resume
	}
	var out []string
	if c.Agent != "" {
		where := "archived"
		if c.OnBoard {
			where = "on the board"
		}
		out = append(out, c.Agent+" · "+where)
	}
	if c.Source == model.SaidInIndex {
		return append(out, model.IndexWords)
	}
	return append(out, fmt.Sprintf("attn agent log %s --session %s", c.Agent, c.SessionID))
}

func markWords(s model.SaidLine, bold bool) string {
	if !bold {
		return s.Line
	}
	line := []rune(s.Line)
	var out strings.Builder
	at := 0
	for _, m := range s.Marks {
		out.WriteString(string(line[at:m[0]]) + "\x1b[1m" + string(line[m[0]:m[1]]) + "\x1b[22m")
		at = m[1]
	}
	return out.String() + string(line[at:])
}

// checkSearch says how the index of what was said stands, as the daemon does.
func checkSearch(st model.Status, running bool, now time.Time) finding {
	s := st.Search
	if !running || s == nil {
		return finding{verdict: pass, topic: searchTopic, text: "what was said in conversations is indexed while the daemon runs"}
	}
	words := []string{s.Words(now)}
	switch s.State {
	case model.SearchTurnedOff:
		return finding{verdict: pass, topic: searchTopic, text: words[0]}
	case model.SearchFailed:
		return finding{verdict: warn, topic: searchTopic, text: words[0]}
	case model.SearchReady, model.SearchBuilding:
	}
	v := pass
	if s.Alone > 0 {
		words = append(words, count(s.Alone, "conversation")+" only the index still has, which attn search --rebuild would lose")
	}
	if s.Why != "" {
		v, words = warn, append(words, s.Why)
	}
	if s.Unread > 0 {
		v, words = warn, append(words, "it couldn't read "+count(s.Unread, "transcript")+", and tries again")
	}
	if !s.UpdatedAt.IsZero() && now.Sub(s.UpdatedAt) > searchOverdue {
		v = warn
	}
	return finding{verdict: v, topic: searchTopic, text: strings.Join(words, "; ")}
}
