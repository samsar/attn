package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// The job state fixture (testdata/jobs/state-2.1.304.json) is a session
// handed to Claude's background host and not yet sent a prompt, with an
// environment value nothing may pass on.
const (
	fixtureNeeds = `"needs": "send a prompt to start"`
	fakeSecret   = "fake-provider-secret-0f1e2d3c"
	// blockedJob lists the job as blocked with no reason named, as 2.1.304
	// lists a handed-over session.
	blockedJob = `[{"pid": 2101, "id": "5f3e9a1c", "cwd": "/Users/test/projects/alpha", "kind": "background",
		"sessionId": "5f3e9a1c-0000-4000-8000-000000002101", "name": "alpha-fork-a1", "status": "idle", "state": "blocked"}]`
)

func jobStateFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "jobs", "state-2.1.304.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (h *rig) jobState() string {
	return filepath.Join(h.configDir, "jobs", "5f3e9a1c", "state.json")
}

func (h *rig) writeJobState(s string) {
	h.t.Helper()
	writeFile(h.t, h.jobState(), s)
}

// A blocked job with no reason named needs what its state says: a
// handed-over session not yet prompted is turn done, an API error an
// error, anything else Claude's question. A missing, partial or stale state
// says nothing, and none of the state's environment reaches a run or log.
func TestObserveBlockedJobNeeds(t *testing.T) {
	whole := jobStateFixture(t)
	question := func(detail string) mapped {
		return mapped{parkedJob, model.ActivityNeedsYou, model.BecauseQuestion, detail}
	}
	unknown := question("waiting for you")
	tests := []struct {
		name  string
		state func(h *rig)
		want  mapped
	}{
		{"handed over, not yet sent a prompt", func(h *rig) { h.writeJobState(whole) },
			mapped{parkedJob, model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"}},
		{"Claude's question", func(h *rig) {
			h.writeJobState(strings.Replace(whole, fixtureNeeds, `"needs": "Should I open the\u001b[2J pull request now?"`, 1))
		}, question("Should I open the[2J pull request now?")},
		{"Claude's words, long", func(h *rig) {
			h.writeJobState(strings.Replace(whole, fixtureNeeds, `"needs": "`+strings.Repeat("w", 300)+`"`, 1))
		}, question(strings.Repeat("w", maxDetailRunes-1) + "…")},
		{"an API error", func(h *rig) {
			h.writeJobState(strings.Replace(whole, fixtureNeeds, `"needs": "rate limited — wait and retry"`, 1))
		}, mapped{parkedJob, model.ActivityNeedsYou, model.BecauseError, "rate limited — wait and retry"}},
		{"no state", func(*rig) {}, unknown},
		{"its state empty", func(h *rig) { h.writeJobState("") }, unknown},
		{"its state half-written", func(h *rig) { h.writeJobState(whole[:len(whole)/2]) }, unknown},
		{"its state too large", func(h *rig) {
			h.writeJobState(strings.Replace(whole, `"output": null`, `"output": "`+strings.Repeat("o", maxJobStateBytes)+`"`, 1))
		}, unknown},
		{"its state unreadable", func(h *rig) {
			h.writeJobState(whole)
			if err := os.Chmod(h.jobState(), 0o000); err != nil {
				h.t.Fatal(err)
			}
		}, unknown},
		{"its state no file", func(h *rig) {
			if err := os.MkdirAll(h.jobState(), 0o700); err != nil {
				h.t.Fatal(err)
			}
		}, unknown},
		{"its needs not a string", func(h *rig) { h.writeJobState(strings.Replace(whole, fixtureNeeds, `"needs": 3`, 1)) }, unknown},
		{"its needs gone", func(h *rig) { h.writeJobState(strings.Replace(whole, fixtureNeeds+",", "", 1)) }, unknown},
		{"moved on since it was listed", func(h *rig) {
			h.writeJobState(strings.Replace(whole, `"tempo": "blocked"`, `"tempo": "active"`, 1))
		}, unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs strings.Builder
			h := newHarness(t, debugLog(&logs))
			h.output = []byte(blockedJob)
			tt.state(h)
			obs := h.observe()
			if got := mappedRuns(obs.Runs); len(got) != 1 || got[0] != tt.want {
				t.Errorf("runs %v, want [%v]", got, tt.want)
			}
			if out := logs.String(); strings.Contains(out, fakeSecret) || strings.Contains(out, h.configDir) {
				t.Errorf("the log names the state's environment or its path:\n%s", out)
			}
			if strings.Contains(obs.Runs[0].Detail, fakeSecret) {
				t.Errorf("the run's detail is %q", obs.Runs[0].Detail)
			}
		})
	}
}

// A job's state is read only when the job is listed as blocked with no
// reason named; one blocked on a named dialog, or working, is mapped from
// the listing without opening its state.
func TestObserveReadsJobStateOnlyWhenBlocked(t *testing.T) {
	for _, listed := range []string{
		strings.Replace(blockedJob, `"status": "idle"`, `"status": "waiting", "waitingFor": "dialog open"`, 1),
		strings.Replace(blockedJob, `"state": "blocked"`, `"state": "working"`, 1),
	} {
		var logs strings.Builder
		h := newHarness(t, debugLog(&logs))
		h.output = []byte(listed)
		h.writeJobState(jobStateFixture(t))
		if err := os.Chmod(h.jobState(), 0o000); err != nil {
			t.Fatal(err)
		}
		h.observe()
		if strings.Contains(logs.String(), "job state unreadable") {
			t.Errorf("listed %s, the job's state was opened:\n%s", listed, logs.String())
		}
	}
}

// A job's state is reread only when its size or modification time
// changes: a change that keeps both isn't seen.
func TestObserveRereadsJobStateOnlyChanged(t *testing.T) {
	h := newHarness(t, nil)
	h.output = []byte(blockedJob)
	whole := jobStateFixture(t)
	h.writeJobState(whole)
	info, err := os.Stat(h.jobState())
	if err != nil {
		t.Fatal(err)
	}
	needs := func() string { return h.observe().Runs[0].Detail }
	if got := needs(); got != "turn done" {
		t.Fatalf("detail %q, want turn done", got)
	}

	// Same size and time: not reread.
	sameSize := strings.Replace(whole, fixtureNeeds, `"needs": "Should I merge it now?"`, 1)
	if len(sameSize) != len(whole) {
		t.Fatalf("the rewrite is %d bytes, not %d", len(sameSize), len(whole))
	}
	h.writeJobState(sameSize)
	h.touch(h.jobState(), info.ModTime())
	if got := needs(); got != "turn done" {
		t.Errorf("unchanged, the state was read again: detail %q", got)
	}
	// Later time: reread.
	h.touch(h.jobState(), info.ModTime().Add(time.Second))
	if got := needs(); got != "Should I merge it now?" {
		t.Errorf("dated later, detail %q", got)
	}
	// Another size, same time: reread.
	h.writeJobState(strings.Replace(whole, fixtureNeeds, `"needs": "Which branch?"`, 1))
	h.touch(h.jobState(), info.ModTime().Add(time.Second))
	if got := needs(); got != "Which branch?" {
		t.Errorf("another size, detail %q", got)
	}
	// Half-written: unknown; whole again, it is reread.
	h.writeJobState(whole[:len(whole)/2])
	if got := needs(); got != "waiting for you" {
		t.Errorf("half-written, detail %q", got)
	}
	h.writeJobState(strings.Replace(whole, fixtureNeeds, `"needs": "Which branch?"`, 1))
	h.touch(h.jobState(), info.ModTime().Add(time.Second))
	if got := needs(); got != "Which branch?" {
		t.Errorf("whole again, detail %q", got)
	}
}
