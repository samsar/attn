package mcpserver

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
)

// searchIn is a view's optional search.
type searchIn struct {
	Search string `json:"search,omitempty" jsonschema:"only the agents whose title or folder (and, off the board, goal, done-when, or a message of one of its conversations) holds every one of these words"`
}

type boardOut struct {
	Search  string      `json:"search,omitempty" jsonschema:"the search, as attn read it"`
	Trust   trustOut    `json:"trust"`
	Counts  countsOut   `json:"counts" jsonschema:"the whole board's agents per state, whatever the search"`
	Columns []columnOut `json:"columns"`
}

type trustOut struct {
	Level   string `json:"level" jsonschema:"ok, or degraded: attn can't trust all it shows (the poll failing, agents it can't hear from)"`
	Summary string `json:"summary" jsonschema:"why, in words"`
}

type countsOut struct {
	NeedsYou int `json:"needs_you"`
	Running  int `json:"running"`
	Unknown  int `json:"unknown"`
	Waiting  int `json:"waiting"`
	Paused   int `json:"paused"`
	Total    int `json:"total"`
}

type columnOut struct {
	ID    string `json:"id" jsonschema:"needs_you, running, waiting or paused"`
	Label string `json:"label"`
	Count int    `json:"count" jsonschema:"its agents"`
	// Matching is the column's count under a search.
	Matching int        `json:"matching" jsonschema:"its agents the search matches: all of them without one"`
	Agents   []agentRow `json:"agents" jsonschema:"in attention order: the first needs the user most"`
}

// agentRow is an agent as a board column lists it.
type agentRow struct {
	ID      string      `json:"id" jsonschema:"attn's id for the agent (a-…), which agent, agent_events, agent_work and agent_text take"`
	Title   string      `json:"title" jsonschema:"what the board calls it: the user's title, else its session's"`
	Goal    string      `json:"goal,omitempty" jsonschema:"what the user wrote it is for"`
	Status  string      `json:"status" jsonschema:"needs_you, running, unknown (attn can't tell what it does), waiting or paused"`
	Because string      `json:"because,omitempty" jsonschema:"why it needs the user: approval, question, dialog, turn_done, error or exited"`
	Detail  string      `json:"detail" jsonschema:"the board's words for its status: what it asks, or waits on"`
	Since   time.Time   `json:"since" jsonschema:"when it came to its status"`
	For     string      `json:"for" jsonschema:"how long it has been so, as the board says it: 45s, 12m, 3h, 2d"`
	Unread  bool        `json:"unread" jsonschema:"something happened to it since the user last looked at it"`
	Folder  string      `json:"folder" jsonschema:"its working directory"`
	Where   string      `json:"where,omitempty" jsonschema:"where it is open: its terminal, or attn's tmux and whether a terminal shows it"`
	Model   string      `json:"model,omitempty"`
	Context *contextOut `json:"context,omitempty" jsonschema:"how full its conversation's context window is"`
}

type contextOut struct {
	UsedPercent  int   `json:"used_percent"`
	UsedTokens   int64 `json:"used_tokens"`
	WindowTokens int64 `json:"window_tokens"`
}

func (t tools) board(ctx context.Context, in searchIn) (string, boardOut, error) {
	b, err := t.r.Board(ctx, in.Search)
	if err != nil {
		return "", boardOut{}, err
	}
	st, err := t.r.Status(ctx)
	if err != nil {
		return "", boardOut{}, err
	}
	c := b.Counts
	out := boardOut{
		Search:  clean(b.Search),
		Trust:   trustOut{Level: string(st.Trust.Level), Summary: clean(st.Trust.Summary)},
		Counts:  countsOut{NeedsYou: c.NeedsYou, Running: c.Running, Unknown: c.Unknown, Waiting: c.Waiting, Paused: c.Paused, Total: c.Total},
		Columns: []columnOut{},
	}
	for _, col := range b.Columns {
		rows := make([]agentRow, 0, len(col.Rows))
		for _, a := range col.Rows {
			rows = append(rows, t.row(a))
		}
		out.Columns = append(out.Columns, columnOut{ID: string(col.ID), Label: clean(col.Label), Count: col.Count, Matching: col.Matching, Agents: rows})
	}
	return boardText(out), out, nil
}

func (t tools) row(a model.Agent) agentRow {
	return agentRow{
		ID: a.ID, Title: clean(a.Title), Goal: clean(a.Goal),
		Status: string(a.State), Because: string(a.Because), Detail: clean(a.Detail),
		Since: a.Since, For: t.since(a.Since), Unread: a.Unread,
		Folder: clean(a.Cwd), Where: where(a), Model: clean(a.Model), Context: contextOf(a.Context),
	}
}

func contextOf(c *model.Context) *contextOut {
	if c == nil {
		return nil
	}
	return &contextOut{UsedPercent: c.UsedPercent, UsedTokens: c.UsedTokens, WindowTokens: c.WindowTokens}
}

// where says where a's live run is open: in attn's tmux, and which terminal
// shows it if any; else the terminal app it runs in and its tty. "" once its
// process has ended, or when attn can't tell.
func where(a model.Agent) string {
	switch {
	case a.Activity == model.ActivityEnded:
		return ""
	case a.Hosted():
		return "attn's tmux, " + hostedPlace(a)
	}
	return strings.TrimSpace(a.Terminal.Name() + " " + clean(a.TTY))
}

// hostedPlace is where a terminal shows a hosted agent, as its card says.
func hostedPlace(a model.Agent) string {
	if !a.Attached {
		return "detached: no terminal shows it"
	}
	switch a.AttachedIn {
	case model.PlaceTab:
		return "attached in a tab"
	case model.PlaceSplit:
		return "attached in the split beside a board"
	case model.PlaceBoard:
		return "attached in a board's own tab"
	}
	return "attached"
}

