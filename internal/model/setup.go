package model

// Setup is attn setup --json's answer: what attn found, each thing setup does
// and how it stands, and what is left for a person.
type Setup struct {
	Attn string `json:"attn"`
	// System is darwin or linux.
	System string `json:"system"`
	// CLIs are the coding agents' CLIs found here; Missing names those attn runs
	// that aren't installed.
	CLIs    []SetupCLI  `json:"clis"`
	Missing []string    `json:"missing"`
	Steps   []SetupStep `json:"steps"`
	// NeedsHuman is what only a person can do.
	NeedsHuman []HumanTodo `json:"needs_human"`
	// Blocked says why setup does nothing here, "" where it does.
	Blocked string `json:"blocked,omitempty"`
}

// SetupCLI is a coding agent's CLI attn found.
type SetupCLI struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
	// SignedIn is null where attn can't tell.
	SignedIn *bool `json:"signed_in"`
	// Open is how many of its sessions attn's daemon sees; null where none runs.
	Open *int `json:"open_sessions"`
	// Early marks one attn's support of is young.
	Early bool `json:"early_support,omitempty"`
}

// SetupState is how a step stands.
type SetupState string

const (
	// SetupTodo: attn setup --yes does it.
	SetupTodo SetupState = "todo"
	// SetupInPlace: it was so already.
	SetupInPlace SetupState = "in_place"
	// SetupDone: this run did it.
	SetupDone SetupState = "done"
	// SetupFailed: this run tried, and Why says what went wrong.
	SetupFailed SetupState = "failed"
	// SetupWaits: it can't be done yet, and Why says what comes first.
	SetupWaits SetupState = "waits"
	// SetupLeft: it is asked for by a flag of its own.
	SetupLeft SetupState = "left_out"
)

// What a step does.
const (
	SetupHooks  = "hooks"
	SetupLogin  = "login"
	SetupLinger = "linger"
	SetupMCP    = "mcp"
	SetupDaily  = "daily"
)

// SetupStep is one thing setup does.
type SetupStep struct {
	// Kind is one of hooks, login, linger, mcp and daily, and CLI the harness a
	// step of hooks or mcp is about.
	Kind string `json:"kind"`
	CLI  string `json:"cli,omitempty"`
	Does string `json:"does"`
	// Files are the files it writes, Backup the copy of the one it changed.
	Files  []string `json:"files,omitempty"`
	Backup string   `json:"backup,omitempty"`
	// Writes is exactly what it puts there, in words.
	Writes string     `json:"writes,omitempty"`
	State  SetupState `json:"state"`
	Why    string     `json:"why,omitempty"`
}

// HumanTodo is something left for a person: what, why, and the command that
// does it, "" for none.
type HumanTodo struct {
	What    string `json:"what"`
	Command string `json:"command,omitempty"`
	Why     string `json:"why,omitempty"`
}

// SetupGlance is what the board says of setup by itself.
type SetupGlance struct {
	// Ask has the board open setup: a home that asks first, which you haven't
	// answered, with a coding agent there to connect.
	Ask bool
	// Off is that you put setup off, and attn's hooks are in none.
	Off bool
	// New are the coding agents found here that setup hasn't shown you, and
	// Broken those that attn's hooks were in and left.
	New, Broken []SetupCLI
	// Newest is a newer attn than the board's, "" for none known, and Notes
	// what to tell you, once.
	Newest string
	Notes  []string
}

// SetupChoice is what you have setup do.
type SetupChoice struct {
	// CLIs are the harnesses attn's hooks go in; MCP those given attn's tools.
	CLIs, MCP []string
	Login     bool
	Daily     bool
}

// Has reports whether s has a step of kind in one of states.
func (s Setup) Has(kind string, states ...SetupState) bool {
	for _, step := range s.Steps {
		for _, state := range states {
			if step.Kind == kind && step.State == state {
				return true
			}
		}
	}
	return false
}

// Failed reports whether a step went wrong.
func (s Setup) Failed() bool {
	for _, step := range s.Steps {
		if step.State == SetupFailed {
			return true
		}
	}
	return false
}
