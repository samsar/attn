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
	if s.Pending.AfterTurn {
		parts = append(parts, "after its turn")
	}
	if s.Held {
		parts = append(parts, "held")
	}
	if s.Settles != harness.SettlesNone {
		parts = append(parts, map[harness.Settles]string{harness.SettlesCall: "settles-call", harness.SettlesAsked: "settles-asked", harness.SettlesThread: "settles-thread"}[s.Settles])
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
		{"done, a command left running and a question that didn't wait", "turns", 42, `needs_you question question: fake title 14 [question request_user_input_async "fake title 14"] after its turn`, OutcomeDone},
		{"that command ended since", "turns", 43, `needs_you question question: fake title 14 [question request_user_input_async "fake title 14"] after its turn`, OutcomeDone},
		{"the next turn begun", "turns", 50, "running busy", ""},
		{"an ask of the reviewer's or yours", "turns", 53, "running busy", ""},
		{"failed", "turns", 95, "needs_you error error: model not found", OutcomeFailed},
		{"interrupted", "turns", 114, "needs_you turn_done turn done · interrupted", OutcomeInterrupted},
		{"interrupted, its command ended since", "turns", 0, "needs_you turn_done turn done · interrupted", OutcomeInterrupted},
		{"a question answered", "root", 57, "running busy", ""},
		{"compacted by hand", "root", 71, "needs_you turn_done turn done", OutcomeDone},
		{"a plan proposed", "root", 82, `needs_you approval approve the plan [approval Plan ""] after its turn`, OutcomeDone},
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
		{"its turn over", func(s *script) { s.turn().item(itemWords, async).done() }, `needs_you question question: Which one? [question request_user_input_async "Which one?"] after its turn`},
		{"that one answered", func(s *script) { s.turn().item(itemWords, async).prompt(replyTo("item-2")).done() }, "needs_you turn_done turn done"},
		{"answered in a form attn doesn't know", func(s *script) { s.turn().item(itemWords, async).prompt("<" + answerTag + "a</" + answerTag).done() }, "needs_you turn_done turn done"},
		{"answered with one it can't be told to be to", func(s *script) {
			s.turn().item(itemWords, async).prompt("<" + answerTag + `[{"answer":"a","questionItemId":"item-2"}]</` + answerTag).done()
		}, "needs_you turn_done turn done"},
		{"answered with one that names no call", func(s *script) {
			s.turn().item(itemWords, async).prompt("<" + answerTag + `[{"answer":"a","questionItemId":"[\"item-2\"]"}]</` + answerTag).done()
		}, "needs_you turn_done turn done"},
		{"answered with one to a question it never asked", func(s *script) { s.turn().item(itemWords, async).prompt(replyTo("item-9")).done() }, "needs_you turn_done turn done"},
		{"answered with one to it and one it never asked", func(s *script) {
			s.turn().item(itemWords, async).item(itemWords, async).prompt(replyTo("item-3", "item-9")).done()
		}, "needs_you turn_done turn done"},
		{"answered as you steered the turn", func(s *script) { s.turn().item(itemWords, async).prompt("a").done() }, "needs_you turn_done turn done"},
		{"asked after you did", func(s *script) { s.turn().prompt("a").item(itemWords, async).done() }, `needs_you question question: Which one? [question request_user_input_async "Which one?"] after its turn`},
		{"another answered", func(s *script) {
			s.turn().item(itemWords, async).item(itemWords, async).prompt(replyTo("item-3")).done()
		}, `needs_you question question: Which one? [question request_user_input_async "Which one?"] after its turn`},
		{"another answered, in no words", func(s *script) {
			s.turn().item(itemWords, async).item(itemWords, async).prompt(strings.Replace(replyTo("item-3"), `"Tea"`, `["Tea"]`, 1)).done()
		}, `needs_you question question: Which one? [question request_user_input_async "Which one?"] after its turn`},
		{"answered with a list of something else", func(s *script) {
			s.turn().item(itemWords, async).prompt("<" + answerTag + `["a"]</` + answerTag).done()
		}, "needs_you turn_done turn done"},
		{"another answered, after you typed something", func(s *script) {
			s.turn().item(itemWords, async).prompt("a").item(itemWords, async).prompt(replyTo("item-4")).done()
		}, "needs_you turn_done turn done"},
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

// Codex asks without waiting, then sleeps until you answer or it wakes: it
// waits for you while that is all it does.
func TestStatusOfAQuestionSleptOn(t *testing.T) {
	const asked, busy = `needs_you question question: Which one? [question request_user_input_async "Which one?"]`, "running busy"
	h := newHome(t)
	s := begin(threadN(1), "").turn().prompt("go")
	call := func(id, name, args string) func() {
		return func() {
			s.line("response_item", fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":%q,"arguments":%q}`, id, name, args))
		}
	}
	returned := func(id, output string) func() {
		return func() {
			s.line("response_item", fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":%q}`, id, output))
		}
	}
	const sleep = `{"duration_ms":60000}`
	question := 0 // its line
	for _, tt := range []struct {
		name string
		do   func()
		want string
		// since is how many lines back the state began, for a question.
		since int
	}{
		{"asleep before it asked anything", call("s0", toolSleep, sleep), busy, 0},
		{"awake", returned("s0", "x"), busy, 0},
		{"it asks", call("q", toolAsyncQuestion, `{"questions":[{"title":"Which one?","options":["a","b"]}]}`), busy, 0},
		{"the question is shown", func() {
			question = s.ordinal
			s.item(itemWords, `,"phase":"final_answer","delivery":"async","content":[],"questions":[{"title":"Which one?","options":["a","b"]}]`)
		}, busy, 0},
		{"its call returned", returned("q", `{"accepted":true}`), busy, 0},
		{"asleep", call("s1", toolSleep, sleep), asked, 1},
		{"something else of the same request runs", call("c", toolCommand, `{"cmd":"make"}`), busy, 0},
		{"and ended", returned("c", "x"), asked, 3},
		{"the sleep is over", func() { s.item(itemExtension, `,"kind":"clock.sleep","durationMs":60000`) }, asked, 4},
		{"and returned, the last call being another", returned("s1", "x"), busy, 0},
		{"asleep again", call("s4", toolSleep, sleep), asked, 1},
		{"awake with no answer", returned("s4", "x"), asked, 1},
		{"and asleep once more", call("s6", toolSleep, sleep), asked, 1},
		{"which ran out too", returned("s6", "x"), asked, 1},
		{"a script runs", func() {
			s.line("response_item", `{"type":"custom_tool_call","call_id":"x","name":"exec","input":"await tools.exec_command({cmd:\"make\"})"}`)
		}, busy, 0},
		{"asleep beside it", call("s2", toolSleep, sleep), busy, 0},
		{"which returned", func() {
			s.line("response_item", `{"type":"custom_tool_call_output","call_id":"x","output":"x"}`)
		}, asked, 2},
		{"awake, the script called since it last slept", returned("s2", "x"), asked, 1},
		{"a call of something else", call("c2", toolCommand, `{"cmd":"make"}`), busy, 0},
		{"which returned too", returned("c2", "x"), busy, 0},
		{"asleep after it", call("s5", toolSleep, sleep), asked, 1},
		{"woken by the answer", returned("s5", "Sleep interrupted by new input."), asked, 1},
		{"which follows", func() { s.prompt("<" + answerTag + "a</" + answerTag) }, busy, 0},
		{"asleep once answered", call("s3", toolSleep, sleep), busy, 0},
		{"done", func() { s.done() }, "needs_you turn_done turn done", 1},
	} {
		tt.do()
		h.rollout(threadN(1), s.String())
		got, err := h.read.Status(t.Context(), threadN(1))
		if err != nil {
			t.Fatal(err)
		}
		if said(got.Signal) != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, said(got.Signal), tt.want)
		}
		if tt.since > 0 && !got.Since.Equal(at(s.ordinal-tt.since)) {
			t.Errorf("%s: since %v, want %v", tt.name, got.Since, at(s.ordinal-tt.since))
		}
		if p := got.Signal.Pending; p.ID != "" && (!p.Since.Equal(at(question)) || p.ID != pendingID(fmt.Sprintf("item-%d", question))) {
			t.Errorf("%s: pending %+v", tt.name, p)
		}
	}
}

// replyTo is the message in which Codex passes on your answer to the question
// each of these asked, as recorded live.
func replyTo(messages ...string) string {
	given := make([]string, 0, len(messages))
	for _, id := range messages {
		given = append(given, fmt.Sprintf(`{"answer":"Tea","question":"Which one?","questionItemId":"[\"request_user_input_async\",\"%s\"]"}`, id))
	}
	return "<" + answerTag + "\n[" + strings.Join(given, ",") + "]\n</" + answerTag
}

// While the turn goes on, only a reply answers a question that didn't wait, and
// only the one it names: Codex can sleep on it still, whatever else you type.
func TestStatusOfQuestionsLeftOpen(t *testing.T) {
	const busy = "running busy"
	asks := func(title string) string {
		return fmt.Sprintf(`needs_you question question: %s [question request_user_input_async "%s"]`, title, title)
	}
	h := newHome(t)
	s := begin(threadN(1), "").turn().prompt("go")
	ask := func(title string) (id string) {
		id = fmt.Sprintf("item-%d", s.ordinal)
		s.item(itemWords, fmt.Sprintf(`,"questions":[{"title":%q}]`, title))
		return id
	}
	calls := 0
	sleep := func() {
		calls++
		s.line("response_item", fmt.Sprintf(`{"type":"function_call","call_id":"s%d","name":"sleep","arguments":"{}"}`, calls))
	}
	wake := func() {
		s.line("response_item", fmt.Sprintf(`{"type":"function_call_output","call_id":"s%d","output":"x"}`, calls))
	}
	var first, second, third string
	for _, tt := range []struct {
		name string
		do   func()
		want string
	}{
		{"asleep on one", func() { first = ask("Tea?"); sleep() }, asks("Tea?")},
		{"you typed something else", func() { wake(); s.prompt("and hurry") }, busy},
		{"asleep again", sleep, asks("Tea?")},
		{"another beside it", func() { wake(); second = ask("Milk?"); sleep() }, asks("Milk?")},
		{"the first answered", func() { wake(); s.prompt(replyTo(first)) }, busy},
		{"asleep on the second", sleep, asks("Milk?")},
		{"a third, answered", func() { wake(); third = ask("Sugar?"); sleep(); wake(); s.prompt(replyTo(third)) }, busy},
		{"asleep on the second still", sleep, asks("Milk?")},
		{"answered too", func() { wake(); s.prompt(replyTo(second)); sleep() }, busy},
		{"two more, answered at once", func() { wake(); s.prompt(replyTo(ask("Cup?"), ask("Pot?"))); sleep() }, busy},
		{"another answered, by a reply that names one not asked yet", func() {
			wake()
			ask("Jam?")
			next := fmt.Sprintf("item-%d", s.ordinal+1)
			s.prompt(replyTo(next))
			if id := ask("Pie?"); id != next {
				t.Fatalf("asked by %s, want %s", id, next)
			}
			s.prompt(replyTo(next))
			sleep()
		}, busy},
		{"one more, its turn over", func() { wake(); ask("Cake?"); s.done() }, asks("Cake?") + " after its turn"},
		{"and your next prompt's over", func() { s.turn().prompt("go on").done() }, "needs_you turn_done turn done"},
	} {
		tt.do()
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

// Codex takes its question's form away once you type anything: your answer, as
// recorded live, after which the turn ends; or an aside, after which it sleeps
// on, still waiting for one.
func TestStatusOfAQuestionYouTypedAfter(t *testing.T) {
	const asked, busy, done = `needs_you question question: Which one? [question request_user_input_async "Which one?"]`, "running busy", "needs_you turn_done turn done"
	sleep := func(s *script, id string) {
		s.line("response_item", fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":"sleep","arguments":"{}"}`, id))
	}
	wake := func(s *script, id string) {
		s.line("response_item", fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":"Sleep interrupted by new input."}`, id))
	}
	type step struct {
		do   func(*script)
		want string
	}
	typed := func(text string) []step {
		return []step{
			{func(s *script) { s.item(itemWords, `,"questions":[{"title":"Which one?"}]`); sleep(s, "s1") }, asked},
			{func(s *script) { wake(s, "s1") }, asked},
			{func(s *script) { s.prompt(text) }, busy},
			{func(s *script) { s.words("noted") }, busy},
		}
	}
	for _, tt := range []struct {
		name  string
		steps []step
	}{
		{"the answer", append(typed("blue please"), step{func(s *script) { s.done() }, done})},
		{"an aside", append(typed("by the way, I like tabs"), step{func(s *script) { sleep(s, "s2") }, asked}, step{func(s *script) { wake(s, "s2"); s.done() }, done})},
	} {
		h := newHome(t)
		s := begin(threadN(1), "").turn().prompt("go")
		for i, step := range tt.steps {
			step.do(s)
			h.rollout(threadN(1), s.String())
			got, err := h.read.Status(t.Context(), threadN(1))
			if err != nil {
				t.Fatal(err)
			}
			if said(got.Signal) != step.want {
				t.Errorf("%s, step %d: %q, want %q", tt.name, i, said(got.Signal), step.want)
			}
		}
	}
}

func TestStatusReadsModelAndContext(t *testing.T) {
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
		if s.Model != tt.model || s.Reviewer != tt.reviewer || s.Context == nil {
			t.Errorf("%s: %+v", tt.thread, s)
		}
	}
	h.rollout(threadN(1), begin(threadN(1), "").turn().event(typeTokens, `,"info":{"last_token_usage":{"total_tokens":64600},"model_context_window":258400}`).done().String())
	s, err := h.read.Status(t.Context(), threadN(1))
	if err != nil {
		t.Fatal(err)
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
	sleptOn := begin(threadN(1), "").turn().item(itemWords, `,"questions":[{"title":"Which one?"}]`).
		line("response_item", `{"type":"function_call","call_id":"c","name":"sleep","arguments":"{}"}`).String()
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
		{"one that doesn't, while Codex sleeps on it", "PreModelRequest-sampling", sleptOn, 0, "", [3]string{"running", "question", ""}},
		{"a question that doesn't, its turn over", "Stop", "turns", 42, "state=done:app=codex", [3]string{"turn_done", "question", "turn_done"}},
		{"done", "Stop", "root", 0, "state=done:app=codex", [3]string{"turn_done", "turn_done", "turn_done"}},
		{"failed, with no Stop", "PostModelRequest-sampling-failed", "turns", 95, "state=error:app=codex", [3]string{"", "error", "error"}},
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
			case content != asked && content != sleptOn:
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
