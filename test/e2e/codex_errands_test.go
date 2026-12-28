//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

const (
	// errandsNoted, in Codex's home, has each errand's arguments, environment
	// and what it was told, and errandGoes lets one that waits answer.
	errandsNoted = "fake-errands"
	errandGoes   = "fake-errand-goes"
	// codexPacketWords are in the agent's conversation, and so in its packet.
	codexPacketWords = "e2e codex errand: make the sync safe"
)

// answerCodexErrand is the app-server of an errand of the chief's: it begins a
// thread with no tools, and answers its one turn once errandGoes is there.
func answerCodexErrand(dir string, args []string) error {
	notes, err := os.OpenFile(filepath.Join(dir, errandsNoted), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer notes.Close()
	fmt.Fprintf(notes, "argv %q\ninternal %s\nkey %v\n", args, os.Getenv("ATTN_INTERNAL"), os.Getenv("OPENAI_API_KEY") != "")
	requests := bufio.NewScanner(os.Stdin)
	requests.Buffer(nil, 1<<20)
	for requests.Scan() {
		fmt.Fprintf(notes, "told %s\n", requests.Bytes())
		var asked struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(requests.Bytes(), &asked); err != nil {
			return err
		}
		var result string
		switch asked.Method {
		case "initialize", "turn/start":
			result = `{}`
		case "config/read":
			result = `{"config":{"model_provider":null},"origins":{}}`
		case "account/read":
			result = `{"account":{"type":"chatgpt","email":"` + plantedAccount + `","planType":"plus"},"requiresOpenaiAuth":true}`
		case "model/list":
			result = `{"data":[{"model":"gpt-6-luna","hidden":false,"supportedReasoningEfforts":[{"reasoningEffort":"low"}]}],"nextCursor":null}`
		case "thread/start":
			result = `{"thread":{"id":"` + codexThread(99) + `"},"modelProvider":"openai","isolatedDynamicTools":true}`
		default:
			continue
		}
		fmt.Printf(`{"id":%d,"result":%s}`+"\n", asked.ID, result)
		if asked.Method != "turn/start" {
			continue
		}
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, errandGoes)); err == nil {
				break
			}
		}
		answer := `{"stands":"tests pass; waiting on review","next_step":"merge once approved","needs":"a review of the sync PR",` +
			`"decisions":["a mutex, not a queue"],"goal":"make the sync safe","health":{"verdict":"fine","why":"steady progress"}}`
		fmt.Printf(`{"method":"item/completed","params":{"threadId":%[1]q,"turnId":"t","item":{"type":"agentMessage","text":%[2]q}}}`+"\n"+
			`{"method":"thread/tokenUsage/updated","params":{"threadId":%[1]q,"turnId":"t","tokenUsage":{"total":{"totalTokens":9600,"inputTokens":9000,"cachedInputTokens":3000,"outputTokens":600}}}}`+"\n"+
			`{"method":"turn/completed","params":{"threadId":%[1]q,"turn":{"id":"t","status":"completed","error":null}}}`+"\n", codexThread(99), answer)
	}
	return requests.Err()
}

