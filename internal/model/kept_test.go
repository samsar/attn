package model

import (
	"testing"
	"time"
)

// What attn says of an agent's transcript, and over one read from its copy.
func TestTranscriptWords(t *testing.T) {
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 15, 0, 0, 0, time.UTC) }
	now := day(12, 20)
	for _, tt := range []struct {
		t    AgentTranscript
		want string
	}{
		{AgentTranscript{DeletesAt: day(12, 2), UnusedSince: day(11, 2), PeriodDays: 30}, "Claude deletes it Dec 2 · unused since Nov 2 (cleanupPeriodDays 30)"},
		{AgentTranscript{DeletesAt: day(12, 2), UnusedSince: day(11, 2), PeriodDays: 30, KeptAt: day(11, 29), KeptBytes: 1_200_000}, "kept by attn since Nov 29 · 1 MB"},
		{AgentTranscript{PeriodDays: 30, KeptAt: day(11, 29), DeletedAt: day(12, 2)}, "Claude deleted it Dec 2 · attn's copy, kept Nov 29"},
		{AgentTranscript{DeletesAt: day(10, 31).AddDate(1, 0, 0), UnusedSince: day(10, 31), PeriodDays: 365}, "Claude deletes it Oct 31, 2027 · unused since Oct 31 (cleanupPeriodDays 365)"},
		{AgentTranscript{PeriodDays: 30, KeptAt: day(11, 29).AddDate(-2, 0, 0), DeletedAt: day(12, 2).AddDate(-2, 0, 0)}, "Claude deleted it Dec 2, 2024 · attn's copy, kept Nov 29, 2024"},
		{AgentTranscript{PeriodDays: 30, Gone: true}, "gone: Claude deleted it; attn kept no copy"},
	} {
		if got := tt.t.Words(now); got != tt.want {
			t.Errorf("%+v:\n %q\nwant\n %q", tt.t, got, tt.want)
		}
	}
	if got := (AgentTranscript{PeriodDays: 7, Gone: true}).NoneWords(); got != "Claude deleted its transcript after 7 days unused · attn kept no copy" {
		t.Errorf("gone: %q", got)
	}
	for _, tt := range []struct {
		t    AgentTranscript
		want string
	}{
		{AgentTranscript{PeriodDays: 30, UnusedSince: day(12, 19)}, ""},
		{AgentTranscript{PeriodDays: 30, KeptAt: day(11, 29), DeletedAt: day(12, 2)}, "Claude deleted its transcript · attn has no copy now"},
		{AgentTranscript{PeriodDays: 7, Gone: true}, "Claude deleted its transcript after 7 days unused · attn kept no copy"},
	} {
		if got := tt.t.AbsentWords(NoCopyNow); got != tt.want {
			t.Errorf("%+v:\n %q\nwant\n %q", tt.t, got, tt.want)
		}
	}
	copied := Transcript{KeptAt: day(11, 29), DeletedAt: day(12, 2)}
	const line = "Claude deleted this transcript Dec 2 · attn's copy, kept Nov 29"
	if got := copied.CopyWords(now, ""); got != line {
		t.Errorf("a copy: %q", got)
	}
	if got := copied.CopyWords(now, "u resumes from it"); got != line+" · u resumes from it" {
		t.Errorf("a copy to resume from: %q", got)
	}
	if got := (Transcript{}).CopyWords(now, "u resumes from it"); got != "" {
		t.Errorf("Claude's own: %q", got)
	}
}
