package api

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// deskSaid is a desk's transcript of records, read in pages back from its end, or
// failing with err past the newest record; reads counts those of a whole page.
type deskSaid struct {
	records []model.Record
	err     error
	reads   int
}

func (d *deskSaid) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	if q.Limit > 1 {
		d.reads++
		if d.err != nil {
			return model.Transcript{}, d.err
		}
	}
	end := len(d.records)
	if q.Before != "" {
		end, _ = strconv.Atoi(q.Before)
	}
	start := max(end-q.Limit, 0)
	return model.Transcript{SessionID: q.SessionID, Records: d.records[start:end], Start: strconv.Itoa(start), More: start > 0}, nil
}

// What you asked last at an earlier desk is its newest prompt that is yours: not what
// attn told the chief there, nor a slash command alone. It is read again only once
// the conversation went on, or where it couldn't be read.
func TestEarlierDeskAsked(t *testing.T) {
	c := memoryFixture(t)
	desk, ok := c.srv.opts.State.RunningDesk()
	if !ok {
		t.Fatal("no desk runs")
	}
	prompt := func(text string) model.Record {
		return model.Record{ID: "u-" + text, Kind: model.RecordPrompt, Text: text}
	}
	said := func(n int) (out []model.Record) {
		for i := range n {
			out = append(out, model.Record{ID: "a-" + strconv.Itoa(i), Kind: model.RecordText, Text: "words"})
		}
		return out
	}
	read := func(d *deskSaid) resumableRead {
		c.node.mu.Lock()
		c.node.transcripts = d
		c.node.mu.Unlock()
		c.srv.resumables.Lock()
		for id, r := range c.srv.resumables.m {
			r.at = r.at.Add(-2 * resumableFor)
			c.srv.resumables.m[id] = r
		}
		c.srv.resumables.Unlock()
		return c.srv.resumable(t.Context(), desk.Agent.ID)
	}
	news := prompt(model.WakePrefix + `t-0123456789ab "tidy the docs" ended its turn`)
	for _, tt := range []struct {
		name    string
		records []model.Record
		want    string
	}{
		{"its newest prompt", append([]model.Record{prompt("first"), prompt("which\n design? ")}, said(3)...), "which design?"},
		{"news and a command after it", append(append([]model.Record{prompt("/tidy the docs")}, said(2)...), news, prompt("/effort")), "/tidy the docs"},
		{"pages back", append([]model.Record{prompt("far back")}, said(2*askedRecords)...), "far back"},
		{"a long one", []model.Record{prompt(strings.Repeat("x", 2*askedRunes))}, strings.Repeat("x", askedRunes-1) + "…"},
		{"nothing of yours", []model.Record{news, prompt("/effort")}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if r := read(&deskSaid{records: tt.records}); !r.ok || r.asked != tt.want {
				t.Errorf("resumable %v, asked %q; want %q", r.ok, r.asked, tt.want)
			}
		})
	}

	d := &deskSaid{records: []model.Record{prompt("one")}, err: errors.New("busy")}
	if r := read(d); !r.ok || r.asked != "" {
		t.Errorf("unreadable: %+v; want it resumable, asking nothing", r)
	}
	d.err = nil
	if r := read(d); r.asked != "one" || d.reads != 2 {
		t.Errorf("readable again: asked %q after %d reads", r.asked, d.reads)
	}
	if r := read(d); r.asked != "one" || d.reads != 2 {
		t.Errorf("no further on: asked %q after %d reads", r.asked, d.reads)
	}
	d.records = append(d.records, prompt("two"))
	if r := read(d); r.asked != "two" || d.reads != 3 {
		t.Errorf("gone on: asked %q after %d reads", r.asked, d.reads)
	}
	if past := c.srv.pastDesksFrom(t.Context(), "", nil); past == nil || len(past) != 0 {
		t.Errorf("no earlier desks: %v, want an empty list", past)
	}
}
