package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// kept is when attn copied a transcript and when Claude deleted it.
var kept = model.Transcript{KeptAt: testNow.AddDate(0, 0, -4), DeletedAt: testNow.AddDate(0, 0, -1)}

// keptModel is tabsModel with the agent's process ended and its transcripts
// read from attn's copies.
func keptModel(t *testing.T, w, h int, pressed ...string) (Model, *fakeAPI) {
	t.Helper()
	f := cardFixture(t)
	a := &f.Board.Columns[0].Rows[1]
	a.Activity, a.Detail, a.TTY, a.Terminal, a.Pending = model.ActivityEnded, "ended", "", "", nil
	a.Actions = append(a.Actions, model.ActionResume)
	m, api := apiModel(t, f, w, h)
	api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): transcriptRecords(), transcriptKey(a.ID, sessionB): transcriptRecords()[:4]}
	api.copied = map[string]model.Transcript{transcriptKey(a.ID, ""): kept, transcriptKey(a.ID, sessionB): kept}
	api.conversations = map[string]model.Conversations{a.ID: conversations(a.ID)}
	api.standing = &model.AgentTranscript{PeriodDays: 30, KeptAt: kept.KeptAt, KeptBytes: 1_200_000, DeletedAt: kept.DeletedAt}
	return pressAll(t, press(t, m, "j"), pressed...), api
}

// Golden frames of a transcript Claude deleted: its agent's Overview, the
// Transcript tab read from attn's copy, an earlier conversation read from
// one, and the tab with nothing left to read.
func TestKeptGolden(t *testing.T) {
	for _, tc := range []struct {
		name    string
		w, h    int
		pressed []string
	}{
		{"kept_overview_160x40", 160, 40, []string{"d"}},
		{"kept_transcript_120x32", 120, 32, []string{"t"}},
		{"kept_transcript_80x24", 80, 24, []string{"t"}},
		{"kept_conversation_120x32", 120, 32, []string{"d", "3", "j", "enter"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := keptModel(t, tc.w, tc.h, tc.pressed...)
			golden(t, tc.name, m)
			fitsTheWindow(t, m)
		})
	}
	t.Run("kept_gone_120x32", func(t *testing.T) {
		m, api := keptModel(t, 120, 32)
		api.transcripts, api.standing = nil, &model.AgentTranscript{PeriodDays: 30, Gone: true}
		golden(t, "kept_gone_120x32", pressAll(t, m, "t"))
	})
	// The cards' words, where attn has no copy.
	t.Run("kept_cards_200x50", func(t *testing.T) {
		f := cardFixture(t)
		for i, words := range map[int]string{0: "ended · transcript goes in 2d", 2: "waiting: review · ended · transcript goes today", 3: "paused · ended · transcript gone"} {
			a := &f.Board.Columns[i].Rows[0]
			a.Activity, a.Detail = model.ActivityEnded, words
		}
		golden(t, "kept_cards_200x50", boardModel(t, f, 200, 50))
	})
}

// The agent view's transcript row in each form, and none for an agent whose
// transcript there is nothing to say of.
func TestTranscriptRow(t *testing.T) {
	at := testNow
	for _, tt := range []struct {
		standing *model.AgentTranscript
		want     string
	}{
		{&model.AgentTranscript{PeriodDays: 30, UnusedSince: at.AddDate(0, 0, -20), DeletesAt: at.AddDate(0, 0, 10)},
			fmt.Sprintf("Claude deletes it %s · unused since %s (cleanupPeriodDays 30)", at.AddDate(0, 0, 10).Format("Jan 2"), at.AddDate(0, 0, -20).Format("Jan 2"))},
		{&model.AgentTranscript{PeriodDays: 30, UnusedSince: at, DeletesAt: at, KeptAt: at, KeptBytes: 12_000_000}, "kept by attn since " + at.Format("Jan 2") + " · 12 MB"},
		{&model.AgentTranscript{PeriodDays: 30, KeptAt: at.AddDate(0, 0, -3), DeletedAt: at},
			fmt.Sprintf("Claude deleted it %s · attn's copy, kept %s", at.Format("Jan 2"), at.AddDate(0, 0, -3).Format("Jan 2"))},
		{&model.AgentTranscript{PeriodDays: 30, Gone: true}, "gone: Claude deleted it; attn kept no copy"},
		{nil, ""},
	} {
		m, api := keptModel(t, 160, 50)
		api.standing = tt.standing
		s := stripped(pressAll(t, m, "d"))
		if tt.want == "" {
			if strings.Contains(s, "deleted it") || strings.Contains(s, "kept by attn") {
				t.Errorf("a row with nothing to say:\n%s", s)
			}
			continue
		}
		if !strings.Contains(s, tt.want) {
			t.Errorf("the view lacks %q:\n%s", tt.want, s)
		}
	}
}

