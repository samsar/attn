package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

func TestAgentActions(t *testing.T) {
	startAPI(t, boardRuns(), healthy)
	id := state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}

	if code := c.run("agent", "wait", id, "--on", "time", "--until", "2h"); code != 0 {
		t.Fatalf("wait on a time: exit %d: %s", code, c.stderr.String())
	}
	if want := id + "  ◌ waiting  waiting until 14:00  fix token refresh race  (change "; !strings.HasPrefix(c.stdout.String(), want) {
		t.Errorf("wait on a time printed %q, want it to start %q", c.stdout.String(), want)
	}

	if code := c.run("agent", "wait", id, "--on", "review", "--note", "from infra", "--json"); code != 0 {
		t.Fatalf("wait: exit %d: %s", code, c.stderr.String())
	}
	var res model.ActionResult
	if err := json.Unmarshal(c.stdout.Bytes(), &res); err != nil || res.Agent.Detail != "waiting: review · from infra" || res.Change == 0 {
		t.Fatalf("wait --json: %v %+v", err, res)
	}

	if code := c.run("agent", "resume", id); code != 0 {
		t.Fatalf("resume: exit %d", code)
	}
	if code := c.run("agent", "resume", id); code != 0 || !strings.HasSuffix(c.stdout.String(), "(unchanged)\n") {
		t.Errorf("a second resume: exit %d, %q", code, c.stdout.String())
	}

	// The daemon's refusals are the command's errors.
	for _, args := range [][]string{
		{"agent", "explode", id},
		{"agent", "park", "a-ffffffffffff"},
		{"agent", "wait", id, "--on", "weather"},
	} {
		if code := c.run(args...); code != exitFailure || !strings.HasPrefix(c.stderr.String(), "attn: ") {
			t.Errorf("%q: exit %d, stderr %q", args, code, c.stderr.String())
		}
	}
}

// park_until is gone: the command names what to run instead before it
// parses --until (18:00 isn't a time it takes) or asks the daemon; a word
// that isn't an agent's id becomes <id>.
func TestAgentParkUntilIsGone(t *testing.T) {
	for id, wait := range map[string]string{
		"a-000000000001":     "attn agent wait a-000000000001 --on time --until T",
		"fix the token race": "attn agent wait <id> --on time --until T",
	} {
		c := &testCLI{t: t}
		code := c.run("agent", "park_until", id, "--until", "18:00")
		want := "attn: park_until is gone: " + wait + " waits on a time, the agent back at it\n"
		if code != exitUsage || !strings.HasPrefix(c.stderr.String(), want) || c.ensured != 0 {
			t.Errorf("%s: exit %d, stderr %q, daemon started %d times; want 2, %q first, no daemon", id, code, c.stderr.String(), c.ensured, want)
		}
	}
	c := &testCLI{t: t}
	if code := c.run("agent", "--help"); code != 0 || strings.Contains(c.stdout.String(), "park_until") {
		t.Errorf("attn agent --help: exit %d, still offering park_until: %v", code, strings.Contains(c.stdout.String(), "park_until"))
	}
}

// The daemon refuses to resume an agent whose process has ended; the
// command says how to pick it up, exits 1 and leaves the agent unchanged.
func TestAgentResumeOnceItsProcessEnded(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	id := state.AgentID("local", "pid:2:2")
	c := &testCLI{t: t}
	if code := c.run("agent", "done", id); code != 0 {
		t.Fatalf("done: exit %d: %s", code, c.stderr.String())
	}
	runs := boardRuns()
	s.Node.Set(node.Snapshot{Runs: []node.Run{runs[0], runs[2], runs[3]}, Health: healthy}) // pid:2:2 ends
	archived := func() string {
		t.Helper()
		if code := c.run("agents", "--archived", "--plain"); code != 0 {
			t.Fatalf("--archived: exit %d: %s", code, c.stderr.String())
		}
		return c.stdout.String()
	}
	before := archived()
	if !strings.Contains(before, id+"\tmarked_done\t0s\tended\t") {
		t.Fatalf("archived:\n%s", before)
	}

	code := c.run("agent", "resume", id)
	want := "attn: its process has ended, and attn can't start Claude here; to pick it up, run this in a terminal: " +
		"cd /Users/test/projects/attn && claude --resume 00000000-0000-4000-8000-000000000001\n"
	if code != exitFailure || c.stderr.String() != want || c.stdout.Len() != 0 {
		t.Errorf("resume: exit %d, stdout %q, stderr %q", code, c.stdout.String(), c.stderr.String())
	}
	if after := archived(); after != before {
		t.Errorf("a refused resume changed the Archived view:\n%s\nwas\n%s", after, before)
	}
}

