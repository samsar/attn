//go:build e2e

package e2e

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// What TestProposals plants in the chief's words, which no log line may
// hold.
const (
	plantedValue = "plantedvaluezebra"
	plantedWhy   = "plantedwhyzebra"
)

// TestProposals runs the chief's proposals end to end, through attn mcp
// --as chief over stdio, against agents attn hosts: write_card writes the
// chief's lines and proposes yours; a title and a status proposed; the
// board counts them; accepted as the board would (the title becoming yours,
// done asking what becomes of a working Claude); declined, and refused
// again; expired by your write; refused from the chief; open across a
// restart; and no planted word in the log.
func TestProposals(t *testing.T) {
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
	bin := buildAttn(t)
	stopDaemonAtEnd(t, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	configDir, hostedDir, projects := t.TempDir(), t.TempDir(), t.TempDir()
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMUX=") }),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+hostedDir,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	ids, dirs := map[string]string{}, map[string]string{}
	for _, name := range []string{"alpha", "beta"} {
		dirs[name] = filepath.Join(projects, name)
		if err := os.Mkdir(dirs[name], 0o700); err != nil {
			t.Fatal(err)
		}
		out, code := attn(t, bin, env, "new", dirs[name])
		ids[name], _ = startedAgent(t, out, code)
	}
	alpha := ids["alpha"]
	c := client.New(h.Socket())
	if out, code := attn(t, bin, env, "agent", "edit", alpha, "--stands", "tests pass"); code != 0 {
		t.Fatalf("attn agent edit --stands: exit %d\n%s", code, out)
	}

	tool := chiefTools(t, bin, env)
	// 1. write_card writes the chief's line, and proposes the one you wrote.
	card, err := c.Card(t.Context(), alpha, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, isErr := tool("write_card", map[string]any{"agent": alpha, "version": card.Version, "stands": "tests fail " + plantedValue,
		"next_step": "fix them", "why": plantedWhy})
	if isErr || !strings.Contains(got, "Wrote next_step") || !strings.Contains(got, "The person wrote its stands: proposed, as p-") {
		t.Fatalf("write_card: %q", got)
	}
	if card, err = c.Card(t.Context(), alpha, nil); err != nil || card.Stands.Value != "tests pass" || card.NextStep.By != model.AuthorChief {
		t.Errorf("the card after write_card: %+v, %v", card, err)
	}

	// 2. A title proposed; done, while alpha works.
	if got, isErr := tool("propose", map[string]any{"agent": alpha, "kind": "field", "field": "title", "value": "the e2e title", "why": "clearer"}); isErr {
		t.Fatalf("propose a title: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dirs["alpha"], busyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "alpha to work", func() bool { return hostedAgent(t, bin, env, alpha).Busy == "is working" })
	if got, isErr := tool("propose", map[string]any{"agent": alpha, "kind": "status", "status": map[string]any{"action": "done"}, "why": "merged"}); isErr {
		t.Fatalf("propose done: %q", got)
	}

	// 3. The board counts them at its top right.
	if out, code := attn(t, bin, env, "--snapshot", "120x30"); code != 0 || !strings.Contains(out, "◇ 3 proposals") {
		t.Errorf("the board's snapshot: exit %d\n%s", code, out)
	}
	open := openProposals(t, c, alpha)
	byTarget := func(target string) model.Proposal {
		t.Helper()
		i := slices.IndexFunc(open, func(p model.Proposal) bool { return p.Target == target })
		if i < 0 {
			t.Fatalf("no open proposal of %q in %+v", target, open)
		}
		return open[i]
	}
	title, done, stands := byTarget(model.FieldTitle), byTarget(""), byTarget(model.FieldStands)

	// 7. The chief can't answer one.
	if _, err := c.Acting("chief").AcceptProposal(t.Context(), title.ID, model.AcceptRequest{}); !isProblem(err, http.StatusForbidden, model.ProblemAnswerIsYours) {
		t.Errorf("accepted as the chief: %v", err)
	}

	// 4. Accepted as the board would: the title the chief's words, yours;
	// done asking what becomes of alpha's working Claude, then done.
	if _, err := c.AcceptProposal(t.Context(), title.ID, model.AcceptRequest{}); err != nil {
		t.Fatal(err)
	}
	if card, err = c.Card(t.Context(), alpha, nil); err != nil || card.Title.Value != "the e2e title" || card.Title.By != model.AuthorYou {
		t.Errorf("the title after accepting: %+v, %v", card.Title, err)
	}
	if _, err := c.AcceptProposal(t.Context(), done.ID, model.AcceptRequest{}); !isProblem(err, http.StatusConflict, model.ProblemWorking) {
		t.Fatalf("done on a working Claude: %v", err)
	}
	a, err := c.AcceptProposal(t.Context(), done.ID, model.AcceptRequest{Process: model.ProcessKeep})
	if err != nil || a.Action == nil || a.Action.Agent.Intent != model.IntentDone {
		t.Fatalf("done, keeping its Claude: %+v, %v", a, err)
	}

	// 5. The stands proposal, expired as alpha left the board, can't be
	// declined; on beta, one declined is refused again.
	if _, err := c.DeclineProposal(t.Context(), stands.ID); !isProblem(err, http.StatusConflict, model.ProblemProposalEnded) {
		t.Errorf("declining one alpha's done expired: %v", err)
	}
	beta := ids["beta"]
	if out, code := attn(t, bin, env, "agent", "edit", beta, "--stands", "tests pass"); code != 0 {
		t.Fatalf("attn agent edit --stands: exit %d\n%s", code, out)
	}
	propose := map[string]any{"agent": beta, "kind": "field", "field": "stands", "value": "tests fail " + plantedValue, "why": plantedWhy}
	if got, isErr := tool("propose", propose); isErr {
		t.Fatalf("propose beta's stands: %q", got)
	}
	if _, err := c.DeclineProposal(t.Context(), openProposals(t, c, beta)[0].ID); err != nil {
		t.Fatal(err)
	}
	if got, isErr := tool("propose", propose); !isErr || !strings.Contains(got, "declined this on") {
		t.Errorf("proposed again after a decline: %q", got)
	}

	// 6. Another expires as you write that line.
	if got, isErr := tool("propose", map[string]any{"agent": beta, "kind": "field", "field": "stands", "value": "tests flaky", "why": "it retried"}); isErr {
		t.Fatalf("propose: %q", got)
	}
	if out, code := attn(t, bin, env, "agent", "edit", beta, "--stands", "tests pass again"); code != 0 {
		t.Fatalf("attn agent edit: exit %d\n%s", code, out)
	}
	if n := len(openProposals(t, c, beta)); n != 0 {
		t.Errorf("%d of beta's open after your write", n)
	}

	// 8. A status suggestion open across a restart.
	if got, isErr := tool("propose", map[string]any{"agent": beta, "kind": "status", "status": map[string]any{"action": "wait", "on": "ci"}, "why": "CI runs"}); isErr {
		t.Fatalf("propose a wait: %q", got)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents after the restart: exit %d\n%s", code, out)
	}
	waitUntil(t, "the daemon's first poll", func() bool { return hostedAgent(t, bin, env, beta).Activity != model.ActivityUnknown })
	if p := openProposals(t, c, beta); len(p) != 1 || p[0].Status == nil || p[0].Status.On != model.WaitingOnCI {
		t.Errorf("beta's open proposals after a restart: %+v", p)
	}

	// 9. No planted word in the log.
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{plantedValue, plantedWhy, "the e2e title"})
}

// chiefTools connects to attn mcp --as chief over stdio, closed as the test
// ends, and returns a call of its tools: the answer's text, and whether it
// is the tool's error.
func chiefTools(t *testing.T, bin string, env []string) func(name string, args map[string]any) (string, bool) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, "mcp", "--as", "chief")
	cmd.Env = env
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return func(name string, args map[string]any) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || len(res.Content) != 1 {
			t.Fatalf("%s: %+v, %v", name, res, err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
}

// openProposals is agent id's open proposals.
func openProposals(t *testing.T, c *client.Client, id string) []model.Proposal {
	t.Helper()
	p, err := c.Proposals(t.Context(), model.ProposalsQuery{State: model.ProposalsOpen, Agent: id})
	if err != nil {
		t.Fatal(err)
	}
	return p.Proposals
}

// isProblem reports whether err is the daemon's problem of type typ, with
// status.
func isProblem(err error, status int, typ string) bool {
	var apiErr *client.APIError
	return errors.As(err, &apiErr) && apiErr.Status == status && apiErr.Problem.Type == typ
}
