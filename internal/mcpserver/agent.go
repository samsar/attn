package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/model"
)

// idIn names one agent.
type idIn struct {
	ID string `json:"id" jsonschema:"the agent's id (a-…), as board or archived gives it"`
}

type agentOut struct {
	ID      string    `json:"id"`
	Card    cardOut   `json:"card"`
	Status  string    `json:"status" jsonschema:"needs_you, running, unknown, waiting or paused on the board; done, dropped or ended off it"`
	Because string    `json:"because,omitempty" jsonschema:"why it needs the user: approval, question, dialog, turn_done, error or exited"`
	Detail  string    `json:"detail" jsonschema:"the board's words for its status"`
	Since   time.Time `json:"since"`
	For     string    `json:"for" jsonschema:"how long it has been so: 45s, 12m, 3h, 2d"`
	Unread  bool      `json:"unread" jsonschema:"something happened to it since the user last looked at it"`
	Asks    *asksOut  `json:"asks,omitempty" jsonschema:"what its run asks the user for, as its hooks reported it"`
	Left    string    `json:"left,omitempty" jsonschema:"how it left the board, while it is off it"`
	Folder  string    `json:"folder" jsonschema:"its working directory"`
	Host    string    `json:"host" jsonschema:"the machine it runs on"`
	Harness string    `json:"harness" jsonschema:"the coding agent it is a session of, by its id: claude (Claude Code), opencode (OpenCode), codex (Codex) or antigravity (Antigravity)"`
	Run     *runOut   `json:"run,omitempty" jsonschema:"its live run; absent once its process has ended"`
	Session string    `json:"session_id,omitempty" jsonschema:"its current conversation's session id"`
	Parent  string    `json:"parent,omitempty" jsonschema:"the agent whose conversation started it, a background job (claude --bg), and whose background work it is"`
	Under   string    `json:"under_way,omitempty" jsonschema:"a restart or a move attn has under way, in words"`
	Convs   []convOut `json:"conversations" jsonschema:"its conversations, the most recent first"`
}

type asksOut struct {
	Kind  string    `json:"kind" jsonschema:"approval or question"`
	Tool  string    `json:"tool"`
	Wants string    `json:"wants,omitempty" jsonschema:"what it wants to run, or asks"`
	Since time.Time `json:"since"`
}

type runOut struct {
	PID     int         `json:"pid,omitempty"`
	Runtime string      `json:"runtime" jsonschema:"tmux: attn hosts it in its own tmux; adopted: the user started it in a terminal of theirs; observed: a session of a harness attn only observes, run by that harness's own server, with no pid of its own"`
	RunID   string      `json:"run_id,omitempty" jsonschema:"its run in attn's tmux"`
	Where   string      `json:"where,omitempty" jsonschema:"where it is open"`
	Model   string      `json:"model,omitempty"`
	Context *contextOut `json:"context,omitempty" jsonschema:"how full its conversation's context window is"`
	Version string      `json:"version,omitempty" jsonschema:"the version of its harness it runs"`
	Working string      `json:"working,omitempty" jsonschema:"what ending it now would cut short, for one attn hosts"`
}

