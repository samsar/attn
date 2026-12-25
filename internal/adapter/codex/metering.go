package codex

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
)

// Codex writes down what is used of the account's limits with each answer of a
// model, in the thread's rollout, and asks OpenAI for all of them when attn has
// it do so. The newer of the two holds, limit by limit.
//
// Neither says which account it is of, and Codex keeps that with its tokens, in
// auth.json, which attn never opens. So whenever that file changes, what was
// read before counts for nothing: it may be an earlier account's.

const (
	// usageEvery is how often Codex's files are looked at for its usage.
	usageEvery = 10 * time.Second
	// usageLimit is how long such a look may take, and usageReads how long it
	// goes on to another rollout: the next one goes on from there.
	usageLimit = time.Second
	usageReads = usageLimit / 2
	// askUsageEvery is the least time between two questions to OpenAI: a little
	// less than between two refreshes, which are counted from a moment earlier.
	askUsageEvery = model.UsageRefreshEvery - 10*time.Second
)

// metering is what is used of the account's limits, as last read and asked.
type metering struct {
	looks *looks.Looks

	mu   sync.Mutex
	seen usageLook
	// failed: the last look didn't answer.
	failed bool
	// answer is OpenAI's last, and asked when it was last asked.
	answer harness.Usage
	asked  time.Time
	// given is what ReadUsage last returned.
	given harness.Usage
}

// usageLook is what a look at Codex's files found, and what the next goes on
// from. A look changes nothing of the last one's.
type usageLook struct {
	at time.Time
	// auth is auth.json, nil for none, and since when the account may last have
	// changed; zero when nothing says.
	auth  fs.FileInfo
	since time.Time
	// limits are what the rollouts say, each limit's as last written since then.
	limits []model.UsageLimit
	// read is how far those last written were read, by path; left says there
	// was no time for one of them.
	read map[string]readTo
	left bool
}

// UsageFile is none: it is in many files, and attn has Codex ask for it.
func (*Adapter) UsageFile() string { return "" }

// ConfigDir is Codex's home, which holds its sign-in.
func (a *Adapter) ConfigDir() string { return a.cfg.Home }

// RefetchesAfter is the age at which another question is worth asking: a window
// that resets sooner has none asked of its own.
func (*Adapter) RefetchesAfter() time.Duration { return model.UsageRefreshEvery }

// ReadUsage is what Codex has written down of its usage, or was last told when
// attn had it ask, whichever is newer.
func (a *Adapter) ReadUsage() (u harness.Usage, fresh bool, err error) {
	m := &a.meter
	m.mu.Lock()
	defer m.mu.Unlock()
	now := a.cfg.Now()
	if was := m.seen; m.failed || was.left || was.at.IsZero() || now.Sub(was.at) >= usageEvery {
		seen, err := looks.Do(context.Background(), m.looks, "usage", func() (usageLook, error) {
			ctx, cancel := context.WithTimeout(context.Background(), usageReads)
			defer cancel()
			return a.lookForUsage(ctx, was, now)
		})
		if err != nil {
			m.failed = true
			return harness.Usage{}, false, fmt.Errorf("read Codex's usage: %w", err)
		}
		m.seen = seen
	}
	if u = m.holds(now); !m.failed && reflect.DeepEqual(u, m.given) {
		return harness.Usage{}, false, nil
	}
	m.failed, m.given = false, u
	return u, true, nil
}

// lookForUsage reads what was written since the look was, in the rollouts last
// written to, for as long as ctx lasts.
func (a *Adapter) lookForUsage(ctx context.Context, was usageLook, now time.Time) (usageLook, error) {
	all, err := a.listed()
	if err != nil {
		return usageLook{}, err
	}
	seen := usageLook{at: now, auth: a.stat("auth.json"), since: was.since, limits: slices.Clone(was.limits), read: map[string]readTo{}}
	if !sameFile(was.auth, seen.auth) {
		seen.since = signedInAt(seen.auth, was.at, now)
	}
	for _, f := range all.lastWritten(usageRollouts) {
		to := was.read[f.path]
		if !sameFile(to.file, f.info) {
			limits, end, err := limitsIn(ctx, f, to)
			seen.limits = newest(seen.limits, limits)
			switch {
			case ctx.Err() != nil:
				seen.left = true
			case err != nil:
				// The others still say what they know.
				a.cfg.Log.Debug("no usage from a Codex rollout", "err", pathless(err))
			default:
				to = readTo{f.info, end}
			}
		}
		seen.read[f.path] = to
	}
	seen.limits = slices.DeleteFunc(seen.limits, func(l model.UsageLimit) bool { return l.ReportedAt.Before(seen.since) })
	return seen, nil
}

