package model

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// AgentDetail is GET /v1/agents/{id}: an agent plus what only its own
// view shows.
type AgentDetail struct {
	Agent Agent `json:"agent"`
	// Conversations counts the agent's conversations: its first, then one
	// per /clear, resume or rollover. Conversation is the current one's
	// number, from 1 in the order attn saw them; 0 when it has none.
	Conversations int    `json:"conversations"`
	Conversation  int    `json:"conversation,omitempty"`
	HostName      string `json:"host_name"`
	// Transcript is how its current conversation's transcript stands; nil for
	// a harness that deletes none, an agent on another host, and a
	// conversation with nothing said in it yet.
	Transcript *AgentTranscript `json:"transcript,omitempty"`
}

// Process is the resource use of an agent's live process and everything
// under it (shells, MCP servers, background commands), read on demand by
// the agent's view, never the board. A run with no process of its own (an
// OpenCode session) is read from the pane showing it, which may show other
// runs too (Shows), and from the harness's server (Server). PID is 0 when
// no pane shows it (a background run).
type Process struct {
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	// Processes counts it and everything under it; Under groups those by
	// executable, most numerous first. Unreadable counts those the host
	// can't read (another user's), which the numbers below leave out.
	Processes  int            `json:"processes"`
	Under      []ProcessCount `json:"under,omitempty"`
	Unreadable int            `json:"unreadable,omitempty"`
	// CPUPercent is their CPU from CPUSince to ReadAt, in percent of one
	// core (250 is two and a half cores).
	CPUPercent float64   `json:"cpu_percent"`
	CPUSince   time.Time `json:"cpu_since,omitzero"`
	// MemoryBytes sums their physical footprints, as Activity Monitor
	// counts memory.
	MemoryBytes uint64    `json:"memory_bytes"`
	ReadAt      time.Time `json:"read_at,omitzero"`
	// Shows is how many runs the pane shows, this one included, for a run
	// with no process of its own; 0 otherwise.
	Shows int `json:"shows,omitempty"`
	// Server is the use of the harness's server running the run, for a run
	// with no process of its own; nil otherwise or when the node knows of
	// no such server.
	Server *Process `json:"server,omitempty"`
}

// Breakdown counts p's processes, naming the top one what (the agent, its
// TUI, the server), then those under it.
func (p Process) Breakdown(what string) string {
	out := fmt.Sprintf("%d: %s", p.Processes, what)
	if len(p.Under) == 0 {
		return out
	}
	names := make([]string, len(p.Under))
	for i, c := range p.Under {
		names[i] = c.String()
	}
	return out + ", and under it " + strings.Join(names, ", ")
}

// Counted says how many of p's processes its CPU and memory cover.
func (p Process) Counted() string {
	if p.Unreadable == 0 {
		return fmt.Sprintf("all %d", p.Processes)
	}
	return fmt.Sprintf("%d of %d", p.Processes-p.Unreadable, p.Processes)
}

// ProcessCount is how many processes under an agent run one executable.
type ProcessCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

func (c ProcessCount) String() string {
	if c.Count == 1 {
		return c.Name
	}
	return c.Name + " ×" + strconv.Itoa(c.Count)
}

// FormatBytes writes memory as Activity Monitor does, in decimal units:
// 980 KB, 412 MB, 1.2 GB.
func FormatBytes(n uint64) string {
	switch {
	case n < 1_000_000:
		return strconv.FormatUint(n/1000, 10) + " KB"
	case n < 1_000_000_000:
		return strconv.FormatUint(n/1_000_000, 10) + " MB"
	}
	return fmt.Sprintf("%.1f GB", float64(n)/1e9)
}
