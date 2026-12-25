package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/textutil"
)

// agy keeps what is used of the account's limits in no file, so attn has it
// ask Google (`agy usage --json`), which takes no turn of a model, and keeps
// the last answer in memory. An answer doesn't say which account it is of.
//
// Any agy that starts tidies the list of conversations in its home: it drops the
// rows of those whose files are gone. So attn asks in a home of its own, where a
// Mac's agy is signed in too, by the Keychain. Elsewhere the sign-in is a file in
// the user's home, and attn doesn't ask.
//
// Asking can have macOS ask the user for the Keychain, a locked one or for an agy
// that has changed, which attn can't tell from an agy that fails. So after a
// question that may have, it asks nothing more by itself for a long while.

var (
	_ harness.Metered      = (*Adapter)(nil)
	_ harness.Refreshes    = (*Adapter)(nil)
	_ harness.RefreshesNow = (*Adapter)(nil)
	_ harness.Homed        = (*Adapter)(nil)
)

const (
	// usageTimeout bounds one question. An answer took 1.4 to 4.9 s, and
	// failing offline 7.2 s. One of the user's own has yourTimeout, since they are
	// there to type the password macOS may ask for, with the wait for agy's version
	// in it: the node gives a refresh a minute.
	usageTimeout   = 15 * time.Second
	yourTimeout    = 45 * time.Second
	maxUsageOutput = 1 << 20
	maxUsageStderr = 64 << 10
	// slowAnswer is how long an answer takes at least that somebody may have had
	// to allow first.
	slowAnswer = 7 * time.Second
	// askUsageEvery is the least time between two questions: a little less than
	// between two refreshes, which are counted from a moment earlier.
	askUsageEvery = model.UsageRefreshEvery - 10*time.Second
	// askAgainAfter is that time after a question in doubt, and yoursAfter the
	// least between any question's end and one of the user's own.
	askAgainAfter = 6 * time.Hour
	yoursAfter    = model.UsageAgainAfter
	// idleWithin is how far from a whole window away the reset of one that
	// isn't running may be.
	idleWithin = 2 * time.Minute

	// mainLimit is the id of the limit on Google's own models, which is shown
	// first, and alone where there is room for one.
	mainLimit = "gemini"

	maxLimitRunes = 64
	maxNameRunes  = 40
	maxWordRunes  = 20
	maxWhyRunes   = 110
)

// signInFile, in agy's folder, is where agy keeps a sign-in outside the
// Keychain, and signInVariable what tells it to.
const (
	signInFile     = "antigravity-oauth-token-unified"
	signInVariable = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE"
)

// askedFile, in attn's own home for agy, is there while a question is in doubt:
// from before it is asked until one is answered well and at once, so that one cut
// short is too. Its time is when it was asked, and it holds why, in attn's words.
const askedFile = "attn-asked"

// oldestAsked is the oldest agy attn asks: the oldest seen to keep to the home it
// is told (--gemini_dir). One that didn't would ask in the user's own.
const oldestAsked = "1.6.4"

// Words of agy's on stderr, with exit status 1, as for any failure: where nobody
// is signed in, and where Google can't be reached, which it finds only once it
// has read the sign-in.
const (
	signInWords  = "Please sign in to view account usage"
	offlineWords = "retrieving quota summary"
	noDialWords  = "dial tcp"
)

var (
	errOffline     = errors.New("agy can't reach Google")
	errNoAgy       = errors.New("attn finds no agy to ask for it: set harnesses: antigravity: path: in config.yaml, then attn daemon restart")
	errNoHome      = errors.New("attn has no folder of its own to ask agy in")
	errNoVersion   = errors.New("attn can't tell which version the agy here is, and asks only one it knows")
	errOnlyMac     = errors.New("attn asks Antigravity for it on a Mac alone so far")
	errSignInFile  = errors.New("agy here keeps its sign-in in a file, and attn asks for the Keychain's account alone, which can be another")
	errUsageStatus = errors.New("agy's answer doesn't say that it worked")
	errUsageForm   = errors.New("agy's answer isn't of a form attn knows")
	errUsageNumber = errors.New("agy's answer has no number attn can read")
	errUsageScale  = errors.New("agy's answer says that more than all is left")
)

