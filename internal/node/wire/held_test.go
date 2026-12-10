package wire_test

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/version"
)

// dialed is when each dial was made.
func (l *link) dialed() []time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]time.Time(nil), l.dials...)
}

// A dial declined with a HeldError drops the host offline with its why,
// since when it began to be reached, as any failed dial does, and logs as
// one does: once at warn, then at debug. The host is dialed again only once
// the hold's Until closes, never by the backoff, which the hold leaves as
// it was: a failure after it waits a second, doubling from there.
func TestAHeldDialWaitsForItsChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		logs := &lockedBuffer{}
		asleep, starting := make(chan struct{}), make(chan struct{})
		const why = "box is asleep since 10:42: attn host start box wakes it"
		l := serveWith(t, n, hello(n), linkOptions{
			fail:      &wire.HeldError{Why: why, Until: asleep},
			remoteLog: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		})
		began := time.Now()
		time.Sleep(time.Hour)
		down := l.remote.Status()
		if dials := l.dialed(); len(dials) != 1 || !dials[0].Equal(began) {
			t.Errorf("dialed at %v over an hour held, want once, at once", dials)
		}
		if down.State != model.HostOffline || down.Why != why || !down.Since.Equal(began) {
			t.Errorf("held: %+v; want offline since it began, saying why", down)
		}
		if _, err := l.remote.Process(t.Context(), "pid:1:1"); !errors.Is(err, node.ErrNotAnswering) || !strings.Contains(err.Error(), why) {
			t.Errorf("a call while held: %v", err)
		}

		// Its change comes: dialed at once, and held again, saying the new why.
		l.failDials(fmt.Errorf("held again: %w", &wire.HeldError{Why: "box is starting", Until: starting}))
		close(asleep)
		time.Sleep(time.Hour)
		if dials := l.dialed(); len(dials) != 2 || !dials[1].Equal(began.Add(time.Hour)) {
			t.Errorf("dialed at %v, want once more as the hold ended", dials)
		}
		if h := l.remote.Status(); h.State != model.HostOffline || h.Why != "held again: box is starting" || !h.Since.Equal(began) {
			t.Errorf("held again: %+v; want offline since it began, saying the new why", h)
		}
		if warns, debugs := strings.Count(logs.String(), `"level":"WARN","msg":"host isn't answering"`),
			strings.Count(logs.String(), `"level":"DEBUG","msg":"host still isn't answering"`); warns != 1 || debugs != 1 {
			t.Errorf("logged %d warns and %d debugs, want one each:\n%s", warns, debugs, logs)
		}

		// A failure once the hold ends waits the backoff as it was.
		l.failDials(errors.New("no route to box"))
		close(starting)
		synctest.Wait()
		time.Sleep(3*time.Second + time.Millisecond)
		dials := l.dialed()
		if len(dials) != 5 || !dials[2].Equal(began.Add(2*time.Hour)) || dials[3].Sub(dials[2]) != time.Second || dials[4].Sub(dials[3]) != 2*time.Second {
			t.Errorf("dials after the hold at %v, want at once, then a second, then two", dials[2:])
		}
		l.failDials(nil)
		awaitState(t, l.remote, model.HostConnected)
	})
}

// A host held until its Run's ctx ends returns from Run as that ctx ends.
func TestAHoldEndsWithRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serveFailing(t, n, hello(n), &wire.HeldError{Why: "exe lists no box since 10:42"}) // a nil Until: never
		time.Sleep(time.Hour)
		if dials := l.dialed(); len(dials) != 1 {
			t.Errorf("dialed %d times, want once", len(dials))
		}
		// The test's cleanup ends Run's ctx and waits for it.
	})
}

// An upgrade whose own calls are held is no failed upgrade: the host is
// offline with the hold's why, not refused, and its node is upgraded once
// the hold ends.
func TestAnUpgradeHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		until := make(chan struct{})
		const why = "box is asleep since 10:42: attn host start box wakes it"
		h := newSSHHost(t, sshHello(n, oldHash, version.Version, ""), nil, oldHash, func(h *sshHost) {
			h.fail = &wire.HeldError{Why: why, Until: until}
		})
		time.Sleep(time.Hour)
		if got := h.remote.Status(); got.State != model.HostOffline || got.Why != why || got.Upgrade != nil || h.count() != 1 {
			t.Errorf("held: %+v, upgrade %+v, %d upgrades; want offline with the hold's why, once", got, got.Upgrade, h.count())
		}
		h.set(func(h *sshHost) { h.fail = nil })
		close(until)
		if got := awaitState(t, h.remote, model.HostConnected); got.Node == nil || got.Node.Hash != newHash || h.count() != 2 {
			t.Errorf("after the hold: %+v, %d upgrades", got, h.count())
		}
	})
}
