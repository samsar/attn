package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/procutil"
)

// usageFixture is a file of agy's own words about its usage, with some planted
// where agy has words attn must never keep.
func usageFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "usage", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReplacer(
		"(the /usage tab's text, left out)", "PLANTED jane@example.com",
		"(words on the reset, faked)", "PLANTED jane@example.com",
		"(the cause)", `Post "https://PLANTED/jane@example.com": dial tcp: lookup PLANTED: no such host`,
	).Replace(string(b))
}

// showLimits is each limit with its windows: how long, how much is used, and
// when it resets, ? and – for what isn't there.
func showLimits(limits []model.UsageLimit) string {
	out := make([]string, 0, len(limits))
	for _, l := range limits {
		windows := make([]string, 0, len(l.Windows))
		for _, w := range l.Windows {
			used, resets := "?", "–"
			if w.UsedPercent != nil {
				used = fmt.Sprintf("%v%%", *w.UsedPercent)
			}
			if !w.ResetsAt.IsZero() {
				resets = w.ResetsAt.Format("01-02T15:04:05")
			}
			windows = append(windows, fmt.Sprintf("%s %s %s %s", w.Slot, model.WindowLabel(w.Minutes), used, resets))
		}
		out = append(out, fmt.Sprintf("%s (%s): %s", l.ID, l.Name, strings.Join(windows, ", ")))
	}
	return strings.Join(out, "; ")
}

// What the recorded answer says.
const (
	geminiWeekly = "gemini-weekly 7d 25% 12-29T12:00:00"
	geminiLimit  = "gemini (Gemini Models): " + geminiWeekly + ", gemini-5h 5h 50% 12-24T05:00:00"
	othersLimit  = "3p (Claude and GPT models): 3p-weekly 7d 0% –, 3p-5h 5h 0% –"
	bothLimits   = geminiLimit + "; " + othersLimit
)

func TestParseUsage(t *testing.T) {
	answered := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	const (
		half     = `"remaining_fraction": 0.5`
		fiveEnds = `"reset_time": "2026-12-24T05:00:00Z"`
		groups   = `"groups": [`
		unused5h = "\"window\": \"5h\",\n       \"remaining_fraction\": 1"
	)
	five := func(says string) string {
		return "gemini (Gemini Models): " + geminiWeekly + ", gemini-5h " + says + "; " + othersLimit
	}
	unused := func(says string) string {
		return geminiLimit + "; 3p (Claude and GPT models): 3p-weekly 7d 0% –, 3p-5h " + says
	}
	for _, tt := range []struct {
		name, old, new string
		want, odd      string
		err            error
	}{
		{name: "as recorded", want: bothLimits},

		{name: "no fraction", old: half + ",", want: five("5h ? 12-24T05:00:00")},
		{name: "an amount and no fraction", old: half, new: `"remaining_amount": 12`, want: five("5h ? 12-24T05:00:00")},
		{name: "a fraction of null", old: half, new: `"remaining_fraction": null`, want: five("5h ? 12-24T05:00:00")},
		{name: "a fraction in text", old: half, new: `"remaining_fraction": "0.5"`, want: five("5h ? 12-24T05:00:00")},
		{name: "a fraction in percent", old: half, new: `"remaining_fraction": 50`, err: errUsageScale},
		{name: "fractions in percent, one of them 1", old: `"remaining_fraction": 0.`, new: `"remaining_fraction": `, err: errUsageScale},
		{name: "a hair over all", old: half, new: `"remaining_fraction": 1.0000001`, want: five("5h 0% 12-24T05:00:00")},
		{name: "a true fraction", old: half, new: `"remaining_fraction": true`, want: five("5h ? 12-24T05:00:00")},
		{name: "a fraction of nothing", old: half, new: `"remaining_fraction": {}`, want: five("5h ? 12-24T05:00:00")},
		{name: "a fraction no number holds", old: half, new: `"remaining_fraction": 1e999`, want: five("5h ? 12-24T05:00:00")},
		{name: "nothing left", old: half, new: `"remaining_fraction": 0`, want: five("5h 100% 12-24T05:00:00")},
		{name: "less than nothing left", old: half, new: `"remaining_fraction": -0.046`, want: five("5h 104.6% 12-24T05:00:00")},
		{name: "a fraction that isn't exact", old: half, new: `"remaining_fraction": 0.57`, want: five("5h 43% 12-24T05:00:00")},

		{name: "no reset", old: half + ",\n       " + fiveEnds, new: half, want: five("5h 50% –")},
		{name: "a reset of null", old: fiveEnds, new: `"reset_time": null`, want: five("5h 50% –")},
		{name: "a reset at no time", old: fiveEnds, new: `"reset_time": "1970-01-01T00:00:00Z"`, want: five("5h 50% –")},
		{name: "a reset in other words", old: fiveEnds, new: `"reset_time": "tomorrow"`, want: five("5h 50% –")},
		{name: "a reset in seconds", old: fiveEnds, new: `"reset_time": 1798088400`, want: five("5h 50% –")},
		{name: "a window that isn't running", old: unused5h, new: unused5h + `, "reset_time": "2026-12-24T06:00:30Z"`, want: unused("5h 0% –")},
		{name: "one that runs, though nothing is used", old: unused5h, new: unused5h + `, "reset_time": "2026-12-24T05:30:00Z"`, want: unused("5h 0% 12-24T05:30:00")},
		{name: "one that has just begun", old: unused5h, new: `"window": "5h", "remaining_fraction": 0.99, "reset_time": "2026-12-24T06:00:00Z"`, want: unused("5h 1% 12-24T06:00:00")},

		{name: "a window of another length", old: "\"window\": \"5h\",\n       " + half, new: `"window": "24h", ` + half, want: five("1d 50% 12-24T05:00:00")},
		{name: "a window in an unknown word", old: "\"window\": \"5h\",\n       " + half, new: `"window": "sprint", ` + half,
			want: five("limit 50% 12-24T05:00:00"), odd: `a window of no known length, "sprint"`},
		{name: "windows in no words", old: `"window"`, new: `"span"`,
			want: strings.NewReplacer(" 7d ", " limit ", " 5h ", " limit ").Replace(bothLimits), odd: `a window of no known length, ""`},

		{name: "a third group", old: "\n    }\n   ]\n", new: `}, {"name": "Image models", "buckets": [{"id": "image-hd-daily", "window": "daily", "remaining_fraction": 0.9}]}]`,
			want: bothLimits + "; image-hd (Image models): image-hd-daily 1d 10% –"},
		{name: "a group that only says something", old: groups, new: groups + `{"name": "PLANTED", "description": "PLANTED"}, {"name": "PLANTED", "buckets": []},`, want: bothLimits},
		{name: "a group of one id with another", old: `"3p-`, new: `"gemini-`, want: geminiLimit, odd: "two groups of one id"},
		{name: "a bucket with no id", old: `"id": "gemini-5h",`, want: "gemini (Gemini Models): " + geminiWeekly + "; " + othersLimit, odd: "a bucket with no id of its own"},
		{name: "two buckets of one id", old: `"gemini-5h"`, new: `"gemini-weekly"`, want: "gemini (Gemini Models): " + geminiWeekly + "; " + othersLimit, odd: "a bucket with no id of its own"},
		{name: "ids with nothing in common", old: `"gemini-5h"`, new: `"five"`,
			want: "gemini-weekly (Gemini Models): " + geminiWeekly + ", five 5h 50% 12-24T05:00:00; " + othersLimit},
		{name: "another name", old: "Gemini Models", new: "Gems", want: strings.Replace(bothLimits, "Gemini Models", "Gems", 1)},
		{name: "a name that says whose", old: "Gemini Models", new: "PLANTED jane@example.com", want: strings.Replace(bothLimits, "Gemini Models", "", 1)},
		{name: "a name that can't be drawn", old: "Gemini Models", new: `Gemini\u001b[31m\nModels`, want: strings.Replace(bothLimits, "Gemini Models", "Gemini[31m Models", 1)},

		{name: "one that failed, with numbers", old: `"SUCCESS"`, new: `"ERROR"`, err: errUsageStatus},
		{name: "one that doesn't say it worked", old: `"status"`, new: `"state"`, err: errUsageStatus},
		{name: "a plan without limits", old: groups, new: `"groups": [], "was": [`},
		{name: "fractions by another name", old: "remaining_fraction", new: "left", err: errUsageNumber},
		{name: "buckets by another name", old: `"buckets"`, new: `"limits"`, err: errUsageNumber},
		{name: "groups by another name", old: groups, new: `"pools": [`, err: errUsageForm},
		{name: "groups of null", old: groups, new: `"groups": null, "was": [`, err: errUsageForm},
		{name: "groups that are none", old: groups, new: `"groups": {"PLANTED": 1}, "was": [`, err: errUsageForm},
		{name: "cut short", old: othersLimit[:2], new: "\x00", err: errUsageForm},
	} {
		answer := usageFixture(t, "answer.json")
		if tt.old != "" {
			if !strings.Contains(answer, tt.old) {
				t.Fatalf("%s: the answer has no %s", tt.name, tt.old)
			}
			answer = strings.ReplaceAll(answer, tt.old, tt.new)
		}
		limits, odd, err := parseUsage([]byte(answer), answered)
		if got := showLimits(limits); got != tt.want || odd != tt.odd || !errors.Is(err, tt.err) {
			t.Errorf("%s:\n got %s, odd %q, %v\nwant %s, odd %q, %v", tt.name, got, odd, err, tt.want, tt.odd, tt.err)
		}
		if all := fmt.Sprintf("%+v %s %v", limits, odd, err); strings.Contains(all, "PLANTED") || strings.Contains(all, "@") {
			t.Errorf("%s: it says too much: %s", tt.name, all)
		}
		for _, l := range limits {
			if !l.ReportedAt.Equal(answered) {
				t.Errorf("%s: %s read at %v", tt.name, l.ID, l.ReportedAt)
			}
		}
	}
	for _, garbage := range []string{"", "PLANTED", "null", "[]", "7", `{"status": "SUCCESS", "command": 7}`, `{"status": "ERROR", "response": "PLANTED"}`} {
		if limits, odd, err := parseUsage([]byte(garbage), answered); !errors.Is(err, errUsageForm) || limits != nil || odd != "" {
			t.Errorf("%q: %+v, %q, %v", garbage, limits, odd, err)
		}
	}
}

