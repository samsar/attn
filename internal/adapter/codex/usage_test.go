package codex

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// showLimits is each window on a line, after its limit, which has a dash for
// none.
func showLimits(limits []model.UsageLimit) []string {
	var out []string
	for _, l := range limits {
		if len(l.Windows) == 0 {
			out = append(out, l.ID+" –")
		}
		for _, w := range l.Windows {
			used := "?"
			if w.UsedPercent != nil {
				used = fmt.Sprint(*w.UsedPercent)
			}
			resets := "?"
			if !w.ResetsAt.IsZero() {
				resets = w.ResetsAt.Format("01-02T15:04:05")
			}
			out = append(out, strings.Join(strings.Fields(fmt.Sprintf("%s %s %s %dm %s%% %s", l.ID, l.Name, w.Slot, w.Minutes, used, resets)), " "))
		}
	}
	return out
}

// limits are those the home's rollouts name, looked at for the first time.
func (h *testHome) limits() []model.UsageLimit {
	h.t.Helper()
	seen, err := New(Config{Home: h.dir, Log: h.read.log}).lookForUsage(h.t.Context(), usageLook{}, at(3600))
	if err != nil || seen.left {
		h.t.Fatalf("a look for usage: %+v, %v", seen, err)
	}
	return seen.limits
}

// Each recorded or made-up case, as a rollout has it and as the app-server
// answers it: they agree but for rounding.
func TestUsageFixtures(t *testing.T) {
	const five, week = "codex primary 300m 12% 01-02T17:59:33", "codex secondary 10080m 34% 01-09T12:59:33"
	for name, want := range map[string][]string{
		"recorded":                 {five, week},
		"synthetic-null-length":    {"codex primary 0m 12% 01-02T17:59:33", week},
		"synthetic-null-secondary": {"codex primary 10080m 34% 01-09T12:59:33"},
		"synthetic-second-limit":   {five, week, "codex_other fake-model primary 60m 56% 01-02T15:59:33"},
		"synthetic-over-100":       {"codex primary 300m 104.6% 01-02T17:59:33", week},
	} {
		h := newHome(t)
		h.rollout(threadN(1), begin(threadN(1), "").String()+fixture(t, "rate-limits-0.180.0/token_count-"+name+".jsonl"))
		written := h.limits()
		equalLines(t, showLimits(written), want)
		if l := written[len(written)-1]; l.ReportedAt.IsZero() || l.ReportedAt.After(at(3600)) {
			t.Errorf("%s: read at %v", name, l.ReportedAt)
		}

		asked, ok := parseLimits([]byte(fixture(t, "rate-limits-0.180.0/read-"+name+".json")), at(0))
		if !ok {
			t.Fatalf("%s: not of a form attn knows", name)
		}
		want = slices.Clone(want)
		want[0] = strings.Replace(want[0], "104.6%", "105%", 1)
		equalLines(t, showLimits(asked), want)
		if !asked[0].ReportedAt.Equal(at(0)) {
			t.Errorf("%s: read at %v", name, asked[0].ReportedAt)
		}
	}
}

// limits writes a token_count line of one limit, at a used percent.
func (s *script) limits(id string, used int) *script {
	return s.event(typeTokens, tokenLimit(id, fmt.Sprintf(`{"used_percent":%d,"window_minutes":299}`, used)))
}

// tokenLimit is the rate_limits of a token_count, with a primary window alone,
// among what attn must never keep.
func tokenLimit(id, primary string) string {
	return fmt.Sprintf(`,"rate_limits":{"limit_id":%s,"primary":%s,"secondary":null,"account_id":"PLANTED","creator_id":"PLANTED","email":"PLANTED"}`, id, primary)
}

