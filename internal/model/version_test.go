package model

import "testing"

// Versions order as semver; a non-version orders nothing and is behind
// nothing.
func TestCompareVersions(t *testing.T) {
	for _, tt := range []struct {
		a, b  string
		order int
		ok    bool
	}{
		{"2.1.300", "2.1.301", -1, true},
		{"2.1.301", "2.1.301", 0, true},
		{"2.1.301", "2.1.300", 1, true},
		{"2.1.99", "2.1.100", -1, true},
		{"2.9.0", "2.10.0", -1, true},
		{"1.99.99", "2.0.0", -1, true},
		{"2.1.301-beta.1", "2.1.301", -1, true},
		{"2.1.301", "2.1.301-beta.1", 1, true},
		{"2.1.301-beta.2", "2.1.301-beta.10", -1, true},
		{"2.1.301-alpha", "2.1.301-beta", -1, true},
		{"2.1.301-1", "2.1.301-alpha", -1, true},
		{"2.1.301-beta", "2.1.301-beta.1", -1, true},
		{"2.1.301+build.5", "2.1.301", 0, true},
		{"", "2.1.301", 0, false},
		{"2.1", "2.1.301", 0, false},
		{"v2.1.301", "2.1.301", 0, false},
		{"2.1.0301", "2.1.301", 0, false},
		{"2.1.301-", "2.1.301", 0, false},
		{"2.1.301-be ta", "2.1.301", 0, false},
		{"2.1.301", "latest", 0, false},
	} {
		order, ok := CompareVersions(tt.a, tt.b)
		if order != tt.order || ok != tt.ok {
			t.Errorf("CompareVersions(%q, %q) = %d, %v; want %d, %v", tt.a, tt.b, order, ok, tt.order, tt.ok)
		}
		if Behind(tt.a, tt.b) != (tt.ok && tt.order < 0) {
			t.Errorf("Behind(%q, %q) = %v", tt.a, tt.b, Behind(tt.a, tt.b))
		}
	}
	if !IsVersion("2.1.301") || IsVersion("2.1.301.4") || IsVersion("claude") {
		t.Error("IsVersion")
	}
}

func TestRestartWords(t *testing.T) {
	for _, tt := range []struct {
		r    Restart
		want string
	}{
		{Restart{State: OperationWaiting, Save: true, Version: "2.1.301", Waits: "its turn to end"}, "on Claude 2.1.301, saving first: waits for its turn to end"},
		{Restart{State: OperationWaiting, Version: "2.1.301", Waits: "you to answer it"}, "on Claude 2.1.301, without saving: waits for you to answer it"},
		{Restart{State: OperationWaiting, Version: "2.1.301"}, "on Claude 2.1.301, without saving: about to begin"},
		{Restart{State: OperationSaving, Save: true, Version: "2.1.301", Waits: "its save to end"}, "on Claude 2.1.301: saving first, waits for its save to end"},
		{Restart{State: OperationStarting, Save: true, Version: "2.1.301"}, "on Claude 2.1.301: ending its Claude and resuming its conversation"},
	} {
		if got := tt.r.Words(HarnessClaude); got != tt.want {
			t.Errorf("%+v: %q, want %q", tt.r, got, tt.want)
		}
	}
}