// asked is an agy that answers for its usage with says, or fails.
type asked struct {
	w     *world
	mu    sync.Mutex
	says  string
	fails error
	cmds  []procutil.Cmd
	// takes is how long it takes, and onAsk what happens meanwhile.
	takes time.Duration
	onAsk func()
	// version is what it says it is, versionTakes how long that takes it, and
	// versionFails why it says nothing.
	version      string
	versionTakes time.Duration
	versionFails error
}

// takesForVersion is how long agy takes from now on to say its version, and what it
// fails with.
func (a *asked) takesForVersion(takes time.Duration, fails error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.versionTakes, a.versionFails = takes, fails
}

// usage has w's agy answer for its usage as recorded.
func (w *world) usage() *asked {
	a := &asked{w: w, says: usageFixture(w.t, "answer.json"), version: "1.6.4"}
	w.installed = filepath.Join(w.t.TempDir(), "agy")
	w.write(w.installed, "1.6.4")
	w.cfg.Run = func(ctx context.Context, c procutil.Cmd) ([]byte, error) {
		if !slices.Contains(c.Args, "usage") {
			a.mu.Lock()
			version, takes, fails := a.version, a.versionTakes, a.versionFails
			a.mu.Unlock()
			select {
			case <-time.After(takes):
				return []byte(version + "\n"), fails
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.cmds = append(a.cmds, c)
		if a.onAsk != nil {
			a.onAsk()
		}
		if a.takes != 0 {
			w.now = w.now.Add(a.takes)
		}
		if a.fails != nil {
			return nil, a.fails
		}
		return []byte(a.says), nil
	}
	w.restart()
	return a
}

// answers has it answer says from now on, or fail with fails.
func (a *asked) answers(says string, fails error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.says, a.fails = says, fails
}

func (a *asked) times(when string, want int) {
	a.w.t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.cmds) != want {
		a.w.t.Errorf("%s: asked %d times, want %d", when, len(a.cmds), want)
	}
}

// exits is agy's exit with code, and the words of its in the fixture called
// name.
func (w *world) exits(code int, name string) error {
	w.t.Helper()
	return &procutil.ExitError{Code: code, Stderr: usageFixture(w.t, name)}
}

// used checks what the adapter says of its usage: "same" for nothing new, else
// its state, how long after the world began it is from, and its limits.
func (w *world) used(when, want string) {
	w.t.Helper()
	u, fresh, err := w.a.ReadUsage()
	got := "same"
	if fresh {
		got = string(u.State)
		if !u.FetchedAt.IsZero() {
			got += " +" + u.FetchedAt.Sub(w.a.began).String()
		}
		if len(u.Limits) > 0 {
			got += "; " + showLimits(u.Limits)
		}
	} else if u.State != "" || u.Limits != nil {
		w.t.Errorf("%s: usage that isn't fresh: %+v", when, u)
	}
	if got != want || err != nil {
		w.t.Errorf("%s:\n got %s, %v\nwant %s", when, got, err, want)
	}
	if all := fmt.Sprintf("%+v", u) + w.log.String(); strings.Contains(all, "PLANTED") || strings.Contains(all, "@") {
		w.t.Errorf("%s: it says too much: %s", when, all)
	}
}

// refreshes checks what a refresh comes to: "" for an answer, else its error.
func (w *world) refreshes(when, want string) {
	w.t.Helper()
	w.comesTo(when, w.a.RefreshUsage(w.t.Context()), want)
}

// refreshesNow is refreshes at the user's own word.
func (w *world) refreshesNow(when, want string) {
	w.t.Helper()
	w.comesTo(when, w.a.RefreshUsageNow(w.t.Context()), want)
}

func (w *world) comesTo(when string, err error, want string) {
	w.t.Helper()
	got := ""
	if err != nil {
		got = err.Error()
	}
	if got != want {
		w.t.Errorf("%s: a refresh: %q, want %q", when, got, want)
	}
	if strings.Contains(got, "PLANTED") || strings.Contains(got, "@") || len(got) > 200 {
		w.t.Errorf("%s: it says too much: %q", when, got)
	}
}

// inDoubt is whether the last question is.
func (w *world) inDoubt() bool {
	w.t.Helper()
	_, err := os.Stat(filepath.Join(w.cfg.UsageHome, askedFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
	return err == nil
}

const (
	notFetched = "no fetch was tried"
	offline    = "agy can't reach Google"
	silent     = "agy gave no answer in 15s"
	exited1    = "agy usage --json exited with status 1"
	signedOut  = "agy says that nobody is signed in"
)

// stopped is what a refresh says of a question in doubt for why, asked at at.
func stopped(why string, at time.Time) string {
	return why + ", so attn stopped asking until " + at.Add(6*time.Hour).Local().Format("Jan 2 15:04") + ": attn usage --refresh asks now"
}

var errTooSlow = fmt.Errorf("%w after 15s: %w", procutil.ErrTimeout, context.DeadlineExceeded)

func TestUsageOfTheHarness(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		if dir, file, after := w.a.ConfigDir(), w.a.UsageFile(), w.a.RefetchesAfter(); dir != w.home || file != "" || after != model.UsageRefreshEvery {
			t.Errorf("of %q, in %q, after %v", dir, file, after)
		}
		if caps := harness.Capabilities(w.a); !slices.Contains(caps, "usage") {
			t.Errorf("it can %q", caps)
		}
	})
}

// The last answer holds until the next, through any question that fails, which
// leaves it as old as it is; not through a sign-out. Only one that can't have had
// macOS ask for the Keychain is asked again ten minutes later.
func TestUsageKeepsTheLastAnswer(t *testing.T) {
	good := usageFixture(t, "answer.json")
	for _, tt := range []struct {
		name, says string
		fails      func(w *world) error
		want       string
		doubt      bool
		then       string // what it holds then, "" for the last answer
	}{
		{name: "offline", fails: func(w *world) error { return w.exits(1, "offline.stderr") }, want: offline},
		{name: "no agy to start", fails: func(*world) error {
			return fmt.Errorf("run /PLANTED/agy: %w", &os.PathError{Op: "fork/exec", Path: "/PLANTED/agy", Err: syscall.ENOENT})
		}, want: "start agy: no such file or directory"},
		{name: "no agy to look up", fails: func(*world) error {
			return fmt.Errorf("run PLANTED: %w", &exec.Error{Name: "PLANTED", Err: exec.ErrNotFound})
		}, want: "agy can't be started"},
		{name: "garbage", says: "PLANTED", want: errUsageForm.Error()},
		{name: "one that failed", says: strings.Replace(good, "SUCCESS", "ERROR", 1), want: errUsageStatus.Error()},
		{name: "no number", says: `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"PLANTED"}]}}}`, want: errUsageNumber.Error()},
		{name: "a plan without limits", says: `{"status":"SUCCESS","command":{"data":{"groups":[]}}}`, then: "cached +10m0s"},

		{name: "signed out", fails: func(w *world) error { return w.exits(1, "signed-out.stderr") }, want: signedOut, doubt: true, then: "no_account +10m0s"},
		{name: "signed out in other words", fails: func(*world) error {
			return &procutil.ExitError{Code: 1, Stderr: "Error: PLANTED isn't signed in"}
		}, want: exited1, doubt: true},
		{name: "no quota for another reason", fails: func(*world) error {
			return &procutil.ExitError{Code: 1, Stderr: "Error: retrieving quota summary: the keyring is locked"}
		}, want: exited1, doubt: true},
		{name: "offline before it had read the sign-in", fails: func(*world) error {
			return &procutil.ExitError{Code: 1, Stderr: "Error: dial tcp: retrieving quota summary"}
		}, want: exited1, doubt: true},
		{name: "not available with an API key", fails: func(w *world) error { return w.exits(2, "offline.stderr") }, want: "agy usage --json exited with status 2", doubt: true},
		{name: "too slow", fails: func(*world) error { return errTooSlow }, want: silent, doubt: true},
		{name: "too long", fails: func(*world) error { return procutil.ErrOutputTooLarge }, want: "agy's answer is too long to read", doubt: true},
		{name: "its answer can't be read", fails: func(*world) error {
			return fmt.Errorf("run /PLANTED/agy: %w", &os.PathError{Op: "read", Path: "|0", Err: syscall.EIO})
		}, want: "agy usage --json: input/output error", doubt: true},
		{name: "an error of the system's", fails: func(*world) error { return fmt.Errorf("run /Users/PLANTED/agy: %w", syscall.EIO) }, want: "agy usage --json: input/output error", doubt: true},
		{name: "anything else", fails: func(*world) error { return errors.New("run /Users/PLANTED/agy: no idea") }, want: "agy usage --json failed", doubt: true},
	} {
		for _, now := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, at your word %t", tt.name, now), func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					agy, refreshes := w.usage(), w.refreshes
					if now {
						refreshes = w.refreshesNow
					}
					w.used("never asked", "none")
					w.used("still", "same")
					w.refreshes("asked", "")
					w.used("asked", "cached +0s; "+bothLimits)
					w.used("still", "same")

					w.pass(model.UsageRefreshEvery)
					var fails error
					if tt.fails != nil {
						fails = tt.fails(w)
					}
					agy.answers(tt.says, fails)
					want := tt.want
					if now {
						want = strings.Replace(want, "15s", "45s", 1)
					}
					if tt.doubt {
						want = stopped(want, w.now)
					}
					refreshes("then", want)
					w.used("then", cmp.Or(tt.then, "same"))
					if w.inDoubt() != tt.doubt {
						t.Errorf("in doubt: %t", !tt.doubt)
					}

					w.pass(model.UsageRefreshEvery)
					agy.answers(good, nil)
					if tt.doubt {
						w.refreshes("ten minutes later", notFetched)
						agy.times("ten minutes later", 2)
						w.pass(6*time.Hour - model.UsageRefreshEvery - time.Second)
						w.refreshes("just before six hours", notFetched)
						w.pass(time.Second)
					}
					at := w.now.Sub(w.a.began)
					w.refreshes("it works again", "")
					w.used("it works again", "cached +"+at.String()+"; "+bothLimits)
					agy.times("in all", 3)
					if w.inDoubt() {
						t.Error("still in doubt")
					}
				})
			})
		}
	}
}

