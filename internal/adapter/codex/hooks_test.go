package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

func readHook(t *testing.T, payload, reviewer string) model.HookEvent {
	t.Helper()
	e, ok := ReadHook([]byte(payload), func(string) string { return reviewer })
	if !ok {
		t.Fatalf("not a hook of Codex's: %s", payload)
	}
	return e
}

// Every recorded payload, by what it says of its session.
func TestRecordedHooks(t *testing.T) {
	const command = "curl -sI https://fake.example"
	want := map[string]string{
		"Interrupt":                "turn_end needs_you turn_done turn done · interrupted settles-thread",
		"PermissionRequest-bash":   `needs_you approval approve Bash: ` + command + ` [approval Bash "` + command + `"] held`,
		"PostCompact-manual":       "turn_end needs_you turn_done turn done settles-thread",
		"PreCompact-manual":        "compact running compacting",
		"SessionEnd":               "",
		"SessionStart-resume":      "begin conversation",
		"SessionStart-startup":     "begin conversation",
		"Stop":                     "turn_end needs_you turn_done turn done settles-thread",
		"SubagentStart":            "",
		"SubagentStop":             "agent_end settles-thread",
		"UserPromptSubmit":         "prompt running busy",
		"UserPromptSubmit-child":   "",
		"PreToolUse-bash":          "",
		"PreToolUse-bash-child":    "",
		"PreToolUse-mcp":           "",
		"PreToolUse-spawn_agent":   "",
		"PostToolUse-bash":         "settles-call",
		"PostToolUse-bash-child":   "settles-call",
		"PostToolUse-mcp":          "settles-call",
		"PostToolUse-spawn_agent":  "settles-call",
		"PreModelRequest-sampling": "running busy settles-asked",

		"SessionStart-startup-never":                       "begin conversation",
		"PreToolUse-request_user_input":                    `needs_you question question: fake question 166 [question request_user_input "fake question 166"] held`,
		"PostToolUse-request_user_input":                   "settles-call",
		"PreModelRequest-foreground_compaction":            "running busy settles-asked",
		"PreModelRequest-sampling-child":                   "settles-asked",
		"PostModelRequest-foreground_compaction-completed": "",
		"PostModelRequest-sampling-cancelled":              "",
		"PostModelRequest-sampling-completed":              "",
		"PostModelRequest-sampling-completed-child":        "",
		"PostModelRequest-sampling-failed":                 "",
	}
	files, err := filepath.Glob("testdata/hooks-0.180.0/*.json")
	if err != nil || len(files) != len(want) {
		t.Fatalf("%d recorded hooks, %d expected, %v", len(files), len(want), err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		e := readHook(t, string(b), ReviewerYou)
		seen[e.Event] = true
		if e.V != model.HookEventVersion || e.Harness != ID || !strings.HasPrefix(name, e.Event) || !threadID.MatchString(e.SessionID) {
			t.Errorf("%s: %+v", name, e)
		}
		// SubagentStop fires in the root, naming the subagent that stopped.
		child := strings.HasSuffix(name, "-child") || strings.HasPrefix(name, "Subagent")
		if e.Subagent != child || threadID.MatchString(e.Agent) != child {
			t.Errorf("%s: subagent = %v, %q", name, e.Subagent, e.Agent)
		}
		if got := said(Interpret(e)); got != want[name] {
			t.Errorf("%s: %q, want %q", name, got, want[name])
		}
	}
	for _, event := range HookEvents {
		if !seen[event] {
			t.Errorf("no recorded %s", event)
		}
	}
}

func TestReadHookKeepsLittle(t *testing.T) {
	const session = `"session_id":"` + turnsThread + `"`
	e := readHook(t, `{"hook_event_name":"UserPromptSubmit",`+session+`,"prompt":"fake prompt"}`, "")
	if e.PromptHash != model.PromptHash("fake prompt") {
		t.Errorf("prompt hash = %q", e.PromptHash)
	}
	e = readHook(t, `{"hook_event_name":"UserPromptSubmit","agent_id":"a",`+session+`,"prompt":"fake prompt"}`, "")
	if e.PromptHash != "" || !e.Subagent {
		t.Errorf("a subagent's prompt: %+v", e)
	}
	e = readHook(t, `{"hook_event_name":"PermissionRequest",`+session+`,"tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch PLANTED"}}`, ReviewerYou)
	if e.Wants != "" || said(Interpret(e)) != `needs_you approval approve apply_patch [approval apply_patch ""] held` {
		t.Errorf("a patch: %+v, %q", e, said(Interpret(e)))
	}
	e = readHook(t, `{"hook_event_name":"PreToolUse",`+session+`,"tool_name":"mcp__x__y","tool_input":["an array"]}`, "")
	if e.Tool != "mcp__x__y" || e.Wants != "" {
		t.Errorf("input of another shape: %+v", e)
	}
	e = readHook(t, `{"hook_event_name":"PreToolUse",`+session+`,"tool_name":"Bash","tool_input":{"command":"a\u001b[31m\nb`+strings.Repeat("x", 500)+`"}}`, "")
	if strings.ContainsAny(e.Wants, "\x1b\n") || len([]rune(e.Wants)) > maxWantsRunes {
		t.Errorf("a command isn't cleaned: %q", e.Wants)
	}
	for _, payload := range []string{
		``, `[]`, `{`, `{"hook_event_name":"Stop"}`, `{"hook_event_name":"Stop","session_id":"../x"}`, `{"hook_event_name":"Dream",` + session + `}`,
	} {
		if e, ok := ReadHook([]byte(payload), nil); ok {
			t.Errorf("%s: %+v", payload, e)
		}
	}
}

// Who answers a request decides whether it needs you: the rollout says, and
// one that nobody is known to answer is yours.
func TestPermissionRequestByReviewer(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), lines(t, "turns", 53)) // in a turn Codex's reviewer answers for
	h.rollout(threadN(2), lines(t, "turns", 74)) // in one you do
	h.rollout(threadN(3), begin(threadN(3), "").String())
	payload := fixture(t, "hooks-0.180.0/PermissionRequest-bash.json")
	for _, tt := range []struct {
		path, reviewer string
		yours          bool
	}{
		{h.path(threadN(1)), ReviewerCodex, false},
		{h.path(threadN(2)), ReviewerYou, true},
		{h.path(threadN(3)), "", true},
		{h.path(threadN(4)), "", true},
		{filepath.Join(h.dir, "auth.json"), "", true},
	} {
		reviewer := func(string) string {
			who, err := ReviewerOf(t.Context(), tt.path)
			if (err != nil) != (tt.path == h.path(threadN(4)) || strings.HasSuffix(tt.path, "auth.json")) {
				t.Errorf("%s: %v", tt.path, err)
			}
			if err != nil && strings.Contains(err.Error(), h.dir) {
				t.Errorf("the error names the path: %v", err)
			}
			return who
		}
		e, ok := ReadHook([]byte(payload), reviewer)
		if !ok || e.Kind != tt.reviewer {
			t.Errorf("%s: kind %q, want %q", tt.path, e.Kind, tt.reviewer)
		}
		if got := Interpret(e); (got.Because == model.BecauseApproval) != tt.yours || !tt.yours && got != (harness.Signal{}) {
			t.Errorf("%s: %+v", tt.path, got)
		}
	}
}

