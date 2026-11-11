package model

import (
	"testing"
	"time"
)

// Work runs to now while running and to its end once ended; "–" when its
// start, or an ended item's end, is unknown.
func TestWorkRan(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	began := now.Add(-12 * time.Minute)
	for _, c := range []struct {
		name string
		it   WorkItem
		want string
	}{
		{"running", WorkItem{Status: WorkRunning, StartedAt: began}, "12m"},
		{"waiting on you", WorkItem{Status: WorkNeedsYou, StartedAt: began}, "12m"},
		{"finished", WorkItem{Status: WorkFinished, StartedAt: began, EndedAt: began.Add(2 * time.Minute)}, "2m"},
		{"finished, when not known", WorkItem{Status: WorkFinished, StartedAt: began}, "–"},
		{"unknown", WorkItem{Status: WorkUnknown, StartedAt: began}, "–"},
		{"begun when not known", WorkItem{Status: WorkRunning}, "–"},
		{"ended before it began, as clocks say", WorkItem{Status: WorkStopped, StartedAt: began, EndedAt: began.Add(-time.Second)}, "0s"},
	} {
		if got := c.it.RanWords(now); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Only running work counts, workflow agents under their workflow.
func TestWorkCountsWords(t *testing.T) {
	items := []WorkItem{
		{Kind: WorkSubagent, Status: WorkRunning},
		{Kind: WorkSubagent, Status: WorkRunning},
		{Kind: WorkSubagent, Status: WorkFinished},
		{Kind: WorkWorkflow, Status: WorkRunning},
		{Kind: WorkWorkflowAgent, Status: WorkRunning},
		{Kind: WorkShell, Status: WorkUnknown},
		{Kind: WorkJob, Status: WorkRunning},
	}
	if got := CountRunning(items).Words(); got != "2 subagents · 1 workflow · 1 job" {
		t.Errorf("words %q", got)
	}
	if got := CountRunning(nil).Words(); got != "" {
		t.Errorf("nothing running: %q", got)
	}
}
