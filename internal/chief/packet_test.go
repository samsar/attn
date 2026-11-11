package chief

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/model"
)

// The packet holds the card with each field's writer, the agent's state,
// events, words and tripwire, then its transcript cut from the start to
// fit, never tool output or notices, all scrubbed and counted.
func TestPacket(t *testing.T) {
	now := time.Date(2026, 10, 20, 15, 0, 0, 0, time.Local)
	last := now.Add(-time.Hour)
	p := parts{
		agent: model.Agent{ID: "a-000000000001", Title: "fix the sync", Activity: model.ActivityNeedsYou, Since: now.Add(-2 * time.Minute),
			Display: model.Display{Label: "needs you"}, Detail: "turn done", Cwd: "/Users/test/projects/sync", Model: "claude-opus-5-5",
			Context: model.ContextOf(90_000, 200_000), Busy: "has 1 shell running", Harness: model.HarnessClaude, Version: "2.1.306"},
		harness: "Claude Code",
		card: model.Card{
			Version:   6,
			Goal:      model.Field[string]{Value: "make sync safe", Written: model.Written{By: model.AuthorYou, Version: 1}},
			Stands:    model.Field[string]{Value: "tests flaky", Written: model.Written{By: model.AuthorChief, Version: 6}},
			Decisions: model.Field[[]string]{Value: []string{"a mutex", "no queue"}, Written: model.Written{By: model.AuthorChief, Version: 5}},
			Title:     model.Field[string]{Value: "fix the sync", Written: model.Written{By: model.AuthorClaude}},
		},
		events: []model.AgentEvent{
			{At: now.Add(-2 * time.Minute), Source: "poll", Summary: "needs you: turn done"},
			{At: now.Add(-30 * time.Minute), Source: "poll", Summary: "running"},
		},
		facts: &model.Facts{
			Prompt: &model.Fact{Text: "the token is GITHUB_TOKEN=ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789 use it", At: now.Add(-40 * time.Minute)},
			Words:  &model.Fact{Text: "TestSync passes now", At: now.Add(-2 * time.Minute)},
			Recap:  &model.Fact{Text: "sync work, nearly done", At: now.Add(-time.Minute)},
			PRs:    &model.Fact{Count: 1, Items: []string{"test/sync#9"}},
		},
		trip:  &Trip{Rule: model.TripRepeatedFailure, Says: "the same tool call failed 3 times in this turn", Lines: []string{"Bash: go test · failed ×3"}},
		since: last, now: now,
	}
	head := p.head()
	records := make([]model.Record, 0, 3*400+1)
	for i := range 400 {
		records = append(records,
			model.Record{ID: fmt.Sprint("p", i), Kind: model.RecordPrompt, At: last.Add(time.Duration(i) * time.Second), Text: fmt.Sprintf("prompt %03d %s", i, strings.Repeat("x", 60))},
			model.Record{ID: fmt.Sprint("t", i), Kind: model.RecordTool, At: last.Add(time.Duration(i) * time.Second),
				Tool: &model.ToolCall{Name: "Read", Input: "sync.go", Result: &model.ToolResult{Lines: 1, Head: []string{"SECRET-OUTPUT"}}}},
			model.Record{ID: fmt.Sprint("n", i), Kind: model.RecordNotice, Notice: model.NoticeOutput, At: last.Add(time.Duration(i) * time.Second), Text: "SECRET-NOTICE"})
	}
	records = append(records, model.Record{ID: "last", Kind: model.RecordText, At: now, Text: "done; AKIA" + "ABCDEFGHIJKLMNOP was in the log"})
	fetch := func(context.Context, string, string) (model.Transcript, error) {
		return model.Transcript{SessionID: "s1", Records: records, End: "end"}, nil
	}
	text, err := agenttext.Read(t.Context(), fetch, agenttext.Cursor{}, transcriptBudget(head), last)
	if err != nil {
		t.Fatal(err)
	}
	pkt, scrubbed := packet(head, text, last)
	if n := utf8.RuneCountInString(pkt); n > packetBudget {
		t.Errorf("the packet is %d characters, past its budget of %d", n, packetBudget)
	}
	if scrubbed != 2 {
		t.Errorf("scrubbed %d, want the token and the key", scrubbed)
	}
	for _, leaked := range []string{"SECRET-OUTPUT", "SECRET-NOTICE", "ghp_", "AKIA"} {
		if strings.Contains(pkt, leaked) {
			t.Errorf("the packet holds %q", leaked)
		}
	}
	order := []string{
		"# Its card, version 6",
		"- goal (you, version 1, the person's: stays as they wrote it): make sync safe",
		"- where it stands (chief, version 6): tests flaky",
		"- decisions (chief, version 5):\n  - a mutex\n  - no queue",
		"- how it's going: none",
		"# The agent",
		"- status: needs you (turn done), since",
		"- it needs the person now",
		"- harness: Claude Code 2.1.306",
		"- context: 45% full",
		"- background work: it has 1 shell running",
		"# Its events since " + clock(last) + ", the newest last\n- " + clock(now.Add(-30*time.Minute)) + " poll: running\n- " + clock(now.Add(-2*time.Minute)) + " poll: needs you: turn done",
		"# Its own words",
		"- the person's last prompt (" + clock(now.Add(-40*time.Minute)) + "): the token is GITHUB_TOKEN=[removed] use it",
		"- its recap (" + clock(now.Add(-time.Minute)) + "): sync work, nearly done",
		"- pull requests it linked since: test/sync#9",
		"# A tripwire fired during its turn: the same tool call failed 3 times in this turn\n- Bash: go test · failed ×3",
		"# Its transcript since " + clock(last),
		"[tool] Read: sync.go\n[agent] done; [removed] was in the log\n",
	}
	at := 0
	for _, want := range order {
		i := strings.Index(pkt[at:], want)
		if i < 0 {
			t.Fatalf("the packet lacks %q after where it was:\n%s", want, pkt[at:min(len(pkt), at+2000)])
		}
		at += i + len(want)
	}
	if strings.Contains(pkt, "prompt 000") {
		t.Error("the transcript kept its start, not its end")
	}
}