// The line over a copy names the resume key as you set it, only where a
// resume goes on from that copy: not of an earlier conversation, a live agent
// or one attn can't bring back.
func TestCopyLine(t *testing.T) {
	const says = "resumes from it"
	m, api := keptModel(t, 120, 32, "t")
	if s := stripped(m); !strings.Contains(s, "attn's copy, kept") || !strings.Contains(s, "· u "+says) {
		t.Errorf("the current conversation:\n%s", s)
	}
	if s := stripped(withKeys(t, m, yourKeys(map[string][]string{model.ActionResume: {"U"}}))); !strings.Contains(s, "· U "+says) {
		t.Errorf("with your own key:\n%s", s)
	}
	earlier := pressAll(t, m, "3", "j", "enter")
	if s := stripped(earlier); !strings.Contains(s, "attn's copy, kept") || strings.Contains(s, says) {
		t.Errorf("an earlier conversation:\n%s", s)
	}
	delete(api.transcripts, transcriptKey(m.open.id, sessionB))
	if s := stripped(pressAll(t, m, "3", "j", "enter")); !strings.Contains(s, "Claude keeps no transcript of it, and attn has no copy") {
		t.Errorf("an earlier one with no copy:\n%s", s)
	}
	live, _ := tabsModel(t, 120, 32)
	a := live.board.Columns[0].Rows[1]
	live = pressAll(t, live, "t")
	live.open.transcript.keptAt, live.open.transcript.deletedAt = kept.KeptAt, kept.DeletedAt
	if s := stripped(live); !strings.Contains(s, "attn's copy, kept") || strings.Contains(s, says) {
		t.Errorf("%s, live:\n%s", a.ID, s)
	}
}

// What only Claude's own transcript tells says that Claude deleted it, and
// that attn has a copy or none, never that there isn't one yet.
func TestDeletedTranscriptPanels(t *testing.T) {
	const deleted = "Claude deleted its transcript"
	for _, tt := range []struct {
		name     string
		standing model.AgentTranscript
		overview string
		work     string
	}{
		{"kept", model.AgentTranscript{PeriodDays: 30, KeptAt: kept.KeptAt, DeletedAt: kept.DeletedAt},
			deleted + " · attn's copy is in the Transcript tab", deleted + " · attn's copy is in the Transcript tab, without its background work"},
		{"gone", model.AgentTranscript{PeriodDays: 30, Gone: true},
			deleted + " after 30 days unused · attn kept no copy", deleted + " after 30 days unused · attn kept no copy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := keptModel(t, 200, 50)
			api.standing = &tt.standing
			a := m.board.Columns[0].Rows[1]
			api.work = map[string]model.Work{a.ID: {Missing: true}}
			if s := stripped(pressAll(t, m, "d")); !strings.Contains(s, tt.overview) || strings.Contains(s, "can't be found") {
				t.Errorf("the Overview lacks %q:\n%s", tt.overview, s)
			}
			if s := stripped(pressAll(t, m, "d", "5")); !strings.Contains(s, tt.work) || strings.Contains(s, "no transcript yet") {
				t.Errorf("the Background tab lacks %q:\n%s", tt.work, s)
			}
		})
	}
}

// Moving, paging and clicking in a copy keep to the rows under its line.
func TestCopyLineRows(t *testing.T) {
	m, _ := keptModel(t, 80, 24, "t")
	w, h := m.transcriptArea(&m.open.transcript)
	_, all := m.tabContentSize()
	line := len(m.copyLines(m.open.transcript, w))
	if line == 0 || h != all-line {
		t.Fatalf("%d rows of %d beside a line of %d", h, all, line)
	}
	for _, k := range []string{"g", "j", "ctrl+f", "ctrl+b", "G", "k"} {
		m = pressAll(t, m, k)
		fitsTheWindow(t, m)
		tv := m.open.transcript
		if tv.off >= h || tv.off+m.height(&tv, tv.sel, w) <= 0 {
			t.Errorf("after %s the selected record is off the screen: row %d of %d", k, tv.off, h)
		}
	}
	tv := m.open.transcript
	top := tv.off
	m.clickTranscript(&m.open.transcript, line+top)
	if m.open.transcript.sel != tv.sel {
		t.Errorf("a click on the selected record's first row selected %d, not %d", m.open.transcript.sel, tv.sel)
	}
}