// agy is asked nothing in a home where it has never run, and else every ten
// minutes at most, however the last time went, by the clock on the wall, but at
// the user's own word.
func TestUsageIsAskedForSeldom(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		w.dropDB(summaries)
		w.refreshes("agy has never run", notFetched)
		w.refreshesNow("agy has never run", notFetched)
		w.used("agy has never run", "none")
		agy.times("agy has never run", 0)
		if _, err := os.Stat(w.cfg.UsageHome); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("attn made a home for it: %v", err)
		}
		w.makeDB(summaries, "summaries-1.6.4.sql")
		w.refreshes("it has", "")
		w.pass(9 * time.Minute)
		w.refreshes("nine minutes later", notFetched)
		agy.times("nine minutes later", 1)
		w.pass(time.Minute)
		agy.answers("", w.exits(1, "offline.stderr"))
		w.refreshes("ten minutes later", offline)
		w.pass(time.Minute)
		w.refreshes("soon after a failure", notFetched)
		w.pass(-time.Hour)
		w.refreshes("the clock set back", offline)
		w.pass(time.Minute)
		w.refreshes("soon after that", notFetched)
		agy.times("so far", 3)
		w.pass(29 * time.Second)
		w.refreshesNow("at your word", offline)
		w.refreshes("soon after that", notFetched)
		agy.times("in all", 4)
	})
}

