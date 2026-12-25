package model

import "testing"

// The board says that it can't see the chief only once that lasts, or where attn
// doesn't know what it did before, and never of an older daemon, which doesn't say
// for how long it has been so.
func TestUnseenOnceItLasts(t *testing.T) {
	desk := func(st State, lost *Lost) Chief { return Chief{Running: true, Desk: &Agent{State: st, Lost: lost}} }
	ended := desk(StateUnknown, &Lost{Long: true})
	ended.Running = false
	for _, tt := range []struct {
		name  string
		chief Chief
		want  bool
	}{
		{"none", Chief{Running: true}, false},
		{"ended", ended, false},
		{"seen", desk(StateNeedsYou, nil), false},
		{"lost sight of just now", desk(StateUnknown, &Lost{Was: StateNeedsYou}), false},
		{"never seen", desk(StateUnknown, &Lost{}), true},
		{"for long", desk(StateUnknown, &Lost{Was: StateNeedsYou, Long: true}), true},
		{"an older daemon's", desk(StateUnknown, nil), false},
	} {
		if got := tt.chief.Unseen(); got != tt.want {
			t.Errorf("%s: unseen %v, want %v", tt.name, got, tt.want)
		}
	}
}

// The chief waits on you while you haven't looked since it came to. That attn lost
// sight of it is news of the desk, but no reply: one you had read stays read, and
// one you hadn't still waits.
func TestTheChiefWaitsOnYou(t *testing.T) {
	desk := func(st State, unread bool, lost *Lost) Chief {
		return Chief{Running: true, Desk: &Agent{State: st, Unread: unread, Lost: lost}}
	}
	for _, tt := range []struct {
		name  string
		chief Chief
		want  bool
	}{
		{"none", Chief{Running: true}, false},
		{"replied", desk(StateNeedsYou, true, nil), true},
		{"read", desk(StateNeedsYou, false, nil), false},
		{"at work, unread", desk(StateRunning, true, nil), false},
		{"replied, lost sight of just now", desk(StateUnknown, true, &Lost{Was: StateNeedsYou, Unread: true}), true},
		{"read, lost sight of just now", desk(StateUnknown, true, &Lost{Was: StateNeedsYou}), false},
		{"replied, unknown for long", desk(StateUnknown, true, &Lost{Was: StateNeedsYou, Unread: true, Long: true}), false},
		{"never seen", desk(StateUnknown, true, &Lost{}), false},
		{"an older daemon's, unknown", desk(StateUnknown, true, nil), false},
	} {
		if got := tt.chief.WaitsOnYou(); got != tt.want {
			t.Errorf("%s: waits %v, want %v", tt.name, got, tt.want)
		}
	}
}