// tooSlow is errNoVersion of an agy that only took too long to say it. attn asks it
// again soon, so that is no try to fetch the usage, which would put off the next.
type tooSlow struct{}

func (tooSlow) Error() string { return errNoVersion.Error() }

func (tooSlow) Is(err error) bool { return err == harness.ErrNotFetched }

// doubtful is a question that may have had macOS ask the user something, and why.
type doubtful string

func (d doubtful) Error() string { return string(d) }

// doubt is the question in doubt that askedFile notes.
type doubt struct {
	at  time.Time
	why string
}

// metering is what agy last answered of the account's limits.
type metering struct {
	mu    sync.Mutex
	usage harness.Usage
	// given says ReadUsage has returned usage.
	given bool
	// asked is when agy was last asked, ended when that was over, and came what
	// came of it, nil for an answer.
	asked, ended time.Time
	came         error
	// told says that why it isn't asked again yet was returned.
	told bool
	// odd is what the last answer had that attn doesn't know, as logged.
	odd string
}

// UsageFile is none: attn has agy ask for it.
func (*Adapter) UsageFile() string { return "" }

// ConfigDir is agy's home, which stands for the account signed in there.
func (a *Adapter) ConfigDir() string { return a.cfg.Home }

// RefetchesAfter is the age at which another question is worth asking: a window
// that resets sooner has none asked of its own.
func (*Adapter) RefetchesAfter() time.Duration { return model.UsageRefreshEvery }

// ReadUsage is what agy last answered. A question that failed changes nothing
// of it.
func (a *Adapter) ReadUsage() (u harness.Usage, fresh bool, err error) {
	m := &a.meter
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.given {
		return harness.Usage{}, false, nil
	}
	m.given = true
	u = m.usage
	u.State = cmp.Or(u.State, model.UsageNotCached)
	return u, true, nil
}

// RefreshUsage has agy ask Google what is used of the account's limits. It
// asks nothing where agy has never run, and nothing again within askUsageEvery,
// or askAgainAfter a question in doubt: that is harness.ErrNotFetched, once it has
// said why.
func (a *Adapter) RefreshUsage(ctx context.Context) error { return a.refreshUsage(ctx, false) }

// RefreshUsageNow is RefreshUsage without either wait, but for the shortest.
func (a *Adapter) RefreshUsageNow(ctx context.Context) error { return a.refreshUsage(ctx, true) }

func (a *Adapter) refreshUsage(ctx context.Context, yours bool) error {
	m := &a.meter
	called := a.cfg.Now()
	path, err := a.askable(ctx, yours)
	if err != nil {
		return err
	}
	began := a.cfg.Now()
	at := began.Round(0) // by the wall clock, which goes on while the Mac sleeps
	before, err := a.doubted(at)
	if err != nil {
		return err
	}
	if wait := before.wait(at); wait != nil && !yours {
		return m.tellOnce(harness.UnaskedError{Why: wait})
	}
	if err := m.ask(at, yours); err != nil {
		return err
	}
	// Without this note nothing would keep it from asking on and on.
	if err := a.note(&doubt{at, "attn was stopped as it asked agy"}); err != nil {
		return err
	}
	timeout := usageTimeout
	if yours {
		timeout = max(yourTimeout-began.Sub(called).Truncate(time.Second), usageTimeout)
	}
	u, odd, err := a.askUsage(ctx, path, timeout)
	if err != nil && ctx.Err() != nil {
		return err // attn stops, and the question stays in doubt
	}
	if u.State != "" && m.take(u, odd) {
		a.cfg.Log.Info("agy's usage has something attn doesn't know", "what", odd)
	}
	left := inDoubt(at, a.cfg.Now().Sub(began), err) // a Mac asleep meanwhile is no slow answer
	keep := left
	if left == nil && err != nil {
		keep = before // which only a good answer, given at once, ends
	}
	if failed := a.note(keep); failed != nil {
		err = errors.Join(err, failed)
	} else if left != nil && err != nil {
		err = m.tellOnce(left.wait(at))
	}
	m.done(a.cfg.Now().Round(0), err)
	return err
}

