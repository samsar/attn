package claude

import (
	"bytes"
	"context"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
	"github.com/samsar/attn/internal/words"
)

// A search goes through a transcript from its beginning, a line at a time. A
// tool call and its result are two lines, whose record holds the words of both,
// so a call waits for its result, and what follows for the call.

// searchBytes is the longest line a search decodes. A line over decodeBytes,
// which a view doesn't decode, is mostly a tool's image, seen at 1.7 MB.
const searchBytes = 8 << 20

// Search finds the records of q's transcript that hold every word of q.Search.
func (t *TranscriptReader) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	return t.search(ctx, q, harness.SearchTime)
}

func (t *TranscriptReader) search(ctx context.Context, q node.SearchQuery, limit time.Duration) (model.Matches, error) {
	out := model.Matches{SessionID: q.SessionID, Item: q.Item, Matches: []model.Match{}}
	var from cursor
	if q.After != "" {
		var err error
		if from, err = parseCursor(q.After); err != nil {
			return out, err
		}
	}
	m := harness.NewMatcher(q.Search, limit)
	_, found, err := t.readFile(node.TranscriptQuery{Harness: q.Harness, SessionID: q.SessionID, Cwd: q.Cwd, Item: q.Item},
		func(path string, mode fileMode) error { return searchFile(ctx, path, mode, from, m, &out) })
	out.Missing = !found
	if err != nil || !found {
		return out, err
	}
	m.Into(&out)
	return out, nil
}

// searchFile has m look at the records of the transcript at path from from on,
// or all of them when from isn't of this file, and says in out how far it came.
func searchFile(ctx context.Context, path string, mode fileMode, from cursor, m *harness.Matcher, out *model.Matches) error {
	tf, err := openTranscript(path, mode)
	if err != nil {
		return err
	}
	defer tf.close()
	tf.gone = ctx.Err
	begin := int64(0)
	if from != (cursor{}) {
		switch ok, err := tf.valid(from, tf.size); {
		case err != nil:
			return err
		case ok:
			begin = from.offset
		default:
			out.Reset = true
		}
	}
	s := searching{m: m, calls: map[string]*searched{}}
	stopped := begin
	err = tf.lines(begin, false, func(start, stop int64) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		e, tooLong, err := tf.whole(start, stop)
		if err != nil {
			return false, err
		}
		if tooLong {
			out.TooLong++
		}
		s.take(e, start, stop)
		stopped = stop
		out.More = m.Late()
		return !out.More, nil
	})
	if err != nil {
		return err
	}
	if end := s.finish(stopped); !out.More || end > begin {
		stopped = end
	}
	out.End = tf.at(stopped)
	return nil
}

// whole is entries for a search, with the whole texts. tooLong says the line
// holds a record, or a result, that is too long to decode.
func (tf *transcriptFile) whole(start, stop int64) (e entries, tooLong bool, err error) {
	size := stop - start
	if tf.mode == modeOutput {
		line, err := tf.read(start, min(size, searchBytes))
		if err != nil {
			return entries{}, false, err
		}
		shown := line
		if size > decodeBytes {
			shown = line[:peekBytes]
		}
		e = outputOf(shown, start, len(shown) < len(line))
		text, _ := textutil.Text(string(bytes.TrimSuffix(line, []byte("\n"))), 0)
		e.whole = []words.Part{{Text: text, Shown: e.records[0].Text}}
		return e, size > searchBytes, nil
	}
	prefix, err := tf.read(start, min(size, prefixBytes))
	if err != nil || skipped(prefix) {
		return entries{}, false, err
	}
	sidechain := tf.mode == modeSidechain
	if size > searchBytes {
		line, err := tf.read(start, peekBytes)
		if err != nil {
			return entries{}, false, err
		}
		e = parseWhole(line, start, size-1, sidechain)
		return e, len(e.records)+len(e.results) > 0, nil
	}
	line, err := tf.read(start, size)
	if err != nil {
		return entries{}, false, err
	}
	e = parseWhole(bytes.TrimSuffix(line, []byte("\n")), start, size-1, sidechain)
	if size > decodeBytes {
		e = e.shownAs(parseWhole(line[:peekBytes], start, size-1, sidechain))
	}
	return e, false, nil
}

// shownAs is e, of a line that a view doesn't decode, as the view shows it:
// shown, with e's whole texts.
func (e entries) shownAs(shown entries) entries {
	for i, r := range shown.records {
		if r.Tool != nil && i < len(e.whole) {
			shown.whole[i] = e.whole[i]
			continue
		}
		texts := make([]string, len(e.whole))
		for j, w := range e.whole {
			texts[j] = w.Text
		}
		shown.whole[i] = words.Part{Text: strings.Join(texts, "\n")}
	}
	shown.outputs = e.outputs
	return shown
}

// searching has a Matcher look at a transcript's records in their order. A call
// waits for its result until that is too far on for a view to show with it.
type searching struct {
	m       *harness.Matcher
	waiting []*searched
	calls   map[string]*searched // those waiting for their results, by the call's id
}

// searched is a record of the line that starts at line, with its whole texts;
// call is the id of a call that has no result yet.
type searched struct {
	line  int64
	call  string
	rec   model.Record
	parts []words.Part
}

// take takes in e, of the line from start to stop, and has the matcher look at
// what no longer waits.
func (s *searching) take(e entries, start, stop int64) {
	for id, r := range e.results {
		if c := s.calls[id]; c != nil {
			c.rec.Tool.Result = &r
			c.parts = append(c.parts, words.Part{Text: e.outputs[id], Shown: strings.Join(r.Head, "\n")})
			s.settle(c)
		}
	}
	for i, r := range e.records {
		c := &searched{line: start, call: e.callIDs[i], rec: r, parts: []words.Part{e.whole[i]}}
		if c.call != "" {
			s.calls[c.call] = c
		}
		s.waiting = append(s.waiting, c)
	}
	for len(s.waiting) > 0 && (s.waiting[0].call == "" || stop-s.waiting[0].line > callReach) {
		s.look()
	}
}

func (s *searching) settle(c *searched) {
	delete(s.calls, c.call)
	c.call = ""
}

// look has the matcher look at the first record waiting.
func (s *searching) look() {
	c := s.waiting[0]
	s.settle(c)
	s.waiting = s.waiting[1:]
	s.m.Look(c.rec, c.parts...)
}

// finish looks at what still waits, and returns the first line to search again
// from once more is written: that of a call with no result yet, else stopped.
func (s *searching) finish(stopped int64) int64 {
	from := stopped
	for len(s.waiting) > 0 {
		if c := s.waiting[0]; c.call != "" {
			from = min(from, c.line)
		}
		s.look()
	}
	return from
}
