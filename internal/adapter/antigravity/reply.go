package antigravity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// agy takes a paste while it asks for your approval too, and Enter then approves. So
// a reply is typed only while its steps, and its subagents', say that it asks
// nothing, and nothing works that could begin to. A step waits in agy's database some
// milliseconds before the question is on screen, and until it is answered.

// replyLimit is how long one of a reply's looks may take: some reads of a few
// milliseconds, each of which can wait on agy's lock.
const replyLimit = 2 * time.Second

// Replies says that attn types replies to agy, as Guards does.
func (*Adapter) Replies() {}

// AtPrompt says where run's conversation is while its agy waits at its prompt.
func (a *Adapter) AtPrompt(ctx context.Context, run node.Run) (harness.Spot, error) {
	return looks.Do(ctx, a.replies, "prompt "+run.Key, func() (harness.Spot, error) { return a.atPrompt(ctx, run) })
}

func (a *Adapter) atPrompt(ctx context.Context, run node.Run) (harness.Spot, error) {
	var none harness.Spot
	id := run.Conversation.SessionID
	switch {
	case !conversationID.MatchString(id):
		return none, errors.New("it has no conversation yet")
	case run.Activity != model.ActivityNeedsYou, run.Unsure:
		return none, errors.New("the last look didn't see it wait at its prompt")
	}
	held, err := a.filesOf(run.PID)
	switch {
	case err != nil:
		return none, fmt.Errorf("look at the files it holds open: %w", cause(err))
	case !slices.Equal(held.locks, []string{id}):
		return none, errors.New("it is on another conversation, or doesn't hold its own")
	}
	under, err := a.db.summaries(ctx, filepath.Join(a.cfg.Home, stateDir, summaries), []string{id}, held.open)
	switch {
	case err != nil:
		return none, fmt.Errorf("agy's list of conversations: %w", err)
	case under.more:
		return none, errors.New("it has more subagents at work than attn reads")
	}
	// No step from before its process began is its own. The last look knows of another
	// agy that had the conversation since, and then doesn't say that it needs you.
	came, now := stay{after: run.StartedAt, by: run.StartedAt}, a.cfg.Now()
	read := func(id string) conversation {
		c := conversation{id: id}
		if row, ok := under.rows[id]; ok {
			c.row = &row
		}
		c.steps, c.err = a.db.steps(ctx, a.stepsFile(id), wanted{came: came})
		return c
	}
	its := read(id)
	if d := judge(its, came, now); !atEase(d) || its.steps.asks(came) {
		return none, fmt.Errorf("its steps don't show it at its prompt: %s", d.detail)
	}
	if its.row != nil && its.row.busy {
		return none, errors.New("something its last turn began still runs, and it goes on by itself as that ends")
	}
	for _, child := range under.under(id) {
		sub := read(child.id)
		if d, atWork := judgeAgent(sub, came, now); atWork && !atEase(d) || sub.steps.asks(came) {
			return none, fmt.Errorf("a subagent of its isn't done: %s", d.detail)
		}
	}
	spot := harness.Spot{Step: -1}
	if last := its.steps.last; last != nil {
		spot.Step = last.idx
	}
	record, err := a.transcripts.transcript(id)
	switch {
	case errors.Is(err, fs.ErrNotExist): // agy writes it with the first prompt
		return spot, nil
	case err != nil:
		return none, fmt.Errorf("agy's transcript: %w", cause(err))
	}
	spot.Size = record.end
	return spot, record.Close()
}

// atEase reports whether d is a turn that is over, with nothing asked.
func atEase(d doing) bool { return d.activity == model.ActivityNeedsYou && !d.waits() }

// asks reports whether a step since the agy came waits for you, or one whose time
// can't be read. It counts one that another agy marked canceled, which hides it from
// judge, but not from your screen.
func (s steps) asks(came stay) bool {
	return slices.ContainsFunc(slices.Concat(s.open, s.canceled), func(o step) bool {
		return o.waits() && (o.at.IsZero() || !came.before(o.at))
	})
}

// PromptsSince reads the prompts in the transcript of run's conversation past from.
func (a *Adapter) PromptsSince(ctx context.Context, run node.Run, from harness.Spot) ([]string, error) {
	return looks.Do(ctx, a.replies, "record "+run.Key, func() (hashes []string, err error) {
		record, err := a.transcripts.transcript(run.Conversation.SessionID)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil
		case err != nil:
			return nil, fmt.Errorf("agy's transcript: %w", cause(err))
		}
		defer func() { err = errors.Join(err, record.Close()) }()
		err = record.forward(ctx, from.Size, func(at span) (bool, error) {
			l, ok, err := record.line(at)
			if ok && l.Kind == linePrompt {
				hashes = append(hashes, model.PromptHash(typed(l.Content)))
			}
			return err == nil, err
		})
		return hashes, err
	})
}