// A question that may have had macOS ask for the Keychain is the last for six
// hours, whatever becomes of the daemon meanwhile. attn says so once, and what
// asks sooner.
func TestUsageStopsAskingInDoubt(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		asked := w.now
		agy.answers("", errTooSlow)
		w.refreshes("too slow", stopped(silent, asked))
		for i := range 5 {
			w.pass(time.Hour)
			w.refreshes("an hour later", notFetched)
			w.restart()
			err := w.a.RefreshUsage(t.Context())
			w.comesTo(fmt.Sprintf("daemon %d", i), err, stopped(silent, asked))
			if _, unasked := errors.AsType[harness.UnaskedError](err); !unasked {
				t.Errorf("daemon %d doesn't say that it asked nothing: %T", i, err)
			}
			w.refreshes("the same daemon", notFetched)
		}
		agy.times("within six hours", 1)

		again := w.now
		w.refreshesNow("at your word", stopped("agy gave no answer in 45s", again))
		w.pass(5 * time.Hour)
		w.refreshes("six hours after the first", notFetched)
		agy.times("six hours after the first", 2)
		w.pass(time.Hour)
		w.refreshes("six hours after yours", stopped(silent, w.now))
		agy.times("six hours after yours", 3)

		w.pass(time.Minute)
		if err := os.RemoveAll(w.cfg.UsageHome); err != nil {
			t.Fatal(err)
		}
		w.restart()
		agy.answers(usageFixture(t, "answer.json"), nil)
		w.refreshes("with its folder gone", "")
		agy.times("in all", 4)
	})
}

// A clock set back puts the next question off by six hours at most.
func TestUsageInDoubtWithTheClockSetBack(t *testing.T) {
	inWorld(t, func(_ *testing.T, w *world) {
		agy := w.usage()
		agy.answers("", errTooSlow)
		w.refreshes("too slow", stopped(silent, w.now))
		w.pass(-1000 * time.Hour)
		w.restart()
		back := w.now
		w.refreshes("the clock set back", stopped(silent, back))
		w.pass(6*time.Hour - time.Second)
		w.refreshes("just before six hours", notFetched)
		agy.times("just before six hours", 1)
		w.pass(time.Second)
		w.refreshes("after six hours", stopped(silent, w.now))
		agy.times("in all", 2)
	})
}

// An answer somebody may have had to allow counts, and is the last for a while.
func TestUsageAnsweredSlowly(t *testing.T) {
	for _, tt := range []struct {
		took time.Duration
		last bool
	}{{6900 * time.Millisecond, false}, {7 * time.Second, true}, {-time.Hour, false}} {
		inWorld(t, func(t *testing.T, w *world) {
			agy := w.usage()
			agy.takes = tt.took
			asked := w.now
			w.refreshes("slowly", "")
			w.used("slowly", "cached +"+tt.took.String()+"; "+bothLimits)
			if w.inDoubt() != tt.last {
				t.Errorf("after %v in doubt: %t", tt.took, !tt.last)
			}
			if tt.last {
				w.pass(model.UsageRefreshEvery)
				w.refreshes("ten minutes later", stopped("agy's answer took 7 s, as if it had waited for you", asked))
				w.used("ten minutes later", "same")
				agy.times("ten minutes later", 1)
			}
		})
	}
}

// marked is what the note of a question in doubt says, and since when that is.
func (w *world) marked() string {
	w.t.Helper()
	if !w.inDoubt() {
		return "nothing"
	}
	path := filepath.Join(w.cfg.UsageHome, askedFile)
	info, err := os.Stat(path)
	if err != nil {
		w.t.Fatal(err)
	}
	why, err := os.ReadFile(path)
	if err != nil {
		w.t.Fatal(err)
	}
	return strings.TrimSpace(string(why)) + ", +" + info.ModTime().Sub(w.a.began).String()
}

// Only a good answer given at once ends the wait after a question in doubt. One
// that says nothing of the Keychain leaves it as it was, and another in doubt, or a
// slow one, begins it again.
func TestUsageWhatEndsTheWait(t *testing.T) {
	const garbage, earlier = "PLANTED", "agy gave no answer in 15s, +0s"
	good := usageFixture(t, "answer.json")
	for _, tt := range []struct {
		name, says string
		fails      func(w *world) error
		takes      time.Duration
		alone      string // what is noted where nothing was
		after      string // and where a question was in doubt
	}{
		{"a good answer", good, nil, 6 * time.Second, "nothing", "nothing"},
		{"a slow one", good, nil, 8 * time.Second, "agy's answer took 8 s, as if it had waited for you, +1h0m0s", ""},
		{"an unreadable one", garbage, nil, 6 * time.Second, "nothing", earlier},
		{"a slow unreadable one", garbage, nil, 8 * time.Second, errUsageForm.Error() + ", and took 8 s, as if it had waited for you, +1h0m0s", ""},
		{"offline", "", func(w *world) error { return w.exits(1, "offline.stderr") }, 8 * time.Second, "nothing", earlier},
		{"no agy to start", "", func(*world) error { return &os.PathError{Op: "fork/exec", Path: "PLANTED", Err: syscall.EACCES} }, 8 * time.Second, "nothing", earlier},
		{"no answer", "", func(*world) error { return errTooSlow }, 45 * time.Second, "agy gave no answer in 45s, +1h0m0s", ""},
		{"nobody signed in", "", func(w *world) error { return w.exits(1, "signed-out.stderr") }, time.Second, signedOut + ", +1h0m0s", ""},
	} {
		for _, inDoubt := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, after one in doubt %t", tt.name, inDoubt), func(t *testing.T) {
				inWorld(t, func(t *testing.T, w *world) {
					agy, want := w.usage(), tt.alone
					if inDoubt {
						agy.answers("", errTooSlow)
						w.refreshes("the earlier one", stopped(silent, w.now))
						want = cmp.Or(tt.after, tt.alone)
					}
					w.pass(time.Hour)
					var fails error
					if tt.fails != nil {
						fails = tt.fails(w)
					}
					agy.answers(tt.says, fails)
					agy.takes = tt.takes
					if err := w.a.RefreshUsageNow(t.Context()); err != nil {
						w.comesTo("then", err, err.Error()) // for what it may not say
					}
					if got := w.marked(); got != want {
						t.Errorf("noted: %q, want %q", got, want)
					}
				})
			})
		}
	}
}

// Slow answers attn can't read are no reason to go on asking.
func TestUsageAnsweredSlowlyAndUnreadably(t *testing.T) {
	inWorld(t, func(_ *testing.T, w *world) {
		agy := w.usage()
		agy.answers("PLANTED", nil)
		agy.takes = 8 * time.Second
		asked := w.now
		w.refreshes("slowly", stopped(errUsageForm.Error()+", and took 8 s, as if it had waited for you", asked))
		for range 5 {
			w.pass(model.UsageRefreshEvery)
			w.refreshes("ten minutes later", notFetched)
		}
		agy.times("in an hour", 1)
	})
}