// Where the daemon starts agents, resuming an agent whose process ended
// restarts it in attn's tmux and names the run (listed, or still resuming
// when the command returns). One whose conversation never began has no
// transcript, so it starts fresh, saying why.
func TestAgentResumeHosted(t *testing.T) {
	for _, tt := range []struct {
		name          string
		listed, fresh bool
		want          []string
	}{
		{"listed", true, false, []string{"(resumed in attn's tmux as r-"}},
		{"not yet listed", false, false, []string{"(resuming in attn's tmux as r-"}},
		{"never begun, listed", true, true, []string{"(started again in attn's tmux as r-", ": it had no conversation yet)"}},
		{"never begun, not yet listed", false, true, []string{"(starting again in attn's tmux as r-", ": it had no conversation yet)"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runs := boardRuns()
			runs[1].Cwd, runs[1].Conversation.SessionID = t.TempDir(), "00000000-0000-4000-8000-000000000002"
			if tt.fresh {
				runs[1].Conversation.Title = ""
			}
			n := apitest.NewNode(node.Snapshot{Runs: runs, Health: healthy})
			s := apitest.Start(t, n, apitest.Options{
				Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, Hosts: true,
				API: func(o *api.Options) {
					o.LoginEnv = func(context.Context) ([]string, error) { return []string{"HOME=/Users/test"}, nil }
				},
			})
			t.Setenv("ATTN_HOME", s.Home)
			if !tt.fresh {
				n.SetTranscripts(found{})
			}
			id := state.AgentID("local", "pid:2:2")
			c := &testCLI{t: t}
			if code := c.run("agent", "done", id); code != 0 {
				t.Fatalf("done: exit %d: %s", code, c.stderr.String())
			}
			n.Set(node.Snapshot{Runs: []node.Run{runs[0], runs[2], runs[3]}, Health: healthy}) // pid:2:2 ends
			n.SetStart(func(_ context.Context, spec node.RunSpec) (node.Started, error) {
				if !tt.listed {
					return node.Started{ID: spec.ID}, nil
				}
				back := runs[1]
				back.Key, back.Terminal, back.RunID = "pid:9:9", model.TerminalTmux, spec.ID
				n.Set(node.Snapshot{Runs: []node.Run{runs[0], back, runs[2], runs[3]}, Health: healthy})
				return node.Started{ID: spec.ID, Key: back.Key}, nil
			})
			code := c.run("agent", "resume", id)
			for _, want := range tt.want {
				if code != 0 || !strings.Contains(c.stdout.String(), want) {
					t.Errorf("resume: exit %d, stdout %q, stderr %q; want %q", code, c.stdout.String(), c.stderr.String(), want)
				}
			}
		})
	}
}

// attn agent resume says where a conversation is open that it doesn't resume for that,
// and attn agent show does after it, with no command: one that resumes it by hand would
// open it a second time.
func TestAgentResumeOpenElsewhere(t *testing.T) {
	runs := boardRuns()
	runs[1].Harness, runs[1].Cwd, runs[1].Conversation.SessionID = model.HarnessAntigravity, t.TempDir(), "00000000-0000-4000-8000-000000000002"
	health := healthy
	health.Harnesses = append(slices.Clone(healthy.Harnesses), node.HarnessHealth{Harness: model.HarnessAntigravity, LastAttempt: cliNow, LastSuccess: cliNow})
	n := apitest.NewNode(node.Snapshot{Runs: runs, Health: health})
	n.WithHarness(node.HarnessInfo{ID: model.HarnessAntigravity, Name: "Antigravity"})
	s := apitest.Start(t, n, apitest.Options{
		Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, Hosts: true,
		API: func(o *api.Options) {
			o.LoginEnv = func(context.Context) ([]string, error) { return []string{"HOME=/Users/test"}, nil }
		},
	})
	t.Setenv("ATTN_HOME", s.Home)
	n.SetStart(func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: in Ghostty", node.ErrInUse)
	})
	id := state.AgentID("local", "pid:2:2")
	c := &testCLI{t: t}
	if code := c.run("agent", "wait", id, "--on", "ci"); code != 0 { // so that it stays on the board
		t.Fatalf("wait: exit %d: %s", code, c.stderr.String())
	}
	n.Set(node.Snapshot{Runs: []node.Run{runs[0], runs[2], runs[3]}, Health: health}) // pid:2:2 ends

	code := c.run("agent", "resume", id)
	const why = "its conversation is open in another process: in Ghostty; end it there, then resume it here"
	if code != exitFailure || c.stderr.String() != "attn: "+why+"\n" || c.stdout.Len() != 0 {
		t.Errorf("resume: exit %d, stdout %q, stderr %q", code, c.stdout.String(), c.stderr.String())
	}
	if starts := n.Starts(); len(starts) != 1 || starts[0].Resume == "" {
		t.Errorf("asked the node for %+v, want one resume", starts)
	}
	for _, args := range [][]string{{"agent", "show", id}, {"agents", "--plain"}, {"agent", "events", id}} {
		if code := c.run(args...); code != 0 || strings.Contains(c.stdout.String(), "--conversation") || strings.Contains(c.stdout.String(), "agy ") {
			t.Errorf("%q: exit %d, stderr %q, stdout %s", args, code, c.stderr.String(), c.stdout.String())
		}
	}
}

