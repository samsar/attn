package claude

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// The fixtures in testdata/hooks have the input shape Claude Code 2.1.289
// builds for each event, with made-up values, including the prompt,
// transcript path, tool output and last message, which attn must never
// pass on.

func readHookFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "hooks", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReadHook(t *testing.T) {
	const session = "0b1f6b8e-3c4d-4e5f-8a9b-0c1d2e3f4a5b"
	tests := []struct {
		fixture, event string
		want           model.HookEvent
	}{
		{"SessionStart", HookSessionStart, model.HookEvent{Kind: "clear"}},
		{"UserPromptSubmit", HookUserPromptSubmit, model.HookEvent{PromptHash: model.PromptHash("please read ~/secret-plans.md and summarize")}},
		{"PermissionRequest", HookPermissionRequest, model.HookEvent{Tool: "Bash", Wants: "git push origin main # and then some"}},
		{"PermissionRequest-question", HookPermissionRequest, model.HookEvent{Tool: "AskUserQuestion", Wants: "Which database should the cache use?"}},
		{"PermissionRequest-plan", HookPermissionRequest, model.HookEvent{Tool: "ExitPlanMode"}},
		{"Notification", HookNotification, model.HookEvent{Kind: "permission_prompt"}},
		{"PostToolUse", HookPostToolUse, model.HookEvent{Tool: "Read"}},
		{"PostToolUse-subagent", HookPostToolUse, model.HookEvent{Tool: "Grep", Subagent: true}},
		{"PermissionRequest-subagent", HookPermissionRequest, model.HookEvent{Tool: "WebFetch", Wants: "https://example.com/docs", Subagent: true}},
		{"PostToolUseFailure", HookPostToolUseFailure, model.HookEvent{Tool: "Bash"}},
		{"PreCompact", HookPreCompact, model.HookEvent{Kind: "auto"}},
		{"Stop", HookStop, model.HookEvent{Background: new(0)}},
		{"Stop-background", HookStop, model.HookEvent{Background: new(2)}},
		{"SubagentStop", HookSubagentStop, model.HookEvent{Subagent: true}},
		{"StopFailure", HookStopFailure, model.HookEvent{Kind: "rate_limit"}},
		{"SessionEnd", HookSessionEnd, model.HookEvent{Kind: "prompt_input_exit"}},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			payload := readHookFixture(t, tt.fixture)
			got := ReadHook(tt.event, payload)
			want := tt.want
			want.V, want.Event, want.SessionID = model.HookEventVersion, tt.event, session
			if got.V != want.V || got.Event != want.Event || got.SessionID != want.SessionID || got.Kind != want.Kind ||
				got.Tool != want.Tool || got.Wants != want.Wants || got.Subagent != want.Subagent || !sameCount(got.Background, want.Background) ||
				got.PromptHash != want.PromptHash {
				t.Errorf("ReadHook = %+v, want %+v", got, want)
			}
			// Nothing attn doesn't read leaves the hook; the prompt only as its hash.
			b, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"secret", "someone", "summarize", "Redis", "toolu_", "429", "Push the branch", "a1b2c3d4", "hunter2"} {
				if strings.Contains(string(b), secret) {
					t.Errorf("the event carries %q: %s", secret, b)
				}
			}
		})
	}
}

