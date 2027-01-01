//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// What TestHearing has the chief and its agents write, which no log line may hold.
const (
	plantedMessage = "keep both, plantedmessagezebra"
	plantedOutcome = "the change is in review, plantedoutcomezebra"
	plantedNews    = "the keys need you, plantednewszebra"
	plantedAnswer  = "the second, plantedanswerzebra"
	plantedStands  = "half done, plantedstandszebra"
	plantedRule    = "- decide small things yourself, plantedrulezebra"
	plantedDraft   = "# Review\n\nRead it, planteddraftzebra"
	plantedReason  = "it came up twice, plantedreasonzebra"
)

// TestHearing has the chief hear from its agents and answer them, end to end, with
// the fake Claude in attn's tmux: an agent ends its turn and another asks for an
// approval, and nothing is typed into the desk while text sits typed in it, nor
// while a terminal in use shows it; once you leave, one line of attn's has your answer
// to what the chief asked you, and names both.
// message_agent reaches the first, which goes on, and is refused for the second;
// tell_person lights the top of the board, which attn's own line didn't. A daemon
// killed after the first's next turn ended leaves the next one with that alone to
// tell, once. The first writes its own card through the attn mcp it was started
// with, and end_task ends it with its outcome, and tells what you said about it, which
// a lesson may keep.
func TestHearing(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := shortHome(t)
	srv := tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	if !installed.SaysPaste() {
		t.Skipf("tmux %s types nothing for attn: that needs 3.7", installed.Version)
	}
	env, bin, configDir := memoryEnv(t, self, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the daemon: exit %d\n%s", code, out)
	}
	c := client.New(h.Socket())
	watching(t, c)
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("start the chief: %v", err)
	}
	desk := awaitChief(t, c, "the desk listed", func(ch model.Chief) bool { return ch.Running && ch.Desk != nil && ch.Desk.RunID == ch.Run.ID }).Desk
	writePrompt(t, configDir, session{cwd: h.Chief(), sessionID: desk.SessionID}, plantedAsk)
	told := func() []string { return promptsOf(t, h.Chief()) }

	// Something is typed at the desk's prompt, and left there.
	shown := attachIn(t, bin, env, "chief")
	shown.waitFor(t, "the desk", func(s string) bool { return strings.Contains(s, hostedMark) })
	shown.send(t, "and then")
	shown.waitFor(t, "what was typed", func(s string) bool { return strings.Contains(s, "TYPED[and then]") })
	shown.send(t, "\x1c")
	if err := shown.exited(t); err != nil {
		t.Errorf("attn attach chief, detached: %v", err)
	}

	// Two agents: one's turn ends, and one asks for an approval.
	tool, projects := chiefTools(t, bin, env), t.TempDir()
	give := func(name string) (model.Task, string) {
		t.Helper()
		dir := filepath.Join(projects, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if out, isErr := tool("start_task", map[string]any{"title": "Task " + name, "folder": dir, "brief": plantedBrief, "done_when": name + " is done"}); isErr {
			t.Fatalf("start_task %s: %s", name, out)
		}
		all, err := c.Tasks(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range all.Requests[0].Tasks {
			if task.Title == "Task "+name && task.Agent != nil {
				return task, dir
			}
		}
		t.Fatalf("no agent has task %s: %+v", name, all)
		return model.Task{}, ""
	}
	parser, parserDir := give("parser")
	rotate, rotateDir := give("rotate")
	if err := os.WriteFile(filepath.Join(rotateDir, waitingName), []byte("permission prompt"), 0o600); err != nil {
		t.Fatal(err)
	}
	awaitChief(t, c, "the news to wait for what is typed", func(ch model.Chief) bool {
		return ch.News != nil && ch.News.Tasks == 2 && ch.News.Waits == "you to send what may be typed at the desk's prompt"
	})

	// It asks you something of the first, which you answer: that waits as the news does.
	if out, isErr := tool("tell_person", map[string]any{"text": "Which way?", "task": parser.ID, "choices": []string{"The first", "The second"}, "suggest": 1}); isErr {
		t.Errorf("tell_person, asking: %s", out)
	}
	ch, err := c.Chief(t.Context())
	if err != nil || len(ch.Says) != 1 || ch.Says[0].Task != parser.ID || len(ch.Says[0].Choices) != 2 {
		t.Fatalf("what it asks you: %+v, %v", ch.Says, err)
	}
	if ch, err = c.AnswerChief(t.Context(), ch.Says[0].ID, plantedAnswer); err != nil || len(ch.Says) != 0 || ch.News == nil || ch.News.Answers != 1 {
		t.Errorf("once you answered: says %+v, news %+v, %v", ch.Says, ch.News, err)
	}

	// You send it, and stay: the news waits for you to leave.
	shown = attachIn(t, bin, env, "chief")
	shown.waitFor(t, "the desk, as it was left", func(s string) bool { return strings.Contains(s, "TYPED[and then]") })
	shown.send(t, "\r")
	awaitChief(t, c, "the news to wait for you to leave, once the desk answered you", func(ch model.Chief) bool {
		return ch.WaitsOnYou() && ch.News != nil && strings.HasPrefix(ch.News.Waits, "you to leave the desk")
	})
	if _, err := c.Act(t.Context(), desk.ID, model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
		t.Fatal(err)
	}
	if got := told(); !slices.Equal(got, []string{"and then"}) {
		t.Errorf("while you were at the desk it took %q", got)
	}
	shown.send(t, "\x1c")
	if err := shown.exited(t); err != nil {
		t.Errorf("attn attach chief, detached: %v", err)
	}
	waitUntil(t, "attn's line", func() bool { return len(told()) == 2 })
	name := func(task model.Task) string {
		return task.ID + " \"" + task.Title + "\" (agent " + task.Agent.ID + ")"
	}
	both := "attn: the person answered \"Which way?\" about " + name(parser) + ": \"" + plantedAnswer + "\"; " + name(parser) + " ended its turn; " + name(rotate) + " needs an approval, which is the person's to give"
	if got := told()[1]; got != both {
		t.Errorf("the desk was told %q, want %q", got, both)
	}
	awaitChief(t, c, "the desk to have taken it", func(ch model.Chief) bool { return ch.News == nil })
	holds(t, "the board, not lit by a turn attn's line began", 5*time.Second, func() bool {
		ch, err := c.Chief(t.Context())
		return err == nil && !ch.WaitsOnYou() && ch.News == nil
	})

	// It answers the first, which goes on; the second's approval is yours, and it
	// tells you so.
	out, isErr := tool("message_agent", map[string]any{"task": parser.ID, "text": plantedMessage})
	if isErr || strings.TrimSpace(out) != "It took your message, and goes on." {
		t.Errorf("message_agent: %s", out)
	}
	if got := promptsOf(t, parserDir); len(got) != 2 || got[1] != "From your chief of staff: "+plantedMessage {
		t.Errorf("the first was told %q", got)
	}
	if out, isErr := tool("message_agent", map[string]any{"task": rotate.ID, "text": "yes"}); !isErr || !strings.Contains(out, "it needs an approval") {
		t.Errorf("message_agent to one on an approval: %s", out)
	}
	if got := promptsOf(t, rotateDir); len(got) != 1 {
		t.Errorf("the second was told %q", got)
	}
	if out, isErr := tool("tell_person", map[string]any{"text": plantedNews}); isErr {
		t.Errorf("tell_person: %s", out)
	}
	if out, code := attn(t, bin, env, "--snapshot", "120x30"); code != 0 || !strings.Contains(out, "chief has news") {
		t.Errorf("the board: exit %d\n%s", code, out)
	}

	// The first works on, and the daemon is killed once its turn has ended.
	atWork := filepath.Join(parserDir, busyName)
	if err := os.WriteFile(atWork, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the first to work", func() bool { return hostedAgent(t, bin, env, parser.Agent.ID).Activity == model.ActivityRunning })
	if err := os.Remove(atWork); err != nil {
		t.Fatal(err)
	}
	awaitChief(t, c, "news of the first's turn", func(ch model.Chief) bool { return ch.News != nil && ch.News.Tasks == 1 })
	if err := syscall.Kill(daemonPID(t, h), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the next daemon: exit %d\n%s", code, out)
	}
	watching(t, c)
	time.Sleep(30 * time.Second) // most of what news gathers for, and lines are apart
	awaitChief(t, c, "the next daemon to tell it", func(ch model.Chief) bool { return len(told()) > 2 && ch.News == nil })
	if got, want := told(), []string{"and then", both, "attn: " + name(parser) + " ended its turn"}; !slices.Equal(got, want) {
		t.Errorf("the desk was told %q, want %q", got, want)
	}

	// Its own card, through the attn mcp it was started with.
	starts := startsOf(t, parserDir)
	if len(starts) != 1 || len(starts[0]) != 8 || starts[0][2] != "--mcp-config" || !slices.Equal(starts[0][4:7], []string{"--allowedTools", "mcp__attn-task__card", "--"}) {
		t.Fatalf("the first's Claude was started %q", starts)
	}
	if out, isErr := ownCard(t, starts[0][3], env, map[string]any{"stands": plantedStands}); isErr {
		t.Errorf("card: %s", out)
	}
	for id, want := range map[string]string{parser.Agent.ID: plantedStands, rotate.Agent.ID: ""} {
		card, err := c.Card(t.Context(), id, nil)
		if err != nil || card.Stands.Value != want || want != "" && card.Stands.By != model.AuthorAgent {
			t.Errorf("%s stands %+v, %v; want %q", id, card.Stands, err, want)
		}
	}

	if out, isErr := tool("end_task", map[string]any{"task": parser.ID, "how": "done", "outcome": plantedOutcome}); isErr || !strings.Contains(out, "“"+plantedAnswer+"”, when you asked “Which way?”") {
		t.Errorf("end_task: %s", out)
	}
	d, err := c.Task(t.Context(), parser.ID)
	if err != nil || d.Task.Ended != model.TaskDone || d.Task.Outcome != plantedOutcome || d.Task.Agent == nil || d.Task.Agent.State != model.StateDone {
		t.Errorf("the first, ended: %+v, %v", d.Task, err)
	}
	waitUntil(t, "its Claude to end", func() bool { return !alive(parser.Agent.PID) })
	if ch, err := c.Chief(t.Context()); err != nil || ch.News != nil || len(ch.Says) != 1 || ch.Says[0].Text != plantedNews {
		t.Errorf("at the end: news %+v, says %+v, %v", ch.News, ch.Says, err)
	}
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("go to the desk: %v", err)
	}
	if ch, err := c.Chief(t.Context()); err != nil || ch.Says != nil {
		t.Errorf("once you went to the desk: says %+v, %v", ch.Says, err)
	}

	// What you answered is a lesson it may suggest, in your words, which your yes
	// keeps; a change to its instructions is written as you say yes, and taken back; and
	// a draft goes to your library.
	if out, isErr := tool("propose_lesson", map[string]any{"text": plantedAnswer, "task": parser.ID, "why": plantedReason}); isErr {
		t.Errorf("propose_lesson: %s", out)
	}
	if out, isErr := tool("propose_instructions", map[string]any{"with": plantedRule, "why": plantedReason}); isErr {
		t.Errorf("propose_instructions: %s", out)
	}
	if out, isErr := tool("sessions_review", map[string]any{"days": 30}); isErr || !strings.Contains(out, "Typed in 3 conversations or more") {
		t.Errorf("sessions_review: %s", out)
	}
	if out, isErr := tool("propose_library", map[string]any{"kind": "workflow", "name": "review", "text": plantedDraft, "why": plantedReason}); isErr {
		t.Errorf("propose_library: %s", out)
	}
	open, err := c.Proposals(t.Context(), model.ProposalsQuery{})
	if err != nil || len(open.Proposals) != 3 {
		t.Fatalf("its proposals: %+v, %v", open, err)
	}
	for _, p := range open.Proposals {
		if p.Lesson != nil && !p.Lesson.Yours {
			t.Errorf("your answer is the chief's words: %+v", p.Lesson)
		}
		if _, err := c.AcceptProposal(t.Context(), p.ID, model.AcceptRequest{}); err != nil {
			t.Errorf("accept a %s: %v", p.Kind, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(h.Library(), "workflows", "review.md")); err != nil || string(got) != plantedDraft+"\n" {
		t.Errorf("the draft in your library: %q, %v", got, err)
	}
	if out, isErr := tool("memory_wake", map[string]any{}); isErr || !strings.Contains(out, plantedAnswer) {
		t.Errorf("memory_wake, once you kept it: %s", out)
	}
	if out, isErr := tool("propose_lesson", map[string]any{"text": plantedAnswer, "why": plantedReason}); !isErr {
		t.Errorf("the same lesson again: %s", out)
	}
	if out, code := attn(t, bin, env, "chief", "instructions"); code != 0 || !strings.HasPrefix(out, plantedRule+"\n") || !strings.Contains(out, "version 2, the chief's, accepted") {
		t.Errorf("attn chief instructions: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "chief", "instructions", "--undo"); code != 0 || !strings.Contains(out, "(nothing in them)") {
		t.Errorf("attn chief instructions --undo: exit %d\n%s", code, out)
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{plantedRule, plantedDraft, plantedReason, plantedAsk, plantedBrief, plantedMessage, plantedOutcome, plantedNews, plantedAnswer, plantedStands, "Task parser"})
}

// ownCard calls the card tool of the one server the MCP config at path names, as
// the agent it was written for does.
func ownCard(t *testing.T, path string, env []string, args map[string]any) (string, bool) {
	t.Helper()
	var cfg struct {
		Servers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	server, ok := cfg.Servers["attn-task"]
	if !ok || len(cfg.Servers) != 1 {
		t.Fatalf("its MCP config: %s", b)
	}
	cmd := exec.CommandContext(t.Context(), server.Command, server.Args...)
	cmd.Env = env
	for name, value := range server.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "card", Arguments: args})
	if err != nil || len(res.Content) != 1 {
		t.Fatalf("card: %+v, %v", res, err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}