// A limit's newest line counts, in whichever rollout it is, the main limit
// first.
func TestUsageTakesEachLimitsNewest(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").limits(`"codex"`, 1).limits(`"another"`, 2).limits(`null`, 3).event(typeTokens, `,"rate_limits":null`).String())
	late := begin(threadN(2), "")
	late.ordinal = 100
	h.rollout(threadN(2), late.limits(`"codex"`, 4).limits(`"other"`, 5).String())
	h.rollout(threadN(4), "not a rollout")
	equalLines(t, showLimits(h.limits()), []string{"codex primary 300m 4% ?", "another primary 300m 2% ?", "other primary 300m 5% ?"})
}

// What a subagent was given of its parent's to begin with isn't its own, and
// may be older than it says.
func TestUsagePassesOverWhatWasGiven(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), `,"subagent_history_start_ordinal":2`).limits(`"given"`, 1).limits(`"own"`, 2).String())
	equalLines(t, showLimits(h.limits()), []string{"own primary 300m 2% ?"})
}

// A turn that ran on an API key or another provider writes the main limit
// without its windows, which says nothing of the account's plan. Nor does a
// line that says it in a form attn doesn't know, or not when.
func TestUsagePassesOverWhatSaysNothing(t *testing.T) {
	h := newHome(t)
	late := begin(threadN(1), "").limits(`"codex"`, 42)
	for _, fields := range []string{
		`,"rate_limits":{"limit_id":"codex","primary":null,"secondary":null}`,
		tokenLimit(`"codex"`, `{"window_minutes":300}`),
		tokenLimit(`"codex"`, `{"used_percent":"7","window_minutes":300}`),
		tokenLimit(`"codex"`, `{"used_percent":7,"window_minutes":"5h"}`),
		tokenLimit(`"codex"`, `7`),
		`,"rate_limits":[7]`,
	} {
		late.event(typeTokens, fields)
	}
	h.rollout(threadN(1), late.String()+`{"timestamp":"a while ago","type":"event_msg","payload":{"type":"token_count"`+tokenLimit(`"undated"`, `{"used_percent":7}`)+"}}\n")
	got := h.limits()
	equalLines(t, showLimits(got), []string{"codex primary 300m 42% ?"})
	if len(got) != 1 || !got[0].ReportedAt.Equal(at(1)) {
		t.Errorf("limits = %+v", got)
	}
}

// Codex compresses a rollout a week after its last line: what one says of a
// limit is over, and the end of it is dear to find.
func TestUsageReadsTheLastWritten(t *testing.T) {
	h := newHome(t)
	for i := range usageRollouts + 1 {
		h.rollout(threadN(i), begin(threadN(i), "").limits(fmt.Sprintf(`"n%02d"`, i), i).String())
		if err := os.Chtimes(h.path(threadN(i)), at(0), at(-60*i)); err != nil {
			t.Fatal(err)
		}
	}
	h.packed(threadN(99), begin(threadN(99), "").limits(`"packed"`, 5).String())
	got := h.limits()
	if len(got) != usageRollouts || got[0].ID != "n00" || got[usageRollouts-1].ID != "n19" {
		t.Errorf("limits = %q", showLimits(got))
	}
}

func TestUsageOfNone(t *testing.T) {
	if got := newHome(t).limits(); len(got) != 0 {
		t.Errorf("limits = %+v", got)
	}
}

// A window that isn't running has its reset a whole window from whenever it is
// read, which is no time to show.
func TestAnIdleWindowHasNoReset(t *testing.T) {
	const length = 300 * time.Minute
	for _, tt := range []struct {
		used   float64
		off    time.Duration
		resets bool
	}{
		{0, 0, false},
		{0, 2 * time.Minute, false},
		{0, -2 * time.Minute, false},
		{0, 2*time.Minute + time.Second, true},
		{0, -2*time.Minute - time.Second, true},
		{0, -time.Hour, true},
		{1, 0, true},
	} {
		w := rolloutWindow{Used: &tt.used, Minutes: 300, ResetsAt: at(0).Add(length + tt.off).Unix()}
		got := w.window(slotPrimary, at(0))
		if !got.ResetsAt.IsZero() != tt.resets || *got.UsedPercent != tt.used || got.Minutes != 300 {
			t.Errorf("%v%% used, reset a window and %v away: %+v", tt.used, tt.off, got)
		}
	}
	none := 0.0
	if got := (rolloutWindow{Used: &none, ResetsAt: at(0).Unix()}).window(slotPrimary, at(0)); got.ResetsAt.IsZero() {
		t.Errorf("one of no known length: %+v", got)
	}
}

