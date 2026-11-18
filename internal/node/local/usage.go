package local

import (
	"context"
	"errors"
	"io/fs"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The account's usage comes from the harness's own record (Claude's global
// config file), reread whenever it changes; the node keeps the last good
// read. Claude rewrites the file often, so a failed read (caught mid-write)
// is retried at the next observation.
//
// Claude fetches usage only when asked (/usage), so while a board is open
// the node has the harness refresh a record older than refreshEvery, and
// at once one whose window has reset since the last refresh.

// refreshEvery is how old the usage record may grow while a board is
// open, and the least time between refreshes started for age.
const refreshEvery = model.UsageRefreshEvery

// watchUsage rereads the usage record if it changed since the last good
// read. A deleted record clears the numbers; any other failed read keeps
// them. Callers don't hold mu.
func (n *Node) watchUsage() {
	if n.metered == nil {
		return
	}
	n.usageReads.Lock()
	defer n.usageReads.Unlock()
	u, fresh, err := n.metered.ReadUsage()
	if err == nil && !fresh {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	src := &n.usageSource
	if err != nil {
		src.Error = textutil.Clean(err.Error(), maxErrorRunes)
		if errors.Is(err, fs.ErrNotExist) {
			n.usage, src.Cache, src.FetchedAt = harness.Usage{}, "", time.Time{}
		}
		return
	}
	n.usage = u
	src.Cache, src.FetchedAt, src.Error = u.State, u.FetchedAt, ""
}

// refreshUsageIfDue starts a refresh of the usage record when one is due,
// without waiting for it. Callers don't hold mu.
func (n *Node) refreshUsageIfDue(ctx context.Context) {
	now := time.Now()
	n.mu.Lock()
	due := n.refreshDue(now)
	if due {
		n.refreshing, n.refreshStarted = true, now
	}
	n.mu.Unlock()
	if due {
		n.refreshes.Go(func() { n.refreshUsage(ctx, now) })
	}
}

// refreshDue reports whether to have the harness fetch usage at now: a
// board is open, no refresh runs, and either a window reset since the last
// refresh began, or no refresh began within refreshEvery and the record is
// stale or not the signed-in account's. With no account signed in, or no
// record read yet, a fetch can't help. Callers hold mu.
func (n *Node) refreshDue(now time.Time) bool {
	if n.metered == nil || !n.watched || n.refreshing || n.served != nil {
		return false
	}
	recent := !n.refreshStarted.IsZero() && now.Sub(n.refreshStarted) < refreshEvery
	switch n.usage.State {
	case model.UsageCached:
		return n.resetSinceRefresh(now) || (!recent && now.Sub(n.usage.FetchedAt) >= refreshEvery)
	case model.UsageNotCached, model.UsageOtherAccount:
		return !recent
	case model.UsageNoAccount:
		return false
	}
	return false // the file not read yet
}

// resetSinceRefresh reports whether a usage window reset after the last
// refresh began, so only a fetch can bring the new window's number. Within
// RefetchesAfter of its last fetch the harness answers from its record, so
// a refresh then brings nothing new. Callers hold mu.
func (n *Node) resetSinceRefresh(now time.Time) bool {
	if now.Sub(n.usage.FetchedAt) < n.metered.RefetchesAfter() {
		return false
	}
	for _, w := range []*model.UsageWindow{n.usage.FiveHour, n.usage.SevenDay} {
		if w != nil && !now.Before(w.ResetsAt) && w.ResetsAt.After(n.refreshStarted) {
			return true
		}
	}
	return false
}

// refreshUsage has the harness fetch usage, rereads the record, and notes
// whether the refresh begun at started renewed it: fetched since, or just
// before, within RefetchesAfter. A refresh cut short by shutdown records
// nothing.
func (n *Node) refreshUsage(ctx context.Context, started time.Time) {
	err := n.metered.RefreshUsage(ctx)
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		n.watchUsage()
	}
	n.mu.Lock()
	if err == nil && (n.usage.State != model.UsageCached || n.usage.FetchedAt.Before(started.Add(-n.metered.RefetchesAfter()))) {
		err = errNotRenewed
	}
	src := &n.usageSource
	src.RefreshedAt, src.RefreshError = time.Now(), ""
	if err != nil {
		src.RefreshError = firstLine(err.Error())
	}
	failing := n.refreshFailing
	n.refreshing, n.refreshFailing = false, err != nil
	n.mu.Unlock()
	switch {
	case err != nil && !failing:
		n.log.Warn("refreshing Claude's usage cache failed", "err", err)
	case err == nil && failing:
		n.log.Info("refreshing Claude's usage cache works again")
	}
	signal(n.changed)
}

// errNotRenewed means Claude ran /usage but left its usage cache as it was.
var errNotRenewed = errors.New("claude -p /usage left the usage cache as it was")

// usageAt is the metered account's usage windows at now, leaving out those
// already reset, whose number is over. Callers hold mu.
func (n *Node) usageAt(now time.Time) []model.AccountUsage {
	if n.metered == nil {
		return nil
	}
	u := model.AccountUsage{Harness: n.meteredID}
	if w := n.usage.FiveHour; w != nil && now.Before(w.ResetsAt) {
		c := *w
		u.FiveHour = &c
	}
	if w := n.usage.SevenDay; w != nil && now.Before(w.ResetsAt) {
		c := *w
		u.SevenDay = &c
	}
	return []model.AccountUsage{u}
}