// boardText is the board as a few lines per column, for a client that shows
// the model text.
func boardText(b boardOut) string {
	var s strings.Builder
	if b.Search != "" {
		fmt.Fprintf(&s, "Search “%s”.\n", b.Search)
	}
	for _, c := range b.Columns {
		fmt.Fprintf(&s, "%s: %s\n", c.Label, columnCount(c, b.Search != ""))
		for _, a := range c.Agents {
			s.WriteString(rowLine(a))
		}
	}
	fmt.Fprintf(&s, "attn: %s, %s\n", b.Trust.Level, b.Trust.Summary)
	return s.String()
}

func columnCount(c columnOut, searched bool) string {
	if searched {
		return fmt.Sprintf("%d of %d match", c.Matching, c.Count)
	}
	return strconv.Itoa(c.Count)
}

// rowLine is one agent on a line, its goal on the next.
func rowLine(a agentRow) string {
	parts := []string{a.ID, "“" + a.Title + "”", a.Detail, "for " + a.For}
	if a.Unread {
		parts = append(parts, "unread")
	}
	parts = append(parts, a.Folder)
	if a.Where != "" {
		parts = append(parts, a.Where)
	}
	if a.Model != "" {
		parts = append(parts, a.Model)
	}
	if a.Context != nil {
		parts = append(parts, fmt.Sprintf("context %d%%", a.Context.UsedPercent))
	}
	line := "- " + strings.Join(parts, " · ") + "\n"
	if a.Goal != "" {
		line += "  goal: “" + a.Goal + "”\n"
	}
	return line
}

// archivedShown is the most archived agents an answer lists: the most
// recent, with the rest counted.
const archivedShown = 50

type archivedOut struct {
	Search string `json:"search,omitempty" jsonschema:"the search, as attn read it"`
	// Total counts the agents off the board, Matching those the search matches,
	// and Agents lists the most recent of those.
	Total    int           `json:"total" jsonschema:"the agents off the board"`
	Matching int           `json:"matching" jsonschema:"those the search matches: all of them without one"`
	Note     string        `json:"note,omitempty" jsonschema:"why the search may have missed what was said in some conversations"`
	Agents   []archivedRow `json:"agents" jsonschema:"the 50 most recent of them to leave the board, the most recent first"`
}

type archivedRow struct {
	ID       string    `json:"id" jsonschema:"attn's id for the agent (a-…)"`
	Title    string    `json:"title"`
	Goal     string    `json:"goal,omitempty"`
	DoneWhen string    `json:"done_when,omitempty" jsonschema:"how the user wrote they would know it is done"`
	Status   string    `json:"status" jsonschema:"done, dropped, or ended: its process ended while it was active"`
	Left     string    `json:"left" jsonschema:"how it left the board, in words"`
	LeftAt   time.Time `json:"left_at,omitzero"`
	Ago      string    `json:"ago,omitempty" jsonschema:"how long ago it left: 45s, 12m, 3h, 2d"`
	Folder   string    `json:"folder" jsonschema:"its working directory"`
	Said     string    `json:"said,omitempty" jsonschema:"for one found only by what was said in its conversations, the line said, and by whom"`
}

func (t tools) archived(ctx context.Context, in searchIn) (string, archivedOut, error) {
	v, err := t.r.Archived(ctx, in.Search)
	if err != nil {
		return "", archivedOut{}, err
	}
	out := archivedOut{Search: clean(v.Search), Total: v.Total, Matching: v.Matching, Note: clean(v.Note), Agents: []archivedRow{}}
	for _, a := range v.Agents[:min(len(v.Agents), archivedShown)] {
		row := archivedRow{
			ID: a.ID, Title: clean(a.Title), Goal: clean(a.Goal), DoneWhen: clean(a.DoneWhen),
			Status: string(a.State), Left: leftWords(a), Folder: clean(a.Cwd),
		}
		if a.Left != nil {
			row.LeftAt, row.Ago = a.Left.At, t.since(a.Left.At)
		}
		if said, ok := v.Said[a.ID]; ok {
			row.Said = said.Who(a.Harness) + ": " + clean(said.Line)
		}
		out.Agents = append(out.Agents, row)
	}
	return archivedText(out), out, nil
}

func archivedText(v archivedOut) string {
	var s strings.Builder
	switch {
	case v.Search != "":
		fmt.Fprintf(&s, "%d of %d agents off the board match “%s”", v.Matching, v.Total, v.Search)
	default:
		fmt.Fprintf(&s, "%d agents off the board", v.Total)
	}
	if len(v.Agents) < v.Matching {
		fmt.Fprintf(&s, ", the %d most recent shown", len(v.Agents))
	}
	s.WriteString(":\n")
	for _, a := range v.Agents {
		ago := ""
		if a.Ago != "" {
			ago = " " + a.Ago + " ago"
		}
		fmt.Fprintf(&s, "- %s “%s” · %s · %s%s · %s\n", a.ID, a.Title, a.Status, a.Left, ago, a.Folder)
		if a.Goal != "" {
			fmt.Fprintf(&s, "  goal: “%s”\n", a.Goal)
		}
		if a.DoneWhen != "" {
			fmt.Fprintf(&s, "  done when: “%s”\n", a.DoneWhen)
		}
		if a.Said != "" {
			fmt.Fprintf(&s, "  said: “%s”\n", a.Said)
		}
	}
	if v.Note != "" {
		s.WriteString(v.Note + "\n")
	}
	return s.String()
}