// listed are the home's rollouts, as the last look at Codex's sessions listed
// them, or listed now before the first.
func (a *Adapter) listed() (rollouts, error) {
	a.mu.Lock()
	seen := a.seen
	a.mu.Unlock()
	if seen.walked.IsZero() {
		return a.read.rollouts()
	}
	return seen.all, nil
}

// signedInAt is when the account may last have changed, auth.json having
// changed to auth, nil for none, between the look at was and now. The file says
// so itself, unless it was put there with a time of its own from before.
func signedInAt(auth fs.FileInfo, was, now time.Time) time.Time {
	if auth != nil && auth.ModTime().After(was) && !auth.ModTime().After(now) {
		return auth.ModTime()
	}
	return now
}

// SignedInSince is when the account signed in here may last have changed, as of
// the last look at its usage.
func (a *Adapter) SignedInSince() time.Time {
	a.meter.mu.Lock()
	defer a.meter.mu.Unlock()
	return a.meter.seen.since
}

// holds is the account's usage at now. An answer of OpenAI's names every limit
// there is, so what was written before it counts for nothing. Callers hold mu.
func (m *metering) holds(now time.Time) harness.Usage {
	answer := m.answer
	if answer.FetchedAt.Before(m.seen.since) {
		answer = harness.Usage{}
	}
	written := slices.DeleteFunc(slices.Clone(m.seen.limits), func(l model.UsageLimit) bool { return !l.ReportedAt.After(answer.FetchedAt) })
	if len(written) == 0 && answer.State != model.UsageCached {
		if answer.State == model.UsageNoAccount || m.seen.auth == nil {
			return harness.Usage{State: model.UsageNoAccount}
		}
		return harness.Usage{State: model.UsageNotCached}
	}
	u := harness.Usage{State: model.UsageCached, FetchedAt: answer.FetchedAt}
	for _, l := range newest(answer.Limits, written) {
		if l.ReportedAt.After(u.FetchedAt) {
			u.FetchedAt = l.ReportedAt
		}
		if counts(l, now) {
			u.Limits = append(u.Limits, l)
		}
	}
	if len(u.Limits) > 0 && u.Limits[0].ID != mainLimit {
		// The first is taken for the main one, which another must not pass for.
		u.Limits = slices.Insert(u.Limits, 0, model.UsageLimit{ID: mainLimit})
	}
	return u
}

// counts reports whether l still says what is used of it at now: one of its
// windows, at least, hasn't reset since it was read.
func counts(l model.UsageLimit, now time.Time) bool {
	return !model.AccountUsage{Limits: []model.UsageLimit{l}}.At(now).Limits[0].AsOf().IsZero()
}

// RefreshUsage has Codex ask OpenAI what is used of the account's limits, in a
// `codex app-server` of its own. It asks nothing before Codex has been signed
// in here, and nothing again within askUsageEvery, whatever came of the last
// time: that is harness.ErrNotFetched.
func (a *Adapter) RefreshUsage(ctx context.Context) error {
	m := &a.meter
	if !m.ask(a.cfg.Now()) {
		return harness.ErrNotFetched
	}
	u, err := harness.Usage{}, errNoCodex
	if path := a.Path(); path != "" {
		u, err = a.read.AskUsage(ctx, path, a.env())
	}
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answer = u
	return nil
}

// errNoCodex means there is no Codex to have ask.
var errNoCodex = errors.New("attn finds no codex to ask for it: set harnesses: codex: path: in config.yaml, then attn daemon restart")

// ask reports whether to ask OpenAI at now, and notes it if so. Before a
// sign-in there is nothing to ask.
func (m *metering) ask(now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen.auth == nil && len(m.seen.limits) == 0 {
		return false
	}
	// A clock set back mustn't put the next question off until it catches up.
	if since := now.Sub(m.asked); !m.asked.IsZero() && since >= 0 && since < askUsageEvery {
		return false
	}
	// By the wall clock, as windows reset: the monotonic one stands still while
	// the Mac sleeps.
	m.asked = now.Round(0)
	return true
}