func sameCount(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// Only a Stop's list of background tasks counts, and only its agents and
// workflows still at work. An older Claude Code without the list, a list
// of another type, or a subagent's end says nothing.
func TestReadHookBackground(t *testing.T) {
	tests := []struct {
		name, event, payload string
		want                 *int
	}{
		{"no list", HookStop, `{"session_id":"s1"}`, nil},
		{"an empty list", HookStop, `{"background_tasks":[]}`, new(0)},
		{"a list of another type", HookStop, `{"background_tasks":{"id":"a1"}}`, nil},
		{"work, and what isn't", HookStop, `{"background_tasks":[{"id":"a1","type":"subagent","status":"running"},` +
			`{"id":"a2","type":"subagent","status":"completed"},{"id":"w1","type":"workflow","status":"pending"},` +
			`{"id":"b1","type":"shell","status":"running"},{"id":"t1","type":"teammate","status":"running"},{"id":"x","type":7}]}`, new(2)},
		{"a subagent's end", HookSubagentStop, `{"agent_id":"a1","background_tasks":[{"id":"a2","type":"subagent","status":"running"}]}`, nil},
		{"another event", HookPostToolUse, `{"agent_id":"a1","background_tasks":[{"id":"a2","type":"subagent","status":"running"}]}`, nil},
	}
	for _, tt := range tests {
		if got := ReadHook(tt.event, []byte(tt.payload)).Background; !sameCount(got, tt.want) {
			t.Errorf("%s: Background = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestReadHookLeniently(t *testing.T) {
	tests := []struct {
		name, payload string
		want          model.HookEvent
	}{
		{"not JSON", "{oops", model.HookEvent{}},
		{"nothing", "", model.HookEvent{}},
		{"a field of another type", `{"session_id":"s1","notification_type":7}`, model.HookEvent{SessionID: "s1"}},
		{"an older StopFailure", `{"session_id":"s1","error_type":"overloaded"}`, model.HookEvent{SessionID: "s1", Kind: "overloaded"}},
		{"control characters", "{\"session_id\":\"s\\u001b[31m1\",\"notification_type\":\"idle_prompt\\n\"}", model.HookEvent{SessionID: "s[31m1", Kind: "idle_prompt"}},
	}
	for _, tt := range tests {
		event := HookNotification
		if strings.Contains(tt.name, "StopFailure") {
			event = HookStopFailure
		}
		got := ReadHook(event, []byte(tt.payload))
		tt.want.V, tt.want.Event = model.HookEventVersion, event
		if got.SessionID != tt.want.SessionID || got.Kind != tt.want.Kind || got.Event != event || got.V != tt.want.V {
			t.Errorf("%s: ReadHook = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// A UserPromptSubmit whose prompt can't be read says so; another mistyped
// field leaves the prompt's hash alone.
func TestReadHookUnreadablePrompt(t *testing.T) {
	for _, tt := range []struct {
		name, payload, want string
	}{
		{"not JSON", "{oops", model.PromptUnreadable},
		{"the prompt not text", `{"session_id":"s1","prompt":7}`, model.PromptUnreadable},
		{"a background task's end", `{"session_id":"s1","prompt":"<task-notification>\n<status>completed</status></task-notification>"}`, model.PromptNotTyped},
		{"another field mistyped", `{"session_id":"s1","prompt":"yes","agent_id":7}`, model.PromptHash("yes")},
	} {
		if got := ReadHook(HookUserPromptSubmit, []byte(tt.payload)); got.PromptHash != tt.want {
			t.Errorf("%s: prompt_hash %q, want %q", tt.name, got.PromptHash, tt.want)
		}
	}
	if got := ReadHook(HookNotification, []byte("{oops")); got.PromptHash != "" {
		t.Errorf("a Notification that doesn't decode: prompt_hash %q", got.PromptHash)
	}
}

// Claude puts tags around a long paste, which is how attn types: the prompt is
// still the words pasted, where they are all of it. Words left typed beside them,
// or another paste, make it another prompt.
func TestReadHookPastedPrompt(t *testing.T) {
	const message = "From your chief of staff: go on with the second part.\n\nKeep the check's purpose.\n\nThen say how to try it."
	pasted := func(id, text string) string {
		return `<pasted_content id="` + id + `">` + "\n" + text + "\n" + `</pasted_content id="` + id + `">`
	}
	quoting := "it reads <pasted_content id=\"4713\">\nwords\n</pasted_content id=\"4713\"> there"
	escaped := "it reads <\\pasted_content id=\"4713\">\nwords\n<\\/pasted_content id=\"4713\"> there"
	for _, tt := range []struct {
		name, typed, prompt string
		same                bool
	}{
		{"as typed", message, message, true},
		{"one paste", message, "\n\n" + pasted("4713", message) + "\n", true},
		{"a paste with nothing around it", message, pasted("4713", message), true},
		{"a paste that quotes the tags", quoting, "\n\n" + pasted("00ab", escaped) + "\n", true},
		{"words that quote the tags", quoting, escaped, true},
		{"another paste", message, "\n\n" + pasted("4713", "something else") + "\n", false},
		{"part of it", message, "\n\n" + pasted("4713", message[:60]) + "\n", false},
		{"words left before it", message, "left typed\n\n\n" + pasted("4713", message) + "\n", false},
		{"words left on its line", message, "left typed " + pasted("4713", message), false},
		{"words after it", message, "\n\n" + pasted("4713", message) + "\n\n\nand this", false},
		{"a paste left before it", message, pasted("00ab", "left") + "\n\n" + pasted("4713", message) + "\n", false},
		{"a paste of the same id before it", message, pasted("4713", "left") + "\n\n" + pasted("4713", message) + "\n", false},
		{"tags that don't match", message, `<pasted_content id="4713">` + "\n" + message + "\n" + `</pasted_content id="00ab">`, false},
	} {
		payload, err := json.Marshal(map[string]string{"session_id": "s1", "prompt": tt.prompt})
		if err != nil {
			t.Fatal(err)
		}
		if got := ReadHook(HookUserPromptSubmit, payload).PromptHash == model.PromptHash(tt.typed); got != tt.same {
			t.Errorf("%s: taken for what was typed: %v, want %v", tt.name, got, tt.same)
		}
	}
}

func TestReadHookCapsWhatItShows(t *testing.T) {
	long := strings.Repeat("x", 1000)
	got := ReadHook(HookPermissionRequest, []byte(`{"tool_name":"Bash","tool_input":{"command":"`+long+`"}}`))
	if n := len([]rune(got.Wants)); n != maxHookWantsRunes {
		t.Errorf("wants is %d runes, want %d", n, maxHookWantsRunes)
	}
	mcp := ReadHook(HookPermissionRequest, []byte(`{"tool_name":"mcp__db__query","tool_input":{"query":"select secrets"}}`))
	if mcp.Wants != "" {
		t.Errorf("an MCP tool's input shows: %q", mcp.Wants)
	}
}

func TestInterpretHook(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	ev := func(event, kind, tool, wants string) model.HookEvent {
		return model.HookEvent{V: 1, ID: "0123456789abcdef", At: at, Event: event, SessionID: "s1", Kind: kind, Tool: tool, Wants: wants}
	}
	inSubagent := func(e model.HookEvent) model.HookEvent {
		e.Subagent = true
		return e
	}
	withBackground := func(e model.HookEvent, n int) model.HookEvent {
		e.Background = new(n)
		return e
	}
	approval := func(tool, wants string) model.Pending {
		return model.Pending{ID: "r-0123456789ab", Kind: model.PendingApproval, Tool: tool, Wants: wants, Since: at}
	}
	tests := []struct {
		name string
		e    model.HookEvent
		want harness.Signal
	}{
		{"a prompt", ev(HookUserPromptSubmit, "", "", ""), harness.Signal{Event: harness.EventPrompt, Activity: model.ActivityRunning, Detail: "busy"}},
		{"a tool done", ev(HookPostToolUse, "", "Read", ""), harness.Signal{Activity: model.ActivityRunning, Detail: "busy", AfterTool: true}},
		{"a tool failed", ev(HookPostToolUseFailure, "", "Bash", ""), harness.Signal{Activity: model.ActivityRunning, Detail: "busy", AfterTool: true}},
		{"a subagent's tool done", inSubagent(ev(HookPostToolUse, "", "Read", "")), harness.Signal{}},
		{"a subagent's tool failed", inSubagent(ev(HookPostToolUseFailure, "", "Bash", "")), harness.Signal{}},
		{"a subagent's approval", inSubagent(ev(HookPermissionRequest, "", "Bash", "git push")), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve Bash: git push", Pending: approval("Bash", "git push"),
		}},
		{"compacting", ev(HookPreCompact, "auto", "", ""), harness.Signal{Event: harness.EventCompact, Activity: model.ActivityRunning, Detail: "compacting"}},
		{"its turn ended", ev(HookStop, "", "", ""), harness.Signal{Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}},
		{"its turn ended, nothing left running", withBackground(ev(HookStop, "", "", ""), 0), harness.Signal{
			Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done",
		}},
		{"its turn ended, background work going on", withBackground(ev(HookStop, "", "", ""), 2), harness.Signal{Event: harness.EventTurnEnd}},
		{"an API error", ev(HookStopFailure, "rate_limit", "", ""), harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: "error: rate limited"}},
		{"an error attn doesn't know", ev(HookStopFailure, "new_kind", "", ""), harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: "error"}},
		{"an approval", ev(HookPermissionRequest, "", "Bash", "git push"), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve Bash: git push", Pending: approval("Bash", "git push"),
		}},
		{"an approval of an MCP tool", ev(HookPermissionRequest, "", "mcp__db__query", ""), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve mcp__db__query", Pending: approval("mcp__db__query", ""),
		}},
		{"a plan", ev(HookPermissionRequest, "", "ExitPlanMode", ""), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve the plan", Pending: approval("ExitPlanMode", ""),
		}},
		{"a question", ev(HookPermissionRequest, "", "AskUserQuestion", "Which one?"), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseQuestion, Detail: "question: Which one?",
			Pending: model.Pending{ID: "r-0123456789ab", Kind: model.PendingQuestion, Tool: "AskUserQuestion", Wants: "Which one?", Since: at},
		}},
		{"a permission prompt", ev(HookNotification, "permission_prompt", "", ""), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "permission prompt", FollowUp: true,
		}},
		{"an idle prompt", ev(HookNotification, "idle_prompt", "", ""), harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}},
		{"an elicitation", ev(HookNotification, "elicitation_dialog", "", ""), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseQuestion, Detail: "input needed", FollowUp: true,
		}},
		{"another notification", ev(HookNotification, "auth_success", "", ""), harness.Signal{}},
		{"a new conversation", ev(HookSessionStart, "clear", "", ""), harness.Signal{Event: harness.EventBegin, Conversation: true}},
		{"/exit", ev(HookSessionEnd, "prompt_input_exit", "", ""), harness.Signal{Exit: model.ExitOnPurpose}},
		{"/logout", ev(HookSessionEnd, "logout", "", ""), harness.Signal{Exit: model.ExitOnPurpose}},
		{"a closed terminal", ev(HookSessionEnd, "other", "", ""), harness.Signal{Exit: model.ExitClosed}},
		{"/clear's end", ev(HookSessionEnd, "clear", "", ""), harness.Signal{}},
		{"a subagent's end", inSubagent(ev(HookSubagentStop, "", "", "")), harness.Signal{Event: harness.EventAgentEnd}},
		{"an event attn doesn't install", ev("SubagentStart", "", "", ""), harness.Signal{}},
	}
	for _, tt := range tests {
		if got := InterpretHook(tt.e); got != tt.want {
			t.Errorf("%s: InterpretHook = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestHookCommands(t *testing.T) {
	for _, h := range Hooks {
		for _, c := range []string{
			HookCommand(h.Event),
			HookCommandAt(h.Event, "/opt/attn/bin/attn"),
			HookCommandAt(h.Event, "/Users/Someone/My Attn/bin/attn"),
			HookCommandAt(h.Event, "/Users/o'brien/attn"),
		} {
			if !IsHookCommand(c) || !ValidHookEvent(h.Event) {
				t.Errorf("%s: %q isn't recognized as attn's", h.Event, c)
			}
		}
	}
	if !IsHookCommand("attn hook Stop") {
		t.Error("an unguarded hook isn't recognized")
	}
	if !IsHookCommand("/bin/attn hook Stop") {
		t.Error("an absolute attn isn't recognized")
	}
	for _, c := range []string{"attn hook", "attn hook Stop --x", "attn hooks Stop", "my-attn hook Stop", "/bin/other hook Stop", "attn hook Stop || true", "'/bin/attn' hook Stop --x"} {
		if IsHookCommand(c) {
			t.Errorf("%q taken for attn's", c)
		}
	}
}

// A path with a space is quoted for the shell, and the shell runs that file
// with the event, not another attn somewhere on PATH.
func TestHookCommandAtQuotesAPathWithSpaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "My Attn")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "attn")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' \"$*\" > \"$0.args\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", HookCommandAt(HookStop, script))
	cmd.Stdin = strings.NewReader("{}")
	if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
		t.Fatalf("hook: %v, %q", err, out)
	}
	got, err := os.ReadFile(script + ".args")
	if err != nil || string(got) != "hook Stop" {
		t.Errorf("the hook ran with %q, %v; want %q", got, err, "hook Stop")
	}
}

// Without attn on PATH, the hook command still exits 0 and prints nothing,
// so Claude shows no failure in the session.
func TestHookCommandWithoutAttn(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", HookCommand(HookStop))
	cmd.Env = []string{"PATH=" + t.TempDir()}
	cmd.Stdin = strings.NewReader("{}")
	if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
		t.Errorf("exit %v, output %q", err, out)
	}
}