// done and drop on a hosted agent end its Claude: at once at its prompt;
// while it works, only with --end or --keep-running, which the error
// names. A session you started yourself is never ended (--end refused).
// The flags go with done and drop only, one at a time.
func TestAgentDoneEndsHostedClaude(t *testing.T) {
	runs := boardRuns()
	runs[1].Terminal, runs[1].RunID = model.TerminalTmux, "r-000000000002"
	runs[2].Terminal, runs[2].RunID = model.TerminalTmux, "r-000000000003"
	startAPI(t, runs, healthy)
	idle, working, yours := state.AgentID("local", "pid:2:2"), state.AgentID("local", "pid:3:3"), state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}

	if code := c.run("agent", "done", idle); code != 0 || !strings.Contains(c.stdout.String(), "; attn is ending its Claude, r-000000000002)") {
		t.Errorf("done at its prompt: exit %d, %q, %q", code, c.stdout.String(), c.stderr.String())
	}
	if code := c.run("agent", "done", working); code != exitFailure ||
		c.stderr.String() != "attn: “pid:3:3-name” is working: --end ends its Claude anyway, and --keep-running leaves it running\n" {
		t.Errorf("done as it works: exit %d, %q", code, c.stderr.String())
	}
	if code := c.run("agent", "done", working, "--keep-running", "--json"); code != 0 {
		t.Fatalf("done --keep-running: exit %d, %q", code, c.stderr.String())
	}
	var res model.ActionResult
	if err := json.Unmarshal(c.stdout.Bytes(), &res); err != nil || res.Ending != "" || res.Agent.State != model.StateDone {
		t.Errorf("done --keep-running --json: %v %+v", err, res)
	}
	if code := c.run("agent", "drop", working, "--end"); code != 0 || !strings.Contains(c.stdout.String(), "; attn is ending its Claude, r-000000000003)") {
		t.Errorf("drop --end: exit %d, %q, %q", code, c.stdout.String(), c.stderr.String())
	}
	if code := c.run("agent", "done", yours, "--end"); code != exitFailure || !strings.Contains(c.stderr.String(), "attn never ends a Claude it didn't start") {
		t.Errorf("done --end of one of yours: exit %d, %q", code, c.stderr.String())
	}
	for _, args := range [][]string{
		{"agent", "done", yours, "--end", "--keep-running"},
		{"agent", "park", yours, "--end"},
		{"agent", "resume", yours, "--keep-running"},
	} {
		if code := c.run(args...); code != exitUsage {
			t.Errorf("%q: exit %d, %q", args, code, c.stderr.String())
		}
	}
}

type found struct{}

func (found) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}}, nil
}