// However often you ask, agy isn't more than twice a minute, and what came of the
// last time stands. You have the time to type a password; attn alone doesn't wait.
func TestUsageAtYourWordIsSpaced(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		again := func(want error) {
			t.Helper()
			for range 100 {
				err := w.a.RefreshUsageNow(t.Context())
				if soon, ok := errors.AsType[harness.TooSoonError](err); !ok || !errors.Is(soon.Err, want) || (soon.Err == nil) != (want == nil) {
					t.Fatalf("asked again: %v, want one too soon after %v", err, want)
				}
			}
		}
		w.refreshes("by itself", "")
		again(nil)
		w.pass(29 * time.Second)
		again(nil)
		agy.times("within 30 s", 1)
		w.pass(time.Second)
		agy.answers("", w.exits(1, "offline.stderr"))
		agy.takes = 20 * time.Second
		w.refreshesNow("30 s later", offline)
		w.pass(29 * time.Second)
		again(errOffline)
		agy.times("30 s from its beginning", 2)
		w.pass(-time.Hour)
		w.refreshesNow("the clock set back", offline)
		agy.times("in all", 3)
		agy.mu.Lock()
		defer agy.mu.Unlock()
		for i, want := range []time.Duration{15 * time.Second, 45 * time.Second, 45 * time.Second} {
			if got := agy.cmds[i].Timeout; got != want {
				t.Errorf("question %d had %v, want %v", i, got, want)
			}
		}
	})
}

// The first limit is the one the board has room for, so it is Gemini's wherever
// agy puts that, and has no number rather than another's where it is missing.
func TestUsageShowsGeminiFirst(t *testing.T) {
	good := usageFixture(t, "answer.json")
	var a map[string]any
	if err := json.Unmarshal([]byte(good), &a); err != nil {
		t.Fatal(err)
	}
	data := a["command"].(map[string]any)["data"].(map[string]any)
	groups := data["groups"].([]any)
	with := func(groups ...any) []byte {
		t.Helper()
		data["groups"] = groups
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	group := func(id string) map[string]any {
		return map[string]any{"buckets": []any{map[string]any{"id": id, "window": "5h", "remaining_fraction": 0.5}}}
	}
	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name   string
		answer []byte
		ids    string
		number bool
		odd    string
	}{
		{"as agy has them", with(groups...), "gemini 3p", true, ""},
		{"the other way round", with(groups[1], groups[0]), "gemini 3p", true, ""},
		{"last of three", with(groups[1], group("other-5h"), groups[0]), "gemini 3p other", true, ""},
		{"Gemini's without buckets", with(map[string]any{"name": "Gemini Models"}, groups[1]), "gemini 3p", false, "no one limit on Gemini models"},
		{"no Gemini's", with(groups[1]), "gemini 3p", false, "no one limit on Gemini models"},
		{"Gemini's by a longer id", with(groups[1], group("gemini-pro-5h")), "gemini-pro 3p", true, ""},
		{"two of Gemini's", with(group("gemini-pro-5h"), group("gemini-flash-5h")), "gemini gemini-pro gemini-flash", false, "no one limit on Gemini models"},
		{"two, one of them the main one", with(group("gemini-pro-5h"), groups[0]), "gemini gemini-pro", true, ""},
		{"no groups", with([]any{}...), "", false, ""},
	} {
		limits, odd, err := parseUsage(tt.answer, at)
		var ids []string
		for _, l := range limits {
			ids = append(ids, l.ID)
		}
		if err != nil || strings.Join(ids, " ") != tt.ids || odd != tt.odd {
			t.Errorf("%s: %q, odd %q, %v", tt.name, ids, odd, err)
		}
		if len(limits) > 0 && limits[0].AsOf().IsZero() == tt.number {
			t.Errorf("%s: the first is %+v", tt.name, limits[0])
		}
	}
}

// One cut short, by the daemon's end or a crash, is in doubt too.
func TestUsageCutShort(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		ctx, cancel := context.WithCancel(t.Context())
		agy.onAsk = func() {
			if !w.inDoubt() {
				t.Error("nothing says that it is being asked")
			}
			cancel()
		}
		agy.answers("", fmt.Errorf("interrupted: %w", context.Canceled))
		if err := w.a.RefreshUsage(ctx); err == nil {
			t.Error("it was answered")
		}
		asked := w.now
		w.pass(time.Minute)
		w.restart()
		w.refreshes("the next daemon", stopped("attn was stopped as it asked agy", asked))
		agy.times("the next daemon", 1)
	})
	inWorld(t, func(t *testing.T, w *world) {
		ctx, cancel := context.WithCancel(t.Context())
		w.usage().onAsk = cancel
		if err := w.a.RefreshUsage(ctx); err != nil || w.inDoubt() {
			t.Errorf("answered as attn stops: %v, in doubt %t", err, w.inDoubt())
		}
	})
}

// Without its note of a question attn asks none, or it could ask on and on.
func TestUsageWithNowhereToAskIn(t *testing.T) {
	const cant = "use the folder attn asks agy in, agy in attn's home: "
	for _, tt := range []struct {
		name, want string
		prepare    func(home string) error
	}{
		{"a file in its place", cant + "not a directory", func(home string) error { return os.WriteFile(home, nil, 0o600) }},
		{"attn's home can't be written", cant + "permission denied", func(home string) error { return os.Chmod(filepath.Dir(home), 0o500) }},
		{"its note can't", cant + "is a directory", func(home string) error { return os.MkdirAll(filepath.Join(home, askedFile), 0o700) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if os.Getuid() == 0 && strings.Contains(tt.want, "permission") {
				t.Skip("root may write anywhere")
			}
			inWorld(t, func(t *testing.T, w *world) {
				agy, attn := w.usage(), filepath.Dir(w.cfg.UsageHome)
				if err := errors.Join(os.Mkdir(attn, 0o700), tt.prepare(w.cfg.UsageHome)); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(attn, 0o700) })
				w.refreshesNow(tt.name, tt.want)
				agy.times(tt.name, 0)
			})
		})
	}
	inWorld(t, func(_ *testing.T, w *world) {
		agy := w.usage()
		w.a.cfg.UsageHome = ""
		w.refreshes("none", errNoHome.Error())
		agy.times("none", 0)
	})
}

// The folder is the user's alone, also where it was not.
func TestUsageHomeIsTheUsersAlone(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.usage()
		for i, prepare := range []func() error{func() error { return nil }, func() error { return os.Chmod(w.cfg.UsageHome, 0o755) }} {
			if err := prepare(); err != nil {
				t.Fatal(err)
			}
			w.pass(time.Minute)
			w.refreshesNow("asked", "")
			info, err := os.Stat(w.cfg.UsageHome)
			if err != nil || info.Mode() != os.ModeDir|0o700 {
				t.Errorf("time %d: %v, %v", i, info.Mode(), err)
			}
		}
	})
}

// With the sign-in in a file the Keychain's account can be another, so attn
// neither asks for that one's numbers nor goes on showing them.
func TestUsageOfASignInInAFile(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(w *world)
		asks   bool
	}{
		{"a file", func(w *world) { w.write(w.path(signInFile), "PLANTED") }, false},
		{"an empty file", func(w *world) { w.write(w.path(signInFile), "") }, true},
		{"told to", func(w *world) { w.a.cfg.Env = []string{"HOME=/users/own", signInVariable + "=1"} }, false},
		{"told in words agy doesn't take", func(w *world) { w.a.cfg.Env = []string{signInVariable + "=yes"} }, false},
		{"told nothing", func(w *world) { w.a.cfg.Env = []string{signInVariable + "=", "MY_" + signInVariable + "=1"} }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(_ *testing.T, w *world) {
				agy := w.usage()
				w.refreshes("asked", "")
				w.used("asked", "cached +0s; "+bothLimits)
				tt.change(w)
				w.pass(model.UsageRefreshEvery)
				if tt.asks {
					w.refreshes("then", "")
					agy.times("then", 2)
					return
				}
				w.refreshes("then", errSignInFile.Error())
				w.used("then", "none")
				w.refreshesNow("at your word", errSignInFile.Error())
				w.used("still", "same")
				agy.times("then", 1)
			})
		})
	}
	inWorld(t, func(_ *testing.T, w *world) {
		agy := w.usage()
		w.onStat = func(path string) error {
			if filepath.Base(path) == signInFile {
				return &os.PathError{Op: "stat", Path: "PLANTED", Err: os.ErrPermission}
			}
			return nil
		}
		w.refreshes("a file that can't be looked at", "see how agy is signed in here: permission denied")
		agy.times("a file that can't be looked at", 0)
	})
}