// inDoubt is what a question asked at at, which took so long and came to err,
// leaves in doubt; nil for nothing.
func inDoubt(at time.Time, took time.Duration, err error) *doubt {
	if why, ok := errors.AsType[doubtful](err); ok {
		return &doubt{at, string(why)}
	}
	if _, unstarted := errors.AsType[unstartedError](err); unstarted || errors.Is(err, errOffline) || took < slowAnswer {
		return nil
	}
	slow := fmt.Sprintf("took %.0f s, as if it had waited for you", took.Seconds())
	if err != nil {
		return &doubt{at, err.Error() + ", and " + slow}
	}
	return &doubt{at, "agy's answer " + slow}
}

// askable is the agy to ask for the usage, or why attn doesn't: it is
// harness.ErrNotFetched where agy has never run, or only took too long to say its
// version, which it is asked again soon. Numbers that can be another account's go.
func (a *Adapter) askable(ctx context.Context, yours bool) (path string, err error) {
	ran, err := a.has(ctx, summaries, 0)
	if err != nil {
		return "", fmt.Errorf("see whether agy has run here: %w", cause(err))
	}
	if !ran {
		return "", harness.ErrNotFetched
	}
	if a.cfg.OS != "darwin" {
		return "", errOnlyMac
	}
	inFile, err := a.has(ctx, signInFile, 1)
	if err != nil {
		return "", fmt.Errorf("see how agy is signed in here: %w", cause(err))
	}
	told := func(v string) bool { value, ok := strings.CutPrefix(v, signInVariable+"="); return ok && value != "" }
	if inFile || slices.ContainsFunc(a.cfg.Env, told) {
		a.meter.drop()
		return "", errSignInFile
	}
	if path = a.found(ctx); path == "" {
		return "", errNoAgy
	}
	if a.cfg.UsageHome == "" {
		return "", errNoHome
	}
	first := ifDue
	if yours {
		first = atOnce
	}
	version := a.versions.await(ctx, path, first)
	switch order, ok := model.CompareVersions(version, oldestAsked); {
	case !ok && ctx.Err() != nil:
		return "", ctx.Err()
	case !ok && a.versions.retries():
		return "", harness.UnaskedError{Why: tooSlow{}}
	case !ok:
		return "", errNoVersion
	case order < 0:
		return "", fmt.Errorf("attn asks agy %s or later for it, and the one here is %s: run agy update", oldestAsked, version)
	}
	return path, nil
}

// has reports whether agy keeps a file called name in the user's home, of size
// bytes at least. Its list of conversations it makes as it first runs.
func (a *Adapter) has(ctx context.Context, name string, size int64) (bool, error) {
	return looks.Do(ctx, a.reads, "agy's "+name, func() (bool, error) {
		info, err := a.cfg.Stat(filepath.Join(a.cfg.Home, stateDir, name))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil && info.Size() >= size, err
	})
}

// note has askedFile say d, or nothing for nil. It makes attn's own home for agy
// where there is none.
func (a *Adapter) note(d *doubt) error {
	home := a.cfg.UsageHome
	path := filepath.Join(home, askedFile)
	if d == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return ownHomeError(err)
		}
		return nil
	}
	err := os.MkdirAll(home, 0o700)
	if err == nil {
		err = os.Chmod(home, 0o700) //nolint:gosec // G302: a folder's, for its owner alone
	}
	if err == nil {
		err = os.WriteFile(path, []byte(d.why+"\n"), 0o600)
	}
	if err == nil {
		err = os.Chtimes(path, d.at, d.at)
	}
	if err != nil {
		return ownHomeError(err)
	}
	return nil
}

func ownHomeError(err error) error {
	return fmt.Errorf("use the folder attn asks agy in, agy in attn's home: %w", cause(err))
}