// A head at its fullest, every card field at its bound, stays within its
// budget and leaves the transcript room: the newest events that fit, the
// older counted, and link URLs cut.
func TestPacketHeadAtItsFullest(t *testing.T) {
	now := time.Date(2026, 10, 20, 15, 0, 0, 0, time.Local)
	text := func(n int) model.Field[string] {
		return model.Field[string]{Value: strings.Repeat("w", n), By: model.AuthorChief, Version: 99}
	}
	card := model.Card{Version: 99, Title: text(200), Goal: text(1000), DoneWhen: text(1000), Stands: text(200), NextStep: text(1000), Needs: text(1000),
		Health: model.Field[model.HealthLine]{Value: model.HealthLine{Verdict: model.VerdictWatch, Why: strings.Repeat("h", 200)}}}
	for range 20 {
		card.Decisions.Value = append(card.Decisions.Value, strings.Repeat("d", 300))
		card.Links.Value = append(card.Links.Value, model.Link{Label: strings.Repeat("l", 200), URL: "https://example.com/" + strings.Repeat("u", 1980)})
	}
	events := make([]model.AgentEvent, 0, 60)
	for i := range 60 {
		events = append(events, model.AgentEvent{At: now.Add(-time.Duration(i) * time.Minute), Source: "poll", Summary: fmt.Sprintf("event %02d %s", i, strings.Repeat("e", 200))})
	}
	words := &model.Fact{Text: strings.Repeat("s", 3000), At: now}
	p := parts{
		agent: model.Agent{ID: "a-000000000001", Title: strings.Repeat("t", 200), Activity: model.ActivityRunning, Since: now, Cwd: "/Users/test/" + strings.Repeat("f", 200)},
		card:  card, events: events, now: now, since: now.Add(-time.Hour),
		facts: &model.Facts{Prompt: words, Words: words, Recap: words, PRs: &model.Fact{Count: 3, Items: []string{"a/b#1", "a/b#2", "a/b#3"}}},
		trip:  &Trip{Rule: model.TripEditsFailingTests, Says: "sync.go edited 6 times while a test command failed 2 times", Lines: []string{strings.Repeat("x", 300), strings.Repeat("y", 300)}},
	}
	head := p.head()
	if n := utf8.RuneCountInString(head); n > headBudget {
		t.Errorf("the head is %d characters, past its budget of %d", n, headBudget)
	}
	if room := transcriptBudget(head); room < packetBudget-headBudget-200 {
		t.Errorf("the transcript's room is %d characters", room)
	}
	if !strings.Contains(head, "event 00 ") || strings.Contains(head, "event 59 ") || !strings.Contains(head, " older, left out\n") {
		t.Error("the events: want the newest kept, the oldest left out and counted")
	}
	if strings.Contains(head, strings.Repeat("u", linkURLRunes)) {
		t.Error("a link's URL whole")
	}
}

// An OpenCode agent's packet names its harness, omits recap and pull
// requests, which OpenCode doesn't record, and holds no tool output, so a
// planted secret never appears.
func TestPacketOfAnOpenCodeAgent(t *testing.T) {
	now := time.Date(2026, 10, 21, 15, 0, 0, 0, time.Local)
	p := parts{
		agent: model.Agent{ID: "a-000000000002", Title: "fix the lexer", Activity: model.ActivityRunning, Since: now, Cwd: "/Users/test/projects/lexer",
			Display: model.Display{Label: "running"}, Harness: model.HarnessOpenCode, Version: "2.1.2", Model: "opencode/fake-model-1"},
		harness: "OpenCode",
		facts: &model.Facts{Prompt: &model.Fact{Text: "fix the lexer", At: now}, Words: &model.Fact{Text: "on it", At: now},
			Commits: model.Fact{Count: 1, Items: []string{"feat: the lexer"}}},
		now: now,
	}
	records := []model.Record{
		{ID: "8.0", Kind: model.RecordPrompt, At: now, Text: "fix the lexer"},
		{ID: "12.3", Kind: model.RecordTool, At: now, Tool: &model.ToolCall{Name: "shell", Input: "go test ./lexer",
			Result: &model.ToolResult{Error: true, Lines: 2, Head: []string{"PLANTED-tool-output", "FAIL"}}}},
		{ID: "12.4", Kind: model.RecordText, At: now, Text: "on it"},
	}
	fetch := func(context.Context, string, string) (model.Transcript, error) {
		return model.Transcript{SessionID: "ses_fake", Records: records, End: "12.5.0"}, nil
	}
	head := p.head()
	text, err := agenttext.Read(t.Context(), fetch, agenttext.Cursor{}, transcriptBudget(head), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	pkt, _ := packet(head, text, time.Time{})
	for _, want := range []string{"- harness: OpenCode 2.1.2\n", "[user] fix the lexer\n[tool] shell: go test ./lexer · failed\n[agent] on it\n"} {
		if !strings.Contains(pkt, want) {
			t.Errorf("the packet lacks %q:\n%s", want, pkt)
		}
	}
	for _, never := range []string{"PLANTED", "its recap", "pull requests"} {
		if strings.Contains(pkt, never) {
			t.Errorf("the packet holds %q:\n%s", never, pkt)
		}
	}
}
