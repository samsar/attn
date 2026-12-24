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
