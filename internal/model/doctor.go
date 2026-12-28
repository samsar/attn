package model

import "time"

// Verdicts of a doctor's findings: attn doctor's, a host's, and the
// daemon's run of attn doctor.
const (
	VerdictPass = "pass"
	// VerdictWarn: attn works, with less than it could.
	VerdictWarn = "warn"
	// VerdictFail: something attn needs is broken.
	VerdictFail = "fail"
)

// Finding is one thing a doctor found: its verdict, its topic (hooks,
// tmux, signin…) and its words, which say how to fix what isn't right.
type Finding struct {
	Verdict string `json:"verdict"`
	Topic   string `json:"topic"`
	Text    string `json:"text"`
	// Fix puts it right; nil for one that is right, or that no one command
	// fixes.
	Fix *Fix `json:"fix,omitempty"`
}

// Who can run a Fix.
const (
	FixAnyone = "anyone"
	// FixPerson: a sign-in, or saying that a CLI may run attn's hooks.
	FixPerson = "person"
)

// Fix is what puts a finding right: the command, "" for none, and who can run
// it.
type Fix struct {
	Command string `json:"command,omitempty"`
	By      string `json:"by"`
}

// MaxFindingRunes bounds a finding's words as the daemon reads attn
// doctor's: past it, they are cut.
const MaxFindingRunes = 600

// Diagnosis is GET /v1/doctor: what attn doctor found as the daemon last
// ran it, when that run began, and how long it took.
type Diagnosis struct {
	Findings []Finding `json:"findings"`
	RanAt    time.Time `json:"ran_at"`
	TookMS   int64     `json:"took_ms"`
}