// doubted is what askedFile says, nil for nothing. One from after now is of a
// clock since set back, and counts from now.
func (a *Adapter) doubted(now time.Time) (*doubt, error) {
	path := filepath.Join(a.cfg.UsageHome, askedFile)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // no doubt is no error
	}
	var why []byte
	if err == nil {
		why, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, ownHomeError(err)
	}
	d := &doubt{info.ModTime(), cmp.Or(textutil.Clean(string(why), maxWhyRunes), "attn's last question to agy failed")}
	if d.at.After(now) {
		d.at = now
		return d, a.note(d)
	}
	return d, nil
}

// wait is why agy isn't asked again yet at now for d, nil once it is.
func (d *doubt) wait(now time.Time) error {
	if d == nil || !now.Before(d.at.Add(askAgainAfter)) {
		return nil
	}
	return fmt.Errorf("%s, so attn stopped asking until %s: attn usage --refresh asks now", d.why, d.at.Add(askAgainAfter).Local().Format("Jan 2 15:04"))
}

// ask notes that agy is asked at at, or says why it isn't, so soon after the last
// time: that is harness.ErrNotFetched, or a harness.TooSoonError for the user.
func (m *metering) ask(at time.Time, yours bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	// A clock set back mustn't put the next question off until it catches up.
	within := func(last time.Time, d time.Duration) bool {
		since := at.Sub(last)
		return !last.IsZero() && since >= 0 && since < d
	}
	switch {
	case yours && within(m.ended, yoursAfter):
		return harness.TooSoonError{Err: m.came}
	case !yours && within(m.asked, askUsageEvery):
		return harness.ErrNotFetched
	}
	m.asked, m.told = at, false
	return nil
}

// done notes that the question was over at at, and what came of it.
func (m *metering) done(at time.Time, came error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ended, m.came = at, came
}

// tellOnce is why, why agy isn't asked, the first time since it last was, and
// harness.ErrNotFetched from then on.
func (m *metering) tellOnce(why error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.told {
		return harness.ErrNotFetched
	}
	m.told = true
	return why
}

// take keeps u, and reports whether odd, what its answer had that attn doesn't
// know, is something and wasn't in the answer before.
func (m *metering) take(u harness.Usage, odd string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	news := odd != "" && odd != m.odd
	m.usage, m.given, m.odd = u, false, odd
	return news
}

// drop forgets the last answer.
func (m *metering) drop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.usage.State != "" {
		m.usage, m.given = harness.Usage{}, false
	}
}

// askUsage runs `agy usage --json`, the agy at path, in attn's own home for it, for
// timeout at most.
// Its log goes nowhere, and it looks for no update: when agy updates is the
// user's to say. No error quotes agy, whose words can name the account.
func (a *Adapter) askUsage(ctx context.Context, path string, timeout time.Duration) (u harness.Usage, odd string, err error) {
	out, err := a.cfg.Run(ctx, procutil.Cmd{
		Path:    path,
		Args:    []string{"--gemini_dir=" + a.cfg.UsageHome, "--log-file=/dev/null", "usage", "--json"},
		Env:     append(slices.Clone(a.cfg.Env), "AGY_CLI_DISABLE_AUTO_UPDATE=1", "ATTN_INTERNAL=1"),
		Dir:     a.cfg.UsageHome, // where no project's settings apply
		Timeout: timeout, MaxStdout: maxUsageOutput, MaxStderr: maxUsageStderr,
	})
	// One that left its output open had ended well, so it had answered.
	if err != nil && !errors.Is(err, procutil.ErrOutputLeftOpen) {
		return failedUsage(err, a.cfg.Now().Round(0), timeout)
	}
	now := a.cfg.Now().Round(0) // a time to show
	limits, odd, err := parseUsage(out, now)
	if err != nil {
		return harness.Usage{}, "", err
	}
	return harness.Usage{State: model.UsageCached, FetchedAt: now, Limits: limits}, odd, nil
}

// unstartedError is an agy that couldn't be started.
type unstartedError struct{ error }

