package codex

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// showUsage is each window on a line, after its limit.
func showUsage(u Usage) []string {
	var out []string
	for _, l := range u.Limits {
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
		u, err := h.read.Usage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		equalLines(t, showUsage(u), want)
		if l := u.Limits[len(u.Limits)-1]; l.ReadAt.IsZero() || l.ReadAt.After(at(3600)) {
			t.Errorf("%s: read at %v", name, l.ReadAt)
		}

		var a answer
		if !decode([]byte(`{"id":2,"result":`+fixture(t, "rate-limits-0.180.0/read-"+name+".json")+`}`), &a) {
			t.Fatalf("%s: not JSON", name)
		}
		asked, err := a.usage(at(0))
		if err != nil {
			t.Fatal(err)
		}
		want = slices.Clone(want)
		want[0] = strings.Replace(want[0], "104.6%", "105%", 1)
		equalLines(t, showUsage(asked), want)
		if !asked.Limits[0].ReadAt.Equal(at(0)) {
			t.Errorf("%s: read at %v", name, asked.Limits[0].ReadAt)
		}
	}
}

// limits writes a token_count line of one limit, at a used percent.
func (s *script) limits(id string, used int) *script {
	return s.event(typeTokens, fmt.Sprintf(`,"rate_limits":{"limit_id":%s,"primary":{"used_percent":%d,"window_minutes":299}}`, id, used))
}

// A limit's newest line counts, in whichever rollout it is.
func TestUsageTakesEachLimitsNewest(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").limits(`"codex"`, 1).limits(`"other"`, 2).limits(`null`, 3).event(typeTokens, `,"rate_limits":null`).String())
	late := begin(threadN(2), "")
	late.ordinal = 100
	h.rollout(threadN(2), late.limits(`"codex"`, 4).String())
	h.packed(threadN(3), begin(threadN(3), "").limits(`"packed"`, 5).String())
	h.rollout(threadN(4), "not a rollout")
	h.write(h.path(threadN(5))+packedExt, "not zstd")
	u, err := h.read.Usage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	equalLines(t, showUsage(u), []string{"codex primary 300m 4% ?", "other primary 300m 2% ?", "packed primary 300m 5% ?"})
}

// A turn that ran on an API key or another provider writes the main limit
// without its windows, which says nothing of the account's plan.
func TestUsagePassesOverALimitWithoutWindows(t *testing.T) {
	const none = `,"rate_limits":{"limit_id":"codex","primary":null,"secondary":null}`
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").limits(`"codex"`, 42).event(typeTokens, none).String())
	late := begin(threadN(2), "")
	late.ordinal = 100
	h.rollout(threadN(2), late.event(typeTokens, none).String())
	u, err := h.read.Usage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"codex primary 300m 42% ?"}
	equalLines(t, showUsage(u), want)
	if len(u.Limits) != 1 || !u.Limits[0].ReadAt.Equal(at(1)) {
		t.Errorf("usage = %+v", u)
	}
	for _, result := range []string{
		`{"rateLimits":{"limitId":"codex","primary":null,"secondary":null}}`,
		`{"rateLimitsByLimitId":{"codex":{"limitId":"codex","primary":null,"secondary":null}}}`,
	} {
		var a answer
		if !decode([]byte(`{"id":2,"result":`+result+`}`), &a) {
			t.Fatal("not JSON")
		}
		asked, err := a.usage(at(1000))
		if err != nil || len(asked.Limits) != 0 {
			t.Errorf("asked = %+v, %v", asked, err)
		}
		equalLines(t, showUsage(u.Merge(asked)), want)
	}
}

func TestUsageReadsTheLastWritten(t *testing.T) {
	h := newHome(t)
	now := time.Now()
	for i := range usageRollouts + 1 {
		h.rollout(threadN(i), begin(threadN(i), "").limits(fmt.Sprintf(`"n%02d"`, i), i).String())
		if err := os.Chtimes(h.path(threadN(i)), now, now.Add(-time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	u, err := h.read.Usage(t.Context())
	if err != nil || len(u.Limits) != usageRollouts || u.Limits[0].ID != "n00" {
		t.Errorf("%d limits, %v", len(u.Limits), err)
	}
}

func TestUsageOfNone(t *testing.T) {
	if u, err := newHome(t).read.Usage(t.Context()); err != nil || len(u.Limits) != 0 {
		t.Errorf("usage = %+v, %v", u, err)
	}
}

func TestUsageMerge(t *testing.T) {
	limit := func(id string, minute int, used float64) Limit {
		return Limit{ID: id, ReadAt: at(60 * minute), Windows: []Window{{Slot: SlotPrimary, UsedPercent: &used}}}
	}
	passive := Usage{Limits: []Limit{limit("a", 5, 1), limit("b", 1, 2)}}
	asked := Usage{Limits: []Limit{limit("a", 3, 3), limit("b", 3, 4), limit("c", 3, 5)}}
	for _, got := range []Usage{passive.Merge(asked), asked.Merge(passive)} {
		equalLines(t, showUsage(got), []string{"a primary 0m 1% ?", "b primary 0m 4% ?", "c primary 0m 5% ?"})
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

func TestAnswerRefused(t *testing.T) {
	for code, want := range map[int]error{invalidRequest: ErrNoLimits, -32603: nil} {
		var a answer
		if !decode(fmt.Appendf(nil, `{"id":2,"error":{"code":%d,"message":"PLANTED"}}`, code), &a) {
			t.Fatal("not JSON")
		}
		_, err := a.usage(at(0))
		if err == nil || (want != nil) != errors.Is(err, ErrNoLimits) || strings.Contains(err.Error(), "PLANTED") {
			t.Errorf("code %d: %v", code, err)
		}
	}
}
