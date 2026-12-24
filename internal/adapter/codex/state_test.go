package codex

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// said is a signal in a few words: its activity, why and what, then its
// request, and any of its marks.
func said(s harness.Signal) string {
	parts := []string{string(s.Event), string(s.Activity), string(s.Because), s.Detail}
	if s.Pending != (model.Pending{}) {
		parts = append(parts, fmt.Sprintf("[%s %s %q]", s.Pending.Kind, s.Pending.Tool, s.Pending.Wants))
	}
	if s.AfterTool {
		parts = append(parts, "after-tool")
	}
	if s.FollowUp {
		parts = append(parts, "follow-up")
	}
	if s.Conversation {
		parts = append(parts, "conversation")
	}
	if s.Exit != "" {
		parts = append(parts, "exit")
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

// A recorded thread's state as each of its lines was the last written.
func TestStatusOfRecordedThreads(t *testing.T) {
	for _, tt := range []struct {
		name    string
		rollout string
		upTo    int // its lines, all of them for 0
		want    string
		outcome Outcome
	}{
		{"its first line alone", "turns", 1, "needs_you turn_done turn done", ""},
		{"a turn begun", "turns", 11, "running busy", ""},
		{"its command running", "turns", 27, "running busy", ""},
		{"done, a command left running and a question that didn't wait", "turns", 42, `needs_you question question: fake title 14 [question request_user_input_async "fake title 14"]`, OutcomeDone},
		{"that command ended since", "turns", 43, `needs_you question question: fake title 14 [question request_user_input_async "fake title 14"]`, OutcomeDone},
		{"the next turn begun", "turns", 50, "running busy", ""},
		{"an ask of the reviewer's or yours", "turns", 53, "running busy", ""},
		{"failed", "turns", 95, "needs_you error error: model not found", OutcomeFailed},
		{"interrupted", "turns", 114, "needs_you turn_done turn done · interrupted", OutcomeInterrupted},
		{"interrupted, its command ended since", "turns", 0, "needs_you turn_done turn done · interrupted", OutcomeInterrupted},
		{"a question answered", "root", 57, "running busy", ""},
		{"compacted by hand", "root", 71, "needs_you turn_done turn done", OutcomeDone},
		{"a plan proposed", "root", 82, "needs_you approval approve the plan [approval Plan \"\"]", OutcomeDone},
		{"a turn steered midway", "root", 0, "needs_you turn_done turn done", OutcomeDone},
		{"a subagent's own", "child", 0, "needs_you turn_done turn done", OutcomeDone},
		{"cut off as its process was killed", "killed", 0, "running busy", ""},
	} {
		h := newHome(t)
		content := fixture(t, "rollouts-0.180.0/"+tt.rollout+".jsonl")
		if tt.upTo > 0 {
			content = lines(t, tt.rollout, tt.upTo)
		}
		h.rollout(threadN(1), content)
		s, err := h.read.Status(t.Context(), threadN(1))
		if err != nil {
			t.Fatal(err)
		}
		if got := said(s.Signal); got != tt.want || s.Turn.Outcome != tt.outcome || s.Missing {
			t.Errorf("%s: %q, %q; want %q, %q", tt.name, got, s.Turn.Outcome, tt.want, tt.outcome)
		}
		if s.Since.IsZero() || (tt.outcome != "") != !s.Turn.Ended.IsZero() || s.Turn.Ended.Before(s.Turn.Began) && tt.outcome != "" {
			t.Errorf("%s: since %v, turn %+v", tt.name, s.Since, s.Turn)
		}
	}
}

// What a rollout says of a turn's questions, which the recorded ones have
// only once answered: their calls' tool names were made up.
func TestStatusOfQuestions(t *testing.T) {
	const blocking = `const r = await tools.message_user__request_user_input({questions:[{id:"a", header:"h", question:"Which \"one\"?", options:[]}]}); text(r)`
	call := func(s *script, input string) *script {
		return s.line("response_item", fmt.Sprintf(`{"type":"custom_tool_call","call_id":"call-1","name":"exec","input":%q}`, input))
	}
	async := `,"content":[{"type":"Text","text":"hm"}],"questions":[{"title":"Which one?","options":["a","b"]}]`
	for _, tt := range []struct {
		name string
		line func(*script)
		want string
	}{
		{"one that blocks, from a script", func(s *script) { call(s.turn(), blocking) }, `needs_you question question: Which "one"? [question request_user_input "Which \"one\"?"]`},
		{"without its namespace", func(s *script) {
			call(s.turn(), `await tools.request_user_input({questions:[{question:"Which one?"}]})`)
		}, `needs_you question question: Which one? [question request_user_input "Which one?"]`},
		{"by its name in brackets", func(s *script) {
			call(s.turn(), `await tools["message_user__request_user_input"]({questions:[{question:"Which one?"}]})`)
		}, `needs_you question question: Which one? [question request_user_input "Which one?"]`},
		{"by its name, looked up", func(s *script) {
			call(s.turn(), `const t = ALL_TOOLS.find(({name}) => name === "message_user__request_user_input"); await tools[t.name]({questions:[{question:"Which one?"}]})`)
		}, `needs_you question question: Which one? [question request_user_input "Which one?"]`},
		{"a script that only mentions the tool", func(s *script) {
			call(s.turn(), `await tools.exec_command({cmd:'rg -n "request_user_input" src'}); notes.push("message_user__request_user_input")`)
		}, "running busy"},
		{"one whose words a script works out", func(s *script) { call(s.turn(), `await tools.message_user__request_user_input({questions: ask()})`) }, `needs_you question question [question request_user_input ""]`},
		{"one whose words it adds to", func(s *script) {
			call(s.turn(), `await tools.message_user__request_user_input({questions:[{question:"Which of " + n}]})`)
		}, `needs_you question question [question request_user_input ""]`},
		{"the tool that doesn't wait", func(s *script) {
			call(s.turn(), `await tools.message_user__request_user_input_async({questions:[{question:"Which one?"}]})`)
		}, "running busy"},
		{"one that blocks, called directly", func(s *script) {
			s.turn().line("response_item", `{"type":"function_call","call_id":"call-1","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"Which one?\"}]}"}`)
		}, `needs_you question question: Which one? [question request_user_input "Which one?"]`},
		{"answered", func(s *script) {
			call(s.turn(), blocking).line("retained_context", `{"type":"verified_answer","questions":[{"question":"Which one?","answer":"a"}]}`)
		}, "running busy"},
		{"its call returned", func(s *script) {
			call(s.turn(), blocking).line("response_item", `{"type":"custom_tool_call_output","call_id":"call-1","output":"x"}`)
		}, "running busy"},
		{"interrupted instead", func(s *script) { call(s.turn(), blocking).event(typeTurnAborted, `,"reason":"interrupted"`) }, "needs_you turn_done turn done · interrupted"},
		{"one that doesn't block, its turn running", func(s *script) { s.turn().item(itemWords, async) }, "running busy"},
		{"its turn over", func(s *script) { s.turn().item(itemWords, async).done() }, `needs_you question question: Which one? [question request_user_input_async "Which one?"]`},
		{"answered as you steered the turn", func(s *script) { s.turn().item(itemWords, async).prompt("a").done() }, "needs_you turn_done turn done"},
		{"answered by the next turn", func(s *script) { s.turn().item(itemWords, async).done().turn().prompt("a").done() }, "needs_you turn_done turn done"},
		{"a plan you steered past", func(s *script) { s.turn().item(itemPlan, `,"text":"x"`).prompt("no").done() }, "needs_you turn_done turn done"},
	} {
		h := newHome(t)
		s := begin(threadN(1), "")
		tt.line(s)
		h.rollout(threadN(1), s.String())
		got, err := h.read.Status(t.Context(), threadN(1))
		if err != nil {
			t.Fatal(err)
		}
		if said(got.Signal) != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, said(got.Signal), tt.want)
		}
	}
}

