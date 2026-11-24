package cmd

import (
	"context"
	"fmt"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// askForStar asks you once, ever, for a star, after attn new's own output,
// when the daemon says it's time (the run's answer, which is never printed
// as JSON here): on stderr, and only where stdout and stderr are both a
// terminal, so a script never sees it. The ask is recorded first: one that
// can't be is left for a board to make, rather than made twice.
func askForStar(ctx context.Context, d deps, c *client.Client, res model.RunResult) {
	if !res.AskStar || !d.toTerminal() {
		return
	}
	if _, err := c.AskedStar(ctx); err != nil {
		return
	}
	fmt.Fprintf(d.stderr, "★ %d agents in — if attn helps, a star helps it: %s\n", model.StarAgents, model.RepoURL)
}
