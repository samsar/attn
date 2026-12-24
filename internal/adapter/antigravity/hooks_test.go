package antigravity

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// What attn takes of the payloads agy 1.6.4 wrote, and what each means.
func TestHooksOfAgy(t *testing.T) {
	const (
		one   = "00000001-0000-4000-8000-3c28390d2911"
		two   = "00000002-0000-4000-8000-953ccece723c"
		first = "Ask me one multiple-choice question with your question tool: \"A or B?\". Then run the shell command `touch f1.txt`, then `touch f2.txt`, one at a time. Then say ok."
	)
	names := harness.Signal{Conversation: true}
	ended := harness.Signal{Conversation: true, Event: harness.EventTurnEnd}
	done := harness.Signal{Conversation: true, Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}
	failed := harness.Signal{Conversation: true, Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: "error"}
	for _, tt := range []struct {
		name, event, file, payload string
		want                       model.HookEvent
		means                      harness.Signal
	}{
		{name: "a model call", event: HookPreInvocation, file: "PreInvocation",
			want: model.HookEvent{SessionID: one, PromptHash: model.PromptHash(first)}, means: names},
		{name: "a subagent's model call", event: HookPreInvocation, file: "PreInvocation-subagent",
			want: model.HookEvent{SessionID: two, Subagent: true}, means: names},
		{name: "a turn's end", event: HookStop, file: "Stop-fullyidle",
			want: model.HookEvent{SessionID: two, Background: new(0)}, means: done},
		{name: "a turn's end, its work still running", event: HookStop, file: "Stop-stillrunning",
			want: model.HookEvent{SessionID: two, Background: new(1)}, means: ended},
		{name: "a subagent's end", event: HookStop, file: "Stop-subagent-fullyidle",
			want: model.HookEvent{SessionID: two, Subagent: true}, means: names},
		{name: "a turn's end in an error", event: HookStop, payload: `{"conversationId":"` + one + `","rootConversationId":"` + one + `","fullyIdle":true,"error":"PLANTED"}`,
			want: model.HookEvent{SessionID: one, Kind: "error", Background: new(0)}, means: failed},
		{name: "a turn's end in an error, its work still running", event: HookStop, payload: `{"conversationId":"` + one + `","rootConversationId":"` + one + `","fullyIdle":false,"error":"PLANTED"}`,
			want: model.HookEvent{SessionID: one, Kind: "error", Background: new(1)}, means: ended},
		{name: "one that doesn't say whether work still runs", event: HookStop, payload: `{"conversationId":"` + one + `","rootConversationId":"` + one + `","error":"PLANTED"}`,
			want: model.HookEvent{SessionID: one, Kind: "error"}, means: ended},
		{name: "the same in a way attn doesn't know", event: HookStop, payload: `{"conversationId":"` + one + `","rootConversationId":"` + one + `","fullyIdle":"yes"}`,
			want: model.HookEvent{SessionID: one}, means: ended},
		{name: "an error attn can't read", event: HookStop, payload: `{"conversationId":"` + one + `","rootConversationId":"` + one + `","fullyIdle":true,"error":{"words":"PLANTED"}}`,
			want: model.HookEvent{SessionID: one}, means: ended},
		{name: "one that names no root, as if a subagent's", event: HookStop, payload: `{"conversationId":"` + one + `","fullyIdle":true}`,
			want: model.HookEvent{Subagent: true}, means: harness.Signal{}},
		{name: "one that names neither", event: HookStop, payload: `{"fullyIdle":true}`,
			want: model.HookEvent{Subagent: true}, means: harness.Signal{}},
		{name: "one whose root is no text", event: HookStop, payload: `{"conversationId":"` + one + `","rootConversationId":7,"fullyIdle":true}`,
			want: model.HookEvent{Subagent: true}, means: harness.Signal{}},
		{name: "one that names its root alone", event: HookStop, payload: `{"rootConversationId":"` + one + `","fullyIdle":true}`,
			want: model.HookEvent{SessionID: one, Subagent: true}, means: names},
		{name: "a prompt that is no text", event: HookPreInvocation, payload: `{"conversationId":"` + one + `","rootConversationId":"` + one + `","lastUserInput":["PLANTED"]}`,
			want: model.HookEvent{SessionID: one, PromptHash: model.PromptUnreadable}, means: names},
		{name: "words that aren't JSON", event: HookStop, payload: `PLANTED`,
			want: model.HookEvent{Subagent: true}, means: harness.Signal{}},
		{name: "nothing", event: HookPreInvocation,
			want: model.HookEvent{Subagent: true}, means: harness.Signal{}},
	} {
		payload := []byte(tt.payload)
		if tt.file != "" {
			var err error
			if payload, err = os.ReadFile(filepath.Join("testdata", "hooks", tt.file+".json")); err != nil {
				t.Fatal(err)
			}
		}
		tt.want.V, tt.want.Harness, tt.want.Event = model.HookEventVersion, ID, tt.event
		got, ok := ReadHook(tt.event, payload)
		if !ok || !sameEvent(got, tt.want) {
			t.Errorf("%s: %+v, %v; want %+v", tt.name, got, ok, tt.want)
		}
		if means := New(Config{}).Interpret(got); means != tt.means {
			t.Errorf("%s means %+v, want %+v", tt.name, means, tt.means)
		}
	}
	for _, event := range []string{"PostInvocation", "PreToolUse", "SessionStart", ""} {
		if e, ok := ReadHook(event, nil); ok {
			t.Errorf("%q taken: %+v", event, e)
		}
	}
}

func sameEvent(a, b model.HookEvent) bool {
	if (a.Background == nil) != (b.Background == nil) || a.Background != nil && *a.Background != *b.Background {
		return false
	}
	a.Background, b.Background = nil, nil
	return describeEvent(a) == describeEvent(b)
}