func TestStatusReadsModelAndTokens(t *testing.T) {
	h := recordedHome(t)
	for _, tt := range []struct {
		thread, model, reviewer string
	}{
		{turnsThread, "gpt-6.3-astra", ReviewerYou},
		{rootThread, "gpt-6.3-astra", ReviewerCodex},
		{forkThread, "gpt-6.3-astra", ReviewerCodex}, // its parent's, until its first turn
		{guardianThread, "codex-auto-review", ReviewerCodex},
	} {
		s, err := h.read.Status(t.Context(), tt.thread)
		if err != nil {
			t.Fatal(err)
		}
		if s.Model != tt.model || s.Reviewer != tt.reviewer || s.Context == nil || s.Spent == (model.Spent{}) {
			t.Errorf("%s: %+v", tt.thread, s)
		}
	}
	h.rollout(threadN(1), begin(threadN(1), "").turn().event(typeTokens, `,"info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":700,"cache_write_input_tokens":100,"output_tokens":50,"reasoning_output_tokens":10,"total_tokens":1050},"last_token_usage":{"total_tokens":64600},"model_context_window":258400}`).done().String())
	s, err := h.read.Status(t.Context(), threadN(1))
	if err != nil {
		t.Fatal(err)
	}
	if want := (model.Spent{Input: 200, Output: 40, Reasoning: 10, CacheRead: 700, CacheWrite: 100}); s.Spent != want {
		t.Errorf("spent = %+v, want %+v", s.Spent, want)
	}
	if want := model.ContextOf(64600, 258400); s.Context == nil || *s.Context != *want {
		t.Errorf("context = %+v, want %+v", s.Context, want)
	}
}