// With chief: harness: codex, an errand writes an agent's card through Codex:
// no agent of yours and on no board while it runs, its packet on stdin alone.
// The desk says that it can't run there, and what to do; with Codex off, so do
// the errands.
func TestCodexErrands(t *testing.T) {
	c := codexSetup(t)
	c.env = append(c.env, "OPENAI_API_KEY=e2e-not-a-key")
	const chief = "chief:\n  harness: codex\n  errands: cards\n"
	config := func(text string) {
		t.Helper()
		if err := os.WriteFile(c.attnHome.Config(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		restart(t, c.bin, c.env)
	}
	doctor := func(what string, want ...string) {
		t.Helper()
		waitForOutputWithin(t, what, 20*time.Second, func() (string, bool) {
			out, _ := attn(t, c.bin, c.env, "doctor")
			said := strings.Join(strings.Fields(out), " ")
			return out, !slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(said, w) })
		})
	}
	config("harnesses:\n  codex:\n    enabled: false\n" + chief)
	doctor("Codex off", "! chief can't start: attn doesn't run Codex (chief: harness: in config.yaml), so it starts no chief there: take chief: harness: out, or set it to claude",
		"✓ errands off: attn doesn't run Codex, the harness the chief runs on, so it runs no errands: harnesses: codex: enabled: true in config.yaml turns it on")

	config("harnesses:\n  codex:\n    enabled: true\n" + chief)
	const noDesk = "the chief's desk can't run on Codex yet, only its errands: chief: harness: in config.yaml says where both run, so for the desk set it to claude, the one harness that hosts the chief yet"
	doctor("Codex on", "! chief can't start: "+noDesk, "✓ errands on: 0 of 150 today; on Codex: what they read, Claude agents' text included, goes to OpenAI")
	api := client.New(c.attnHome.Socket())
	if _, err := api.StartChief(t.Context(), model.ChiefRequest{}, client.NewIdempotencyKey()); err == nil || !strings.Contains(err.Error(), noDesk) {
		t.Errorf("opening the desk: %v", err)
	}

	dir := c.folder(t, "own")
	_, send := c.start(t, dir, true, "--no-daemon")
	send("open " + codexThread(1))
	c.write(t, 1, codexBegin(1, 0, dir), codexTurn, codexPrompt(codexPacketWords), codexSays("tests pass"), codexDone)
	a := c.await(t, "an agent whose turn ended", func(a map[string]model.Agent) bool {
		one := a[codexThread(1)]
		return one.Because == model.BecauseTurnDone && one.Title == codexPacketWords
	})[codexThread(1)]
	before := c.board(t)
	if _, err := api.Act(t.Context(), a.ID, model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
		t.Fatal(err)
	}
	errand := func(what string, state model.ErrandState) model.Errand {
		t.Helper()
		var got model.Errands
		waitUntil(t, what, func() bool {
			var err error
			if got, err = api.ChiefErrands(t.Context(), "", 0); err != nil {
				t.Fatal(err)
			}
			return len(got.Errands) == 1 && got.Errands[0].State == state
		})
		return got.Errands[0]
	}
	errand("the errand to run", model.ErrandRunning)
	waitUntil(t, "Codex to have its packet", func() bool { return strings.Contains(c.notedErrands(t), "turn/start") })
	time.Sleep(3 * time.Second) // a look or two at what runs
	if during := c.board(t); len(during) != len(before) || len(c.agents(t)) != 1 {
		t.Errorf("the board while it runs: %+v, before it %+v", during, before)
	}
	if err := os.WriteFile(filepath.Join(c.home, errandGoes), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := errand("the errand to be done", model.ErrandDone)
	if e.Agent != a.ID || e.Model != "gpt-6-luna" || e.TokensIn != 6000 || e.TokensCached != 3000 || e.TokensOut != 600 || e.Turns != 1 || e.CostUSD != 0 {
		t.Errorf("its record: %+v", e)
	}
	card, err := api.Card(t.Context(), a.ID, nil)
	if err != nil || card.Stands.Value != "tests pass; waiting on review" || card.Stands.By != model.AuthorChief || card.Health.Value.Verdict != model.VerdictFine {
		t.Errorf("the card it wrote: %+v, %v", card, err)
	}
	if after := c.board(t); len(after) != len(before) {
		t.Errorf("the board after it: %+v", after)
	}
	doctor("once it ran", "✓ errands on: 1 of 150 today")

	noted := c.notedErrands(t)
	argv, told, _ := strings.Cut(noted, "\ntold ")
	if want := `argv ["app-server" "-c" "otel.exporter=\"none\"" "-c" "otel.trace_exporter=\"none\"" "-c" "otel.metrics_exporter=\"none\""]` + "\ninternal 1\nkey false"; argv != want {
		t.Errorf("it ran as\n%s\nwant\n%s", argv, want)
	}
	if !strings.Contains(told, codexPacketWords) || strings.Count(noted, "argv ") != 1 {
		t.Errorf("it was told\n%s", told)
	}
	stopDaemon(t, c.bin, c.env, c.attnHome, daemonPID(t, c.attnHome))
	checkLog(t, c.attnHome, []string{codexPacketWords, "tests pass", plantedAccount, "a mutex, not a queue"})
	// Of what is on disk only attn.db may hold the card, and what it was told.
	err = filepath.WalkDir(c.attnHome.ChiefConfig(), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), codexPacketWords) {
			t.Errorf("its packet is in %s", d.Name())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// notedErrands is what the fake wrote down of its errands, if any ran.
func (c codexTest) notedErrands(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(c.home, errandsNoted))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}
