//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// errandTimeout is the errand time limit the attn TestErrands builds uses
// (internal/chief's errandTimeoutAt) instead of the real 120 s: long
// enough for the fake's answers, short enough that the hanging one doesn't
// stall the suite.
const errandTimeout = 10 * time.Second

// What the e2e transcripts hold that an errand must never pass on, or must
// strip: a tool's output, and a token planted in a prompt.
const (
	toolOutputMark = "SECRET-TOOL-OUTPUT"
	plantedToken   = "ghp_" + "e2eabcdefghijklmnopqrstuvwxyz0123456789"
	promptWords    = "e2e prompt: make the sync safe"
)

// errandNote is what the fake claude records of an errand's run.
type errandNote struct {
	Argv      []string `json:"argv"`
	Stdin     string   `json:"stdin"`
	Internal  string   `json:"attn_internal"`
	APIKey    bool     `json:"api_key"`
	AuthToken bool     `json:"auth_token"`
}

// fakeErrand is claude -p answering a chief's errand as the scenario in
// its agent's title (errand-<scenario>) asks: a card written; turns or
// budget exhausted (exit 1 with its result); a schema-breaking answer;
// garbage; a bare non-zero exit; hanging until attn kills it; or, for a
// tripwire, stuck. It records its argv, stdin and relevant environment
// first.
func fakeErrand(args []string) int {
	in, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	note, err := json.Marshal(errandNote{
		Argv: args, Stdin: string(in), Internal: os.Getenv("ATTN_INTERNAL"),
		APIKey: os.Getenv("ANTHROPIC_API_KEY") != "", AuthToken: os.Getenv("ANTHROPIC_AUTH_TOKEN") != "",
	})
	if err == nil {
		err = os.WriteFile(filepath.Join(os.Getenv(errandsEnv), fmt.Sprintf("%d-%d.json", time.Now().UnixNano(), os.Getpid())), note, 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	result := func(subtype string, isError bool, answer string) string {
		r := fmt.Sprintf(`{"type":"result","subtype":%q,"is_error":%v,"num_turns":%d,"total_cost_usd":0.04,"result":"the model's own words",`+
			`"usage":{"input_tokens":200,"cache_creation_input_tokens":8800,"cache_read_input_tokens":3000,"output_tokens":600}`,
			subtype, isError, map[bool]int{false: 1, true: 3}[isError])
		if answer != "" {
			r += `,"structured_output":` + answer
		}
		return r + "}"
	}
	card := func(verdict, why string) string {
		return `{"stands":"tests pass; waiting on review","next_step":"merge once approved","needs":"a review of the sync PR",` +
			`"decisions":["a mutex, not a queue"],"goal":"make the sync safe","health":{"verdict":"` + verdict + `","why":"` + why + `"}}`
	}
	if answer, ok := memoryAnswer(string(in)); ok {
		fmt.Println(result("success", false, answer))
		return 0
	}
	_, scenario, _ := strings.Cut(string(in), `"errand-`)
	scenario, _, _ = strings.Cut(scenario, `"`)
	switch scenario {
	case "write", "yours":
		fmt.Println(result("success", false, card("fine", "steady progress")))
	case "stuck":
		fmt.Println(result("success", false, card("stuck", "go test ./sync failed 3 times the same way")))
	case "max_turns":
		fmt.Println(result("error_max_turns", true, ""))
		return 1
	case "max_budget":
		fmt.Println(result("error_max_budget_usd", true, ""))
		return 1
	case "broken":
		fmt.Println(result("success", false, `{"stands":"x"}`))
	case "garbage":
		fmt.Println("not json at all")
	case "exit":
		fmt.Fprintln(os.Stderr, "boom: the API said your org's secret")
		return 3
	case "hang":
		time.Sleep(10 * time.Minute)
	default:
		fmt.Fprintf(os.Stderr, "fake claude: no errand scenario in its packet\n")
		return 2
	}
	return 0
}

// writeErrandTranscript gives s a conversation titled title: your prompt
// with a planted token, a tool call whose output must never reach an
// errand, and Claude's words; with failing, the same failing test run
// three times after start, a tripwire's turn.
func writeErrandTranscript(t *testing.T, configDir string, s session, title string, start time.Time, failing bool) {
	t.Helper()
	dir := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	n := 0
	head := func(typ string, at time.Time) string {
		n++
		return fmt.Sprintf(`{"parentUuid":null,"isSidechain":false,"type":%q,"uuid":"33333333-3333-4444-8555-%012d","timestamp":%q,"userType":"external",`+
			`"entrypoint":"cli","cwd":%q,"sessionId":%q,"version":"2.1.304","gitBranch":"main",`, typ, n, at.UTC().Format(time.RFC3339Nano), s.cwd, s.sessionID)
	}
	call := func(at time.Time, id, command string, failed bool) string {
		return head("assistant", at) + `"message":{"model":"claude-opus-5-5","id":"msg_` + id + `","type":"message","role":"assistant","content":[` +
			`{"type":"tool_use","id":"toolu_` + id + `","name":"Bash","input":{"command":"` + command + `"}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":20}}}` + "\n" +
			head("user", at.Add(time.Second)) + `"message":{"role":"user","content":[{"tool_use_id":"toolu_` + id + `","type":"tool_result","content":"` +
			toolOutputMark + ` --- FAIL: TestSync","is_error":` + strconv.FormatBool(failed) + `}]}}` + "\n"
	}
	at := start
	var lines strings.Builder
	lines.WriteString(head("user", at) + `"promptId":"p-1","message":{"role":"user","content":"` + promptWords + `, the token is ` + plantedToken + `"}}` + "\n" +
		call(at.Add(time.Second), "a1", "ls internal/sync", false) +
		head("assistant", at.Add(3*time.Second)) + `"message":{"model":"claude-opus-5-5","id":"msg_a2","type":"message","role":"assistant","content":[` +
		`{"type":"text","text":"I'll look at the sync first."}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":10}}}` + "\n")
	if failing {
		for i := range 3 {
			lines.WriteString(call(at.Add(time.Duration(10+i*10)*time.Second), fmt.Sprintf("f%d", i), "go test ./sync", true))
		}
	}
	lines.WriteString(`{"type":"ai-title","aiTitle":"` + title + `","sessionId":"` + s.sessionID + `"}` + "\n")
	if err := os.WriteFile(filepath.Join(dir, s.sessionID+".jsonl"), []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestErrands runs the chief's card errands end to end, the fake Claude
// (installed as 2.1.304) answering per scenario. Opening an agent runs its
// errand at once, two at a time: one hangs in one slot until attn stops it
// past errandTimeout while the rest run in the other. A tripwire during a
// turn runs one unasked, answered stuck, shown on the agent's view. Each
// argv is exactly the recipe with no packet text; the packet arrives on
// stdin without tool output or the planted token; no API key or token
// reaches it. The log names no agent's title or words.
func TestErrands(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "attn")
	build(t, bin, "-X github.com/samsar/attn/internal/chief.errandTimeoutAt="+errandTimeout.String())
	h := shortHome(t)
	// Errands are opt-in; this test is about them.
	if err := os.WriteFile(h.Config(), []byte(fullView+"chief:\n  errands: on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeDir, configDir, notes := t.TempDir(), t.TempDir(), t.TempDir()
	installVersion(t, self, claudeDir, "2.1.304")
	stopDaemonAtEnd(t, h)

	scenarios := []string{"hang", "write", "yours", "max_turns", "max_budget", "broken", "garbage", "exit"}
	sessions := make([]session, 0, len(scenarios)+1)
	for i, sc := range scenarios {
		s := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/errand-" + sc, name: "errand-" + sc + "-name",
			sessionID: fmt.Sprintf("00000000-0000-4000-8000-0000000e%04d", i), status: "idle"}
		writeErrandTranscript(t, configDir, s, "errand-"+sc, time.Now().Add(-time.Hour), false)
		sessions = append(sessions, s)
	}
	stuck := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/errand-stuck", name: "errand-stuck-name",
		sessionID: "00000000-0000-4000-8000-0000000e0099", status: "busy"}
	writeRegistry(t, configDir, stuck, time.Now().Add(-30*time.Minute))
	writeErrandTranscript(t, configDir, stuck, "errand-stuck", time.Now().Add(-10*time.Minute), true)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+filepath.Join(claudeDir, "claude"),
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, append(sessions, stuck)),
		errandsEnv+"="+notes,
		refreshesEnv+"="+filepath.Join(t.TempDir(), "refreshes"),
		"ANTHROPIC_API_KEY=sk-ant-"+"e2e-not-a-key",
		"ANTHROPIC_AUTH_TOKEN=e2e-not-a-token",
		"GORACE=atexit_sleep_ms=0",
	)

	out, code := attn(t, bin, env, "agents", "--plain")
	if code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	ids := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n") {
		if f := strings.Split(line, "\t"); len(f) == 9 {
			ids[strings.TrimPrefix(f[7], "errand-")] = f[2]
		}
	}
	if len(ids) != len(scenarios)+1 {
		t.Fatalf("agents %v, want one a scenario:\n%s", ids, out)
	}
	if out, code := attn(t, bin, env, "agent", "edit", ids["yours"], "--stands", "mine, by hand"); code != 0 {
		t.Fatalf("attn agent edit: exit %d\n%s", code, out)
	}

	c := client.New(h.Socket())
	errandOf := func(id string) (model.Errand, bool) {
		t.Helper()
		e, err := c.ChiefErrands(t.Context(), "", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range e.Errands {
			if x.Agent == id {
				return x, true
			}
		}
		return model.Errand{}, false
	}
	waitErrand := func(scenario string, done func(model.Errand) bool, within time.Duration) model.Errand {
		t.Helper()
		deadline := time.Now().Add(within)
		for {
			if e, ok := errandOf(ids[scenario]); ok && done(e) {
				return e
			}
			if time.Now().After(deadline) {
				e, _ := errandOf(ids[scenario])
				t.Fatalf("%s's errand: %+v after %s", scenario, e, within)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	ended := func(e model.Errand) bool { return e.State != model.ErrandRunning }
	open := func(scenario string) {
		t.Helper()
		if _, err := c.Act(t.Context(), ids[scenario], model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
			t.Fatal(err)
		}
	}

	// The hanging one takes a slot first; the tripwire's and those you open
	// share the other, one at a time.
	open("hang")
	waitErrand("hang", func(e model.Errand) bool { return e.State == model.ErrandRunning }, 20*time.Second)
	want := map[string]struct {
		state  model.ErrandState
		detail string
	}{
		"write":      {model.ErrandDone, ""},
		"yours":      {model.ErrandDone, ""},
		"max_turns":  {model.ErrandFailed, "its turns ran out before it answered"},
		"max_budget": {model.ErrandFailed, "its budget ran out before it answered"},
		"broken":     {model.ErrandFailed, "its answer broke the card's schema"},
		"garbage":    {model.ErrandFailed, "claude -p printed no result attn can read"},
		"exit":       {model.ErrandFailed, "claude -p exited with status 3"},
	}
	for _, sc := range scenarios[1:] {
		open(sc)
		e := waitErrand(sc, ended, time.Minute)
		if w := want[sc]; e.State != w.state || !strings.HasPrefix(e.Detail, w.detail) || e.Why != model.ErrandOpened {
			t.Errorf("%s's errand: %+v, want %s %q", sc, e, w.state, w.detail)
		}
	}

	// Written: the card as the errand answered, by the chief; your fields
	// left as you wrote them, and counted.
	card, err := c.Card(t.Context(), ids["write"], nil)
	if err != nil || card.Stands.Value != "tests pass; waiting on review" || card.Stands.By != model.AuthorChief ||
		card.Goal.Value != "make the sync safe" || card.Health.Value.Verdict != model.VerdictFine || card.Needs.Value != "a review of the sync PR" {
		t.Errorf("the card written: %+v, %v", card, err)
	}
	if e, _ := errandOf(ids["write"]); e.TokensIn != 9000 || e.TokensOut != 600 || e.TokensCached != 3000 || e.Scrubbed == 0 {
		t.Errorf("the written one's numbers: %+v", e)
	}
	card, err = c.Card(t.Context(), ids["yours"], nil)
	if e, _ := errandOf(ids["yours"]); err != nil || card.Stands.Value != "mine, by hand" || card.Stands.By != model.AuthorYou ||
		!slices.Equal(e.Yours, []string{model.FieldStands}) {
		t.Errorf("a field of yours: card %+v, errand %+v, %v", card.Stands, e, err)
	}

	// The tripwire's turn: three failures of the same call, judged stuck, on
	// the agent's view.
	e := waitErrand("stuck", ended, time.Minute)
	if e.State != model.ErrandDone || e.Why != model.ErrandTripwire || e.Tripwire != model.TripRepeatedFailure || e.Verdict != model.VerdictStuck {
		t.Errorf("the tripwire's errand: %+v", e)
	}
	if out, code := attn(t, bin, env, "agent", "show", ids["stuck"]); code != 0 || !strings.Contains(out, "how it's going   stuck: go test ./sync failed 3 times the same way") {
		t.Errorf("the stuck agent's view: exit %d\n%s", code, out)
	}
	all, err := c.ChiefErrands(t.Context(), "", 0)
	if err != nil || len(all.Stuck) != 1 || all.Stuck[0].Agent != ids["stuck"] || all.Today.Count != len(scenarios)+1 || all.Today.Cap != 150 {
		t.Errorf("the chief's errands: %+v, %v", all, err)
	}

	// The hanging one, killed past errandTimeout.
	e = waitErrand("hang", ended, errandTimeout+time.Minute)
	if e.State != model.ErrandFailed || e.Detail != "claude -p ran past its time, and was stopped" {
		t.Errorf("the hanging one: %+v", e)
	}

	checkErrandRuns(t, notes, filepath.Join(h.ChiefConfig(), "claude", "card-errand.md"), len(scenarios)+1)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	secrets := make([]string, 0, 6+2*(len(scenarios)+1))
	secrets = append(secrets, promptWords, plantedToken, toolOutputMark, "mine, by hand", "tests pass; waiting on review", "go test ./sync failed")
	for _, sc := range append(scenarios, "stuck") {
		secrets = append(secrets, "errand-"+sc+"-name", `"errand-`+sc+`"`)
	}
	checkLog(t, h, secrets)
}

// checkErrandRuns checks the n errand runs the fake claude recorded in
// dir: each argv exactly the recipe with prompt as its prompt file and no
// packet text; each packet on stdin without tool output or the planted
// token; each marked as attn's own work with no API key or token in its
// environment.
func checkErrandRuns(t *testing.T, dir, prompt string, n int) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) != n {
		t.Fatalf("%d errand runs noted, %v; want %d", len(files), err, n)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var run errandNote
		if err := json.Unmarshal(b, &run); err != nil {
			t.Fatal(err)
		}
		if len(run.Argv) != 20 || run.Argv[4] == "" {
			t.Fatalf("argv %q, want the recipe's 20", run.Argv)
		}
		recipe := []string{
			"-p", "--output-format", "json", "--json-schema", run.Argv[4], "--model", "sonnet", "--tools", "", "--safe-mode", "--strict-mcp-config",
			"--settings", `{"disableAllHooks":true,"apiKeyHelper":""}`, "--no-session-persistence", "--max-turns", "3", "--max-budget-usd", "0.3",
			"--system-prompt-file", prompt,
		}
		if !slices.Equal(run.Argv[:len(recipe)], recipe) || len(run.Argv) != len(recipe) {
			t.Errorf("argv %q\nwant %q", run.Argv, recipe)
		}
		if !json.Valid([]byte(run.Argv[4])) || !strings.Contains(run.Argv[4], `"health"`) {
			t.Errorf("the schema %q isn't the card's", run.Argv[4])
		}
		for _, a := range run.Argv {
			if strings.Contains(a, "errand-") || strings.Contains(a, "e2e prompt") {
				t.Errorf("packet text on the command line: %q", a)
			}
		}
		if !strings.Contains(run.Stdin, "# Its card") || !strings.Contains(run.Stdin, promptWords) || !strings.Contains(run.Stdin, "[removed]") ||
			strings.Contains(run.Stdin, plantedToken) || strings.Contains(run.Stdin, toolOutputMark) {
			t.Errorf("the packet:\n%s", run.Stdin)
		}
		if run.Internal != "1" || run.APIKey || run.AuthToken {
			t.Errorf("its environment: ATTN_INTERNAL=%q, an API key %v, a token %v", run.Internal, run.APIKey, run.AuthToken)
		}
	}
}
