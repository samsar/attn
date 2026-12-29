package antigravity

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func (s shelf) facts(id string, since time.Time) model.Facts {
	s.t.Helper()
	got, err := s.Facts(context.Background(), node.FactsQuery{SessionID: id, Cwd: "/work", Since: since})
	if err != nil {
		s.t.Fatal(err)
	}
	return got
}

// The facts of a conversation are its last prompt and words, and what it did
// since the time asked for. Of the steps taken back there are none.
func TestFactsOfTheFixtures(t *testing.T) {
	at := func(clock string) time.Time {
		t.Helper()
		got, err := time.Parse(time.RFC3339, "2026-12-24T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, tt := range []struct {
		name          string
		since         time.Time
		prompt, words string
		calls         int
		partial       bool
	}{
		{"background-and-subagent", time.Time{}, "Do this without waiting", "The background `sleep 40` task finished", 4, false},
		// Asked while a command waited for a yes, which began before that.
		{"background-and-subagent", at("04:32:40"), "Do this without waiting", "The background `sleep 40` task finished", 3, false},
		{"background-and-subagent", at("04:34:00"), "Do this without waiting", "The background `sleep 40` task finished", 2, false},
		{"background-and-subagent", at("05:00:00"), "Do this without waiting", "The background `sleep 40` task finished", 0, false},
		{"question-approvals-canceled", at("04:56:00"), "Run the shell command `touch f4.txt`.", "one\ntwo", 1, false},
		{"rewind-or-compaction", time.Time{}, "Count from 1 to 400", "", 2, true},
		{"rewind-or-compaction", at("04:43:00"), "Count from 1 to 400", "", 0, false},
	} {
		t.Run(fmt.Sprintf("%s since %s", tt.name, tt.since.Format(time.TimeOnly)), func(t *testing.T) {
			s := newShelf(t)
			s.put(convA, fixture(t, tt.name))
			got := s.facts(convA, tt.since)
			if got.First == nil || got.Prompt != nil && got.First.At.After(got.Prompt.At) {
				t.Errorf("first prompt %+v, prompt %+v", got.First, got.Prompt)
			}
			if got.Prompt == nil || !strings.HasPrefix(got.Prompt.Text, tt.prompt) {
				t.Errorf("prompt %+v", got.Prompt)
			}
			if tt.words == "" != (got.Words == nil) || got.Words != nil && !strings.HasPrefix(got.Words.Text, tt.words) {
				t.Errorf("words %+v", got.Words)
			}
			if got.ToolCalls.Count != tt.calls || got.Partial != tt.partial || got.Missing || got.PRs != nil || got.Files.Count+got.Commits.Count != 0 {
				t.Errorf("%+v", got)
			}
		})
	}
	if got := newShelf(t).facts(convA, time.Time{}); !got.Missing {
		t.Errorf("without a transcript: %+v", got)
	}
}

// The first prompt stands beside the last, and an answer longer than a fact holds
// is cut and keeps its last paragraph.
func TestFactsOfALongAnswer(t *testing.T) {
	s := newShelf(t)
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+stepLine(1, lineReply, "DONE", "first")+stepLine(2, linePrompt, "DONE", "go on")+
		stepLine(3, lineReply, "DONE", strings.Repeat("what I did ", 800)+"\n\nShall I push it?"))
	got := s.facts(convA, time.Time{})
	if got.First == nil || got.First.Text != "go" || got.Prompt == nil || got.Prompt.Text != "go on" {
		t.Errorf("first %+v, prompt %+v", got.First, got.Prompt)
	}
	if w := got.Words; w == nil || !w.Cut || w.End != "Shall I push it?" || strings.Contains(w.Text, "push") {
		t.Errorf("words %+v", w)
	}
}

// A call counts by when it ended: one that did since you looked is news, though
// its reply began before, and one that did before isn't.
func TestCallsOfAReplyFromBefore(t *testing.T) {
	s := newShelf(t)
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+stepLine(1, lineReply, "DONE", "first")+
		stepLine(2, lineReply, "DONE", "", "tool_calls", calls("one", "two", "three"))+
		stepLine(3, lineResult, "DONE", "of one")+stepLine(4, lineResult, "DONE", "of two")+stepLine(5, lineResult, "DONE", "of three"))
	for second, want := range map[int]int{1: 3, 3: 3, 4: 2, 5: 1, 6: 0} {
		since := time.Date(2026, 12, 24, 9, 0, second, 0, time.UTC)
		if got := s.facts(convA, since); got.ToolCalls.Count != want || got.Partial {
			t.Errorf("since second %d: %d calls, partial %v; want %d", second, got.ToolCalls.Count, got.Partial, want)
		}
	}

	// So it does with a prompt that arrived between the results.
	s.put(convB, stepLine(0, linePrompt, "DONE", "go")+stepLine(1, lineReply, "DONE", "", "tool_calls", calls("one", "two"))+
		stepLine(2, lineResult, "DONE", "of one")+stepLine(4, linePrompt, "DONE", "wait")+stepLine(3, lineResult, "DONE", "of two")+stepLine(5, lineReply, "DONE", "so"))
	if got := s.facts(convB, time.Date(2026, 12, 24, 9, 0, 3, 0, time.UTC)); got.ToolCalls.Count != 1 {
		t.Errorf("with a prompt between: %d calls, want 1", got.ToolCalls.Count)
	}
}

