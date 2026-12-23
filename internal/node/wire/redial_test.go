package wire_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/wire"
)

// errLogin is a dial's failure for a login, as sshconn's is,
// errTooManyKeys one for a login that offers no key, and errKeyChanged one
// for a host key that changed.
var (
	errLogin       = fmt.Errorf("%w: ssh can't log in to box by itself: %w", wire.ErrNeedsYou, wire.ErrLogin)
	errTooManyKeys = fmt.Errorf("%w: %w", errLogin, wire.ErrTooManyKeys)
	errKeyChanged  = fmt.Errorf("%w: box's host key has changed: %w", wire.ErrNeedsYou, wire.ErrKeyChanged)
)

// A host that needs a login says so, and whether it is one that offers no
// key, as does one whose key changed, until its next dial is over, and is
// dialed only every fifteen minutes; Redial dials it at once, once however often it is asked, and the
// wait after is as long as ever.
func TestRedialEndsTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		began := time.Now()
		l := serveFailing(t, n, hello(n), errLogin)
		time.Sleep(time.Minute)
		if h := l.remote.Status(); h.State != model.HostOffline || !h.NeedsLogin || h.TooManyKeys || len(l.dialed()) != 1 {
			t.Errorf("needing a login: %+v, dialed at %v", h, l.dialed())
		}
		for range 3 {
			l.remote.Redial()
		}
		time.Sleep(time.Minute)
		if dials := l.dialed(); len(dials) != 2 || !dials[1].Equal(began.Add(time.Minute)) {
			t.Errorf("dialed at %v, want once more as it was asked", dials)
		}
		time.Sleep(15 * time.Minute)
		if dials := l.dialed(); len(dials) != 3 || dials[2].Sub(dials[1]) != 15*time.Minute {
			t.Errorf("dialed at %v, want fifteen minutes after the one asked for", dials)
		}

		l.failDials(errTooManyKeys)
		l.remote.Redial()
		synctest.Wait()
		if h := l.remote.Status(); !h.NeedsLogin || !h.TooManyKeys {
			t.Errorf("offered too many keys: %+v", h)
		}

		l.failDials(errKeyChanged)
		l.remote.Redial()
		time.Sleep(time.Second)
		synctest.Wait()
		if h := l.remote.Status(); !h.KeyChanged || h.NeedsLogin || h.TooManyKeys {
			t.Errorf("its key changed: %+v", h)
		}

		l.failDials(errors.New("no route to box"))
		l.remote.Redial()
		time.Sleep(time.Second)
		synctest.Wait()
		if h := l.remote.Status(); h.State != model.HostOffline || h.NeedsLogin || h.TooManyKeys || h.KeyChanged || h.Why != "no route to box" {
			t.Errorf("failing otherwise: %+v", h)
		}

		l.failDials(nil)
		l.remote.Redial()
		time.Sleep(time.Second)
		synctest.Wait()
		if h := l.remote.Status(); h.State != model.HostConnected || h.NeedsLogin || h.Why != "" {
			t.Errorf("logged in: %+v", h)
		}
	})
}

// However often it is asked, a host that fails at once is dialed no sooner
// than a second after its last dial began.
func TestRedialsAreSpaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		began := time.Now()
		l := serveFailing(t, n, hello(n), errLogin)
		for range 99 {
			time.Sleep(10 * time.Millisecond)
			l.remote.Redial()
		}
		time.Sleep(10 * time.Millisecond)
		synctest.Wait()
		if dials := l.dialed(); len(dials) != 2 || !dials[1].Equal(began.Add(time.Second)) {
			t.Errorf("asked 99 times in the second after the first: dialed at %v, want once more, as it ends", dials)
		}
		l.remote.Redial()
		time.Sleep(time.Minute)
		if dials := l.dialed(); len(dials) != 3 || !dials[2].Equal(began.Add(2*time.Second)) {
			t.Errorf("asked once it was dialed: dialed at %v, want once more, a second later", dials)
		}
	})
}

// A connected host is left as it is, and what was asked meanwhile is no dial
// once it drops: it is dialed by the backoff.
func TestRedialLeavesAConnectedHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		l.remote.Redial()
		time.Sleep(time.Minute)
		if h := l.remote.Status(); h.State != model.HostConnected || len(l.dialed()) != 1 {
			t.Errorf("asked while connected: %+v, dialed at %v", h, l.dialed())
		}
		l.drop()
		awaitState(t, l.remote, model.HostOffline)
		awaitState(t, l.remote, model.HostConnected)
		if after := l.redialedAfter(); after != time.Second || len(l.dialed()) != 2 {
			t.Errorf("dropped: dialed again after %s, at %v; want a second", after, l.dialed())
		}
	})
}

// A host held is dialed as its hold ends, whatever was asked: a machine
// asleep stays so. That dial is then the one asked for.
func TestRedialWaitsForAHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		awake := make(chan struct{})
		l := serveFailing(t, n, hello(n), &wire.HeldError{Why: "box is asleep", Until: awake})
		synctest.Wait()
		l.remote.Redial()
		time.Sleep(time.Hour)
		if dials := l.dialed(); len(dials) != 1 {
			t.Errorf("dialed at %v while held, want once", dials)
		}
		l.failDials(errLogin)
		close(awake)
		time.Sleep(time.Minute)
		if dials := l.dialed(); len(dials) != 2 {
			t.Errorf("dialed at %v once the hold ended, want once more", dials)
		}
	})
}

// The log says once that a host dropped, and once that it came to need a
// login, which its first dial after says; then no more of it than of any
// host still away.
func TestALoginNeededIsLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		logs := &lockedBuffer{}
		l := serveWith(t, n, hello(n), linkOptions{remoteLog: slog.New(slog.NewJSONHandler(logs, nil))})
		awaitState(t, l.remote, model.HostConnected)
		l.failDials(errLogin)
		l.drop()
		time.Sleep(time.Hour)
		if !l.remote.Status().NeedsLogin || strings.Count(logs.String(), `"msg":"host stopped answering"`) != 1 ||
			strings.Count(logs.String(), `"msg":"host isn't answering"`) != 1 {
			t.Errorf("%+v, logged:\n%s", l.remote.Status(), logs)
		}
	})
}

// slowDial is a way in whose every dial takes a minute, then needs a login.
type slowDial struct{ dials atomic.Int32 }

func (d *slowDial) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	d.dials.Add(1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Minute):
		return nil, errLogin
	}
}

// A dial under way as Redial asks may have begun before the login: it is
// dialed once more where that one fails.
func TestRedialWhileDialing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		way := &slowDial{}
		r := wire.NewRemote(wire.RemoteOptions{Name: "box", Kind: model.HostKindSSH, Conn: way, Log: discard})
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		go func() { ended <- r.Run(ctx) }()
		time.Sleep(30 * time.Second)
		r.Redial()
		r.Redial()
		time.Sleep(10 * time.Minute)
		if n := way.dials.Load(); n != 2 {
			t.Errorf("dialed %d times, want once more", n)
		}
		cancel()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	})
}
