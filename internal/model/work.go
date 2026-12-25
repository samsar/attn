package model

import (
	"strconv"
	"strings"
	"time"
)

// WorkKind is the kind of a piece of background work: something a
// conversation started that runs behind its turn.
type WorkKind string

const (
	// WorkSubagent is an Agent call running in the background.
	WorkSubagent WorkKind = "subagent"
	// WorkWorkflow is a Workflow call, a script that runs agents of its
	// own; WorkWorkflowAgent is one of them.
	WorkWorkflow      WorkKind = "workflow"
	WorkWorkflowAgent WorkKind = "workflow_agent"
	// WorkShell is a shell command run in, or sent to, the background.
	WorkShell WorkKind = "shell"
	// WorkMonitor is a Monitor: a command whose lines come back as events.
	WorkMonitor WorkKind = "monitor"
	// WorkJob is a `claude --bg` session, which attn follows as an agent
	// of its own.
	WorkJob WorkKind = "job"
)

// WorkStatus is how a piece of background work is doing.
type WorkStatus string

const (
	WorkRunning WorkStatus = "running"
	// WorkNeedsYou is a job waiting on an approval, a question or a dialog.
	WorkNeedsYou WorkStatus = "needs_you"
	WorkFinished WorkStatus = "finished"
	WorkFailed   WorkStatus = "failed"
	WorkStopped  WorkStatus = "stopped"
	// WorkUnknown is work that never reported ending in a session that
	// ended: Claude stops background work on exit without noting it in the
	// transcript.
	WorkUnknown WorkStatus = "unknown"
)

// Ended reports whether s is a final status.
func (s WorkStatus) Ended() bool {
	return s == WorkFinished || s == WorkFailed || s == WorkStopped || s == WorkUnknown
}

// Display is how every client draws s: the glyph and color of the agent
// state it resembles, with its own label.
func (s WorkStatus) Display() Display {
	switch s {
	case WorkRunning:
		return Display{Glyph: GlyphRunning, Label: "running", Token: TokenRunning}
	case WorkNeedsYou:
		return Display{Glyph: GlyphNeedsYou, Label: labelNeedsYou, Token: TokenNeedsBlocking}
	case WorkFinished:
		return Display{Glyph: GlyphDone, Label: "finished", Token: TokenDone}
	case WorkFailed:
		return Display{Glyph: GlyphError, Label: "failed", Token: TokenNeedsError}
	case WorkStopped:
		return Display{Glyph: GlyphDropped, Label: "stopped", Token: TokenDropped}
	case WorkUnknown:
	}
	return Display{Glyph: GlyphUnknown, Label: "unknown", Token: TokenUnknown}
}

// Words is how every client names k.
func (k WorkKind) Words() string {
	if k == WorkWorkflowAgent {
		return "agent"
	}
	return string(k)
}

// WorkItem is one piece of an agent's background work.
type WorkItem struct {
	// ID is the task's own id: an agent id, a task id or a job id.
	ID   string   `json:"id"`
	Kind WorkKind `json:"kind"`
	// Parent is a workflow agent's workflow.
	Parent string `json:"parent,omitempty"`
	// Type is a subagent's type (Explore), a workflow's name, or a
	// workflow agent's phase.
	Type string `json:"type,omitempty"`
	// Label is what it was given to do, in a line.
	Label  string     `json:"label"`
	Status WorkStatus `json:"status"`
	// Detail adds to its status, such as why a job waits on you.
	Detail    string    `json:"detail,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// Readable means GET /v1/agents/{id}/transcript?item=ID can show its
	// transcript or output.
	Readable bool `json:"readable,omitempty"`
	// Agent is a job's own agent.
	Agent string `json:"agent,omitempty"`
}

// Ran is how long w has run, or ran; false when the start, or the end of
// ended work, is unknown.
func (w WorkItem) Ran(now time.Time) (time.Duration, bool) {
	end := now
	switch {
	case w.StartedAt.IsZero():
		return 0, false
	case !w.EndedAt.IsZero():
		end = w.EndedAt
	case w.Status.Ended():
		return 0, false
	}
	return max(end.Sub(w.StartedAt), 0), true
}

// RanWords is Ran as a table shows it ("4m"), or "–" when unknown.
func (w WorkItem) RanWords(now time.Time) string {
	d, ok := w.Ran(now)
	if !ok {
		return "–"
	}
	return FormatSince(d)
}

// WorkCounts counts running background work by kind.
type WorkCounts struct {
	Subagents int `json:"subagents,omitempty"`
	Workflows int `json:"workflows,omitempty"`
	Shells    int `json:"shells,omitempty"`
	Monitors  int `json:"monitors,omitempty"`
	Jobs      int `json:"jobs,omitempty"`
	// Sessions are other sessions of yours in a turn in the same process, which
	// ends with it: one you left with Codex's /new goes on.
	Sessions int `json:"sessions,omitempty"`
}

// Add counts one more of kind; workflow agents count under their
// workflow.
func (c *WorkCounts) Add(kind WorkKind) {
	switch kind {
	case WorkSubagent:
		c.Subagents++
	case WorkWorkflow:
		c.Workflows++
	case WorkShell:
		c.Shells++
	case WorkMonitor:
		c.Monitors++
	case WorkJob:
		c.Jobs++
	case WorkWorkflowAgent:
	}
}

// Any reports whether anything is running.
func (c WorkCounts) Any() bool { return c != WorkCounts{} }

// Words is how a card says what runs ("2 subagents · 1 workflow"), empty
// when nothing does.
func (c WorkCounts) Words() string {
	var parts []string
	for _, k := range []struct {
		n          int
		one, other string
	}{
		{c.Subagents, "subagent", "subagents"},
		{c.Workflows, "workflow", "workflows"},
		{c.Shells, "shell", "shells"},
		{c.Monitors, "monitor", "monitors"},
		{c.Jobs, "job", "jobs"},
		{c.Sessions, "other session", "other sessions"},
	} {
		switch {
		case k.n == 1:
			parts = append(parts, "1 "+k.one)
		case k.n > 1:
			parts = append(parts, strconv.Itoa(k.n)+" "+k.other)
		}
	}
	return strings.Join(parts, " · ")
}

// Work is GET /v1/agents/{id}/work: the current conversation's background
// work, most recent first, each workflow followed by its agents. Partial
// means the read began after the transcript's start, so earlier work is
// missing; Missing means no transcript was found.
type Work struct {
	Agent     string     `json:"agent"`
	SessionID string     `json:"session_id,omitempty"`
	Items     []WorkItem `json:"items"`
	Running   WorkCounts `json:"running"`
	Partial   bool       `json:"partial,omitempty"`
	Missing   bool       `json:"missing,omitempty"`
}

// CountRunning counts the running items by kind.
func CountRunning(items []WorkItem) WorkCounts {
	var c WorkCounts
	for _, it := range items {
		if it.Status == WorkRunning {
			c.Add(it.Kind)
		}
	}
	return c
}
