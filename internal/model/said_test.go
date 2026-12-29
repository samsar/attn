package model

import "testing"

// What is searched names the host where there is one, and what a search may have
// missed is said of each host.
func TestSearchedOnHosts(t *testing.T) {
	ready := SearchHost{Host: "devbox", State: SearchReady}
	for _, tt := range []struct {
		name           string
		hosts          []SearchHost
		searched, note string
	}{
		{"none", nil, "every conversation", ""},
		{"one", []SearchHost{ready}, "every conversation, on devbox too", ""},
		{"some unread", []SearchHost{ready, {Host: "nap", State: SearchBuilding, Why: "attn isn't connected to it"}, {Host: "new", State: SearchBuilding}, {Host: "old", State: SearchFailed, Why: "it is too old"}},
			"every conversation, on your hosts too",
			"not every conversation on nap is searched yet: attn isn't connected to it; not every conversation on new is searched yet: attn is still reading them; what is said on old isn't searched: it is too old"},
	} {
		s := SearchStatus{State: SearchReady, Hosts: tt.hosts}
		if got := (&Status{Search: &s}).Searched(); got != tt.searched {
			t.Errorf("%s: searched %q", tt.name, got)
		}
		if got := s.Note(); got != tt.note {
			t.Errorf("%s: note %q", tt.name, got)
		}
	}
	off := SearchStatus{State: SearchTurnedOff, Hosts: []SearchHost{{Host: "nap", State: SearchBuilding}}}
	if got := off.Note(); got != "conversations aren't searched: config.yaml says search: off" {
		t.Errorf("off: %q", got)
	}
}
