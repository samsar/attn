package codex

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"slices"
)

// checkRollouts is how many of a home's newest rollouts Check opens.
const checkRollouts = 5

// Check is what a doctor says of a Codex home.
type Check struct {
	// Sessions counts the conversations of yours in it.
	Sessions int
	// NoIndex says why Codex's index couldn't be read, "" where it was, and
	// Skipped counts the rollouts that couldn't be then.
	NoIndex string
	Skipped int
	// Unknown is how many of the Newest rollouts, the last begun, can't be read
	// or aren't of a form attn knows.
	Unknown, Newest int
}

// Check reads the home as attn does to show its sessions; it is
// node.ErrLocked while Codex holds its index locked.
func (r *Reader) Check(ctx context.Context) (Check, error) {
	all, err := r.rollouts()
	if err != nil {
		return Check{}, err
	}
	list, err := r.Threads(ctx)
	if err != nil {
		return Check{}, pathless(err)
	}
	c := Check{NoIndex: list.NoIndex, Skipped: list.Skipped}
	for _, t := range list.Threads {
		if t.Root == t.ID {
			c.Sessions++
		}
	}
	files := slices.SortedFunc(maps.Values(all.byThread), func(a, b rolloutFile) int {
		if a.newer(b) {
			return -1
		}
		return 1
	})
	for _, f := range files[:min(len(files), checkRollouts)] {
		p, err := openPart(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue // gone since it was listed
		}
		c.Newest++
		if err == nil {
			err = p.close()
		}
		if err != nil {
			c.Unknown++
		}
	}
	return c, nil
}
