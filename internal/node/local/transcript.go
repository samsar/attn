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

// readable is harnessOf for a read of what the harness keeps, which one that is
// off (a host's node has them all) is never asked for: node.ErrNoHarness.
func (n *Node) readable(id string) (harness.Harness, error) {
	h, err := n.harnessOf(id)
	if err == nil && n.off(n.watchOf(id)) {
		return nil, fmt.Errorf("%w: %q, which is off", node.ErrNoHarness, id)
	}
	return h, err
}

// transcriptsOf returns the transcript reader of harness id; a harness
// without transcripts reports every conversation missing.
func (n *Node) transcriptsOf(id string) (harness.Transcripts, error) {
	h, err := n.readable(id)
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

// maxSearches caps the searches under way: each reads a transcript whole, which
// is a core's work for as long as it takes. Past it one is refused
// (node.ErrBusy), to be asked again.
const maxSearches = 4

// Search searches a conversation's transcript through its harness.
func (n *Node) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	h, err := n.readable(q.Harness)
	if err != nil {
		return model.Matches{}, err
	}
	t, ok := h.(harness.Finds)
	if !ok {
		return model.Matches{}, fmt.Errorf("%w: %s", node.ErrNotSearched, h.Name())
	}
	defer n.searches.Add(-1)
	if n.searches.Add(1) > maxSearches {
		return model.Matches{}, node.ErrBusy
	}
	return t.Search(ctx, q)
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
