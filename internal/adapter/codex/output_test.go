package codex

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node"
)

// ended writes a command that ended behind its turn, with its output.
func (s *script) ended(id, text, output string) *script {
	return s.event(typeItem, fmt.Sprintf(`,"turn_id":"t","item":{"type":%q,"id":%q,"status":"completed","command":["/bin/zsh","-lc",%q],"exit_code":0,"aggregated_output":%q}`, itemCommand, id, text, output))
}

func numbered(from, to int) string {
	var b strings.Builder
	for n := from; n < to; n++ {
		fmt.Fprintf(&b, "line %d\n", n)
	}
	return b.String()
}

// A command's output reads as a transcript does: its end first, then back a
// page at a time, or on from a cursor.
func TestCommandOutput(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").turn().done().ended("exec-1", "make", numbered(0, 250)).ended("exec-2", "true", "").String())
	h.rollout(threadN(2), begin(threadN(2), "").String())
	q := node.TranscriptQuery{SessionID: threadN(1), Item: "exec-1"}
	page := func(q node.TranscriptQuery, from, to int) (start, end string) {
		t.Helper()
		got := h.transcript(q)
		var b strings.Builder
		for i, r := range got.Records {
			if want := fmt.Sprintf("%d.0", from+i); r.ID != want {
				t.Errorf("record %s, want %s", r.ID, want)
			}
			b.WriteString(r.Text + "\n")
		}
		if b.String() != numbered(from, to) || got.Item != q.Item || got.Missing || (got.Start == "") != (from == 0) {
			t.Errorf("%d records from %q to %q, want lines %d to %d", len(got.Records), got.Start, got.End, from, to)
		}
		return got.Start, got.End
	}
	start, end := page(q, 150, 250)
	q.Before = start
	q.Before, _ = page(q, 50, 150)
	page(q, 0, 50)
	q.Before, q.After, q.Limit = "", start, 60
	_, q.After = page(q, 150, 210)
	page(q, 210, 250)
	q.After = end
	if got := h.transcript(q); got.Records == nil || len(got.Records) != 0 || got.End != end {
		t.Errorf("past its end: %+v", got)
	}
	if got := h.transcript(node.TranscriptQuery{SessionID: threadN(1), Item: "exec-2"}); got.Missing || len(got.Records) != 0 || got.End == "" {
		t.Errorf("a command that wrote nothing: %+v", got)
	}
	for _, q := range []node.TranscriptQuery{
		{SessionID: threadN(1), Item: "exec-3"}, {SessionID: threadN(2), Item: "exec-1"}, {SessionID: threadN(3), Item: "exec-1"},
	} {
		if got := h.transcript(q); !got.Missing {
			t.Errorf("%+v: %+v, want it missing", q, got)
		}
	}
}

// Nothing ever follows a command's output, so a read on from its end waits as
// long as it may: a client that follows it asks again at once.
func TestCommandOutputWaits(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").turn().done().ended("exec-1", "make", "one\ntwo").String())
	q := node.TranscriptQuery{SessionID: threadN(1), Item: "exec-1", Wait: maxWait}
	q.After = h.transcript(q).End
	ctx, cancel := context.WithCancel(t.Context())
	failed := make(chan error, 1)
	go func() {
		_, err := h.read.Read(ctx, q)
		failed <- err
	}()
	for h.read.waiting.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-failed; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	q.Wait = time.Millisecond
	if got := h.transcript(q); len(got.Records) != 0 || got.End != q.After {
		t.Errorf("waited out: %+v", got)
	}
	h.read.waiting.Store(maxWaiting)
	if _, err := h.read.Read(t.Context(), q); !errors.Is(err, node.ErrBusy) {
		t.Errorf("too many waiting: %v", err)
	}
}