func TestParseUntil(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	if got, err := parseUntil("90m", now); err != nil || !got.Equal(now.Add(90*time.Minute)) {
		t.Errorf("90m: %s, %v", got, err)
	}
	if got, err := parseUntil("2026-10-04T09:00:00-04:00", now); err != nil || !got.Equal(time.Date(2026, 10, 4, 13, 0, 0, 0, time.UTC)) {
		t.Errorf("RFC 3339: %s, %v", got, err)
	}
	for _, bad := range []string{"", "-1h", "tomorrow", "17:00"} {
		if _, err := parseUntil(bad, now); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// cliFacts answers every facts read with a prompt, Claude's words and a
// commit, two files and a PR among them.
type cliFacts struct{}

func (cliFacts) Facts(_ context.Context, q node.FactsQuery) (model.Facts, error) {
	return model.Facts{
		SessionID: q.SessionID, Since: q.Since,
		Prompt:    &model.Fact{Text: "keep two commas an error\nand say why", At: cliNow.Add(-20 * time.Minute), From: model.FromTranscript},
		Words:     &model.Fact{Text: "Done: two commas stay an error.", At: cliNow.Add(-5 * time.Minute), From: model.FromTranscript},
		ToolCalls: model.Fact{Count: 6, At: cliNow.Add(-6 * time.Minute), From: model.FromTranscript},
		Files:     model.Fact{Count: 2, Items: []string{"parser.go", "parser_test.go"}, From: model.FromTranscript},
		Commits:   model.Fact{Count: 1, Items: []string{"fix(widget): two commas stay an error"}, From: model.FromTranscript},
		PRs:       &model.Fact{Count: 1, Items: []string{"test/alpha#8"}, From: model.FromPRLink},
	}, nil
}

// The chief's assessment follows the card's fields, and Claude's recap
// follows its last words.
func TestAgentShowHealth(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	s.Node.SetFacts(recapFacts{})
	id := state.AgentID("local", "pid:1:1")
	stuck := model.HealthLine{Verdict: model.VerdictStuck, Why: "TestSync failed 4 times the same way"}
	if _, err := s.State.WriteErrandCard(id, 0, model.CardPatch{Health: &stuck}, "e-000000000001", 0, cliNow); err != nil {
		t.Fatal(err)
	}
	c := &testCLI{t: t}
	if code := c.run("agent", "show", id); code != 0 {
		t.Fatalf("show: exit %d: %s", code, c.stderr.String())
	}
	for _, want := range []string{
		"links            –\nhow it's going   stuck: TestSync failed 4 times the same way  · chief, 0s ago · changed\n",
		"its last words   Done: two commas stay an error.  · transcript, 5m ago\nits recap        Two commas stay an error now.  · recap, 1m ago\n",
	} {
		if !strings.Contains(c.stdout.String(), want) {
			t.Errorf("show printed:\n%s\nwant it to hold:\n%s", c.stdout.String(), want)
		}
	}
}

type recapFacts struct{}

func (recapFacts) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	f, err := cliFacts{}.Facts(ctx, q)
	f.Recap = &model.Fact{Text: "Two commas stay an error now.", At: cliNow.Add(-time.Minute), From: model.FromRecap}
	return f, err
}

func TestAgentShow(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	s.Node.SetFacts(cliFacts{})
	s.Node.SetProcess("pid:1:1", model.Process{
		PID: 100, StartedAt: cliNow.Add(-3 * time.Hour), Processes: 4,
		Under:      []model.ProcessCount{{Name: "zsh", Count: 2}, {Name: "curio-mcp", Count: 1}},
		CPUPercent: 12.4, CPUSince: cliNow.Add(-2 * time.Second), MemoryBytes: 858_000_000, ReadAt: cliNow,
	})
	id := state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}
	if code := c.run("agent", "edit", id, "--goal", "refresh tokens safely", "--decision", "a mutex, not a queue", "--decision", "keep the old token 30s",
		"--link", "https://github.com/test/alpha/pull/8 the PR"); code != 0 {
		t.Fatalf("edit: exit %d: %s", code, c.stderr.String())
	}
	if code := c.run("agent", "show", id); code != 0 {
		t.Fatalf("show: exit %d: %s", code, c.stderr.String())
	}
	want := id + "   ◆ needs you · approval\n" +
		"title            fix token refresh race\n" +
		"detail           permission prompt\n" +
		"in state         14m · age 0s\n" +
		"goal             refresh tokens safely  · you, 0s ago\n" +
		"done when        –\n" +
		"where it stands  –\n" +
		"next step        –\n" +
		"needs from you   –\n" +
		"decisions        a mutex, not a queue  · you, 0s ago\n" +
		"                 keep the old token 30s\n" +
		"links            https://github.com/test/alpha/pull/8  the PR  · you, 0s ago\n" +
		"since            you never looked: from its beginning\n" +
		"your prompt      keep two commas an error  · transcript, 20m ago\n" +
		"its last words   Done: two commas stay an error.  · transcript, 5m ago\n" +
		"tool calls       6  · transcript\n" +
		"files edited     2: parser.go, parser_test.go  · transcript\n" +
		"commits          1: fix(widget): two commas stay an error  · transcript\n" +
		"PRs linked       1: test/alpha#8  · pr-link\n" +
		"folder           /Users/test/projects/atlas\n" +
		"terminal         –\n" +
		"host             test\n" +
		"model            – · ctx 62%\n" +
		"session          00000000-0000-4000-8000-000000000001\n" +
		"conversation     1 of 1\n" +
		"process          pid 100 · up 3h\n" +
		"processes        4: the agent, and under it zsh ×2, curio-mcp\n" +
		"cpu              12% of one core, all 4, over the last 2s\n" +
		"memory           858 MB, all 4\n"
	if got := c.stdout.String(); got != want {
		t.Errorf("show printed:\n%s\nwant:\n%s", got, want)
	}

	if code := c.run("agent", "show", id, "--json"); code != 0 {
		t.Fatalf("show --json: exit %d", code)
	}
	var got shown
	if err := json.Unmarshal(c.stdout.Bytes(), &got); err != nil || got.Agent.ID != id || got.Process == nil || got.Process.Processes != 4 || got.HostName != "test" ||
		got.Card.Goal.Value != "refresh tokens safely" || len(got.Card.Decisions.Value) != 2 || got.Facts == nil || got.Facts.ToolCalls.Count != 6 {
		t.Errorf("show --json: %v %+v", err, got)
	}

	// A process of another user's under it is counted but left out of the
	// numbers, which say so.
	s.Node.SetProcess("pid:1:1", model.Process{
		PID: 100, StartedAt: cliNow.Add(-3 * time.Hour), Processes: 4, Unreadable: 1,
		Under:      []model.ProcessCount{{Name: "zsh", Count: 2}, {Name: "sudo", Count: 1}},
		CPUPercent: 12.4, CPUSince: cliNow.Add(-2 * time.Second), MemoryBytes: 858_000_000, ReadAt: cliNow,
	})
	if code := c.run("agent", "show", id); code != 0 || !strings.HasSuffix(c.stdout.String(),
		"processes        4: the agent, and under it zsh ×2, sudo\n"+
			"can't read       1, another user's: left out below\n"+
			"cpu              12% of one core, 3 of 4, over the last 2s\n"+
			"memory           858 MB, 3 of 4\n") {
		t.Errorf("with one it can't read: exit %d\n%s", code, c.stdout.String())
	}

	// Unreadable processes leave the rest printed with the reason, and the
	// exit status says something is missing.
	s.Node.FailProcesses(errors.New("list the processes: operation not permitted"))
	why := "read the processes of " + id + ": list the processes: operation not permitted"
	if code := c.run("agent", "show", id); code != exitDegraded ||
		!strings.Contains(c.stdout.String(), "conversation     1 of 1\nprocess          can't read its processes: "+why) {
		t.Errorf("with its processes unreadable: exit %d\n%s", code, c.stdout.String())
	}
	if code := c.run("agent", "show", id, "--json"); code != exitDegraded || !strings.Contains(c.stdout.String(), `"process_error": "`+why) {
		t.Errorf("with its processes unreadable, --json: exit %d\n%s", code, c.stdout.String())
	}
	s.Node.FailProcesses(nil)

	if code := c.run("agent", "show", state.AgentID("local", "pid:2:2")); code != 0 || strings.Contains(c.stdout.String(), "process") {
		t.Errorf("without a process: exit %d\n%s", code, c.stdout.String())
	}
	if code := c.run("agent", "drop", state.AgentID("local", "pid:2:2")); code != 0 {
		t.Fatalf("drop: exit %d: %s", code, c.stderr.String())
	}
	if code := c.run("agent", "show", state.AgentID("local", "pid:2:2")); code != 0 || !strings.Contains(c.stdout.String(), "\nleft             you dropped it · session still open\n") {
		t.Errorf("off the board: exit %d\n%s", code, c.stdout.String())
	}
	if code := c.run("agent", "show", "a-ffffffffffff"); code != exitFailure {
		t.Errorf("an unknown agent: exit %d", code)
	}
}