type convOut struct {
	Session   string    `json:"session_id"`
	Number    int       `json:"number" jsonschema:"counting from 1, in the order attn first saw them"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	End       string    `json:"end" jsonschema:"how it ended, or that it is current, in words"`
}

func (t tools) agent(ctx context.Context, in idIn) (string, agentOut, error) {
	d, err := t.r.Agent(ctx, in.ID)
	if err != nil {
		return "", agentOut{}, err
	}
	cs, err := t.r.Conversations(ctx, in.ID)
	if err != nil {
		return "", agentOut{}, err
	}
	card, err := t.r.Card(ctx, in.ID, nil)
	if err != nil {
		return "", agentOut{}, err
	}
	a := d.Agent
	out := agentOut{
		ID:     a.ID,
		Card:   cardOf(a, card),
		Status: string(a.State), Because: string(a.Because), Detail: clean(a.Detail),
		Since: a.Since, For: t.since(a.Since), Unread: a.Unread,
		Left: leftWords(a), Folder: clean(a.Cwd), Host: clean(d.HostName), Harness: clean(a.Harness),
		Session: a.SessionID, Parent: a.Parent, Under: underWay(a), Convs: []convOut{},
	}
	if p := a.Pending; p != nil {
		out.Asks = &asksOut{Kind: string(p.Kind), Tool: clean(p.Tool), Wants: clean(p.Wants), Since: p.Since}
	}
	if a.Activity != model.ActivityEnded {
		out.Run = runOf(a)
	}
	for _, c := range cs.Conversations {
		out.Convs = append(out.Convs, convOut{Session: c.SessionID, Number: c.Number, StartedAt: c.StartedAt, EndedAt: c.EndedAt, End: c.End.Words()})
	}
	return agentText(out, t.now()), out, nil
}

// runtimeObserved is the runtime of a run with no process of its own that
// attn doesn't host: its harness's server runs it (OpenCode's), shown by a
// TUI of yours.
const runtimeObserved = "observed"

// leftWords is how a left the board. A process attn ended that hasn't exited
// is said to be there, but neither named nor given the command that ends it:
// whether to end it is the user's to decide, not a model's.
func leftWords(a model.Agent) string {
	if a.Left != nil && a.Left.NotExited != nil {
		left := *a.Left
		left.NotExited = &model.NotExited{Unsure: a.Left.NotExited.Unsure}
		a.Left = &left
	}
	return clean(a.LeftWords())
}

// runOf is a's live run, without its pid once a is off the board: attn may be
// ending that process, whether or not it can tell that it hasn't exited
// (leftWords).
func runOf(a model.Agent) *runOut {
	r := &runOut{
		PID: a.PID, Runtime: string(model.RuntimeAdopted), Where: where(a),
		Model: clean(a.Model), Context: contextOf(a.Context), Version: clean(a.Version), Working: clean(a.Busy),
	}
	switch {
	case a.Hosted():
		r.Runtime, r.RunID = string(a.Runtime), a.RunID
	case a.PID == 0:
		r.Runtime = runtimeObserved
	}
	if a.Left != nil {
		r.PID = 0
	}
	return r
}

// underWay describes the restart or move attn has open for a, if any.
func underWay(a model.Agent) string {
	switch {
	case a.Restart != nil:
		return "restart: " + clean(a.Restart.Words(a.Harness))
	case a.Move != nil:
		return "move: " + clean(a.Move.Words(a.Harness))
	}
	return ""
}

func agentText(a agentOut, now time.Time) string {
	var s strings.Builder
	fmt.Fprintf(&s, "%s “%s” · %s · for %s", a.ID, a.Card.Title.Value, a.Detail, a.For)
	if a.Unread {
		s.WriteString(" · unread")
	}
	s.WriteString("\n")
	s.WriteString(cardText(a.Card, now))
	if a.Asks != nil {
		fmt.Fprintf(&s, "asks: %s, %s %s\n", a.Asks.Kind, a.Asks.Tool, a.Asks.Wants)
	}
	if a.Left != "" {
		fmt.Fprintf(&s, "off the board: %s\n", a.Left)
	}
	fmt.Fprintf(&s, "folder: %s, on %s\n", a.Folder, a.Host)
	fmt.Fprintf(&s, "harness: %s\n", a.Harness)
	if r := a.Run; r != nil {
		s.WriteString("run: ")
		if r.PID > 0 {
			fmt.Fprintf(&s, "pid %d, ", r.PID)
		}
		s.WriteString(r.Runtime)
		for _, part := range []string{r.Where, r.Model, r.Version, r.Working} {
			if part != "" {
				s.WriteString(", " + part)
			}
		}
		if r.Context != nil {
			fmt.Fprintf(&s, ", context %d%% of %d tokens", r.Context.UsedPercent, r.Context.WindowTokens)
		}
		s.WriteString("\n")
	} else {
		s.WriteString("run: its process has ended\n")
	}
	if a.Parent != "" {
		fmt.Fprintf(&s, "started by: %s, whose background work it is\n", a.Parent)
	}
	if a.Under != "" {
		fmt.Fprintf(&s, "under way: %s\n", a.Under)
	}
	fmt.Fprintf(&s, "conversations: %d\n", len(a.Convs))
	for _, c := range a.Convs {
		fmt.Fprintf(&s, "- %d, session %s: %s\n", c.Number, c.Session, c.End)
	}
	return s.String()
}

// eventsPage is how many events a page of agent_events holds.
const eventsPage = 50

type eventsIn struct {
	ID     string `json:"id" jsonschema:"the agent's id (a-…)"`
	Before int64  `json:"before,omitempty" jsonschema:"only the events before this seq: an answer's before, for the next page back"`
}

// constrain sets before's minimum to 1 in the tool's input schema.
func (eventsIn) constrain(s *jsonschema.Schema) {
	s.Properties["before"].Minimum = new(1.0)
}

type eventsOut struct {
	Agent  string     `json:"agent"`
	Events []eventOut `json:"events" jsonschema:"the newest first, 50 at most"`
	Before int64      `json:"before,omitempty" jsonschema:"where older events are left: pass it as before for the next page"`
}

type eventOut struct {
	Seq     int64     `json:"seq"`
	At      time.Time `json:"at"`
	Source  string    `json:"source" jsonschema:"what caused it: you (the user), the poll of Claude Code, a hook, a timer, the chief (of staff)"`
	Type    string    `json:"type"`
	Summary string    `json:"summary" jsonschema:"what it says, in words"`
}

func (t tools) agentEvents(ctx context.Context, in eventsIn) (string, eventsOut, error) {
	page, err := t.r.Events(ctx, in.ID, in.Before, eventsPage)
	if err != nil {
		return "", eventsOut{}, err
	}
	out := eventsOut{Agent: page.Agent, Events: []eventOut{}}
	for _, e := range page.Events {
		out.Events = append(out.Events, eventOut{Seq: e.Seq, At: e.At, Source: clean(e.Source), Type: clean(e.Type), Summary: clean(e.Summary)})
	}
	if page.More && len(out.Events) > 0 {
		out.Before = out.Events[len(out.Events)-1].Seq
	}
	return eventsText(out, t.now()), out, nil
}

func eventsText(e eventsOut, now time.Time) string {
	var s strings.Builder
	fmt.Fprintf(&s, "%d events of %s, the newest first:\n", len(e.Events), e.Agent)
	for _, ev := range e.Events {
		fmt.Fprintf(&s, "- %d, %s ago, %s: %s\n", ev.Seq, model.FormatSince(now.Sub(ev.At)), ev.Source, ev.Summary)
	}
	if e.Before > 0 {
		fmt.Fprintf(&s, "older events: before=%d\n", e.Before)
	}
	return s.String()
}

// workTimeout bounds one answer of agent_work within OpenCode's default 5s per tool
// call. The daemon can wait 2s for a fresh poll at each read, and two are still
// answered: the work, and the agent, which can say why there is no transcript.
// A read of Claude's, its transcript's last 4 MB at most, doesn't stop there: on this
// machine the daemon's tools wait it out, on a host the next call finds it done.
// Codex's and OpenCode's stop with the call, and the next starts over.
const workTimeout = 4500 * time.Millisecond

type workOut struct {
	Agent   string    `json:"agent"`
	Session string    `json:"session_id,omitempty"`
	Running string    `json:"running,omitempty" jsonschema:"what of it runs, in a few words"`
	Items   []workRow `json:"items" jsonschema:"the most recent first, each workflow's agents after it"`
	Partial bool      `json:"partial,omitempty" jsonschema:"attn read the transcript from after its start, so older work isn't listed"`
	Missing bool      `json:"missing,omitempty" jsonschema:"the conversation has no transcript attn can find"`
}

type workRow struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind" jsonschema:"subagent, workflow, workflow_agent, shell, monitor or job"`
	Parent    string    `json:"parent,omitempty" jsonschema:"the workflow a workflow agent is one of"`
	Type      string    `json:"type,omitempty" jsonschema:"a subagent's type, a workflow's name, a workflow agent's phase"`
	Label     string    `json:"label" jsonschema:"what it was given to do, in a line"`
	Status    string    `json:"status" jsonschema:"running, needs_you, finished, failed, stopped or unknown"`
	Detail    string    `json:"detail,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	Ran       string    `json:"ran,omitempty" jsonschema:"how long it has run, or ran"`
	Agent     string    `json:"agent,omitempty" jsonschema:"a job's own agent id"`
}

func (t tools) agentWork(ctx context.Context, in idIn) (string, workOut, error) {
	ctx, cancel := context.WithTimeout(ctx, workTimeout)
	defer cancel()
	w, err := t.r.Work(ctx, in.ID)
	if err != nil {
		return "", workOut{}, err
	}
	now := t.now()
	out := workOut{Agent: w.Agent, Session: w.SessionID, Running: w.Running.Words(), Items: []workRow{}, Partial: w.Partial, Missing: w.Missing}
	for _, it := range w.Items {
		row := workRow{
			ID: clean(it.ID), Kind: string(it.Kind), Parent: clean(it.Parent), Type: clean(it.Type), Label: clean(it.Label),
			Status: string(it.Status), Detail: clean(it.Detail), StartedAt: it.StartedAt, EndedAt: it.EndedAt, Agent: it.Agent,
		}
		if d, ok := it.Ran(now); ok {
			row.Ran = model.FormatSince(d)
		}
		out.Items = append(out.Items, row)
	}
	if out.Missing {
		return t.noTranscript(ctx, in.ID, out.Session, "agent_text reads attn's copy, without its background work"), out, nil
	}
	return workText(out), out, nil
}

func workText(w workOut) string {
	var s strings.Builder
	switch {
	case len(w.Items) == 0:
		fmt.Fprintf(&s, "%s has no background work.\n", w.Agent)
	case w.Running == "":
		fmt.Fprintf(&s, "%s's background work, none of it running:\n", w.Agent)
	default:
		fmt.Fprintf(&s, "%s's background work, %s running:\n", w.Agent, w.Running)
	}
	for _, it := range w.Items {
		fmt.Fprintf(&s, "- %s %s “%s” · %s", it.Kind, it.ID, it.Label, it.Status)
		if it.Ran != "" {
			s.WriteString(" · ran " + it.Ran)
		}
		s.WriteString("\n")
	}
	if w.Partial {
		s.WriteString("Work started before attn's read of the transcript began isn't listed.\n")
	}
	return s.String()
}