// An answer that names no window says that the account has none; one whose
// limits attn can't find, or can't read, says nothing.
func TestParseLimits(t *testing.T) {
	const window = `{"usedPercent":7,"windowDurationMins":300,"resetsAt":null}`
	for _, tt := range []struct {
		answer string
		ok     bool
		want   []string
	}{
		{`{"rateLimits":{"limitId":"codex","primary":null,"secondary":null}}`, true, nil},
		{`{"rateLimits":{"limitId":"codex","primary":null,"secondary":null},"rateLimitsByLimitId":{"codex":{"limitId":"codex","primary":null,"secondary":null}}}`, true, nil},
		{`{"rateLimits":{"limitId":null,"primary":` + window + `,"secondary":null},"rateLimitsByLimitId":null}`, true, []string{"codex primary 300m 7% ?"}},
		{`{"rateLimitsByLimitId":{"b":{"primary":` + window + `},"a":{"secondary":` + window + `},"codex":{"primary":` + window + `}}}`, true,
			[]string{"codex primary 300m 7% ?", "a secondary 300m 7% ?", "b primary 300m 7% ?"}},
		{`{}`, false, nil},
		{`null`, false, nil},
		{`{"rateLimits":null,"rateLimitsByLimitId":{}}`, false, nil},
		{`{"limits":[]}`, false, nil},
		{`{"rateLimits":{"limitId":"codex","windows":[]}}`, false, nil},
		{`{"rateLimits":{"limitId":"codex","primary":{"windowDurationMins":300},"secondary":null}}`, false, nil},
		{`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":"7"},"secondary":null}}`, false, nil},
		{`{"rateLimits":{"limitId":"codex","primary":[],"secondary":null}}`, false, nil},
		{`{"rateLimitsByLimitId":{"codex":{"primary":` + window + `},"other":{"primary":{}}}}`, false, nil},
		{`[]`, false, nil},
	} {
		got, ok := parseLimits([]byte(tt.answer), at(0))
		if ok != tt.ok {
			t.Errorf("%s: understood is %t, want %t", tt.answer, ok, tt.ok)
		}
		equalLines(t, showLimits(got), tt.want)
	}
}

func TestNewest(t *testing.T) {
	limit := func(id string, minute int, used float64) model.UsageLimit {
		return model.UsageLimit{ID: id, ReportedAt: at(60 * minute), Windows: []model.LimitWindow{{Slot: slotPrimary, UsedPercent: &used}}}
	}
	one := []model.UsageLimit{limit("a", 5, 1), limit("codex", 1, 2), {ID: "d", ReportedAt: at(900)}}
	other := []model.UsageLimit{limit("a", 3, 3), limit("codex", 3, 4), limit("c", 3, 5)}
	for _, got := range [][]model.UsageLimit{newest(one, other), newest(other, one)} {
		equalLines(t, showLimits(got), []string{"codex primary 0m 4% ?", "a primary 0m 1% ?", "c primary 0m 5% ?"})
	}
}

func TestEvenMinutes(t *testing.T) {
	for n, want := range map[int64]int{
		299: 300, 285: 300, 284: 284, 315: 300, 316: 316, 60: 60, 1439: 1440, 10079: 10080, 43800: 43200, 527040: 525600, 0: 0, -5: 0,
	} {
		if got := evenMinutes(n); got != want {
			t.Errorf("evenMinutes(%d) = %d, want %d", n, got, want)
		}
	}
}