func TestUsageOnLinux(t *testing.T) {
	inWorld(t, func(_ *testing.T, w *world) {
		agy := w.usage()
		w.a.cfg.OS = "linux"
		w.refreshes("on Linux", errOnlyMac.Error())
		w.refreshesNow("at your word", errOnlyMac.Error())
		agy.times("on Linux", 0)
	})
}

// Its times are the wall clock's, which goes on while the Mac sleeps.
func TestUsageGoesByTheWallClock(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		w.usage()
		w.refreshes("asked", "")
		u, _, err := w.a.ReadUsage()
		if wall := time.Now().Round(0); err != nil || u.FetchedAt != wall || w.a.meter.asked != wall {
			t.Errorf("asked at %v, answered at %v, %v; want %v", w.a.meter.asked, u.FetchedAt, err, wall)
		}
	})
}

// A home that can't be looked at isn't one where agy has never run, nor one to
// ask in.
func TestUsageOfAHomeThatHangs(t *testing.T) {
	inWorld(t, func(_ *testing.T, w *world) {
		agy := w.usage()
		hang := make(chan struct{})
		var denied atomic.Bool
		w.onStat = func(string) error {
			<-hang
			if denied.Load() {
				return &os.PathError{Op: "stat", Path: w.home, Err: os.ErrPermission}
			}
			return nil
		}
		w.refreshes("it hangs", "see whether agy has run here: "+looks.ErrSlow.Error())
		w.refreshes("still", "see whether agy has run here: "+looks.ErrStuck.Error())
		denied.Store(true)
		close(hang)
		synctest.Wait()
		w.refreshes("it can't be read", "see whether agy has run here: "+os.ErrPermission.Error())
		agy.times("so far", 0)
		denied.Store(false)
		w.refreshes("it can", "")
		agy.times("in all", 1)
	})
}

func TestUsageWithoutAnAgyToAsk(t *testing.T) {
	inWorld(t, func(_ *testing.T, w *world) {
		agy := w.usage()
		w.a.cfg.Bin, w.a.cfg.LookPath = "", func(string) (string, error) { return "", exec.ErrNotFound }
		w.refreshes("no agy", errNoAgy.Error())
		w.refreshesNow("no agy", errNoAgy.Error())
		agy.times("no agy", 0)
	})
}

// An agy older than the one seen to keep to the home it is told may ask in the
// user's own. So it isn't asked, nor is one that doesn't say which it is, also where
// it takes the place of one that was. The numbers there were stay.
func TestUsageIsAskedOfNoUnknownAgy(t *testing.T) {
	const older = "attn asks agy 1.6.4 or later for it, and the one here is "
	for _, tt := range []struct{ version, want string }{
		{"1.6.4", ""},
		{"1.10.0", ""},
		{"1.6.3", older + "1.6.3: run agy update"},
		{"1.5.30", older + "1.5.30: run agy update"},
		{"PLANTED", errNoVersion.Error()},
		{"", errNoVersion.Error()},
	} {
		t.Run(tt.version, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				agy, times := w.usage(), 0
				agy.version = tt.version
				if tt.want == "" {
					times = 1
				}
				w.refreshes("at first", tt.want)
				agy.times("at first", times)
				if _, err := os.Stat(w.cfg.UsageHome); (err == nil) != (tt.want == "") {
					t.Errorf("attn's home for it: %v", err)
				}
			})
			inWorld(t, func(_ *testing.T, w *world) {
				agy, times := w.usage(), 1
				w.refreshes("asked", "")
				w.used("asked", "cached +0s; "+bothLimits)
				agy.version = tt.version
				w.write(w.installed, "another, "+tt.version)
				w.pass(model.UsageRefreshEvery)
				if tt.want != "" {
					w.refreshes("in its place", tt.want)
					w.refreshesNow("at your word", tt.want)
					w.used("in its place", "same")
				} else {
					w.refreshes("in its place", "")
					times = 2
				}
				agy.times("in its place", times)
			})
		})
	}
}

// An agy slow to say its version, as after an update on a busy Mac, is asked for the
// usage all the same, while a look waits for it a moment alone. Where it ran out of
// time your word asks it anew, and the looks have what that brought.
func TestUsageOfAnAgySlowToSayItsVersion(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		agy.takesForVersion(3*time.Second, nil)
		w.look()
		began := time.Now()
		if got := w.a.InstalledVersion(w.cfg.Bin); got != "" || time.Since(began) != versionWait {
			t.Errorf("a look has %q after %v, want none after %v", got, time.Since(began), versionWait)
		}
		w.refreshes("slow", "")
		agy.times("slow", 1)
		if got := w.a.InstalledVersion(w.cfg.Bin); got != "1.6.4" {
			t.Errorf("the next look has %q", got)
		}
	})
	inWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		agy.takesForVersion(0, procutil.ErrTimeout)
		slow := func(when string, err error) {
			t.Helper()
			w.comesTo(when, err, errNoVersion.Error())
			if _, says := errors.AsType[harness.UnaskedError](err); !says || !errors.Is(err, harness.ErrNotFetched) {
				t.Errorf("%s: %#v counts as a try to fetch it", when, err)
			}
		}
		slow("out of time", w.a.RefreshUsage(t.Context()))
		slow("out of time at your word", w.a.RefreshUsageNow(t.Context()))
		agy.takesForVersion(0, nil)
		slow("by itself, at once", w.a.RefreshUsage(t.Context()))
		agy.times("so far", 0)
		w.refreshesNow("at your word", "")
		agy.times("at your word", 1)
		w.look()
		if got := w.a.InstalledVersion(w.cfg.Bin); got != "1.6.4" {
			t.Errorf("a look then has %q", got)
		}
	})
	inNodesWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		agy.takesForVersion(3*time.Second, nil)
		w.refreshesNow("slow, at your word", "")
		if got := agy.cmds[0].Timeout; got != yourTimeout-3*time.Second {
			t.Errorf("it then has %v to answer, want 3 s less than %v", got, yourTimeout)
		}
	})
	inNodesWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		agy.takesForVersion(19*time.Second, nil)
		go func() {
			time.Sleep(18 * time.Second)
			w.write(w.installed, "one that took its place")
		}()
		w.refreshesNow("replaced meanwhile, at your word", "")
		if got := agy.cmds[0].Timeout; got != usageTimeout {
			t.Errorf("after two that were slow it has %v to answer, want %v", got, usageTimeout)
		}
	})
	inWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		agy.takesForVersion(5*time.Second, nil)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := w.a.RefreshUsage(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("as attn stops: %v", err)
		}
		agy.times("as attn stops", 0)
	})
}

