package wire_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/node/wire"
)

// readCloser is a stream of text, closed by Close.
type readCloser struct {
	io.Reader
	io.Writer
	closed chan struct{}
}

func (r readCloser) Close() error {
	select {
	case <-r.closed:
	default:
		close(r.closed)
	}
	return nil
}

func streamOf(r io.Reader) readCloser {
	return readCloser{Reader: r, Writer: io.Discard, closed: make(chan struct{})}
}

// The stream begins after attn's line, which must begin a line of its
// own; what comes before it is counted, and without it the stream is
// closed, saying why.
func TestAfterLine(t *testing.T) {
	for _, c := range []struct {
		name, in, rest string
		skipped        int
		err            bool
	}{
		{"at once", "attn dial-stdio\nPRI *", "PRI *", 0, false},
		{"after a greeting", "welcome\nattn dial-stdio\nPRI *", "PRI *", 8, false},
		{"not at a line's start", "echo attn dial-stdio\n", "", 0, true},
		{"never", "welcome\n", "", 0, true},
		{"too much first", strings.Repeat("x", 70000) + "\nattn dial-stdio\n", "", 0, true},
	} {
		s, skipped, err := wire.AfterLine(t.Context(), streamOf(strings.NewReader(c.in)), time.Second)
		if c.err {
			if !errors.Is(err, wire.ErrNoLine) {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		rest, rerr := io.ReadAll(s)
		if err != nil || rerr != nil || skipped != c.skipped || string(rest) != c.rest {
			t.Errorf("%s: skipped %d, rest %q, %v, %v", c.name, skipped, rest, err, rerr)
		}
	}
}

// silent is a stream that says nothing until it is closed.
func silent() readCloser {
	pr, pw := io.Pipe()
	s := readCloser{Reader: pr, Writer: io.Discard, closed: make(chan struct{})}
	go func() {
		<-s.closed
		pw.Close()
	}()
	return s
}

// A line that never comes within the wait closes the stream; so does ctx
// ending first, which AfterLine then returns, so a daemon stopping never
// waits out a login.
func TestAfterLineWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if _, _, err := wire.AfterLine(t.Context(), silent(), 30*time.Second); !errors.Is(err, wire.ErrNoLine) || !strings.Contains(err.Error(), "within 30s") {
			t.Errorf("AfterLine = %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		s := silent()
		start := time.Now()
		if _, _, err := wire.AfterLine(ctx, s, 30*time.Second); !errors.Is(err, context.Canceled) || time.Since(start) != time.Second {
			t.Errorf("ctx ending: %v after %s", err, time.Since(start))
		}
		select {
		case <-s.closed:
		default:
			t.Error("the stream is open after ctx ended")
		}
	})
}

// Once the line came, the stream outlives ctx.
func TestAfterLineOutlivesCtx(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	in := streamOf(strings.NewReader("attn dial-stdio\nPRI *"))
	s, _, err := wire.AfterLine(ctx, in, time.Second)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(s); err != nil || string(rest) != "PRI *" {
		t.Errorf("after ctx ended: %q, %v", rest, err)
	}
	select {
	case <-in.closed:
		t.Error("ctx's end closed the stream")
	default:
	}
}
