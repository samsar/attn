package opencode

import (
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// Each fixture session's activity comes from its row and OpenCode's own
// times, with and without a server; a failed turn's error type comes from
// its idle message.
func TestMapSession(t *testing.T) {
	path, _ := openCodeDB(t)
	ids := []string{
		"ses_fakeroot0001", "ses_fakechild0001", "ses_fakechild0005", "ses_fakedone0002", "ses_fakeintr0003", "ses_fakefail0004",
		"ses_fakenew00005", "ses_fakecmpt0006", "ses_fakearch0007", "ses_fakev1aa0008", "ses_fakerun00010",
	}
	got, err := reader{path: path}.read(t.Context(), ids)
	if err != nil {
		t.Fatal(err)
	}
	at := func(ms int64) time.Time { return time.UnixMilli(1792500000000 + ms) }
	for _, c := range []struct {
		id     string
		served bool
		want   doing
	}{
		{"ses_fakeroot0001", true, doing{model.ActivityRunning, "", "busy", at(60000)}},
		{"ses_fakeroot0001", false, doing{model.ActivityUnknown, "", detailNoServer, time.Time{}}},
		{"ses_fakechild0001", true, doing{model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", at(91000)}},
		{"ses_fakechild0005", true, doing{model.ActivityRunning, "", "busy", at(66000)}},
		{"ses_fakedone0002", true, doing{model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", at(120000)}},
		{"ses_fakedone0002", false, doing{model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", at(120000)}},
		{"ses_fakeintr0003", true, doing{model.ActivityNeedsYou, model.BecauseTurnDone, "turn done · interrupted", at(130000)}},
		{"ses_fakefail0004", true, doing{model.ActivityNeedsYou, model.BecauseError, "error: rate limited", at(140000)}},
		{"ses_fakenew00005", true, doing{model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", at(4000)}},
		{"ses_fakecmpt0006", true, doing{model.ActivityRunning, "", "compacting", at(150000)}},
		{"ses_fakearch0007", true, doing{model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", at(155000)}},
		{"ses_fakev1aa0008", true, doing{model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", at(-86400000)}},
		{"ses_fakerun00010", true, doing{model.ActivityRunning, "", "busy", at(170000)}},
	} {
		s, ok := got.rows[c.id]
		if !ok {
			t.Fatalf("no row of %s", c.id)
		}
		if d := mapSession(s, c.served); d != c.want {
			t.Errorf("%s (served %v) = %+v, want %+v", c.id, c.served, d, c.want)
		}
	}
	// A turn OpenCode 2.5.1 took back, its prompt stopped before any answer:
	// no claim, no turn's end, so turn done since the session began.
	path251, _ := fixtureDB(t, "schema-2.1.0.sql", "sessions-2.1.0.sql", "sessions-2.5.1.sql")
	taken, err := reader{path: path251}.read(t.Context(), []string{"ses_faketake0017"})
	if err != nil {
		t.Fatal(err)
	}
	if d := mapSession(taken.rows["ses_faketake0017"], true); d != (doing{model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", at(200000)}) {
		t.Errorf("a turn taken back: %+v", d)
	}
	// A stale time_compacting with no claim says nothing.
	stale := got.rows["ses_fakedone0002"]
	stale.Compacting = at(1)
	if d := mapSession(stale, true); d.detail != "turn done" {
		t.Errorf("an unclaimed session with a compaction's time: %+v", d)
	}
}

// OpenCode's placeholder titles count as no title, so the card shows the
// folder instead.
func TestTitleOf(t *testing.T) {
	for title, want := range map[string]string{
		"proj-1 task":                              "proj-1 task",
		"New session - 2026-10-20T08:00:04.000Z":   "",
		"Child session - 2026-10-20T08:00:04.000Z": "",
		"New session":                              "New session",
		"a\x1b[2Jtask":                             "a[2Jtask",
		"":                                         "",
	} {
		if got := titleOf(session{Title: title}); got != want {
			t.Errorf("titleOf(%q) = %q, want %q", title, got, want)
		}
	}
}