// On the node an agy that ran out of time is asked for the usage as soon as it has
// said its version, also where you asked in vain meanwhile, which puts nothing off.
// Where it never does, that is said once it is asked no sooner than one that fails.
func TestUsageOnceAgyHasSaidItsVersion(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		agy.takesForVersion(versionTimeout, procutil.ErrTimeout)
		n := w.onNode(true)
		w.wait(versionTimeout + time.Second)
		want := []model.UsageFetch{{Harness: ID, Error: errNoVersion.Error()}}
		if got := n.RefreshUsage(t.Context()); !slices.Equal(got, want) {
			t.Errorf("at your word, still slow: %+v, want %+v", got, want)
		}
		agy.takesForVersion(time.Second, nil)
		w.wait(versionSoon - 5*time.Second)
		agy.times("before its next try", 0)
		w.wait(10 * time.Second)
		agy.times("after it", 1)
		if s := n.Snapshot(); len(s.Usage) != 1 || len(s.Usage[0].Limits) != 2 {
			t.Errorf("then it shows %+v", s.Usage)
		}
	})
	for _, does := range []bool{true, false} {
		inNodesWorld(t, func(t *testing.T, w *world) {
			agy := w.usage()
			agy.takesForVersion(versionTimeout, procutil.ErrTimeout)
			n := w.onNode(true)
			const try = versionTimeout + versionSoon
			w.wait(try - 5*time.Second)
			agy.times("before its next try", 0)
			if got := n.Snapshot().Health.Harness(ID).Usage.RefreshError; got != "" {
				t.Errorf("before its next try it says %q", got)
			}
			if does {
				agy.takesForVersion(time.Second, nil)
				w.wait(10 * time.Second)
				agy.times("then", 1)
				if s := n.Snapshot(); len(s.Usage) != 1 || len(s.Usage[0].Limits) != 2 {
					t.Errorf("then it shows %+v", s.Usage)
				}
				return
			}
			w.wait(time.Hour)
			agy.times("never", 0)
			if got := n.Snapshot().Health.Harness(ID).Usage.RefreshError; got != errNoVersion.Error() {
				t.Errorf("in the end it says %q", got)
			}
		})
	}
}

// A question for the version that a look began goes on once the look is over, also with
// no board open, so an agy that takes nearly all its time is known at a later look.
func TestAVersionOutlivesTheLookThatAskedForIt(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		agy.takesForVersion(versionTimeout-time.Second, nil)
		n := w.onNode(false)
		w.wait(2 * versionTimeout)
		if got := n.Snapshot().Health.Harness(ID).Version; got != "1.6.4" {
			t.Errorf("the node has %q", got)
		}
	})
}

// What attn doesn't know in an answer is logged once, as long as it stays so.
func TestUsageSaysWhatItDoesntKnow(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		known := usageFixture(t, "answer.json")
		odd := strings.Replace(known, `"5h"`, `"sprint"`, 1)
		for i, says := range []string{known, odd, odd, known, odd} {
			agy.answers(says, nil)
			w.refreshes(fmt.Sprintf("answer %d", i), "")
			w.pass(model.UsageRefreshEvery)
		}
		if n := strings.Count(w.log.String(), "agy's usage has something attn doesn't know"); n != 2 || !strings.Contains(w.log.String(), "sprint") {
			t.Errorf("logged %d times, want 2:\n%s", n, w.log.String())
		}
	})
}

// fakeAgy says how it was run, then does as MODE says.
const fakeAgy = `#!/bin/sh
{ pwd -P; echo "$HOME $AGY_CLI_DISABLE_AUTO_UPDATE $ATTN_INTERNAL"; printf '%s\n' "$@"; } > "$ASKED"
trap '' TERM HUP INT
case "$MODE" in
answers) cat "$ANSWER" ;;
leaves) cat "$ANSWER"; sleep 60 & echo $! > "$ASKED.left" ;;
fails) cat "$ANSWER" >&2; exit 1 ;;
slow) echo PLANTED >&2; sleep 60 & echo $! > "$ASKED.left"; wait ;;
esac
`

// gone checks that the process whose pid is in the file at path, if there is
// one, ends at once.
func (w *world) gone(path string) {
	w.t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	pid, bad := strconv.Atoi(strings.TrimSpace(string(b)))
	if err := errors.Join(err, bad, os.Remove(path)); err != nil {
		w.t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			w.t.Fatal("what agy had started still ran")
		}
	}
}

// agy run for real: in attn's own home for it, with no log and no update, and
// gone in time with all it started, whatever it does.
func TestUsageIsAskedOfAgy(t *testing.T) {
	bin, said := filepath.Join(t.TempDir(), "agy"), filepath.Join(t.TempDir(), "asked")
	if err := os.WriteFile(bin, []byte(fakeAgy), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ mode, answer, failure, want string }{
		{"answers", "answer.json", "", "cached +0s; " + bothLimits},
		{"leaves", "answer.json", "", "cached +0s; " + bothLimits},
		{"fails", "signed-out.stderr", signedOut, "no_account +0s"},
		{"fails", "offline.stderr", offline, "none"},
		{"slow", "answer.json", silent, "none"},
	} {
		w := newWorld(t)
		answer := filepath.Join(t.TempDir(), tt.answer)
		if err := os.WriteFile(answer, []byte(usageFixture(t, tt.answer)), 0o600); err != nil {
			t.Fatal(err)
		}
		w.cfg.Bin = bin
		w.cfg.Env = []string{"PATH=/usr/bin:/bin", "HOME=/users/own", "AGY_CLI_DISABLE_AUTO_UPDATE=0", "MODE=" + tt.mode, "ANSWER=" + answer, "ASKED=" + said}
		w.cfg.Run = func(ctx context.Context, c procutil.Cmd) ([]byte, error) {
			if !slices.Contains(c.Args, "usage") {
				return []byte("1.6.4\n"), nil
			}
			if c.Timeout != 15*time.Second {
				t.Errorf("%s: it has %v", tt.mode, c.Timeout)
			}
			c.WaitDelay = 100 * time.Millisecond
			if tt.mode == "slow" {
				c.Timeout = 300 * time.Millisecond
			}
			return procutil.Run(ctx, c)
		}
		w.restart()
		failure := tt.failure
		if failure == signedOut || failure == silent {
			failure = stopped(failure, w.now)
		}
		w.refreshes(tt.mode+" "+tt.answer, failure)
		w.gone(said + ".left")
		w.used(tt.mode+" "+tt.answer, tt.want)
		own, err := filepath.EvalSymlinks(w.cfg.UsageHome)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(said)
		if want := strings.Join([]string{own, "/users/own 1 1", "--gemini_dir=" + w.cfg.UsageHome, "--log-file=/dev/null", "usage", "--json", ""}, "\n"); err != nil || string(got) != want {
			t.Errorf("%s: asked by\n%s(%v), want\n%s", tt.mode, got, err, want)
		}
		if len(w.cfg.Env) != 6 {
			t.Errorf("%s: the environment became %q", tt.mode, w.cfg.Env)
		}
	}
}

