package local

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// A harness account's usage comes from what the harness itself holds
// (Claude's global config file), read whenever it changes; the node keeps
// the last good read. Claude rewrites its file often, so a failed read
// (caught mid-write) is retried at the next observation.
//
// A harness fetches its usage only when asked (Claude's /usage), so while a
// board is open the node has each one that can refresh usage older than
// refreshEvery, and at once one whose window has reset since its last
// refresh. One that keeps it in no one file is refreshed every refreshEvery,
// however new its numbers: they may be of one of its limits alone. RefreshUsage
// has them all fetch at your word, board or none; no harness is ever asked twice
// at a time.

const (
	// refreshEvery is how old a harness's usage may grow while a board is
	// open, and the least time between its refreshes started for age.
	refreshEvery = model.UsageRefreshEvery
	// refreshTimeout ends a refresh its adapter's own bound didn't, and
	// refreshGrace is how long one may then take to end before the node
	// leaves it behind.
	refreshTimeout = time.Minute
	refreshGrace   = 5 * time.Second
	// resetEvery is the least time between a refresh and one begun for a
	// reset, whatever the harness says of its usage.
	resetEvery = time.Minute
)

// Bounds on what a harness calls its limits, and how many it has.
const (
	maxLimits         = 8
	maxWindows        = 4
	maxLimitNameRunes = 40
	maxLimitIDRunes   = 64
)

// meter is the node's view of the usage of one harness's account. The
// node's mu guards usage, source and the refresh's state; the adapter's
// methods are safe to call from any goroutine.
type meter struct {
	harness   string
	configDir string
	// unnamed is Options.Unnamed's answer for the harness.
	unnamed   bool
	metered   harness.Metered
	refreshes harness.Refreshes // nil for a harness that only reads
	// reads serializes the loop's reads with a refresh's.
	reads sync.Mutex

	usage  harness.Usage
	source model.UsageSource
	// refreshing is the refresh that runs, nil for none, begun at
	// refreshStarted; refreshFailing says the last one didn't renew the usage.
	// wanted is one you asked for, which the next look begins.
	refreshing, wanted *refresh
	refreshStarted     time.Time
	refreshFailing     bool
}

// refresh is one refresh of a harness's usage. err is what came of it, once done
// is closed.
type refresh struct {
	yours bool
	done  chan struct{}
	err   error
}

// newMeter returns h's meter, or nil for a harness that meters nothing.
func newMeter(h harness.Harness) *meter {
	metered, ok := h.(harness.Metered)
	if !ok {
		return nil
	}
	m := &meter{harness: h.ID(), metered: metered, source: model.UsageSource{File: metered.UsageFile()}}
	m.refreshes, _ = h.(harness.Refreshes)
	if homed, ok := h.(harness.Homed); ok {
		m.configDir = homed.ConfigDir()
	}
	return m
}

// meters returns the meter of each harness the node looks at, in registry order.
func (n *Node) meters() []*meter {
	var out []*meter
	for _, w := range n.watches {
		if w.meter != nil && n.looksAt(w) {
			out = append(out, w.meter)
		}
	}
	return out
}

// mayFetch reports whether the node may have w's harness fetch its usage by
// itself: config.yaml names it, or you put attn's hooks in it. Callers hold mu.
func (w *watch) mayFetch() bool {
	return !w.meter.unnamed || w.installed || w.waiting != "" || w.unsure != ""
}

// watchUsage reads each harness's usage. Callers don't hold mu.
func (n *Node) watchUsage() {
	for _, m := range n.meters() {
		n.readUsage(m)
	}
}

// readUsage rereads what m's harness holds of its usage if that changed
// since the last good read. A record that is gone clears the numbers; any
// other failed read keeps them. Callers don't hold mu.
func (n *Node) readUsage(m *meter) {
	m.reads.Lock()
	defer m.reads.Unlock()
	u, fresh, err := m.metered.ReadUsage()
	if err == nil && !fresh {
		return
	}
	u.Limits = tidyLimits(u.Limits)
	n.mu.Lock()
	defer n.mu.Unlock()
	if err != nil {
		m.source.Error = textutil.Clean(err.Error(), maxErrorRunes)
		if errors.Is(err, fs.ErrNotExist) || m.usage.State == "" {
			m.usage = harness.Usage{Limits: u.Limits}
			m.source.Cache, m.source.FetchedAt = "", time.Time{}
		}
		return
	}
	m.usage = u
	m.source.Cache, m.source.FetchedAt, m.source.Error = u.State, u.FetchedAt, ""
}

