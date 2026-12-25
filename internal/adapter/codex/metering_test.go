package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
)

// reads is what the adapter says of its usage now: "same" for nothing new,
// else its state, how long after the world began it is from, and its limits.
func (w *world) reads() string {
	w.t.Helper()
	u, fresh, err := w.a.ReadUsage()
	unplanted(w.t, "usage", u, nil)
	switch {
	case (err != nil || !fresh) && (u.State != "" || len(u.Limits) > 0):
		w.t.Errorf("usage that isn't fresh: %+v", u)
	case err != nil:
		return "error: " + err.Error()
	case !fresh:
		return "same"
	}
	state := string(u.State)
	if !u.FetchedAt.IsZero() {
		state += " +" + u.FetchedAt.Sub(at(1000)).String()
	}
	return strings.Join(append([]string{state}, showLimits(u.Limits)...), "; ")
}

func (w *world) used(when, want string) {
	w.t.Helper()
	if got := w.reads(); got != want {
		w.t.Errorf("%s:\n got %s\nwant %s", when, got, want)
	}
}

// signIn has Codex write auth.json now, which holds nothing attn may read.
func (w *world) signIn() {
	w.t.Helper()
	path := filepath.Join(w.dir, "auth.json")
	w.write(path, `{"PLANTED":"PLANTED"}`)
	if err := os.Chtimes(path, w.now, w.now); err != nil {
		w.t.Fatal(err)
	}
}

// uses writes, as a model answers now, how much of limit id's five hours is
// used, and that they reset in left.
func (r *rollout) uses(id string, percent int, left time.Duration) *rollout {
	return r.line("event_msg", `{"type":"token_count"`+tokenLimit(fmt.Sprintf("%q", id),
		fmt.Sprintf(`{"used_percent":%d,"window_minutes":300,"resets_at":%d}`, percent, r.w.now.Add(left).Unix()))+"}")
}

