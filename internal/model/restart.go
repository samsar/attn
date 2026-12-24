package model

// RestartRequest is POST /v1/agents/{id}/restart and POST /v1/restarts:
// restart a hosted agent's harness onto the installed version, resuming its
// conversation in the same run. By default the agent first saves what it
// would keep; NoSave skips that.
type RestartRequest struct {
	NoSave bool `json:"no_save,omitempty"`
}

// Restart is an open restart of an agent. Version is the version of its
// harness it restarts onto; Waits is what it waits for, in words that follow
// "waits for" ("its turn to end").
type Restart struct {
	Operation string         `json:"operation"`
	State     OperationState `json:"state"`
	Save      bool           `json:"save"`
	Version   string         `json:"version"`
	Waits     string         `json:"waits,omitempty"`
}

// Restarts is POST /v1/restarts: one restart for each hosted agent on an
// older Claude than the installed one and with no restart open.
type Restarts struct {
	Operations []Operation `json:"operations"`
}

// ProblemCantRestart refuses a restart, or calling one off, that attn
// can't do now; the detail says why.
const ProblemCantRestart = "urn:attn:problem:cant-restart"

// Words says where r, a restart of an agent of harness, is, as a client
// shows it.
func (r Restart) Words(harness string) string {
	word := HarnessWord(harness)
	onto := "on " + word + " " + r.Version
	waits := "waits for " + r.Waits
	if r.Waits == "" {
		waits = "about to begin"
	}
	switch r.State {
	case OperationSaving:
		return onto + ": saving first, " + waits
	case OperationStarting:
		return onto + ": ending its " + word + " and resuming its conversation"
	case OperationTyping, OperationSent, OperationDelivered, OperationUnconfirmed, OperationFailed, OperationStarted,
		OperationSkipped, OperationWaiting, OperationEnding:
	}
	if !r.Save {
		return onto + ", without saving: " + waits
	}
	return onto + ", saving first: " + waits
}
