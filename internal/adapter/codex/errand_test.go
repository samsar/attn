package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
)

const (
	// errandMode begins fakeMode's value where the test binary stands in for the
	// app-server of an errand; what follows says how it goes.
	errandMode = "errand "
	// packetWords are in the test's packet, promptWords in its prompt.
	packetWords = "the PACKET of an agent's words"
	promptWords = "the PROMPT of attn's"
)

// errandAnswer is the answer the fake gives.
const errandAnswer = `{"stands":"tests pass"}`

// errandModels are models as Codex 0.180.0 lists them, less what attn doesn't
// read.
const errandModels = `[{"model":"gpt-6.3-astra","hidden":false,"supportedReasoningEfforts":[{"reasoningEffort":"low"}],"isDefault":true},` +
	`{"model":"gpt-5.6-luna","hidden":false,"supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"max"}]},` +
	`{"model":"gpt-6-luna","hidden":false,"supportedReasoningEfforts":[{"reasoningEffort":"low"}],"defaultServiceTier":"priority"}]`

// fakeErrand is the app-server of an errand that goes as how says. Each line it
// is told goes to the file ATTN_TEST_HEARD names, after its arguments and what
// it finds in its environment. What it says beside the answer is PLANTED.
func fakeErrand(how string) int {
	heard, err := os.OpenFile(os.Getenv("ATTN_TEST_HEARD"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 65
	}
	note := func(what string, words []string) {
		b, err := json.Marshal(words)
		if err != nil {
			b = []byte(err.Error())
		}
		_, _ = fmt.Fprintf(heard, "%s %s\n", what, b)
	}
	note("args", os.Args[1:])
	note("env", os.Environ())
	_, _ = fmt.Fprintf(heard, "pid %d\n", os.Getpid())
	fmt.Fprintln(os.Stderr, "PLANTED-stderr")

	say := func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
	usage := func(total int) {
		say(`{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-1","turnId":"turn-1","tokenUsage":{"total":{"totalTokens":%d,"inputTokens":%d,"cachedInputTokens":%d,"outputTokens":%d,"reasoningOutputTokens":1},"last":{"totalTokens":1},"modelContextWindow":9}}}`,
			total, total*8/10, total*3/10, total*2/10)
	}
	item := func(when, body string) {
		say(`{"method":"item/%s","params":{"threadId":"thread-1","turnId":"turn-1","item":%s}}`, when, body)
	}
	answer := func(text string) {
		item("completed", fmt.Sprintf(`{"type":"agentMessage","id":"PLANTED","phase":"final_answer","text":%q}`, text))
	}
	over := func(status, err string) {
		say(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","items":[],"status":%q,"error":%s}}}`, status, err)
	}
	failed := func(info string) {
		over("failed", `{"message":"PLANTED","codexErrorInfo":`+info+`,"additionalDetails":"PLANTED"}`)
	}
	limits := func(five int, seven int) {
		say(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","limitName":"PLANTED","primary":{"usedPercent":%d,"windowDurationMins":300,"resetsAt":4000000000},"secondary":{"usedPercent":%d,"windowDurationMins":10080,"resetsAt":4000900000}}}}`, five, seven)
	}

	if how == "ends as it starts" {
		return 1
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		_, _ = fmt.Fprintf(heard, "told %s\n", in.Bytes())
		var m struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil && m.Method != "" {
			return 66
		}
		result := func(format string, args ...any) {
			say(`{"id":%d,"result":`+format+`}`, append([]any{m.ID}, args...)...)
		}
		switch m.Method {
		case "initialize":
			if how == "hangs at hello" {
				time.Sleep(time.Minute)
			}
			say(`{"method":"account/updated","params":{"email":"PLANTED","authMode":"chatgpt"}}`)
			say("PLANTED, and no JSON")
			result(`{"codexHome":%q}`, os.Getenv(homeEnv))
		case "config/read":
			const settings = `{"config":{"model":"PLANTED","approval_policy":null,"analytics":null%s},"origins":{}}`
			switch how {
			case "a gateway":
				result(settings, `,"model_provider":"PLANTED-gateway"`)
			case "a gateway in OpenAI's place":
				result(settings, `,"model_provider":"openai","openai_base_url":"https://chatgpt.com.PLANTED.example/v1"`)
			case "the API in ChatGPT's place":
				result(settings, `,"model_provider":null,"openai_base_url":"https://api.openai.com/v1"`)
			case "a plain ChatGPT":
				result(settings, `,"openai_base_url":"http://chatgpt.com/backend-api/codex"`)
			case "another ChatGPT":
				result(settings, `,"openai_base_url":"","chatgpt_base_url":"https://chatgpt.com@PLANTED.example/backend-api/"`)
			case "settings in another form":
				result(`{"settings":{}}`)
			case "no settings to read":
				say(`{"id":%d,"error":{"code":-32603,"message":"PLANTED"}}`, m.ID)
			case "answers at the cap": // and with settings that change nothing
				result(settings, `,"model_provider":"openai","openai_base_url":"https://chatgpt.com/backend-api/codex","chatgpt_base_url":"https://eu.chatgpt.com/backend-api/"`)
			default:
				result(settings, `,"model_provider":null`)
			}
		case "account/read":
			switch how {
			case "signed out":
				result(`{"account":null,"requiresOpenaiAuth":true}`)
			case "another provider":
				result(`{"account":null,"requiresOpenaiAuth":false}`)
			case "an API key":
				result(`{"account":{"type":"apiKey"},"requiresOpenaiAuth":true}`)
			case "a plan billed by use":
				result(`{"account":{"type":"chatgpt","email":"PLANTED","planType":"self_serve_business_usage_based"},"requiresOpenaiAuth":true}`)
			case "a plan nobody knows":
				result(`{"account":{"type":"chatgpt","email":"PLANTED","planType":"unknown"},"requiresOpenaiAuth":true}`)
			case "no account to read":
				say(`{"id":%d,"error":{"code":-32603,"message":"PLANTED"}}`, m.ID)
			default:
				result(`{"account":{"type":"chatgpt","email":"PLANTED","planType":"plus"},"requiresOpenaiAuth":true}`)
			}
		case "model/list":
			if how == "no small model" {
				result(`{"data":[{"model":"gpt-6.3-astra","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}],"nextCursor":null}`)
				continue
			}
			result(`{"data":%s,"nextCursor":null}`, errandModels)
		case "thread/start":
			switch how {
			case "has tools":
				result(`{"thread":{"id":"thread-1"},"model":"gpt-6-luna","modelProvider":"openai","approvalPolicy":"never"}`)
			case "says it isn't alone":
				result(`{"thread":{"id":"thread-1"},"modelProvider":"openai","isolatedDynamicTools":false}`)
			case "says so in another form":
				result(`{"thread":{"id":"thread-1"},"modelProvider":"openai","isolatedDynamicTools":"true"}`)
			case "a thread at a gateway":
				result(`{"thread":{"id":"thread-1"},"modelProvider":"PLANTED-gateway","isolatedDynamicTools":true}`)
			case "a thread at nobody's":
				result(`{"thread":{"id":"thread-1"},"isolatedDynamicTools":true}`)
			case "refuses the thread":
				say(`{"id":%d,"error":{"code":-32600,"message":"PLANTED"}}`, m.ID)
			default:
				result(`{"thread":{"id":"thread-1","preview":"PLANTED"},"isolatedDynamicTools":true,"model":"gpt-6-luna","modelProvider":"openai","instructionSources":[]}`)
			}
		case "turn/start":
			result(`{"turn":{"id":"turn-1","status":"inProgress"}}`)
			item("started", `{"type":"userMessage","content":[{"type":"text","text":"PLANTED"}]}`)
			item("completed", `{"type":"reasoning","summary":["PLANTED"]}`)
			switch how {
			case "answers":
				limits(40, 60)
				item("completed", `{"type":"agentMessage","phase":"commentary","text":"PLANTED"}`)
				answer(errandAnswer)
				usage(100)
				usage(100) // the limits changed, and nothing else
				say(`{"method":"turn/completed","params":{"threadId":"another","turn":{"status":"failed"}}}`)
				over("completed", "null")
			case "answers at the cap":
				usage(100)
				usage(200)
				answer(errandAnswer)
				usage(300)
				over("completed", "null")
			case "goes on", "goes on after an answer":
				usage(100)
				usage(200)
				usage(200)
				if how != "goes on" {
					answer(errandAnswer)
				}
				usage(300)
				if how != "goes on" {
					usage(400)
				}
			case "says nothing":
				usage(100)
				over("completed", "null")
			case "no JSON":
				answer("PLANTED: tests pass")
				usage(100)
				over("completed", "null")
			case "the 5h limit", "both limits":
				limits(100, map[string]int{"the 5h limit": 99, "both limits": 100}[how])
				usage(100)
				failed(`"usageLimitExceeded"`)
			case "a limit with no reset":
				failed(`"usageLimitExceeded"`)
			case "no such model":
				failed(`"modelNotFound"`)
			case "another failure":
				failed(`"other"`)
			case "a failure in words":
				failed(`"PLANTED words"`)
			case "a failure without a word":
				over("failed", "null")
			case "unauthorized":
				failed(`"unauthorized"`)
			case "a 401":
				failed(`{"httpConnectionFailed":{"httpStatusCode":401}}`)
			case "a 503":
				failed(`{"httpConnectionFailed":{"httpStatusCode":503}}`)
			case "asks to run a command":
				say(`{"id":"PLANTED","method":"item/commandExecution/requestApproval","params":{"threadId":"thread-1","command":"PLANTED"}}`)
			case "asks something else":
				say(`{"id":7,"method":"PLANTED words","params":{}}`)
			case "begins a command":
				item("started", `{"type":"commandExecution","command":"PLANTED"}`)
			case "hangs", "hangs and leaves a process":
				if how != "hangs" {
					if err := leaveHolder(os.Getenv("ATTN_TEST_CHILD"), nil); err != nil {
						return 67
					}
				}
				time.Sleep(time.Minute)
			case "answers and leaves a process":
				if err := leaveHolder(os.Getenv("ATTN_TEST_CHILD"), nil); err != nil {
					return 67
				}
				answer(errandAnswer)
				over("completed", "null")
			case "answers and doesn't end":
				answer(errandAnswer)
				over("completed", "null")
				time.Sleep(time.Minute)
			case "ends":
				return 0
			case "ends badly":
				return 3
			case "is killed":
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			case "closes its output": // and has to be killed
				_ = os.Stdout.Close()
				time.Sleep(time.Minute)
			case "a line too long":
				say("%s", strings.Repeat("PLANTED", maxErrandLine/7+1))
			case "too much":
				for range maxErrandSaid / 1024 {
					say("%s", strings.Repeat("PLANTED ", 128))
				}
				time.Sleep(time.Minute)
			}
		case "turn/interrupt":
			result("{}")
			over("interrupted", "null")
		}
	}
	// Its input ended.
	if os.Getenv("ATTN_TEST_RENEWS") != "" {
		time.Sleep(errandEnds / 4)
		note("renewed", nil)
	}
	return 0
}

// errandHome is a Codex home and the folder of an errand's, for a in it.
type errandHome struct {
	*testHome
	a     *Adapter
	spec  harness.ErrandSpec
	heard string
}

// errandIn is a home whose Codex goes as how says, in the environment env beside.
func errandIn(t *testing.T, how string, env ...string) *errandHome {
	t.Helper()
	h := &errandHome{testHome: newHome(t), heard: filepath.Join(t.TempDir(), "heard")}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.a = New(Config{
		Bin: exe, Home: h.dir, Log: slog.New(slog.NewTextHandler(&h.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Env: append([]string{fakeMode + "=" + errandMode + how, "ATTN_TEST_HEARD=" + h.heard}, env...),
	})
	dir := t.TempDir()
	h.spec = harness.ErrandSpec{
		Dir: filepath.Join(dir, "errand"), Prompt: filepath.Join(dir, "card-errand.md"), Schema: []byte(`{"type":"object"}`),
		Packet: []byte(packetWords + "\n"), Size: harness.ErrandUsual, MaxTurns: 3, Timeout: 20 * time.Second,
	}
	if err := os.Mkdir(h.spec.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.spec.Prompt, []byte(promptWords), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// notes are what the fake wrote down under what, in order.
func (h *errandHome) notes(what string) []string {
	h.t.Helper()
	b, err := os.ReadFile(h.heard)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for line := range strings.Lines(string(b)) {
		if rest, ok := strings.CutPrefix(line, what+" "); ok {
			out = append(out, strings.TrimSuffix(rest, "\n"))
		}
	}
	return out
}

// asked is what the fake was told by each request, by its method.
func (h *errandHome) asked() (methods []string, params map[string]json.RawMessage) {
	h.t.Helper()
	params = map[string]json.RawMessage{}
	for _, line := range h.notes("told") {
		var m struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			h.t.Fatal(err)
		}
		methods = append(methods, m.Method)
		params[m.Method] = m.Params
	}
	return methods, params
}

// keptPrivate checks that nothing of the packet, or that Codex said beside the
// answer, is in what came of the errand, the log, the fake's arguments and
// environment, or a file but the fake's own notes; and that its process is gone.
func (h *errandHome) keptPrivate(res harness.ErrandResult, err error) {
	h.t.Helper()
	said, jsonErr := json.Marshal(res)
	if jsonErr != nil {
		h.t.Fatal(jsonErr)
	}
	places := map[string]string{"the result": string(said), "the error": fmt.Sprint(err), "the log": h.log.String()}
	for _, what := range []string{"args", "env"} {
		places["its "+what] = strings.Join(h.notes(what), "\n")
	}
	for _, dir := range []string{h.dir, filepath.Dir(h.spec.Dir)} {
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || path == h.spec.Prompt {
				return err
			}
			b, err := os.ReadFile(path)
			places["the file "+filepath.Base(path)] = string(b)
			return err
		}); err != nil {
			h.t.Fatal(err)
		}
	}
	for where, text := range places {
		for _, words := range []string{packetWords, promptWords, planted} {
			if strings.Contains(text, words) {
				h.t.Errorf("%s holds %q", where, words)
			}
		}
	}
	var pid int
	if err := json.Unmarshal([]byte(h.notes("pid")[0]), &pid); err != nil {
		h.t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		h.t.Errorf("its app-server is still there: %v", err)
	}
}

// An errand asks for a thread with no tools and nothing of the user's, sends
// the packet in the turn alone, and takes the answer, what it used and the model
// it chose.
func TestErrand(t *testing.T) {
	h := errandIn(t, "answers", "HOME=/Users/test", "CODEX_HOME=/elsewhere", "CODEX_THREAD_ID=x", "ATTN_INTERNAL=0",
		"OPENAI_API_KEY=k", "CODEX_API_KEY=k", "CODEX_ACCESS_TOKEN=k", "OPENAI_FEDERATION_RULE_ID=k", "OPENAI_IDENTITY_TOKEN_FILE=/k",
		"OPENAI_IDENTITY_TOKEN_SOURCE=k", "OPENAI_SPIFFE_AUDIENCE=k", "OPENAI_SPIFFE_ID=k",
		"CODEX_ROLLOUT_TRACE_ROOT=/traces", "CODEX_ANALYTICS_EVENTS_CAPTURE_FILE=/events")
	h.spec.Schema = []byte(`{"type":"object","properties":{"b":{"enum":["x","y"]},"a":{"type":"string","maxLength":200}},"required":["b","a"],"additionalProperties":false}`)
	res, err := h.a.Errand(t.Context(), h.spec)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != errandAnswer || res.Model != "gpt-6-luna" || res.Turns != 1 || res.Failed || res.Limited ||
		res.TokensIn != 50 || res.TokensCached != 30 || res.TokensOut != 20 || res.CostUSD != 0 {
		t.Errorf("the result: %+v, its answer %s", res, res.Output)
	}
	h.keptPrivate(res, err)

	methods, params := h.asked()
	if want := []string{"initialize", "initialized", "config/read", "account/read", "model/list", "thread/start", "turn/start"}; !slices.Equal(methods, want) {
		t.Errorf("asked %q, want %q", methods, want)
	}
	dir, err := json.Marshal(h.spec.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for method, want := range map[string]string{
		"initialize":  `{"capabilities":{"experimentalApi":true},"clientInfo":{"name":"attn","title":"attn","version":"1"}}`,
		"config/read": `{"cwd":` + string(dir) + `,"excludeOrigins":true}`,
		"thread/start": `{"approvalPolicy":"never","baseInstructions":"` + promptWords + `","cwd":` + string(dir) + `,"developerInstructions":"` + errandDeveloper +
			`","dynamicTools":[],"environments":[],"ephemeral":true,"isolatedDynamicTools":true,"model":"gpt-6-luna","sandbox":"read-only","serviceTier":"default"}`,
		"turn/start": `{"effort":"low","input":[{"text":"` + packetWords + `\n","type":"text"}],"outputSchema":` +
			`{"type":"object","properties":{"b":{"enum":["x","y"],"type":"string"},"a":{"type":"string","maxLength":200}},"required":["b","a"],"additionalProperties":false},"threadId":"thread-1"}`,
	} {
		if got := string(params[method]); got != want {
			t.Errorf("%s asks for\n%s\nwant\n%s", method, got, want)
		}
	}

	if got := h.notes("args")[0]; got != `["app-server","-c","otel.exporter=\"none\"","-c","otel.trace_exporter=\"none\"","-c","otel.metrics_exporter=\"none\""]` {
		t.Errorf("its arguments: %s", got)
	}
	var env []string
	if err := json.Unmarshal([]byte(h.notes("env")[0]), &env); err != nil {
		t.Fatal(err)
	}
	env = slices.DeleteFunc(env, func(kv string) bool {
		return strings.HasPrefix(kv, "ATTN_TEST_") || strings.HasPrefix(kv, "PWD=") || strings.HasPrefix(kv, "__CF")
	})
	if want := []string{"HOME=/Users/test", "ATTN_INTERNAL=1", "CODEX_HOME=" + h.dir}; !slices.Equal(env, want) {
		t.Errorf("its environment: %q, want %q", env, want)
	}
	if ProgramOf(append([]string{"codex"}, errandArgs...)) != ProgramServer {
		t.Error("the board takes an errand's app-server for something else")
	}
}

const (
	byUse       = "codex is signed in to a ChatGPT plan billed by use, as each errand would be: attn runs them on a plan with limits of its own alone"
	unknownPlan = "attn doesn't know the ChatGPT plan codex is signed in to, which may be billed by use, so it sent nothing: a newer attn may know it"
)

// An errand runs on a plan with limits of its own; one billed by use is refused,
// and so is one attn has no name for.
func TestCheckPlan(t *testing.T) {
	for plan, want := range map[string]string{
		"free": "", "go": "", "plus": "", "pro": "", "prolite": "", "promax": "", "team": "", "self_serve_business_prolite": "",
		"enterprise": "", "edu": "", "edu_plus": "", "edu_pro": "", "sci": "", "sci_plus": "",
		"self_serve_business_usage_based": byUse, "enterprise_cbp_usage_based": byUse, "enterprise_cbp_automation": byUse,
		"business": byUse, "ent26": byUse, "hc_consumption": byUse, "law": byUse, "finserv": byUse,
		"unknown": unknownPlan, "": unknownPlan, "PLANTED_usage_based": unknownPlan,
	} {
		got := ""
		if err := checkPlan(plan); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("the plan %q: %q, want %q", plan, got, want)
		}
	}
}

// No packet goes to a Codex that doesn't say the thread has no tools, that would
// send it anywhere but to ChatGPT, or whose account an errand mustn't be billed
// to.
func TestErrandSendsNoPacket(t *testing.T) {
	const (
		notAlone = "this Codex doesn't say that it begins an errand with no tools, so attn sent it nothing: codex update installs the newest"
		provider = "codex is set to another provider than OpenAI (model_provider in its config.toml), and attn runs errands on a ChatGPT plan alone"
		address  = "codex is set to reach OpenAI at another address than ChatGPT's (openai_base_url or chatgpt_base_url in its config.toml), and attn sends an errand to ChatGPT alone"
	)
	for _, tt := range []struct{ how, why string }{
		{"a gateway", provider},
		{"a gateway in OpenAI's place", address},
		{"the API in ChatGPT's place", address},
		{"a plain ChatGPT", address},
		{"another ChatGPT", address},
		{"settings in another form", "codex app-server's answer isn't of a form attn knows"},
		{"no settings to read", "codex couldn't read its settings: codex doctor may say why"},
		{"a thread at a gateway", provider},
		{"a thread at nobody's", "this Codex doesn't say which provider an errand would go to, so attn sent it nothing: codex update installs the newest"},
		{"has tools", notAlone},
		{"says it isn't alone", notAlone},
		{"says so in another form", notAlone},
		{"refuses the thread", "thread/start: codex app-server refused (code -32600)"},
		{"signed out", "codex is signed out: codex login signs in"},
		{"an API key", "codex is signed in with an API key, which each errand would be billed to: attn runs them on a ChatGPT plan alone, which codex login signs in to"},
		{"a plan billed by use", byUse},
		{"a plan nobody knows", unknownPlan},
		{"another provider", "codex isn't set to use a ChatGPT plan, and attn runs errands on one alone"},
		{"no account to read", "codex couldn't read its account: codex login status says how it is signed in"},
		{"no small model", "your Codex account lists no small model attn knows (gpt-…-luna or gpt-…-mini), so attn asked none"},
		{"ends as it starts", "codex app-server ended before it answered: exit status 1"},
	} {
		t.Run(tt.how, func(t *testing.T) {
			h := errandIn(t, tt.how)
			res, err := h.a.Errand(t.Context(), h.spec)
			if err == nil || err.Error() != tt.why || res.Output != nil || res.Limited || !res.Refused || !res.Unsent {
				t.Errorf("%+v, %v; want %s", res, err, tt.why)
			}
			h.keptPrivate(res, err)
			told := strings.Join(h.notes("told"), "\n")
			if strings.Contains(told, "PACKET") || strings.Contains(told, "turn/start") || strings.Contains(told, "login") {
				t.Errorf("it was told\n%s", told)
			}
			// A gateway doesn't get to see the prompt either.
			if (tt.why == address || tt.how == "a gateway") && strings.Contains(told, "thread/start") {
				t.Errorf("a thread was begun for it:\n%s", told)
			}
		})
	}
}

// What ends an errand with no answer: attn's words say why, and the result what
// it used, by which model.
func TestErrandFails(t *testing.T) {
	at := time.Unix(4000000000, 0)
	for _, tt := range []struct {
		how, why string
		turns    int
		limited  bool
		resets   time.Time
	}{
		{how: "goes on", why: "its turns ran out before it answered", turns: 3},
		{how: "goes on after an answer", why: "its turns ran out before it answered", turns: 4},
		{how: "says nothing", why: "it gave no answer", turns: 1},
		{how: "no JSON", why: "its answer isn't JSON", turns: 1},
		{how: "the 5h limit", why: "it ran into your Codex usage limit", turns: 1, limited: true, resets: at},
		{how: "both limits", why: "it ran into your Codex usage limit", turns: 1, limited: true, resets: at.Add(900000 * time.Second)},
		{how: "a limit with no reset", why: "it ran into your Codex usage limit", limited: true},
		{how: "no such model", why: "your Codex account lists gpt-6-luna, but may not use it"},
		{how: "another failure", why: "its run failed (other)"},
		{how: "a failure in words", why: "its run failed (something attn doesn't know)"},
		{how: "a failure without a word", why: "its run failed (no reason given)"},
		{how: "unauthorized", why: "codex is signed out: codex login signs in"},
		{how: "a 401", why: "codex is signed out: codex login signs in"},
		{how: "a 503", why: "its run failed (httpConnectionFailed)"},
		{how: "asks to run a command", why: "it asked for something an errand is never given (item/commandExecution/requestApproval), and was stopped"},
		{how: "asks something else", why: "it asked for something an errand is never given (something attn doesn't know), and was stopped"},
		{how: "begins a command", why: "it began something an errand is never given (commandExecution), and was stopped"},
		{how: "ends", why: "codex app-server ended before it answered"},
		{how: "ends badly", why: "codex app-server ended before it answered: exit status 3"},
		{how: "is killed", why: "codex app-server ended before it answered: signal: killed"},
		{how: "closes its output", why: "codex app-server ended before it answered"},
		{how: "a line too long", why: "codex app-server said more than attn reads of it, and was stopped"},
		{how: "too much", why: "codex app-server said more than attn reads of it, and was stopped"},
	} {
		t.Run(tt.how, func(t *testing.T) {
			h := errandIn(t, tt.how)
			res, err := h.a.Errand(t.Context(), h.spec)
			if err == nil || err.Error() != tt.why || res.Output != nil {
				t.Errorf("%+v, %v; want %s", res, err, tt.why)
			}
			if res.Model != "gpt-6-luna" || res.Turns != tt.turns || res.Limited != tt.limited || !res.Resets.Equal(tt.resets) || res.Unsent {
				t.Errorf("the result: %+v", res)
			}
			// What ends it for how Codex is signed in ends the next too.
			if standing := slices.Contains([]string{"no such model", "unauthorized", "a 401"}, tt.how); res.Refused != standing {
				t.Errorf("refused: %v, want %v", res.Refused, standing)
			}
			h.keptPrivate(res, err)
			told := strings.Join(h.notes("told"), "\n")
			if interrupted := strings.Contains(told, `"method":"turn/interrupt","params":{"threadId":"thread-1","turnId":"turn-1"}`); interrupted != strings.HasPrefix(tt.how, "goes on") {
				t.Errorf("interrupted: %v; told\n%s", interrupted, told)
			}
		})
	}
}

// A request of Codex's own is refused, by the id it came with.
func TestErrandRefusesWhatIsAsked(t *testing.T) {
	h := errandIn(t, "asks to run a command")
	if _, err := h.a.Errand(t.Context(), h.spec); err == nil {
		t.Fatal("it went on")
	}
	told := h.notes("told")
	if last := told[len(told)-1]; last != `{"error":{"code":-32601,"message":"attn answers no requests"},"id":"PLANTED"}` {
		t.Errorf("it was told %s last", last)
	}
}

// An answer in the last request to the model allowed is taken.
func TestErrandAnswersAtTheCap(t *testing.T) {
	h := errandIn(t, "answers at the cap")
	res, err := h.a.Errand(t.Context(), h.spec)
	if err != nil || string(res.Output) != errandAnswer || res.Turns != 3 || res.TokensIn != 150 {
		t.Errorf("%+v, %v", res, err)
	}
	if methods, _ := h.asked(); slices.Contains(methods, "turn/interrupt") {
		t.Errorf("asked %q", methods)
	}
}

// Past its time, or as the daemon stops, an errand's app-server is killed with
// what it started; so is what one that answered left behind, or its own process
// where that doesn't end.
func TestErrandLeavesNothing(t *testing.T) {
	for _, tt := range []struct {
		how      string
		timeout  time.Duration
		stop     bool
		why      string
		canceled bool
	}{
		{how: "hangs at hello", timeout: time.Second, why: "codex app-server ran past its time, and was stopped"},
		{how: "hangs", timeout: time.Second, why: "codex app-server ran past its time, and was stopped"},
		{how: "hangs and leaves a process", timeout: 3 * time.Second, why: "codex app-server ran past its time, and was stopped"},
		{how: "hangs and leaves a process", timeout: time.Minute, stop: true, why: "codex app-server was stopped: context canceled", canceled: true},
		{how: "answers and leaves a process", timeout: time.Minute},
		{how: "answers and doesn't end", timeout: time.Minute},
	} {
		t.Run(fmt.Sprintf("%s, %v", tt.how, tt.timeout), func(t *testing.T) {
			child := filepath.Join(t.TempDir(), "child")
			h := errandIn(t, tt.how, "ATTN_TEST_CHILD="+child)
			h.spec.Timeout = tt.timeout
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.stop {
				go cancelOnce(ctx, cancel, child)
			}
			began := time.Now()
			res, err := h.a.Errand(ctx, h.spec)
			if took := time.Since(began); took > 20*time.Second {
				t.Errorf("it took %v", took)
			}
			if tt.why == "" && (err != nil || string(res.Output) != errandAnswer) || tt.why != "" && (err == nil || err.Error() != tt.why) {
				t.Errorf("%+v, %v; want %q", res, err, tt.why)
			}
			if errors.Is(err, context.Canceled) != tt.canceled {
				t.Errorf("stopped by the daemon: %v", err)
			}
			if early := tt.how == "hangs at hello"; res.Refused != early || res.Unsent != early {
				t.Errorf("refused %v, unsent %v; want %v", res.Refused, res.Unsent, early)
			}
			h.keptPrivate(res, err)
			if strings.Contains(tt.how, "leaves") {
				if err := goneSoon(pidIn(t, child)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// However an errand ends, its app-server has a moment to end by itself, in which
// it may be renewing your sign-in; not past its time, nor as the daemon stops.
func TestErrandEndsByItself(t *testing.T) {
	for _, tt := range []struct {
		how       string
		cut, stop bool
	}{
		{how: "answers"},
		{how: "signed out"},
		{how: "goes on"},
		{how: "the 5h limit"},
		{how: "unauthorized"},
		{how: "asks to run a command"},
		{how: "begins a command"},
		{how: "goes silent", cut: true},
		{how: "goes silent", cut: true, stop: true},
	} {
		t.Run(fmt.Sprintf("%s, stopped %v", tt.how, tt.stop), func(t *testing.T) {
			h := errandIn(t, tt.how, "ATTN_TEST_RENEWS=1")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch {
			case tt.stop:
				go func() {
					h.waitTold(ctx, "turn/start")
					cancel()
				}()
			case tt.cut:
				h.spec.Timeout = time.Second
			}
			res, err := h.a.Errand(ctx, h.spec)
			if (err == nil) != (tt.how == "answers") {
				t.Errorf("%+v, %v", res, err)
			}
			if renewed := len(h.notes("renewed")) == 1; renewed == tt.cut {
				t.Errorf("it ended by itself: %v, want %v (%v)", renewed, !tt.cut, err)
			}
			h.keptPrivate(res, err)
		})
	}
}

// waitTold waits until the fake was told what, or ctx ends.
func (h *errandHome) waitTold(ctx context.Context, what string) {
	for ctx.Err() == nil {
		if b, err := os.ReadFile(h.heard); err == nil && strings.Contains(string(b), what) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// goneSoon waits for process pid, which was killed, to be reaped by whoever has
// it now.
func goneSoon(pid int) error {
	for range 500 {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("process %d is still there", pid)
}

// The model is the newest small one the account has that thinks little; a large
// one never stands in for it.
func TestSmallModel(t *testing.T) {
	// Each a name, then "hidden", or an effort in place of low.
	list := func(models ...string) []errandModel {
		out := make([]errandModel, 0, len(models))
		for _, m := range models {
			name, but, _ := strings.Cut(m, " ")
			effort := "low"
			if but != "" && but != "hidden" {
				effort = but
			}
			var e errandModel
			if err := json.Unmarshal(fmt.Appendf(nil, `{"model":%q,"hidden":%v,"supportedReasoningEfforts":[{"reasoningEffort":"max"},{"reasoningEffort":%q}]}`,
				name, but == "hidden", effort), &e); err != nil {
				t.Fatal(err)
			}
			out = append(out, e)
		}
		return out
	}
	for _, tt := range []struct {
		models []errandModel
		want   string
	}{
		{list("gpt-6.3-astra", "gpt-6-sol", "gpt-6-luna", "gpt-5.6-luna", "gpt-5.5"), "gpt-6-luna"},
		{list("gpt-5.6-luna", "gpt-5.10-luna", "gpt-5.9-luna"), "gpt-5.10-luna"},
		{list("gpt-6-luna", "gpt-6.1-luna"), "gpt-6.1-luna"},
		{list("gpt-7-mini", "gpt-5.6-luna"), "gpt-5.6-luna"},
		{list("gpt-5-mini", "gpt-5.4-mini", "gpt-5.5"), "gpt-5.4-mini"},
		{list("gpt-6-luna hidden", "gpt-5.6-luna"), "gpt-5.6-luna"},
		{list("gpt-6-luna medium", "gpt-5.6-luna"), "gpt-5.6-luna"},
		{list("gpt-6.3-astra", "gpt-6-lunatic", "gpt-6-luna-preview", "my-gpt-6-luna", "gpt-6..1-luna"), ""},
		{nil, ""},
	} {
		if got := smallModel(tt.models); got != tt.want {
			t.Errorf("smallModel(%+v) = %q, want %q", tt.models, got, tt.want)
		}
	}
}

// A Codex known to be older than the one attn looked at runs none, and neither
// does one that isn't there; one that doesn't say is asked.
func TestCanRunErrands(t *testing.T) {
	install := func(version string) string {
		at := filepath.Join(t.TempDir(), "releases", version+"-aarch64-apple-darwin", "bin", "codex")
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		return at
	}
	for _, tt := range []struct {
		bin, why  string
		cantStart bool
	}{
		{bin: install("0.180.0")},
		{bin: install("0.181.0")},
		{bin: "/opt/bin/codex"},
		{bin: install("0.179.2"), why: "the chief's errands need Codex 0.180.0 or later, the one attn checked them on, and this is 0.179.2: codex update installs the newest"},
		{why: "attn can't find codex: " + howToFind, cantStart: true},
	} {
		a := New(Config{Bin: tt.bin, Home: t.TempDir(), LookPath: func(string) (string, error) { return "", errors.New("not found") }})
		err := a.CanRunErrands()
		_, old := errors.AsType[*harness.NoDesk](err)
		if tt.why == "" && err != nil || tt.why != "" && (err == nil || !strings.HasSuffix(err.Error(), tt.why)) ||
			errors.Is(err, node.ErrCantStart) != tt.cantStart || old != (tt.why != "" && !tt.cantStart) {
			t.Errorf("CanRunErrands of %q: %v; want %q", tt.bin, err, tt.why)
		}
		if a.ErrandModel(harness.ErrandSmall) != "" {
			t.Error("it names a model before it asked for them")
		}
	}
}

// How Codex is set up is another as config.toml or auth.json is written or goes,
// or codex is another, and holds nothing of what is in them.
func TestSetUp(t *testing.T) {
	h := newHome(t)
	a := New(Config{Bin: "/opt/bin/codex", Home: h.dir})
	was := a.SetUp()
	for _, step := range []struct {
		name string
		do   func() error
	}{
		{"config.toml written", func() error {
			return os.WriteFile(filepath.Join(h.dir, "config.toml"), []byte("model = \"PLANTED\"\n"), 0o600)
		}},
		{"auth.json written", func() error { return os.WriteFile(filepath.Join(h.dir, "auth.json"), []byte("PLANTED"), 0o600) }},
		{"auth.json written again", func() error { return os.WriteFile(filepath.Join(h.dir, "auth.json"), []byte("PLANTED more"), 0o600) }},
		{"auth.json gone", func() error { return os.Remove(filepath.Join(h.dir, "auth.json")) }},
	} {
		if again := a.SetUp(); again != was {
			t.Errorf("before %s it is another", step.name)
		}
		if err := step.do(); err != nil {
			t.Fatal(err)
		}
		now := a.SetUp()
		if now == was || strings.Contains(now, planted) {
			t.Errorf("%s: %q, before it %q", step.name, now, was)
		}
		was = now
	}
	if New(Config{Bin: "/opt/other/codex", Home: h.dir}).SetUp() == was {
		t.Error("another codex is set up the same")
	}
}

// A schema's enums say their type, whatever its properties are called; the rest
// stays, in its order.
func TestTypedEnums(t *testing.T) {
	for in, want := range map[string]string{
		`{"properties":{"enum":{"type":"string"},"b":{"enum":["x"]}},"required":["b","enum"]}`: `{"properties":{"enum":{"type":"string"},"b":{"enum":["x"],"type":"string"}},"required":["b","enum"]}`,
		`{"type":"string","enum":["x"]}`:                                  `{"type":"string","enum":["x"]}`,
		`{"properties":{"l":{"type":"array","items":{"enum":["é\"x"]}}}}`: `{"properties":{"l":{"type":"array","items":{"enum":["é\"x"],"type":"string"}}}}`,
	} {
		got, err := typedEnums([]byte(in))
		if err != nil || string(got) != want {
			t.Errorf("typedEnums(%s) = %s, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"", "{", `{"a":}`, `{"a":1`} {
		if got, err := typedEnums([]byte(in)); err == nil {
			t.Errorf("typedEnums(%s) = %s", in, got)
		}
	}
}