// What Codex writes down as models answer is there at the next look at its
// files, which is every ten seconds at most, and only what it has written since
// is read then.
func TestUsageAsCodexWritesIt(t *testing.T) {
	w := newWorld(t)
	w.used("never signed in", "no_account")
	w.used("still", "same")
	w.signIn()
	th := w.thread(threadN(1), w.dir)
	w.used("looked a moment ago", "same")
	w.pass(usageEvery)
	w.used("signed in", "none")
	th.uses("codex", 4, time.Hour).uses("other", 9, time.Hour)
	w.pass(usageEvery)
	w.used("a model answered", "cached +10s; codex primary 300m 4% 01-02T14:16:50; other primary 300m 9% 01-02T14:16:50")
	w.pass(usageEvery)
	w.used("nothing since", "same")

	written, err := os.ReadFile(w.path(threadN(1)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(w.path(threadN(1)), os.O_WRONLY, 0) // not cut short, and still the same file
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(strings.Replace(string(written), `"used_percent":9`, `"used_percent":8`, 1))
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	th.uses("codex", 5, time.Hour)
	w.pass(usageEvery)
	w.used("another answered", "cached +30s; codex primary 300m 5% 01-02T14:17:10; other primary 300m 9% 01-02T14:16:50")
	w.remove(w.path(threadN(1)))
	w.observe()
	w.pass(usageEvery)
	w.used("its rollout gone, which changes nothing of the account's", "same")
}

// What a look had no time for is read at the next, which isn't put off.
func TestUsageLeftForTheNextLook(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.thread(threadN(1), w.dir).uses("codex", 4, time.Hour)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	seen, err := w.a.lookForUsage(over, usageLook{}, w.now)
	if err != nil || !seen.left || len(seen.limits) != 0 {
		t.Fatalf("a look without time: %+v, %v", seen, err)
	}
	w.a.meter.seen = seen
	w.used("at once", "cached +0s; codex primary 300m 4% 01-02T14:16:40")
}

// A limit says nothing once each of its windows has reset, and then the main
// one's place stays empty: another mustn't pass for it.
func TestUsageLeavesOutWhatIsOver(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	th := w.thread(threadN(1), w.dir)
	th.uses("codex", 90, time.Hour)
	w.pass(30 * time.Minute)
	th.uses("other", 7, time.Hour)
	w.used("both count", "cached +30m0s; codex primary 300m 90% 01-02T14:16:40; other primary 300m 7% 01-02T14:46:40")
	w.pass(30 * time.Minute)
	w.used("the main one has reset", "cached +30m0s; codex –; other primary 300m 7% 01-02T14:46:40")
	w.pass(30 * time.Minute)
	w.used("both have", "cached +30m0s")
	th.line("event_msg", fmt.Sprintf(`{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":5,"window_minutes":300,"resets_at":%d},`+
		`"secondary":{"used_percent":6,"window_minutes":10080}}}`, w.now.Add(time.Second).Unix()))
	w.pass(usageEvery)
	w.used("one of its windows has", "cached +1h30m0s; codex primary 300m 5% 01-02T14:46:41; codex secondary 10080m 6% ?")
}

// A session writes again what it was last told, under the time of the event it
// writes it with. Once a window of it has reset, that is no newer reading.
func TestUsageToldBeforeAReset(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	told := func(five int, resets time.Time) string {
		return fmt.Sprintf(`{"type":"token_count","rate_limits":{"limit_id":"codex","primary":{"used_percent":%d,"window_minutes":300,"resets_at":%d},`+
			`"secondary":{"used_percent":40,"window_minutes":10080,"resets_at":%d}}}`, five, resets.Unix(), at(500_000).Unix())
	}
	th := w.thread(threadN(1), w.dir)
	reset := w.now.Add(5 * time.Minute)
	th.line("event_msg", told(95, reset))
	w.used("told", "cached +0s; codex primary 300m 95% 01-02T13:21:40; codex secondary 10080m 40% 01-08T07:53:20")
	w.pass(6 * time.Minute)
	w.answers("answer", rateLimits(map[string]int{"codex": 2}))
	w.refreshes("once it has reset", "")
	w.used("once it has reset", "cached +6m0s; codex primary 300m 2% 01-02T14:16:40")
	w.pass(time.Minute)
	th.line("event_msg", told(95, reset))
	w.pass(usageEvery)
	w.used("told no more since", "same")
	th.line("event_msg", told(3, w.now.Add(5*time.Hour)))
	w.pass(usageEvery)
	w.used("told anew", "cached +7m10s; codex primary 300m 3% 01-02T18:23:50; codex secondary 10080m 40% 01-08T07:53:20")
}

// Rollouts name the limits used here. The others, the main one too, come with
// OpenAI's answer, and stay beside what is written then.
func TestUsageOfALimitNotUsedHere(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	th := w.thread(threadN(1), w.dir).uses("other", 7, time.Hour)
	w.used("as written", "cached +0s; codex –; other primary 300m 7% 01-02T14:16:40")
	w.answers("answer", rateLimits(map[string]int{"codex": 2, "other": 7}))
	w.refreshes("its numbers new", "")
	w.pass(usageEvery)
	th.uses("other", 8, time.Hour)
	w.pass(usageEvery)
	w.used("as answered, and written since", "cached +10s; codex primary 300m 2% 01-02T14:16:40; other primary 300m 8% 01-02T14:16:50")
}

// What was written before the account may have changed can be another's.
func TestUsageIsOfTheAccountSignedIn(t *testing.T) {
	w := newWorld(t)
	auth := filepath.Join(w.dir, "auth.json")
	th := w.thread(threadN(1), w.dir)
	th.uses("codex", 1, time.Hour)
	w.pass(time.Minute)
	w.used("signed in somewhere attn doesn't look", "cached +0s; codex primary 300m 1% 01-02T14:16:40")
	w.signIn()
	w.pass(usageEvery)
	w.used("signed in anew", "none")
	if got := w.a.SignedInSince(); !got.Equal(w.now) {
		t.Errorf("signed in since %v, want %v", got, w.now)
	}
	th.uses("codex", 2, time.Hour)
	w.pass(usageEvery)
	w.used("used since", "cached +1m10s; codex primary 300m 2% 01-02T14:17:50")

	w.write(auth+".kept", "{}")
	if err := errors.Join(os.Chtimes(auth+".kept", at(0), at(0)), os.Rename(auth+".kept", auth)); err != nil {
		t.Fatal(err)
	}
	w.pass(usageEvery)
	w.used("another sign-in put in its place, with a time of its own", "none")
	th.uses("codex", 3, time.Hour)
	w.pass(usageEvery)
	w.used("used since", "cached +1m30s; codex primary 300m 3% 01-02T14:18:10")
	w.remove(auth)
	w.pass(usageEvery)
	w.used("signed out", "no_account")

	again := newWorld(t)
	again.thread(threadN(1), again.dir).uses("codex", 1, time.Hour)
	again.pass(time.Minute)
	again.signIn()
	again.pass(time.Minute)
	again.used("signed in since, at attn's first look", "none")
}

// A look that doesn't answer keeps nobody waiting, and what comes next is news
// even where nothing changed.
func TestUsageThatDoesntAnswer(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.thread(threadN(1), w.dir).uses("codex", 4, time.Hour)
	const holds = "cached +0s; codex primary 300m 4% 01-02T14:16:40"
	w.used("at first", holds)
	w.a.meter.looks = looks.New(nil, 10*time.Millisecond, 1)
	w.pass(usageEvery)
	w.a.mu.Lock() // which holds up a look
	w.used("a look stuck", "error: read Codex's usage: "+looks.ErrSlow.Error())
	w.used("and still out", "error: read Codex's usage: "+looks.ErrStuck.Error())
	w.a.mu.Unlock()
	w.a.meter.looks = looks.New(nil, time.Minute, 1)
	w.used("once it answers", holds)
	w.used("then", "same")
}

// answers has w's Codex be this test's own binary, in the mode of
// fakeAppServer's, which gives answer. It returns how often it was asked.
func (w *world) answers(mode, answer string) (asked func() int) {
	w.asking(answer)
	said := filepath.Join(w.t.TempDir(), "asked")
	w.a.cfg.Env[0] = fakeMode + "=" + mode
	w.a.cfg.Env = append(w.a.cfg.Env, "ATTN_TEST_ASKED="+said)
	return func() int {
		b, err := os.ReadFile(said)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			w.t.Fatal(err)
		}
		if homes := strings.ReplaceAll(string(b), w.dir+"\n", ""); homes != "" {
			w.t.Errorf("asked of another home than Codex's: %q", homes)
		}
		return strings.Count(string(b), "\n")
	}
}

// declines has a refresh try no fetch.
func (w *world) declines(when string) {
	w.t.Helper()
	if err := w.a.RefreshUsage(w.t.Context()); !errors.Is(err, harness.ErrNotFetched) {
		w.t.Errorf("%s: a refresh: %v, want %v", when, err, harness.ErrNotFetched)
	}
}

func (w *world) refreshes(when, wantErr string) {
	w.t.Helper()
	err := w.a.RefreshUsage(w.t.Context())
	if got := fmt.Sprint(err); (err != nil || wantErr != "") && (err == nil || wantErr == "" || !strings.Contains(got, wantErr)) ||
		strings.Contains(got, planted) || strings.Contains(got, w.dir) {
		w.t.Errorf("%s: a refresh: %v, want %q", when, err, wantErr)
	}
}

// rateLimits is OpenAI's answer: a primary window of five hours for each limit,
// used as said, among what attn must never keep.
func rateLimits(limits map[string]int) string {
	all := make([]string, 0, len(limits))
	for id, used := range limits {
		all = append(all, fmt.Sprintf(`%q:{"limitId":%q,"limitName":null,"primary":{"usedPercent":%d,"windowDurationMins":300,"resetsAt":%d},"secondary":null,"creatorId":"PLANTED"}`,
			id, id, used, at(4600).Unix()))
	}
	return `{"accountId":"PLANTED","email":"PLANTED","rateLimits":{"limitId":"PLANTED"},"rateLimitsByLimitId":{` + strings.Join(all, ",") + `}}`
}

// What OpenAI answers and what Codex writes down since are one: the newer of
// each limit holds, and what was written before an answer that has no such
// limit is over.
func TestUsageAsOpenAIAnswers(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	th := w.thread(threadN(1), w.dir)
	th.uses("codex", 1, time.Hour).uses("gone", 1, time.Hour)
	w.used("as written", "cached +0s; codex primary 300m 1% 01-02T14:16:40; gone primary 300m 1% 01-02T14:16:40")
	w.pass(time.Minute)
	asked := w.answers("answer", rateLimits(map[string]int{"codex": 2, "other": 2}))
	w.refreshes("signed in", "")
	w.used("as answered", "cached +1m0s; codex primary 300m 2% 01-02T14:16:40; other primary 300m 2% 01-02T14:16:40")
	th.uses("codex", 3, time.Hour)
	w.pass(usageEvery)
	w.used("written as it answered", "same")
	th.uses("codex", 4, time.Hour)
	w.pass(usageEvery)
	w.used("written later", "cached +1m10s; codex primary 300m 4% 01-02T14:17:50; other primary 300m 2% 01-02T14:16:40")
	if n := asked(); n != 1 {
		t.Errorf("asked %d times", n)
	}
	if log := w.log.String(); strings.Contains(log, planted) {
		t.Errorf("the log says too much: %s", log)
	}
}

// Codex renews its sign-in as it asks, where that is due, and writes it down:
// the answer it then gets is this account's, though all before it no longer
// counts.
func TestUsageAsCodexRenewsItsSignIn(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.thread(threadN(1), w.dir).uses("other", 1, time.Hour)
	w.used("as written", "cached +0s; codex –; other primary 300m 1% 01-02T14:16:40")
	w.pass(time.Minute)
	w.answers("answer", rateLimits(map[string]int{"codex": 2}))
	w.signIn()
	w.refreshes("signed in", "")
	w.used("as answered", "cached +1m0s; codex primary 300m 2% 01-02T14:16:40")
	w.pass(usageEvery)
	w.used("at the next look", "same")
}

// OpenAI is asked nothing before Codex has been signed in, and then every ten
// minutes at most, however the last time went.
func TestUsageIsAskedForSeldom(t *testing.T) {
	w := newWorld(t)
	asked := w.answers("answer", rateLimits(map[string]int{"codex": 2}))
	w.used("never signed in", "no_account")
	w.declines("never signed in")
	w.used("still", "same")
	if n := asked(); n != 0 {
		t.Fatalf("asked %d times before a sign-in", n)
	}
	w.signIn()
	w.pass(usageEvery)
	w.used("signed in", "none")
	w.refreshes("signed in", "")
	w.used("asked", "cached +10s; codex primary 300m 2% 01-02T14:16:40")
	w.pass(9 * time.Minute)
	w.declines("nine minutes later")
	if n := asked(); n != 1 {
		t.Errorf("asked %d times", n)
	}
	w.pass(time.Minute)
	w.answers("breaks", "{}")
	w.refreshes("ten minutes later", "refused (code -32603)")
	w.pass(time.Minute)
	w.answers("answer", rateLimits(nil))
	w.declines("soon after a failure")
	w.used("a failure", "same")

	written := newWorld(t)
	asked = written.answers("answer", rateLimits(map[string]int{"codex": 2}))
	written.thread(threadN(1), written.dir).uses("codex", 1, time.Hour)
	written.used("signed in where attn doesn't look", "cached +0s; codex primary 300m 1% 01-02T14:16:40")
	written.pass(time.Minute)
	written.refreshes("signed in where attn doesn't look", "")
	if n := asked(); n != 1 {
		t.Errorf("asked %d times", n)
	}
}

// The time between two questions is the wall clock's, which goes on while the
// Mac sleeps, and one set back doesn't put the next question off.
func TestUsageIsAskedForByTheWallClock(t *testing.T) {
	var m metering
	m.seen.limits = []model.UsageLimit{{ID: mainLimit}}
	now := time.Now()
	if !m.ask(now) || m.asked != now.Round(0) {
		t.Fatalf("asked at %v, want %v", m.asked, now.Round(0))
	}
	for _, tt := range []struct {
		name string
		now  time.Time
		due  bool
	}{
		{"soon after", now.Add(time.Minute), false},
		{"the clock set back", now.Add(-time.Hour), true},
		{"soon after that", now.Add(time.Minute - time.Hour), false},
		{"a night later", now.Add(8 * time.Hour), true},
	} {
		if due := m.ask(tt.now); due != tt.due {
			t.Errorf("%s: due %t, want %t", tt.name, due, tt.due)
		}
	}
}

// An answer that names no window takes the numbers away, as does one that no
// account with limits is signed in; one attn can't read keeps them. Each counts
// until Codex writes down something newer.
func TestUsageThatAnswersWithoutNumbers(t *testing.T) {
	const before = "cached +0s; codex primary 300m 1% 01-02T14:16:40"
	for _, tt := range []struct {
		name, mode, answer string
		failure, want      string
	}{
		{"none at all", "answer", `{"rateLimits":{"limitId":"codex","primary":null,"secondary":null},"accountId":"PLANTED"}`, "", "cached +1m0s"},
		{"another form", "answer", `{"rateLimits":{"limitId":"codex","windows":["PLANTED"]},"accountId":"PLANTED"}`, "isn't of a form attn knows", "same"},
		{"no account", "signed out", "{}", "", "no_account"},
	} {
		w := newWorld(t)
		w.signIn()
		th := w.thread(threadN(1), w.dir)
		th.uses("codex", 1, time.Hour)
		w.used(tt.name+", before", before)
		w.pass(time.Minute)
		w.answers(tt.mode, tt.answer)
		w.refreshes(tt.name, tt.failure)
		w.used(tt.name, tt.want)
		w.used(tt.name+", still", "same")
		w.pass(time.Second)
		th.uses("codex", 5, time.Hour)
		w.pass(usageEvery)
		w.used(tt.name+", until it is used", "cached +1m1s; codex primary 300m 5% 01-02T14:17:41")
		if log := w.log.String(); strings.Contains(log, planted) {
			t.Errorf("%s: the log says too much: %s", tt.name, log)
		}
	}
}

func TestUsageWithoutACodexToAsk(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.used("signed in", "none")
	w.a.cfg.Bin, w.a.cfg.LookPath = "", func(string) (string, error) { return "", os.ErrNotExist }
	w.refreshes("no codex", "set harnesses: codex: path:")
}

// The account is that of Codex's home, and no one file holds its usage.
func TestUsageIsOfCodexsHome(t *testing.T) {
	w := newWorld(t)
	if dir := w.a.ConfigDir(); dir != w.dir {
		t.Errorf("its config directory is %q, want %q", dir, w.dir)
	}
	if file := w.a.UsageFile(); file != "" {
		t.Errorf("its usage file is %q", file)
	}
	if got := w.a.RefetchesAfter(); got != model.UsageRefreshEvery {
		t.Errorf("it refetches after %v", got)
	}
}
