package antigravity

import (
	"cmp"
	"context"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Read returns a window of a conversation, or of a piece of its work.
func (a *Adapter) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return a.transcripts.Read(ctx, q)
}

// Running counts the commands that run behind a conversation's turns.
func (a *Adapter) Running(q node.WorkQuery) (model.WorkCounts, []string) {
	return a.transcripts.Running(q)
}

// KeepWork does nothing: what a look used is kept through the next one.
func (*Adapter) KeepWork(int) {}

// Work lists a conversation's background work.
func (a *Adapter) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	return a.transcripts.Work(ctx, q)
}

// Facts is what a conversation says since q.Since.
func (a *Adapter) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	return a.transcripts.Facts(ctx, q)
}

// TokenFiles lists the files where a conversation's responses are.
func (a *Adapter) TokenFiles(sessionID, cwd string) ([]harness.TokenFile, error) {
	return a.transcripts.TokenFiles(sessionID, cwd)
}

// ReadTokens reads one of them on from a place.
func (a *Adapter) ReadTokens(sessionID string, f harness.TokenFile, from harness.TokenPlace, loc *time.Location, maxBytes int64) (harness.TokenRead, error) {
	return a.transcripts.ReadTokens(sessionID, f, from, loc, maxBytes)
}

// use gives runs the model and the tokens of their conversations. It changes
// nothing else of them: what an agy is doing is never read from a transcript.
func (a *Adapter) use(ctx context.Context, runs []node.Run) {
	ctx, cancel := a.share(ctx)
	defer cancel()
	// It begins with another each time, so that slow ones don't take the time of
	// the same ones at every look.
	first := a.transcripts.lookBegins()
	var failed error
	for i := range runs {
		c := &runs[(first+i)%len(runs)].Conversation
		if c.SessionID == "" {
			continue
		}
		used, err := a.transcripts.use(ctx, c.SessionID)
		failed = cmp.Or(failed, err)
		c.Model, c.Context, c.Spent = used.model, used.context, used.spent
	}
	a.transcripts.unread.note(a.cfg.Log, "the transcripts of Antigravity's conversations", failed)
}