// attn agent edit writes only the named fields at the version it read: an
// empty one clears it, a cleared title reverts to Claude's, a list
// replaces the card's, and --decision "" or --link "" alone clears it. It
// prints the card with who wrote each field. Card flags go with edit only.
func TestAgentEdit(t *testing.T) {
	startAPI(t, boardRuns(), healthy)
	id := state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}
	if code := c.run("agent", "edit", id, "--title", "mine", "--done-when", "CI green", "--stands", "tests pass", "--next-step", "open the PR",
		"--needs", "a review", "--decision", "a mutex", "--link", "https://example.test/12", "--json"); code != 0 {
		t.Fatalf("edit: exit %d: %s", code, c.stderr.String())
	}
	var card model.Card
	if err := json.Unmarshal(c.stdout.Bytes(), &card); err != nil || card.Version != 1 || card.Title.Value != "mine" || card.Title.By != model.AuthorYou ||
		card.DoneWhen.Value != "CI green" || card.Stands.Value != "tests pass" || card.NextStep.Value != "open the PR" || card.Needs.Value != "a review" ||
		len(card.Decisions.Value) != 1 || len(card.Links.Value) != 1 || card.Links.Value[0] != (model.Link{URL: "https://example.test/12"}) {
		t.Fatalf("edit --json: %v %+v", err, card)
	}
	if code := c.run("agent", "show", id); code != 0 || !strings.Contains(c.stdout.String(), "title            mine (yours; Claude's is “fix token refresh race”)  · you, 0s ago\n") {
		t.Errorf("show after the edit: exit %d\n%s", code, c.stdout.String())
	}
	if code := c.run("agent", "edit", id, "--title", "", "--decision", "", "--link", ""); code != 0 {
		t.Fatalf("clearing: exit %d: %s", code, c.stderr.String())
	}
	want := id + "   its card, version 2\n" +
		"title            fix token refresh race (Claude's)\n" +
		"goal             –\n" +
		"done when        CI green  · you, 0s ago\n" +
		"where it stands  tests pass  · you, 0s ago\n" +
		"next step        open the PR  · you, 0s ago\n" +
		"needs from you   a review  · you, 0s ago\n" +
		"decisions        –  · you, 0s ago\n" +
		"links            –  · you, 0s ago\n"
	if got := c.stdout.String(); got != want {
		t.Errorf("after clearing the title and the lists:\n%s\nwant:\n%s", got, want)
	}
	for _, args := range [][]string{{"agent", "edit", id}, {"agent", "park", id, "--goal", "x"}, {"agent", "wait", id, "--on", "ci", "--decision", "x"}} {
		if code := c.run(args...); code != exitUsage {
			t.Errorf("%q: exit %d, stderr %q", args, code, c.stderr.String())
		}
	}
	if code := c.run("agent", "edit", id, "--link", "file:///etc/passwd"); code != exitFailure || !strings.Contains(c.stderr.String(), "http or https URL") {
		t.Errorf("a link that isn't one: exit %d, stderr %q", code, c.stderr.String())
	}
}