// On the node: asked every ten minutes while a board is open and not
// otherwise, not even as a window resets or after a failure, which leaves the
// numbers and says why.
func TestUsageOnTheNode(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		began := w.now
		resets := began.Add(11 * time.Minute).UTC().Format(time.RFC3339)
		agy.answers(strings.Replace(usageFixture(t, "answer.json"), "2026-12-24T05:00:00Z", resets, 1), nil)
		w.dropDB(summaries)
		n := w.onNode(true)
		shows := func(when string, fetched time.Duration, five, failure string) {
			t.Helper()
			s := n.Snapshot()
			if len(s.Usage) != 1 {
				t.Fatalf("%s: %d accounts", when, len(s.Usage))
			}
			u, src := s.Usage[0], s.Health.Harness(ID).Usage
			if u.Harness != ID || u.ConfigDir != w.home || src.RefreshError != failure || src.Error != "" {
				t.Errorf("%s: %+v, from %+v; want the failure %q", when, u, src, failure)
			}
			if fetched < 0 {
				if len(u.Limits) != 0 || src.Cache != model.UsageNotCached {
					t.Errorf("%s: %+v, from %+v", when, u, src)
				}
				return
			}
			if len(u.Limits) != 2 || !src.FetchedAt.Equal(began.Add(fetched)) || !u.Limits[0].AsOf().Equal(src.FetchedAt) {
				t.Fatalf("%s: %+v, from %+v", when, u, src)
			}
			got := "–"
			if pct, ok := u.Limits[0].Windows[0].Percent(); ok {
				got = fmt.Sprintf("%d%%", pct)
			}
			if got != five || u.Limits[0].Windows[0].Label() != "5h" {
				t.Errorf("%s: its five hours %s, want %s", when, got, five)
			}
		}
		w.wait(time.Minute)
		shows("agy has never run", -1, "", "")
		agy.times("agy has never run", 0)
		w.makeDB(summaries, "summaries-1.6.4.sql")
		w.wait(2 * time.Second)
		asked := time.Minute + 2*time.Second
		shows("it has", asked, "50%", "")
		agy.times("it has", 1)

		w.wait(9 * time.Minute)
		agy.times("nine minutes on", 1)
		agy.answers("", w.exits(1, "offline.stderr"))
		w.wait(90 * time.Second)
		agy.times("ten minutes on, offline", 2)
		shows("offline, once its five hours have reset", asked, "–", offline)
		w.wait(8 * time.Minute)
		agy.times("until ten minutes after that", 2)

		agy.answers(usageFixture(t, "answer.json"), nil)
		w.wait(2 * time.Minute)
		agy.times("online", 3)
		s := n.Snapshot()
		at := s.Health.Harness(ID).Usage.FetchedAt.Sub(began)
		if at <= asked+19*time.Minute || at > w.now.Sub(began) {
			t.Errorf("online, its numbers are from +%v", at)
		}
		shows("online", at, "50%", "")

		n.SetWatched(false)
		w.wait(time.Hour)
		agy.times("with no board open", 3)
		shows("with no board open", at, "50%", "")
	})
}

// lines is a log that several goroutines write.
type lines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(b)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// What keeps agy from being asked, or it from answering, is logged once at
// most in three hours with a board open, however often the node looks. The
// numbers there were then still say when they are from, and a window that has
// ended since has none.
func TestUsageForHoursWithoutAnAnswer(t *testing.T) {
	noAgy := func(w *world) {
		w.a.cfg.Bin, w.a.cfg.LookPath = "", func(string) (string, error) { return "", exec.ErrNotFound }
	}
	for _, tt := range []struct {
		name          string
		breaks        func(w *world, agy *asked)
		asked, logged int
		failure       string
	}{
		{"agy has never run", func(w *world, _ *asked) { w.dropDB(summaries) }, 0, 0, ""},
		{"nor is it there", func(w *world, _ *asked) { w.dropDB(summaries); noAgy(w) }, 0, 0, ""},
		{"it isn't there any more", func(w *world, _ *asked) { noAgy(w) }, 0, 1, errNoAgy.Error()},
		{"offline", func(w *world, agy *asked) { agy.answers("", w.exits(1, "offline.stderr")) }, 18, 1, offline},
		{"it hangs", func(_ *world, agy *asked) { agy.answers("", errTooSlow) }, 1, 1, silent},
	} {
		for _, answered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, answered before %t", tt.name, answered), func(t *testing.T) {
				inNodesWorld(t, func(t *testing.T, w *world) {
					agy := w.usage()
					ends := w.now.Add(2 * time.Hour).UTC().Format(time.RFC3339)
					agy.answers(strings.Replace(usageFixture(t, "answer.json"), "2026-12-24T05:00:00Z", ends, 1), nil)
					began, before := w.now, 0
					if answered {
						before = 1
						w.refreshes("before", "")
						w.wait(model.UsageRefreshEvery)
					}
					tt.breaks(w, agy)
					var log lines
					n := local.New(harness.NewRegistry(w.a), local.Options{Host: "test-mac", Log: slog.New(slog.NewTextHandler(&log, nil))})
					n.SetWatched(true)
					done := make(chan struct{})
					go func() {
						defer close(done)
						_ = n.Run(t.Context())
					}()
					t.Cleanup(func() { <-done })
					w.wait(3 * time.Hour)
					agy.mu.Lock()
					times := len(agy.cmds) - before
					agy.mu.Unlock()
					if slack := min(tt.asked/9, 1); times < tt.asked-slack || times > tt.asked+slack {
						t.Errorf("asked %d times, want about %d", times, tt.asked)
					}
					if got := strings.Count(log.String(), "\n"); got != tt.logged {
						t.Errorf("logged %d times, want %d:\n%s", got, tt.logged, log.String())
					}
					s := n.Snapshot()
					if got := s.Health.Harness(ID).Usage.RefreshError; !strings.HasPrefix(got, tt.failure) || (got == "") != (tt.failure == "") {
						t.Errorf("it says %q, want %q", got, tt.failure)
					}
					limits := s.Usage[0].Limits
					if !answered {
						if len(limits) != 0 {
							t.Errorf("limits %+v", limits)
						}
						return
					}
					five, week := limits[0].Windows[0], limits[0].Windows[1]
					if _, ok := five.Used(); ok || five.Label() != "5h" {
						t.Errorf("five hours that have ended: %+v", five)
					}
					if pct, ok := week.Percent(); !ok || pct != 25 || !limits[0].AsOf().Equal(began.Round(0)) {
						t.Errorf("the week: %+v, as of %v; want 25%% as of %v", week, limits[0].AsOf(), began)
					}
				})
			})
		}
	}
}

// A question in doubt is the node's last until you ask: then agy is asked once,
// however many ask, and what came of it is said to each.
func TestUsageAtYourWordOnTheNode(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		agy := w.usage()
		agy.answers("", errTooSlow)
		n := local.New(harness.NewRegistry(w.a), local.Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = n.Run(t.Context())
		}()
		t.Cleanup(func() { <-done })
		w.wait(time.Hour)
		agy.times("with no board open", 0)
		n.SetWatched(true)
		w.wait(time.Hour)
		agy.times("with a board open for an hour", 1)

		var both sync.WaitGroup
		for range 2 {
			both.Go(func() {
				if got := n.RefreshUsage(t.Context()); len(got) != 1 || got[0].Fetched || !strings.HasPrefix(got[0].Error, "agy gave no answer in 45s, so attn stopped asking until ") {
					t.Errorf("it still hangs: %+v", got)
				}
			})
		}
		both.Wait()
		agy.times("at your word", 2)
		w.wait(5 * time.Hour)
		agy.times("five hours later", 2)

		agy.answers(usageFixture(t, "answer.json"), nil)
		if got := n.RefreshUsage(t.Context()); len(got) != 1 || !got[0].Fetched || got[0].Error != "" {
			t.Errorf("it answers again: %+v", got)
		}
		s := n.Snapshot()
		if src := s.Health.Harness(ID).Usage; src.RefreshError != "" || len(s.Usage[0].Limits) == 0 {
			t.Errorf("it answers again: %+v, %+v", src, s.Usage)
		}
	})
}
