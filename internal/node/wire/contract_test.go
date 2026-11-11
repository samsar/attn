package wire_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/nodetest"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/version"
)

// TestContract runs the contract suite against a node served by a Server
// and reached by a Remote over an in-memory stream.
func TestContract(t *testing.T) {
	nodetest.Run(t, served)
}

const servedID = "n-0123456789ab"

var discard = slog.New(slog.DiscardHandler)

// served serves n on an in-memory listener and returns a connected
// Remote reaching it.
func served(t *testing.T, n node.Node) node.Node {
	t.Helper()
	ln := newMemListener()
	info := n.Info()
	info.ID = servedID
	srv := wire.NewServer(n, wire.Self(info, "0123abcd"), discard)
	r := wire.NewRemote(wire.RemoteOptions{
		Name: "box", Kind: model.HostKindExec, Conn: ln, Version: version.Version, Commit: version.Commit, Log: discard,
	})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		if err := srv.Serve(ctx, ln); err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	running.Go(func() { _ = r.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
	awaitState(t, r, model.HostConnected)
	return r
}

// awaitState waits, inside a synctest bubble or not, for r to be in state.
func awaitState(t *testing.T, r *wire.Remote, state model.HostState) model.Host {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		h := r.Status()
		if h.State == state {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("host %+v, not %s after a minute", h, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// memListener is a listener whose connections are in-memory pipes made
// by Dial.
type memListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newMemListener() *memListener {
	return &memListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *memListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *memListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (*memListener) Addr() net.Addr { return memAddr{} }

func (l *memListener) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type memAddr struct{}

func (memAddr) Network() string { return "mem" }
func (memAddr) String() string  { return "mem" }
