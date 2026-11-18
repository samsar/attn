package wire

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// Line is what attn node dial-stdio writes before the stream it carries.
// A login shell runs the command that starts it on a host, and anything
// the shell prints first (an echo in ~/.bashrc) would otherwise reach
// HTTP/2 as its first frame.
const Line = "attn dial-stdio\n"

// maxBeforeLine caps what the Mac reads before Line.
const maxBeforeLine = 64 << 10

// ErrNoLine means a stream ended, or passed its cap or its wait, before
// Line: no attn node dial-stdio answered on it.
var ErrNoLine = errors.New("no attn node dial-stdio answered")

// AfterLine waits up to wait for Line on stream and returns the stream
// from just after it, and how many bytes came before it; the stream then
// lives as long as it is open, not ctx. Without the line it closes stream
// and returns why its command ended where it can say (EndedBecause), else
// ErrNoLine with why; ctx ending first returns its cause.
func AfterLine(ctx context.Context, stream io.ReadWriteCloser, wait time.Duration) (io.ReadWriteCloser, int, error) {
	lineCtx, cancel := context.WithTimeoutCause(ctx, wait, fmt.Errorf("%w within %s", ErrNoLine, wait))
	defer cancel()
	stop := context.AfterFunc(lineCtx, func() { _ = stream.Close() })
	r := bufio.NewReader(stream)
	skipped, err := readToLine(r)
	if !stop() {
		if err = context.Cause(lineCtx); ctx.Err() != nil {
			_ = stream.Close() // waits for the close ctx began; how it ended is no news
			return nil, skipped, err
		}
	}
	if err != nil {
		return nil, skipped, endedBecause(stream, err)
	}
	return afterLine{r: r, ReadWriteCloser: stream}, skipped, nil
}

// readToLine reads r up to and including Line, which must begin a line,
// returning how many bytes came before it.
func readToLine(r *bufio.Reader) (int, error) {
	skipped, atStart := 0, true
	for {
		line, err := r.ReadSlice('\n')
		if err == nil && atStart && string(line) == Line {
			return skipped, nil
		}
		skipped += len(line)
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			atStart = false
		case errors.Is(err, io.EOF):
			return skipped, fmt.Errorf("%w: the stream ended after %d bytes", ErrNoLine, skipped)
		case err != nil:
			return skipped, fmt.Errorf("%w: %w", ErrNoLine, err)
		default:
			atStart = true
		}
		if skipped > maxBeforeLine {
			return skipped, fmt.Errorf("%w: more than %d bytes came first", ErrNoLine, maxBeforeLine)
		}
	}
}

// afterLine is a stream read from just after Line: what r buffered first.
type afterLine struct {
	r *bufio.Reader
	io.ReadWriteCloser
}

func (s afterLine) Read(p []byte) (int, error) { return s.r.Read(p) }

// EndedBecause is the stream's own, where it has one.
func (s afterLine) EndedBecause() error {
	if e, ok := s.ReadWriteCloser.(interface{ EndedBecause() error }); ok {
		return e.EndedBecause()
	}
	return nil
}