// A result is dated as its call began, which can be long before you said yes to
// it. When it ended is in its text; one too long to read goes by its reply.
func TestACommitYouAllowedSinceYouLooked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		clock := func(second int) time.Time { return time.Date(2026, 12, 24, 9, 0, second, 0, time.UTC) }
		commit := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T09:00:01Z","content":"so","tool_calls":[{"name":"run_command","args":{"CommandLine":"git commit -m 'fix: it'"}}]}` + "\n"
		s.put(convA, stepLine(0, linePrompt, "DONE", "go")+commit+
			stepLine(2, lineResult, "DONE", "Created At: 2026-12-24T04:00:02-05:00\nCompleted At: 2026-12-24T04:00:30-05:00\nCommand exited with code 0.\n", "exit_code", 0))
		for second, want := range map[int]int{10: 1, 30: 1, 31: 0} {
			got := s.facts(convA, clock(second))
			if got.ToolCalls.Count != want || got.Commits.Count != want || want > 0 && !got.Commits.At.Equal(clock(30)) {
				t.Errorf("since second %d: %d calls, commits %+v; want %d, at 30", second, got.ToolCalls.Count, got.Commits, want)
			}
		}

		s.put(convB, stepLine(0, linePrompt, "DONE", "go")+stepLine(1, lineReply, "DONE", "so", "tool_calls", calls("one"))+
			stepLine(2, lineResult, "DONE", strings.Repeat("x", maxLine)))
		for second, want := range map[int]int{1: 1, 2: 0} {
			if got := s.facts(convB, clock(second)); got.ToolCalls.Count != want {
				t.Errorf("one too long to read, since second %d: %d calls, want %d", second, got.ToolCalls.Count, want)
			}
		}
	})
}

// What agy's own tools for files wrote counts, a file once.
func TestTheFilesOfTheFixture(t *testing.T) {
	s := newShelf(t)
	s.put(convMain, fixture(t, "blocked-and-killed"))
	got, err := s.Facts(t.Context(), node.FactsQuery{SessionID: convMain, Cwd: "/Users/you/agy-home/work"})
	if err != nil {
		t.Fatal(err)
	}
	if got.ToolCalls.Count != 6 || got.Files.Count != 1 || fmt.Sprint(got.Files.Items) != "[a.txt]" || got.Commits.Count != 0 {
		t.Errorf("%+v", got)
	}
	if got.Prompt == nil || !strings.HasPrefix(got.Prompt.Text, "Run `sleep 5`") || got.Words == nil || got.Words.Text != "Done." {
		t.Errorf("prompt %+v, words %+v", got.Prompt, got.Words)
	}
}

// Files changed and commits made count where the call worked, a file once.
func TestWhatAConversationDid(t *testing.T) {
	made := func(step int, tool, args, status string, more ...any) string {
		name := fmt.Sprintf(`"tool_calls":[{"name":%q,"args":%s}]`, tool, args)
		reply := strings.TrimSuffix(stepLine(step, lineReply, "DONE", ""), "}\n") + "," + name + "}\n"
		return reply + stepLine(step+1, lineResult, status, "x", more...)
	}
	s := newShelf(t)
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+
		made(1, "write_file", `{"Path":"/work/a.go"}`, "DONE")+
		made(3, "edit_file", `{"Path":"/work/a.go"}`, "DONE")+
		made(5, "edit_file", `{"Path":"/else/b.go"}`, "DONE")+
		made(7, "edit_file", `{"Path":"/work/refused.go"}`, "ERROR")+
		made(9, "read_file", `{"Path":"/work/read.go"}`, "DONE")+
		made(11, "run_command", `{"CommandLine":"git commit -m 'fix: it'"}`, "DONE", "exit_code", 0)+
		made(13, "run_command", `{"CommandLine":"git commit -m 'fix: not this'"}`, "DONE", "exit_code", 1)+
		made(15, "run_command", `{"CommandLine":"git commit -m 'fix: canceled'"}`, "CANCELED"))
	got := s.facts(convA, time.Time{})
	if got.ToolCalls.Count != 8 || got.Files.Count != 2 || fmt.Sprint(got.Files.Items) != "[/else/b.go a.go]" ||
		got.Commits.Count != 1 || fmt.Sprint(got.Commits.Items) != "[fix: it]" {
		t.Errorf("%+v", got)
	}
}