func TestStatusMissing(t *testing.T) {
	s, err := newHome(t).read.Status(t.Context(), threadN(1))
	if err != nil || !s.Missing || s.Signal != (harness.Signal{}) {
		t.Errorf("status = %+v, %v", s, err)
	}
}

func TestErrorWords(t *testing.T) {
	for code, want := range map[string]string{
		`"usage_limit_exceeded"`: "error: usage limit reached",
		`{"response_stream_disconnected":{"http_status_code":null}}`: "error: the connection was lost",
		`"other"`: "error",
		`null`:    "error",
		`7`:       "error",
	} {
		if got := errorDetail(turnError{Code: []byte(code)}.code()); got != want {
			t.Errorf("%s: %q, want %q", code, got, want)
		}
	}
}

func TestLiteral(t *testing.T) {
	for _, tt := range []struct {
		script, want string
		ok           bool
	}{
		{`{cmd:"ls -l"}`, "ls -l", true},
		{`{"cmd": 'it\'s "x"'}`, `it's "x"`, true},
		{"{cmd:`a\n\tb \\`c\\` \\${d}`}", "a\n\tb `c` ${d}", true},
		{`{cmd:"a\\b\n\u00e9"}`, "a\\b\né", true},
		{"{cmd:`a ${b}`}", "", false},
		{`{cmd: script}`, "", false},
		{`{cmd:"never closed`, "", false},
		{"{cmd: \"ls\"\n\t, workdir: d}", "ls", true},
		{`{cmd:"rg -n " + f}`, "", false},
		{`{cmd:"cat X".replace("X", f)}`, "", false},
		{`{cmd:"ls"`, "", false},
		{`{cmd:`, "", false},
		{`{command:"x"}`, "", false},
	} {
		if got, ok := literal(tt.script, commandKey); got != tt.want || ok != tt.ok {
			t.Errorf("literal(%q) = %q, %v", tt.script, got, ok)
		}
	}
}