// An approval is settled by its own thread's next event, by what hooks attn
// installs say: the call's end, the model asked again, the subagent's end.
func TestWhatSettlesARequest(t *testing.T) {
	ask := readHook(t, fixture(t, "hooks-0.180.0/PermissionRequest-bash.json"), ReviewerYou)
	ran := readHook(t, fixture(t, "hooks-0.180.0/PostToolUse-bash.json"), "")
	if ran.Tool != ask.Tool || ran.Wants == "" || Interpret(ran).Settles != harness.SettlesCall {
		t.Errorf("the call it asked for ends as another: %q %q, asked %q", ran.Tool, ran.Wants, ask.Tool)
	}
	stop := readHook(t, fixture(t, "hooks-0.180.0/SubagentStop.json"), "")
	if stop.Agent == "" || stop.Agent == stop.SessionID || Interpret(stop).Settles != harness.SettlesThread {
		t.Errorf("a subagent's end doesn't name it: %+v", stop)
	}
	installed := map[string]bool{}
	for _, h := range Hooks("/opt/attn") {
		installed[h.Event] = true
	}
	for _, event := range HookEvents {
		e := model.HookEvent{Event: event, Agent: "a", Subagent: true}
		if s := Interpret(e); s != (harness.Signal{}) && !installed[event] {
			t.Errorf("%s says %+v, and attn has no hook for it", event, s)
		}
	}
}

// A subagent's request waits for you in the root's terminal, and none
// of its other events says anything of the root's turn.
func TestSubagentsRequestIsTheRoots(t *testing.T) {
	payload := strings.Replace(fixture(t, "hooks-0.180.0/PermissionRequest-bash.json"), "{", `{"agent_id":"`+childThread+`",`, 1)
	e := readHook(t, payload, ReviewerYou)
	e.ID, e.At = "0123456789abcdef", time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
	got := Interpret(e)
	if !e.Subagent || got.Because != model.BecauseApproval || got.Pending.ID != "r-456789abcdef" || !got.Pending.Since.Equal(e.At) {
		t.Errorf("%+v: %+v", e, got)
	}
}

func TestAutomaticCompaction(t *testing.T) {
	payload := strings.Replace(fixture(t, "hooks-0.180.0/PostCompact-manual.json"), `"manual"`, `"auto"`, 1)
	if got := said(Interpret(readHook(t, payload, ""))); got != "running busy" {
		t.Errorf("after an automatic compaction: %q, want its turn to go on", got)
	}
}