// tidyLimits returns limits as attn serves them, whatever the harness wrote:
// a bounded number of them, their names safe to draw, each window's number
// and times ones JSON can carry, windows in order of length with those of
// unknown length last.
func tidyLimits(limits []model.UsageLimit) []model.UsageLimit {
	out := slices.Clone(limits[:min(len(limits), maxLimits)])
	for i, l := range out {
		windows := slices.Clone(l.Windows[:min(len(l.Windows), maxWindows)])
		for j, w := range windows {
			if _, ok := w.Used(); !ok {
				w.UsedPercent = nil
			}
			windows[j] = model.LimitWindow{
				Slot: textutil.Clean(w.Slot, maxLimitIDRunes), Minutes: max(w.Minutes, 0), UsedPercent: w.UsedPercent, ResetsAt: tidyTime(w.ResetsAt),
			}
		}
		slices.SortStableFunc(windows, func(a, b model.LimitWindow) int {
			if (a.Minutes == 0) != (b.Minutes == 0) {
				return cmp.Compare(b.Minutes, a.Minutes)
			}
			return cmp.Compare(a.Minutes, b.Minutes)
		})
		out[i] = model.UsageLimit{
			ID: textutil.Clean(l.ID, maxLimitIDRunes), Name: textutil.Clean(l.Name, maxLimitNameRunes), ReportedAt: tidyTime(l.ReportedAt), Windows: windows,
		}
	}
	return out
}

// tidyTime is t, or no time for one too far off to write as JSON: seconds
// read as milliseconds, say.
func tidyTime(t time.Time) time.Time {
	if y := t.UTC().Year(); y < 1 || y > 9999 {
		return time.Time{}
	}
	return t
}

// RefreshUsage has each harness that can fetch its usage do so now, whether or
// not a board is open, and waits for them. One already fetching isn't asked
// again. ctx's end ends the wait, not the fetches.
func (n *Node) RefreshUsage(ctx context.Context) []model.UsageFetch {
	n.mu.Lock()
	fetching := slices.DeleteFunc(n.meters(), func(m *meter) bool {
		return m.refreshes == nil || m.unnamed && n.watchOf(m.harness).health.Missing()
	})
	n.mu.Unlock()
	out := make([]model.UsageFetch, len(fetching))
	var wg sync.WaitGroup
	for i, m := range fetching {
		wg.Go(func() {
			err := n.refreshNow(ctx, m)
			out[i] = model.UsageFetch{Harness: m.harness, Fetched: err == nil}
			if soon, ok := errors.AsType[harness.TooSoonError](err); ok {
				out[i].TooSoon, err = true, soon.Err
			}
			if _, says := errors.AsType[harness.UnaskedError](err); err != nil && (says || !errors.Is(err, harness.ErrNotFetched)) {
				out[i].Error = firstLine(err.Error())
			}
		})
	}
	wg.Wait()
	return out
}

