package model

// RunPlace is where a run is. Run is the runtime's name for it (a run key
// for one you started, a run id in attn's tmux), once there is one.
type RunPlace struct {
	Host    string  `json:"host"`
	Runtime Runtime `json:"runtime"`
	Run     string  `json:"run,omitempty"`
}

// Move is an open move of a session you started into attn's tmux (POST
// /v1/agents/{id}/move). Waits is what it waits for, in words that follow
// "waits for". NotExited means the Claude attn ended in your tab outlived
// attn's wait: attn starts nothing, and the move can be called off.
type Move struct {
	Operation string         `json:"operation"`
	State     OperationState `json:"state"`
	Waits     string         `json:"waits,omitempty"`
	NotExited bool           `json:"not_exited,omitempty"`
}

// CanCallOff reports whether m can be called off: while it waits, or once
// the ended Claude has outlived attn's wait, but not mid-end or mid-resume.
func (m Move) CanCallOff() bool {
	return m.State == OperationWaiting || m.NotExited
}

// MovePreview is GET /v1/agents/{id}/move: the names (never values) of
// the environment variables the Claude began with that your login shell
// lacks or sets differently, which the moved Claude would go without.
// Unknown means that environment can't be read, and Variables says nothing.
// Replaces is the harness's server that starting the moved one replaces, for every
// session of the harness.
type MovePreview struct {
	Variables []string        `json:"variables"`
	Unknown   bool            `json:"unknown,omitempty"`
	Replaces  *ServerReplaced `json:"replaces,omitempty"`
}

// ProblemCantMove refuses a move into attn's tmux, or calling one off,
// that attn can't do now; the detail says why.
const ProblemCantMove = "urn:attn:problem:cant-move"

// Words says where m, a move of an agent of harness, is, as a client shows
// it.
func (m Move) Words(harness string) string {
	word := HarnessWord(harness)
	if HarnessFactsOf(harness).MovesBeside && (m.State == OperationEnding || m.State == OperationStarting) {
		return "into attn: opening it in attn's tmux"
	}
	switch m.State {
	case OperationEnding:
		if m.NotExited {
			return "into attn: the " + word + " attn ended in your tab hasn't exited, so attn starts nothing"
		}
		if m.Waits != "" {
			return "into attn: ending its " + word + " in your tab once it can, waits for " + m.Waits
		}
		return "into attn: ending its " + word + " in your tab"
	case OperationStarting:
		return "into attn: resuming its conversation in attn's tmux"
	case OperationTyping, OperationSent, OperationDelivered, OperationUnconfirmed, OperationFailed, OperationStarted,
		OperationSkipped, OperationWaiting, OperationSaving:
	}
	if m.Waits == "" {
		return "into attn: about to begin"
	}
	return "into attn: waits for " + m.Waits
}