// failedUsage is what a question that failed with err at now comes to. It is in
// doubt, unless macOS can't have asked for the Keychain. Nothing is said of an
// error attn doesn't know, which can name a path of the user's.
func failedUsage(err error, now time.Time, timeout time.Duration) (u harness.Usage, _ string, _ error) {
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		_, after, offline := strings.Cut(exit.Stderr, offlineWords)
		switch {
		case exit.Code == 1 && strings.Contains(exit.Stderr, signInWords):
			return harness.Usage{State: model.UsageNoAccount, FetchedAt: now}, "", doubtful("agy says that nobody is signed in")
		case exit.Code == 1 && offline && strings.Contains(after, noDialWords):
			return u, "", errOffline
		}
		return u, "", doubtful(fmt.Sprintf("agy usage --json exited with status %d", exit.Code))
	}
	errno, known := errors.AsType[syscall.Errno](err)
	path, inPath := errors.AsType[*fs.PathError](err)
	_, inLook := errors.AsType[*exec.Error](err)
	unstarted := inLook || inPath && path.Op != "read" // a read is of its answer, so it ran
	switch {
	case unstarted && known:
		return u, "", unstartedError{fmt.Errorf("start agy: %w", errno)}
	case unstarted:
		return u, "", unstartedError{errors.New("agy can't be started")}
	case errors.Is(err, procutil.ErrTimeout):
		return u, "", doubtful(fmt.Sprintf("agy gave no answer in %s", timeout))
	case errors.Is(err, procutil.ErrOutputTooLarge):
		return u, "", doubtful("agy's answer is too long to read")
	case known:
		return u, "", doubtful("agy usage --json: " + errno.Error())
	}
	return u, "", doubtful("agy usage --json failed")
}

// answerWorked is the status of an answer to a question that worked.
const answerWorked = "SUCCESS"