// refreshNow has m's harness fetch its usage, or waits for the refresh that
// runs; one of the node's own that turns out not to have asked doesn't count.
func (n *Node) refreshNow(ctx context.Context, m *meter) error {
	for {
		n.mu.Lock()
		r := m.refreshing
		if r == nil {
			if m.wanted == nil {
				m.wanted = &refresh{yours: true, done: make(chan struct{})}
			}
			r = m.wanted
		}
		n.mu.Unlock()
		signal(n.kick)
		select {
		case <-r.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		_, unasked := errors.AsType[harness.UnaskedError](r.err)
		if r.yours || !unasked && !errors.Is(r.err, harness.ErrNotFetched) {
			return r.err
		}
	}
}

// refreshUsageIfDue starts a refresh of each harness's usage that is due
// one, or that you asked for, without waiting for any. Callers don't hold mu.
func (n *Node) refreshUsageIfDue(ctx context.Context) {
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range n.meters() {
		r := m.wanted
		if r == nil && n.watched && n.served == nil && n.watchOf(m.harness).mayFetch() && m.refreshDue(now) {
			r = &refresh{done: make(chan struct{})}
		}
		if r == nil {
			continue
		}
		before := m.refreshStarted
		m.refreshing, m.wanted, m.refreshStarted = r, nil, now
		n.refreshes.Go(func() {
			r.err = n.refreshUsage(ctx, m, r.yours, before, now)
			n.mu.Lock()
			defer n.mu.Unlock()
			m.refreshing = nil
			close(r.done)
		})
	}
}

// refreshDue reports whether, with a board open, to have the harness fetch
// its usage at now: no refresh runs, and either a window reset since the
// last refresh began, or no refresh began within refreshEvery and the usage
// is stale or not the signed-in account's. With nothing read yet, or no
// account signed in, a fetch can't help a harness whose file will show when
// that changes. One with no such file is always worth a fetch by then: only
// that tells it of a sign-in, or of a limit its newest numbers aren't of.
// Callers hold the node's mu.
func (m *meter) refreshDue(now time.Time) bool {
	if m.refreshes == nil || m.refreshing != nil {
		return false
	}
	if m.usage.State == model.UsageCached && m.resetSinceRefresh(now) {
		return true
	}
	if !m.refreshStarted.IsZero() && now.Sub(m.refreshStarted) < refreshEvery {
		return false
	}
	if m.source.File == "" {
		return true
	}
	switch m.usage.State {
	case model.UsageCached:
		return now.Sub(m.usage.FetchedAt) >= refreshEvery
	case model.UsageNotCached, model.UsageOtherAccount:
		return true
	case model.UsageNoAccount:
	}
	return false
}

// resetSinceRefresh reports whether a usage window reset after the last
// refresh began, so only a fetch can bring the new window's number. Within
// RefetchesAfter of its last fetch the harness answers from its record, so
// a refresh then brings nothing new. Nor is one worth starting within
// resetEvery of the last: a harness could say that an idle window resets
// now, every time. A window that doesn't say when it resets never counts: no
// fetch would settle it. Callers hold the node's mu.
func (m *meter) resetSinceRefresh(now time.Time) bool {
	if now.Sub(m.usage.FetchedAt) < m.refreshes.RefetchesAfter() || now.Sub(m.refreshStarted) < resetEvery {
		return false
	}
	for _, l := range m.usage.Limits {
		for _, w := range l.Windows {
			if !w.ResetsAt.IsZero() && !now.Before(w.ResetsAt) && w.ResetsAt.After(m.refreshStarted) {
				return true
			}
		}
	}
	return false
}

// refreshUsage has m's harness fetch its usage, rereads it, and notes
// whether the refresh begun at started renewed it: fetched since, or just
// before, within RefetchesAfter, or found no account signed in. A refresh cut
// short by shutdown records nothing. One that tried no fetch is none: the last
// one's start, before, holds again, so the next look tries anew.
func (n *Node) refreshUsage(ctx context.Context, m *meter, yours bool, before, started time.Time) error {
	fetch := m.refreshes.RefreshUsage
	if now, ok := m.refreshes.(harness.RefreshesNow); ok && yours {
		fetch = now.RefreshUsageNow
	}
	err := fetchUsage(ctx, fetch)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, soon := errors.AsType[harness.TooSoonError](err); soon || errors.Is(err, harness.ErrNotFetched) {
		n.mu.Lock()
		defer n.mu.Unlock()
		m.refreshStarted = before
		return err
	}
	n.readUsage(m)
	n.mu.Lock()
	renewed := m.usage.State == model.UsageCached && !m.usage.FetchedAt.Before(started.Add(-m.refreshes.RefetchesAfter()))
	if err == nil && !renewed && m.usage.State != model.UsageNoAccount {
		err = errNotRenewed
	}
	m.source.RefreshedAt, m.source.RefreshError = time.Now(), ""
	if err != nil {
		m.source.RefreshError = firstLine(err.Error())
	}
	failing := m.refreshFailing
	m.refreshFailing = err != nil
	n.mu.Unlock()
	switch {
	case err != nil && !failing:
		n.log.Warn("refreshing a harness's usage failed", "harness", m.harness, "err", err)
	case err == nil && failing:
		n.log.Info("refreshing a harness's usage works again", "harness", m.harness)
	}
	signal(n.changed)
	return err
}

// errNotRenewed means a harness fetched its usage and holds none newer.
var errNotRenewed = errors.New("the fetch brought no newer usage")

// fetchUsage runs fetch, a harness's, within refreshTimeout. A fetch that goes on even
// once canceled is left behind, so it holds up neither the harness's next
// refresh nor the daemon's shutdown.
func fetchUsage(ctx context.Context, fetch func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fetch(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select {
	case err := <-done:
		return err
	case <-time.After(refreshGrace):
		return fmt.Errorf("the fetch is still running after %s", refreshTimeout)
	}
}

// usageAt is each metered account's usage at now, in registry order, but for a
// harness config.yaml doesn't name that isn't here and never said any.
// Callers hold mu.
func (n *Node) usageAt(now time.Time) []model.AccountUsage {
	meters := n.meters()
	out := make([]model.AccountUsage, 0, len(meters))
	for _, m := range meters {
		if m.unnamed && len(m.usage.Limits) == 0 && n.watchOf(m.harness).health.Missing() {
			continue
		}
		out = append(out, model.AccountUsage{Harness: m.harness, ConfigDir: m.configDir, Limits: m.usage.Limits}.At(now))
	}
	return out
}
