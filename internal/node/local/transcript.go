package local

import (
	"context"
	"fmt"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// harnessOf returns the harness with id, or node.ErrNoHarness.
func (n *Node) harnessOf(id string) (harness.Harness, error) {
	h, ok := n.harnesses.Get(id)
	if !ok {
		return nil, fmt.Errorf("%w: %q", node.ErrNoHarness, id)
	}
	return h, nil
}

// transcriptsOf returns the transcript reader of harness id; a harness
// without transcripts reports every conversation missing.
func (n *Node) transcriptsOf(id string) (harness.Transcripts, error) {
	h, err := n.harnessOf(id)
	if err != nil {
		return nil, err
	}
	if t, ok := h.(harness.Transcripts); ok {
		return t, nil
	}
	return noTranscripts{}, nil
}

// noTranscripts is the reader for a harness without transcripts.
type noTranscripts struct{}

func (noTranscripts) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Item: q.Item, Records: []model.Record{}, Missing: true}, nil
}

func (noTranscripts) Running(node.WorkQuery) (model.WorkCounts, []string) {
	return model.WorkCounts{}, nil
}

func (noTranscripts) KeepWork(int) {}

func (noTranscripts) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	return model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}, Missing: true}, nil
}

func (noTranscripts) Facts(_ context.Context, q node.FactsQuery) (model.Facts, error) {
	return model.Facts{SessionID: q.SessionID, Since: q.Since, Missing: true}, nil
}

// Transcript reads a window of a conversation's transcript through its
// harness.
func (n *Node) Transcript(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	t, err := n.transcriptsOf(q.Harness)
	if err != nil {
		return model.Transcript{}, err
	}
	return t.Read(ctx, q)
}

// Facts reads what a conversation said since q.Since through its harness.
func (n *Node) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	t, err := n.transcriptsOf(q.Harness)
	if err != nil {
		return model.Facts{}, err
	}
	return t.Facts(ctx, q)
}

// nameOf is harness id's display name, for words; the id for a harness the
// node doesn't run.
func (n *Node) nameOf(id string) string {
	if h, err := n.harnessOf(id); err == nil {
		return h.Name()
	}
	return id
}
