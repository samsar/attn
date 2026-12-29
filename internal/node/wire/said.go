package wire

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/samsar/attn/internal/node"
)

// maxSpoken bounds how many transcripts a node's list may name, as maxRuns does a
// view's runs.
const maxSpoken = 500_000

// saidLine is a line of POST said's answer: a part of what a transcript says, or
// the last, which says that it was all (Done) or why there is no more.
type saidLine struct {
	Part    *node.SaidPart `json:",omitempty"`
	Done    bool           `json:",omitempty"`
	Problem *problem       `json:",omitempty"`
}

// SetSpeaks has the server give what was said in the node's conversations. Call it
// before Serve; without it those calls are answered as ones there aren't.
func (s *Server) SetSpeaks(speaks node.Speaks) { s.speaks = speaks }

func (s *Server) spoken(ctx context.Context, q node.SpokenQuery) (node.SpokenList, error) {
	if s.speaks == nil {
		return node.SpokenList{}, node.ErrOlder
	}
	return s.speaks.Spoken(ctx, q)
}

// said streams what a transcript says, a line for each part as it is read: the next
// is read once the Mac took this one, so a long transcript never waits in memory.
func (s *Server) said(w http.ResponseWriter, r *http.Request) {
	var q node.SaidQuery
	if !read(w, r, &q) {
		return
	}
	if s.speaks == nil {
		s.fail(w, r, node.ErrOlder)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		badRequest(w, "this connection can't stream")
		return
	}
	var gz *gzip.Writer
	write := func(line saidLine) error {
		if gz == nil {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("Content-Encoding", "gzip")
			gz = gzip.NewWriter(w)
		}
		if err := json.NewEncoder(gz).Encode(line); err != nil {
			return err
		}
		if err := gz.Flush(); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}
	err := s.speaks.ReadSaid(r.Context(), q, func(part node.SaidPart) error { return write(saidLine{Part: &part}) })
	last := saidLine{Done: true}
	if err != nil {
		if gz == nil {
			s.fail(w, r, err)
			return
		}
		p := problemOf(err)
		last = saidLine{Problem: &p}
	}
	failed := write(last)
	if failed == nil {
		failed = gz.Close()
	}
	if err := errors.Join(err, failed); err != nil {
		s.log.Debug("what was said in a transcript cut short", "err", err)
	}
}

func (c *Conn) Spoken(ctx context.Context, q node.SpokenQuery) (node.SpokenList, error) {
	var l node.SpokenList
	if _, err := c.call(ctx, http.MethodPost, "spoken", nil, q, &l, maxAnswer); err != nil {
		return node.SpokenList{}, err
	}
	if n := len(l.Spoken); n > maxSpoken {
		return node.SpokenList{}, fmt.Errorf("%w: its list names %d transcripts, over %d", ErrTooLarge, n, maxSpoken)
	}
	return l, nil
}

func (c *Conn) ReadSaid(ctx context.Context, q node.SaidQuery, take func(node.SaidPart) error) error {
	ctx, cancel := context.WithCancel(ctx) // which ends the stream where take fails
	defer cancel()
	resp, err := c.send(ctx, http.MethodPost, "said", nil, q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return errorOf(resp.StatusCode, resp.Body)
	}
	var body io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return fmt.Errorf("%w: reading what was said: %w", ErrDropped, err)
		}
		defer func() { _ = gz.Close() }() // reading says what it would
		body = gz
	}
	lines := bufio.NewScanner(body)
	lines.Buffer(nil, maxAnswer)
	for lines.Scan() {
		var line saidLine
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			return fmt.Errorf("the node's answer to said isn't its JSON: %w", err)
		}
		switch {
		case line.Problem != nil:
			return line.Problem.asError(line.Problem.Status)
		case line.Done:
			return nil
		case line.Part != nil:
			if err := take(*line.Part); err != nil {
				return err
			}
		}
	}
	if errors.Is(lines.Err(), bufio.ErrTooLong) {
		return fmt.Errorf("%w: a part of what was said is over %d MiB", ErrTooLarge, maxAnswer>>20)
	}
	return fmt.Errorf("%w: reading what was said: %w", ErrDropped, errors.Join(lines.Err(), io.ErrUnexpectedEOF))
}