// usageAnswer is what attn reads of agy's answer: groups of models that share
// their limits, with a bucket for each window.
type usageAnswer struct {
	Status  string `json:"status"`
	Command struct {
		Data struct {
			Groups []usageGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type usageGroup struct {
	Name    string        `json:"name"`
	Buckets []usageBucket `json:"buckets"`
}

// usageBucket is a window of a group's limit. Left is as agy wrote it, since
// what isn't a number mustn't read as zero, which is all used.
type usageBucket struct {
	ID     string          `json:"id"`
	Window string          `json:"window"`
	Left   json.RawMessage `json:"remaining_fraction"`
	Reset  string          `json:"reset_time"`
}

// parseUsage reads the limits in agy's answer, given at at, Gemini's first, and
// says what is odd about them, "" for nothing. A field of another type is
// absent; an answer of groups without one number is an error, since agy may
// only have come to call it something else. So is one with a share over 1: were
// they percents now, the last one left would read as nothing used.
func parseUsage(answer []byte, at time.Time) (limits []model.UsageLimit, odd string, err error) {
	var a usageAnswer
	err = json.Unmarshal(answer, &a)
	groups := a.Command.Data.Groups
	if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mistyped || groups == nil {
		return nil, "", errUsageForm
	}
	if a.Status != answerWorked {
		return nil, "", errUsageStatus
	}
	var odds []string
	numbers := len(groups) == 0
	for _, g := range groups {
		if slices.ContainsFunc(g.Buckets, func(b usageBucket) bool { left, ok := b.left(); return ok && left > allLeft }) {
			return nil, "", errUsageScale
		}
		l, unknown := g.limit(at)
		odds = append(odds, unknown...)
		if len(l.Windows) == 0 {
			continue // some plans' groups only say something
		}
		if slices.ContainsFunc(limits, func(o model.UsageLimit) bool { return o.ID == l.ID }) {
			odds = append(odds, "two groups of one id")
			continue
		}
		limits = append(limits, l)
		numbers = numbers || !l.AsOf().IsZero()
	}
	if !numbers {
		return nil, "", errUsageNumber
	}
	if len(limits) > 0 && !mainFirst(limits) {
		// The first is taken for the main one, which another must not pass for.
		limits = slices.Insert(limits, 0, model.UsageLimit{ID: mainLimit})
		odds = append(odds, "no one limit on Gemini models")
	}
	return limits, strings.Join(slices.Compact(odds), ", "), nil
}

// mainFirst moves the main limit to the front, and reports whether there is one:
// the one of that id, or the only one whose id begins with it.
func mainFirst(limits []model.UsageLimit) bool {
	at := slices.IndexFunc(limits, func(l model.UsageLimit) bool { return l.ID == mainLimit })
	if at < 0 {
		for i, l := range limits {
			if strings.HasPrefix(l.ID, mainLimit+"-") {
				if at >= 0 {
					return false
				}
				at = i
			}
		}
	}
	if at < 0 {
		return false
	}
	main := limits[at]
	copy(limits[1:at+1], limits[:at])
	limits[0] = main
	return true
}

// limit is g as one limit, a window for each bucket, and what attn doesn't know
// of it.
func (g usageGroup) limit(at time.Time) (l model.UsageLimit, odds []string) {
	l = model.UsageLimit{Name: textutil.Clean(g.Name, maxNameRunes), ReportedAt: at}
	if strings.Contains(l.Name, "@") {
		l.Name = "" // whose it is, not what
	}
	var ids []string
	for _, b := range g.Buckets {
		id := textutil.Clean(b.ID, maxLimitRunes)
		if id == "" || slices.Contains(ids, id) {
			odds = append(odds, "a bucket with no id of its own")
			continue
		}
		ids = append(ids, id)
		w := b.window(id, at)
		if w.Minutes == 0 {
			odds = append(odds, fmt.Sprintf("a window of no known length, %q", textutil.Clean(b.Window, maxWordRunes)))
		}
		l.Windows = append(l.Windows, w)
	}
	l.ID = limitID(ids)
	return l, odds
}

// limitID is what the ids of a group's buckets begin with, each having more of
// its own: gemini, of gemini-weekly and gemini-5h. A group has no id, and its
// name is only for show. Ids with nothing in common go by the first.
func limitID(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	var shared []string
	for i, id := range ids {
		words := strings.Split(id, "-")
		words = words[:len(words)-1]
		if i == 0 {
			shared = words
		}
		n := 0
		for n < min(len(shared), len(words)) && shared[n] == words[n] {
			n++
		}
		shared = shared[:n]
	}
	return cmp.Or(strings.Join(shared, "-"), ids[0])
}

// allLeft is 1, and as much more as a sum of shares can be off.
const allLeft = 1.001

// left is the share of the window that is left, which can be under 0; ok is
// false where agy gives no number.
func (b usageBucket) left() (share float64, ok bool) {
	share, err := strconv.ParseFloat(string(b.Left), 64)
	return share, err == nil
}

// window is b as the window slot. What agy leaves out is absent there too.
func (b usageBucket) window(slot string, at time.Time) model.LimitWindow {
	w := model.LimitWindow{Slot: slot, Minutes: windowMinutes(b.Window)}
	if left, ok := b.left(); ok {
		used := max(0, math.Round((1-left)*1e4)/100) // to a hundredth of a percent
		w.UsedPercent = &used
	}
	resets, err := time.Parse(time.RFC3339, b.Reset)
	if err != nil || resets.Unix() <= 0 {
		return w
	}
	// One that isn't running resets a whole window from whenever it is asked
	// about, which is no time to show.
	begins := resets.Add(-time.Duration(w.Minutes) * time.Minute)
	idle := w.Minutes > 0 && w.UsedPercent != nil && *w.UsedPercent == 0 && begins.Sub(at).Abs() <= idleWithin
	if !idle {
		w.ResetsAt = resets.UTC()
	}
	return w
}

// windowMinutes is the length of a window agy calls word, as weekly or 5h; 0
// for a word attn doesn't know.
func windowMinutes(word string) int {
	const day = 24 * 60
	switch word {
	case "daily":
		return day
	case "weekly":
		return model.SevenDayMinutes
	}
	for unit, minutes := range map[string]int{"h": 60, "d": day} {
		if digits, ok := strings.CutSuffix(word, unit); ok {
			if n, err := strconv.ParseUint(digits, 10, 16); err == nil {
				return int(n) * minutes
			}
		}
	}
	return 0
}
