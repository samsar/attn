package node

import (
	"encoding/json"
	"testing"
	"time"
)

// A process's run key reads back as its pid and start, to the
// microsecond; nothing else reads as one.
func TestProcessKey(t *testing.T) {
	start := time.Date(2026, 10, 16, 9, 30, 0, 123456789, time.UTC)
	key := ProcessKey(4242, start)
	if key != "pid:4242:1792143000123456" {
		t.Errorf("ProcessKey = %q", key)
	}
	pid, got, ok := ParseProcessKey(key)
	if !ok || pid != 4242 || !got.Equal(start.Truncate(time.Microsecond)) {
		t.Errorf("ParseProcessKey(%q) = %d, %v, %v", key, pid, got, ok)
	}
	for _, other := range []string{"bg:7c0ffee1", "pid:4242", "pid:0:1", "pid:-1:1", "pid:x:1", "pid:1:x", "4242:1", ""} {
		if _, _, ok := ParseProcessKey(other); ok {
			t.Errorf("ParseProcessKey(%q) took it for a process's", other)
		}
	}
}

// A node's health of a harness it doesn't run is zero.
func TestHealthHarness(t *testing.T) {
	h := Health{Interval: time.Second, Harnesses: []HarnessHealth{{Harness: "claude", Path: "/opt/test/claude"}, {Harness: "other", Stale: true}}}
	if got := h.Harness("other"); !got.Stale || got.Path != "" {
		t.Errorf("Harness(other) = %+v", got)
	}
	if got := h.Harness("none"); got != (HarnessHealth{}) {
		t.Errorf("Harness(none) = %+v, want zero", got)
	}
}

// A host's node on an earlier attn hears of a run what it always did: what a
// later one added is sent only where it says something.
func TestRunSpecOnTheWire(t *testing.T) {
	b, err := json.Marshal(RunSpec{ID: "r-1", Harness: "claude", Dir: "/p"})
	if want := `{"ID":"r-1","Harness":"claude","Dir":"/p","Args":null,"Env":null,"Resume":"","Begin":""}`; err != nil || string(b) != want {
		t.Errorf("%s, %v; want %s", b, err, want)
	}
	b, err = json.Marshal(RunSpec{ID: "r-1", Prompt: "fix the parser"})
	if err != nil {
		t.Fatal(err)
	}
	var got RunSpec
	if err := json.Unmarshal(b, &got); err != nil || got.Prompt != "fix the parser" {
		t.Errorf("read back %+v, %v", got, err)
	}
}
