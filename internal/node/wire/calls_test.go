package wire

import (
	"log/slog"
	"maps"
	"slices"
	"testing"
)

// Each call the server answers is marked read or write, so a viewer that
// only reads would be one check on the writes: those that start, end,
// type into, interrupt or stop runs, tell them something, take a hook in or
// acknowledge the log.
func TestReadAndWriteCalls(t *testing.T) {
	writes := map[string]bool{
		"POST start": true, "POST restart": true, "POST end": true, "POST send": true, "POST interrupt": true, "POST stop": true, "POST hint": true,
		"POST status-lines": true, "POST end-idle": true, "POST hook": true, "POST ack": true,
	}
	reads := []string{
		"GET hello", "GET snapshot", "GET watch", "GET process", "GET hosting", "GET server-gone", "GET log",
		"POST refresh", "POST transcript", "POST search", "POST work", "POST facts", "POST spoken", "POST said", "POST left-behind", "POST sign-in", "POST ask-sign-in",
	}
	// A Remote is a node that keeps a log, which is all the server needs.
	s := NewServer(NewRemote(RemoteOptions{Name: "box"}), Hello{}, slog.New(slog.DiscardHandler))
	got := map[string]bool{}
	for _, c := range s.calls {
		if _, twice := got[c.pattern]; twice {
			t.Errorf("%s twice", c.pattern)
		}
		got[c.pattern] = c.write
	}
	want := maps.Clone(writes)
	for _, r := range reads {
		want[r] = false
	}
	for _, pattern := range slices.Sorted(maps.Keys(want)) {
		if write, ok := got[pattern]; !ok || write != want[pattern] {
			t.Errorf("%s: answered %v, a write %v; want a write %v", pattern, ok, write, want[pattern])
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d calls, want %d", len(got), len(want))
	}
}