// An OpenCode agent's view names its harness and version, what its session
// spent and which of its TUI's tabs it is, and reads its processes in the
// TUI and in OpenCode's shared server. What it cost shows only where it is known.
func TestShowAnOpenCodeAgent(t *testing.T) {
	read := func(pid int, ago time.Duration, n int) model.Process {
		return model.Process{PID: pid, StartedAt: cliNow.Add(-ago), Processes: n, CPUPercent: 3, CPUSince: cliNow.Add(-2 * time.Second), MemoryBytes: 230_000_000, ReadAt: cliNow}
	}
	p := read(901, 2*time.Hour, 1)
	p.Shows, p.Server = 2, &model.Process{}
	*p.Server = read(900, 5*time.Hour, 3)
	s := shown{Agent: model.Agent{
		ID: "a-000000000001", Harness: model.HarnessOpenCode, Version: "2.1.2", Activity: model.ActivityRunning,
		Spent: &model.Spent{Input: 1000, Output: 200, CacheRead: 3000, CostUSD: 0.42},
		TTY:   "/dev/ttys001", Terminal: model.TerminalITerm2, Tab: &model.Tab{N: 2, Of: 3},
	}, Conversations: 1, Conversation: 1, Process: &p}
	var b strings.Builder
	if err := printShown(&b, s, cliNow); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"terminal         iTerm2, /dev/ttys001 · OpenCode tab 2 of 3\n",
		"spent            4200 tokens · $0.42\n",
		"opencode         2.1.2\n",
		"its TUI          pid 901 · up 2h · shows 2\n",
		"processes        1: its TUI\n",
		"server           pid 900 · up 5h · shared by every session\n",
		"processes        3: the server\n",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("show lacks %q:\n%s", want, b.String())
		}
	}
	s.Agent.Tab, s.Agent.Spent.CostUSD = nil, 0
	b.Reset()
	if err := printShown(&b, s, cliNow); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"terminal         iTerm2, /dev/ttys001\n", "spent            4200 tokens\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("show without a tab or a cost lacks %q:\n%s", want, b.String())
		}
	}
}