// One table for each thing a session may be doing: what its hooks, its
// rollout and its terminal say of it agree, or say less.
func TestEverySourceOfAState(t *testing.T) {
	asked := begin(threadN(1), "").turn().line("response_item",
		`{"type":"custom_tool_call","call_id":"c","name":"exec","input":"await tools.message_user__request_user_input({questions:[{question:'Which one?'}]})"}`).String()
	for _, tt := range []struct {
		state   string
		hook    string // a recorded payload, "" where no hook says
		rollout string // a recorded rollout, or a made-up one, and how many of its lines
		lines   int
		osc     string
		want    [3]string // by hook, rollout, OSC 7501
	}{
		{"a turn running", "UserPromptSubmit", "turns", 11, "state=working:app=codex", [3]string{"running", "running", "running"}},
		{"your approval needed", "PermissionRequest-bash", "turns", 53, "state=blocked:app=codex:kind=permission", [3]string{"approval", "running", "approval"}},
		{"a question that blocks", "PreToolUse-request_user_input", asked, 0, "state=blocked:app=codex:kind=question", [3]string{"question", "question", "question"}},
		{"a question that doesn't", "Stop", "turns", 42, "state=done:app=codex", [3]string{"turn_done", "question", "turn_done"}},
		{"done", "Stop", "root", 0, "state=done:app=codex", [3]string{"turn_done", "turn_done", "turn_done"}},
		{"failed, with no Stop", "PostModelRequest-sampling-failed", "turns", 95, "state=error:app=codex", [3]string{"error", "error", "error"}},
		{"interrupted", "Interrupt", "turns", 114, "state=idle:app=codex", [3]string{"turn_done", "turn_done", "turn_done"}},
		{"a command left running", "Stop", "turns", 114, "state=done:app=codex", [3]string{"turn_done", "turn_done", "turn_done"}},
		{"a subagent's own turn", "UserPromptSubmit-child", "", 0, "", [3]string{"", "", ""}},
		{"compacted by hand", "PostCompact-manual", "root", 71, "state=done:app=codex", [3]string{"turn_done", "turn_done", "turn_done"}},
		{"a plan awaiting your choice", "Stop", "root", 82, "state=done:app=codex", [3]string{"turn_done", "approval", "turn_done"}},
	} {
		h := newHome(t)
		e, ok := ReadHook([]byte(fixture(t, "hooks-0.180.0/"+tt.hook+".json")), func(string) string { return ReviewerYou })
		if !ok {
			t.Fatalf("%s: not a hook", tt.hook)
		}
		got := [3]string{word(Interpret(e))}
		if tt.rollout != "" {
			content := tt.rollout
			switch {
			case tt.lines > 0:
				content = lines(t, tt.rollout, tt.lines)
			case content != asked:
				content = fixture(t, "rollouts-0.180.0/"+tt.rollout+".jsonl")
			}
			h.rollout(threadN(1), content)
			s, err := h.read.Status(t.Context(), threadN(1))
			if err != nil {
				t.Fatal(err)
			}
			got[1] = word(s.Signal)
		}
		for _, r := range (&StatusReader{}).Read([]byte("\x1b]7501;" + tt.osc + "\x1b\\")) {
			got[2] = word(r.Signal())
		}
		if got != tt.want {
			t.Errorf("%s: %q, want %q", tt.state, got, tt.want)
		}
	}
}

// word is why s's run needs you, or that it runs.
func word(s harness.Signal) string {
	if s.Because != "" {
		return string(s.Because)
	}
	return string(s.Activity)
}

// A turn longer than one read of the thread is still running.
func TestStatusOfAVeryLongTurn(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").turn()
	for s.Len() < scanBytes+maxLine {
		s.line("compacted", fmt.Sprintf(`{"message":%q}`, strings.Repeat("x", maxLine/2)))
	}
	h.rollout(threadN(1), s.String())
	got, err := h.read.Status(t.Context(), threadN(1))
	if err != nil || said(got.Signal) != "running busy" {
		t.Errorf("status = %+v, %v", got, err)
	}
	if tr := h.transcript(node.TranscriptQuery{SessionID: threadN(1)}); tr.Start == "" || len(tr.Records) != 0 {
		t.Errorf("transcript = %+v: want nothing yet, and where to go on", tr)
	}
	if got.Turn.Began != (time.Time{}) {
		t.Errorf("began = %v, which wasn't read", got.Turn.Began)
	}
}
