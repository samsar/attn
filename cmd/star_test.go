package cmd

import (
	"context"
	"testing"

	"github.com/samsar/attn/internal/node"
)

// attn new that makes attn's fifth agent asks for a star once, on stderr
// after its own output, where stdout and stderr are a terminal, and records
// the ask so the board won't make it; never as JSON or to a script, which
// leave the ask to the board, nor before the fifth agent. Run again, it
// asks nothing.
func TestNewAsksForAStar(t *testing.T) {
	const line = "★ 5 agents in — if attn helps, a star helps it: https://github.com/samsar/attn\n"
	for _, tt := range []struct {
		name   string
		runs   []node.Run
		term   bool
		asJSON bool
		asks   bool
	}{
		{"the fifth agent, at a terminal", boardRuns(), true, false, true},
		{"the fifth agent, as JSON", boardRuns(), true, true, false},
		{"the fifth agent, to a script", boardRuns(), false, false, false},
		{"the fourth agent", boardRuns()[:3], true, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &testCLI{t: t, term: tt.term}
			s := startAPI(t, append(tt.runs, hostedFixtureRun()), healthy)
			s.Node.SetStart(func(_ context.Context, spec node.RunSpec) (node.Started, error) {
				return node.Started{ID: spec.ID, Key: "pid:5:5"}, nil
			})
			args := []string{"new", t.TempDir()}
			if tt.asJSON {
				args = append(args, "--json")
			}
			if code := c.run(args...); code != 0 || c.stdout.Len() == 0 {
				t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
			}
			if got := c.stderr.String(); (got == line) != tt.asks || (!tt.asks && got != "") {
				t.Errorf("stderr %q", got)
			}
			b, err := s.Client.Board(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if fifth := len(tt.runs)+1 >= 5; b.AskStar != (fifth && !tt.asks) {
				t.Errorf("the board's ask_star after: %v", b.AskStar)
			}
			c.stdout.Reset()
			c.stderr.Reset()
			if code := c.run(args...); code != 0 || c.stderr.Len() != 0 {
				t.Errorf("again: exit %d, stderr %q", code, c.stderr.String())
			}
		})
	}
}
