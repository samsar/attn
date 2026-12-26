package local

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
)

// Typing a reply to a harness that takes a paste while it asks something too
// (harness.Guards): between two looks at what it does, and confirmed by its own
// record, as a prompt that its hooks report is.

const (
	// promptEvery is how often the look before the paste is tried again, and promptFor
	// for how long: a hook tells of a turn's end before the node's own looks and all of
	// the harness's records do.
	promptEvery = 200 * time.Millisecond
	promptFor   = 3 * time.Second
	// recordEvery is how often the harness's record is read for a typed reply, and
	// recordFor for how long.
	recordEvery = 200 * time.Millisecond
	recordFor   = 15 * time.Second
)

var errMovedOn = errors.New("its conversation moved on as attn typed")

// typed is a reply typed at run at at, whose conversation was at from.
type typed struct {
	h    harness.Guards
	run  node.Run
	from harness.Spot
	at   time.Time
}

// sendGuarded types text at r's prompt, and leaves it to followTyped. Its errors are
// the runtime's, or node.ErrNotReady where r doesn't wait at its prompt.
func (n *Node) sendGuarded(ctx context.Context, h harness.Guards, r node.Run, text string) error {
	t := typed{h: h, run: r, at: time.Now()}
	// A line break at its end would leave the cursor where an empty prompt has it.
	err := n.runtime.SendGuarded(ctx, r.RunID, strings.TrimRight(text, " \t\n"), func(ctx context.Context, pasted bool) error {
		if !pasted {
			return n.awaitPrompt(ctx, &t)
		}
		spot, err := h.AtPrompt(ctx, t.run)
		switch {
		case err != nil:
			return fmt.Errorf("%w: %w", node.ErrNotReady, err)
		case spot.Step != t.from.Step:
			return errMovedOn
		}
		return nil
	})
	if err != nil {
		n.log.Info("a reply wasn't submitted", "run", r.RunID, "harness", r.Harness, "err", err) // none of its text
		return err
	}
	select {
	case n.typed <- t:
	default: // it stays unconfirmed
		n.log.Warn("too many replies wait to be looked for in their harness's record", "run", r.RunID, "harness", r.Harness)
	}
	return nil
}

// awaitPrompt is the look before t's paste, tried again with the node's newest look at
// the run for as long as promptFor. It sets where the run is, and refuses at once one
// that has another process, or another conversation, than when the reply came.
func (n *Node) awaitPrompt(ctx context.Context, t *typed) error {
	ctx, cancel := context.WithTimeout(ctx, promptFor)
	defer cancel()
	pace := time.NewTicker(promptEvery)
	defer pace.Stop()
	was := t.run
	var why error
	for asked := false; ; asked = true {
		spot, err := t.h.AtPrompt(ctx, t.run)
		if err == nil {
			t.from = spot
			return nil
		}
		if why == nil || ctx.Err() == nil {
			why = err
		}
		if !asked {
			n.lookIn(0) // however fresh the last
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", node.ErrNotReady, why)
		case <-pace.C:
		}
		_ = n.Refresh(ctx) // it fails only as ctx ends
		now, ok := n.runOf(was.RunID)
		id := was.Conversation.SessionID
		if !ok || processKey(now) != processKey(was) || id != "" && now.Conversation.SessionID != id {
			return fmt.Errorf("%w: attn no longer sees it as it was when the reply came", node.ErrNotReady)
		}
		t.run = now
	}
}

// followTyped looks for each typed reply in its harness's record, until ctx ends.
func (n *Node) followTyped(ctx context.Context) {
	var following sync.WaitGroup
	defer following.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-n.typed:
			following.Go(func() { n.findTyped(ctx, t) })
		}
	}
}

// findTyped takes in the prompts that t's harness's record has since t was typed, as
// their hook's. It leaves off once there are any, or the hooks said so first.
func (n *Node) findTyped(ctx context.Context, t typed) {
	ctx, cancel := context.WithTimeout(ctx, recordFor)
	defer cancel()
	pace := time.NewTicker(recordEvery)
	defer pace.Stop()
	var failed error
	for {
		hashes, err := t.h.PromptsSince(ctx, t.run, t.from)
		if ctx.Err() == nil {
			failed = err
		}
		if err == nil && (len(hashes) > 0 || n.tookPrompts(t, nil)) {
			// First, as the next reply can follow at once.
			if err := n.runtime.Took(ctx, t.run.RunID); err != nil {
				n.log.Warn("the next reply waits until a terminal has shown the run", "run", t.run.RunID, "err", err)
			}
			n.tookPrompts(t, hashes)
			return
		}
		select {
		case <-ctx.Done():
			n.log.Info("a typed reply isn't in its harness's record", "run", t.run.RunID, "harness", t.run.Harness, "err", failed)
			return
		case <-pace.C:
		}
	}
}

// tookPrompts adds hashes to the prompts heard of t's run, unless a hook reported one
// since t was typed, and reports whether there is one now.
func (n *Node) tookPrompts(t typed, hashes []string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	w, key := n.watchOf(t.run.Harness), processKey(t.run)
	g := w.heard[key]
	if g != nil && slices.ContainsFunc(g.prompts, func(p node.Prompt) bool { return !p.At.Before(t.at) }) {
		return true
	}
	if len(hashes) == 0 {
		return false
	}
	if g == nil {
		g = &heard{}
		w.heard[key] = g
	}
	for _, hash := range hashes {
		g.addPrompt(node.Prompt{Hash: hash, At: time.Now()})
	}
	signal(n.changed)
	return true
}
