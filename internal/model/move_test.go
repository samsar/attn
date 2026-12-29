package model

import "testing"

// A move can be called off while it waits or once the ended Claude
// outlived attn's wait, but not mid-end or mid-resume.
func TestMoveWords(t *testing.T) {
	for _, tt := range []struct {
		m       Move
		words   string
		callOff bool
	}{
		{Move{State: OperationWaiting, Waits: "its turn to end"}, "into attn: waits for its turn to end", true},
		{Move{State: OperationWaiting}, "into attn: about to begin", true},
		{Move{State: OperationEnding}, "into attn: ending its Claude in your tab", false},
		{Move{State: OperationEnding, Waits: "its turn to end"}, "into attn: ending its Claude in your tab once it can, waits for its turn to end", false},
		{Move{State: OperationEnding, NotExited: true}, "into attn: the Claude attn ended in your tab hasn't exited, so attn starts nothing", true},
		{Move{State: OperationStarting}, "into attn: resuming its conversation in attn's tmux", false},
	} {
		if got := tt.m.Words(HarnessClaude); got != tt.words {
			t.Errorf("%+v: Words = %q, want %q", tt.m, got, tt.words)
		}
		if got := tt.m.CanCallOff(); got != tt.callOff {
			t.Errorf("%+v: CanCallOff = %t, want %t", tt.m, got, tt.callOff)
		}
	}
}

// A move that ends nothing says so wherever it is.
func TestMoveWordsBeside(t *testing.T) {
	for state, want := range map[OperationState]string{
		OperationWaiting:  "into attn: about to begin",
		OperationEnding:   "into attn: opening it in attn's tmux",
		OperationStarting: "into attn: opening it in attn's tmux",
	} {
		if got := (Move{State: state}).Words(HarnessOpenCode); got != want {
			t.Errorf("%s: Words = %q, want %q", state, got, want)
		}
	}
}

// A restart that replaces the harness's shared server says so while it can still be
// called off.
func TestRestartWordsWhatItReplaces(t *testing.T) {
	const besides = "; it restarts OpenCode's server for every session too: turns there pick up again"
	for state, want := range map[OperationState]string{
		OperationWaiting: "on OpenCode 2.6.7, without saving: waits for its turn to end" + besides,
		OperationSaving:  "on OpenCode 2.6.7: saving first, waits for its turn to end" + besides,
	} {
		r := Restart{State: state, Version: "2.6.7", Waits: "its turn to end", Replaces: "2.5.1"}
		if got := r.Words(HarnessOpenCode); got != want {
			t.Errorf("%s: Words = %q, want %q", state, got, want)
		}
	}
}
