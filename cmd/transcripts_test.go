package cmd

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// The doctor's lines about transcripts: how long Claude keeps one, what attn
// keeps, what stops it, and how to have Claude keep them longer while it
// keeps them 30 days or fewer.
func TestTranscriptsFindings(t *testing.T) {
	const longer = `to have Claude keep every session's transcript longer, add "cleanupPeriodDays": 365 to ~/.claude/settings.json`
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.Local)
	usual := model.TranscriptsStatus{PeriodDays: 30, Keep: model.KeepAll, MaxBytes: model.DefaultKeptMax, Agents: 4, Copies: 6, Bytes: 5_200_000, LastPassAt: at}
	const unset = "Claude deletes a transcript unused 30 days (cleanupPeriodDays unset); "
	const unread = "; config.yaml's transcripts: hasn't been read since the daemon started, so attn makes no copies and drops none for room (attn keys check says what to fix)"
	const four = "attn keeps copies of 4 agents' transcripts (5 MB of 1 GiB)"
	for _, tt := range []struct {
		name string
		edit func(*model.TranscriptsStatus)
		v    verdict
		text string
		tip  bool
		up   time.Duration
	}{
		{"usual", func(*model.TranscriptsStatus) {}, pass, unset + four, true, 0},
		{"one agent", func(st *model.TranscriptsStatus) { st.Agents, st.MaxBytes = 1, 500_000_000 }, pass,
			unset + "attn keeps copies of 1 agent's transcripts (5 MB of 500 MB)", true, 0},
		{"none yet", func(st *model.TranscriptsStatus) { st.Agents, st.Copies, st.Bytes, st.MaxBytes = 0, 0, 0, 512<<20 }, pass,
			unset + "attn copies them before then, none so far (up to 512 MiB)", true, 0},
		{"a longer period", func(st *model.TranscriptsStatus) { st.PeriodDays, st.PeriodSet = 365, true }, pass,
			"Claude deletes a transcript unused 365 days (cleanupPeriodDays 365); " + four, false, 0},
		{"a shorter one", func(st *model.TranscriptsStatus) { st.PeriodDays, st.PeriodSet = 1, true }, pass,
			"Claude deletes a transcript unused 1 day (cleanupPeriodDays 1); " + four, true, 0},
		{"off", func(st *model.TranscriptsStatus) { st.Keep, st.Copies = model.KeepOff, 0 }, warn,
			unset + "attn keeps no copies (transcripts: keep: off)", true, 0},
		{"the cap", func(st *model.TranscriptsStatus) { st.Dropped, st.DroppedSince, st.NoRoom = 2, at, 1 }, warn,
			unset + four + "; it dropped 2 copies since Dec 2 to stay within transcripts: max:; transcripts: max: has no room for a copy of 1 more transcript", true, 0},
		{"failing", func(st *model.TranscriptsStatus) {
			st.LowSpace, st.Lost, st.LastError, st.ErrorAgent = true, 1, "couldn't put a transcript back: attn's copy of its transcript is damaged", "a-000000000001"
		}, warn, unset + four + "; the disk has too little space free to copy more; 1 copy had gone from attn's home when the daemon started; " +
			"attn couldn't put a transcript back: attn's copy of its transcript is damaged (a-000000000001)", true, 0},
		{"what the daemon found as it started", func(st *model.TranscriptsStatus) { st.Unrecorded = 2 }, warn,
			unset + four + "; attn.db had no record of 2 copies, which the daemon removed as it started", true, 0},
		{"config.yaml unread", func(st *model.TranscriptsStatus) { st.SettingUnread, st.Keep, st.MaxBytes = true, "", 0 }, warn,
			unset + "attn keeps copies of 4 agents' transcripts (5 MB)" + unread, true, 0},
		{"config.yaml unread, with no copies", func(st *model.TranscriptsStatus) {
			*st = model.TranscriptsStatus{PeriodDays: 30, SettingUnread: true, LastPassAt: at}
		}, warn, unset + "attn has no copies" + unread, true, 0},
		{"passes stopped", func(st *model.TranscriptsStatus) { st.LastPassAt = at.Add(-7 * time.Hour) }, warn,
			unset + four + "; attn last looked at the transcripts 9h ago, not within the hour", true, 0},
		{"settings it can't read", func(st *model.TranscriptsStatus) { st.Unreadable = []string{"/w/.claude/settings.json"} }, warn,
			unset + four + "; can't read /w/.claude/settings.json, so attn goes by the settings it can read", true, 0},
		{"no daemon", func(st *model.TranscriptsStatus) { *st = model.TranscriptsStatus{PeriodDays: 30} }, pass,
			strings.TrimSuffix(unset, "; "), true, 0},
		{"a daemon just started", func(st *model.TranscriptsStatus) { *st = model.TranscriptsStatus{PeriodDays: 30} }, pass,
			strings.TrimSuffix(unset, "; "), true, time.Minute},
		{"a first pass that never ends", func(st *model.TranscriptsStatus) { *st = model.TranscriptsStatus{PeriodDays: 30} }, warn,
			unset + "attn hasn't finished a look at the transcripts since its daemon started 9h ago", true, 9 * time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := usual
			tt.edit(&st)
			want := []finding{{verdict: tt.v, topic: "transcripts", text: tt.text}}
			if tt.tip {
				want = append(want, finding{verdict: pass, topic: "transcripts", text: longer})
			}
			if got := transcriptsFindings(st, "~/.claude/settings.json", at.Add(2*time.Hour), tt.up); !slices.Equal(got, want) {
				t.Errorf("got\n %+v\nwant\n %+v", got, want)
			}
		})
	}
}

// Without a daemon the doctor reads the period from Claude's own settings,
// and names them where they are.
func TestDoctorReadsThePeriod(t *testing.T) {
	home := t.TempDir()
	inst := config.Install{Home: filepath.Join(home, ".claude")}
	if err := os.Mkdir(inst.Home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inst.Home, "settings.json"), []byte(`{"cleanupPeriodDays":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := checkTranscripts(inst, home, model.Status{}, false, time.Now())
	if len(got) != 2 || got[0].text != "Claude deletes a transcript unused 7 days (cleanupPeriodDays 7)" || !strings.HasSuffix(got[1].text, "365 to ~/.claude/settings.json") {
		t.Errorf("findings: %+v", got)
	}
}

// keptTranscripts is a keeper that has a copy of every agent's transcript, or
// says it is gone.
type keptTranscripts struct{ of model.AgentTranscript }

func (*keptTranscripts) Status() model.TranscriptsStatus { return model.TranscriptsStatus{} }
func (k *keptTranscripts) Transcript(context.Context, state.LocalConversation) *model.AgentTranscript {
	return &k.of
}
func (*keptTranscripts) Restore(context.Context, string, string) (bool, error) { return false, nil }

// readsCopy reads every transcript from attn's copy, or finds none.
type readsCopy struct{ missing bool }

func (r readsCopy) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	if r.missing {
		return model.Transcript{SessionID: q.SessionID, Missing: true}, nil
	}
	return model.Transcript{SessionID: q.SessionID, End: "e.1", KeptAt: cliNow.AddDate(0, 0, -4), DeletedAt: cliNow.AddDate(0, 0, -1),
		Records: []model.Record{{ID: "1.0", Kind: model.RecordPrompt, Text: "tidy the parser"}}}, nil
}

// noWork finds no transcript to read work from.
type noWork struct{}

func (noWork) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	return model.Work{SessionID: q.SessionID, Missing: true}, nil
}

// attn agent show says how an agent's transcript stands; attn agent log reads
// attn's copy, saying whose it is, or says why there is nothing to read; and
// what only Claude's own tells says where the copy is.
func TestAgentKeptTranscript(t *testing.T) {
	kept := model.AgentTranscript{PeriodDays: 30, KeptAt: cliNow.AddDate(0, 0, -4), DeletedAt: cliNow.AddDate(0, 0, -1)}
	keeper := &keptTranscripts{kept}
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Runs: boardRuns(), Health: healthy}), apitest.Options{
		Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) { o.Transcripts = keeper },
	})
	t.Setenv("ATTN_HOME", s.Home)
	id := state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}
	s.Node.SetTranscripts(readsCopy{})
	if code := c.run("agent", "show", id); !strings.Contains(c.stdout.String(), "transcript       "+kept.Words(cliNow.Local())+"\n") {
		t.Errorf("show: exit %d\n%s", code, c.stdout.String())
	}
	if out := c.stdout.String(); !strings.Contains(out, "Claude deleted its transcript · attn agent log reads attn's copy\n") {
		t.Errorf("show, since you looked:\n%s", out)
	}
	s.Node.SetWork(noWork{})
	if c.run("agent", "work", id); c.stdout.String() != "※ Claude deleted its transcript · attn agent log reads attn's copy, without its background work\n" {
		t.Errorf("work: %q", c.stdout.String())
	}
	want := "※ " + model.Transcript{KeptAt: kept.KeptAt, DeletedAt: kept.DeletedAt}.CopyWords(cliNow.Local(), "") + "\n> tidy the parser\n"
	if code := c.run("agent", "log", id); code != 0 || c.stdout.String() != want {
		t.Errorf("log: exit %d\n%s\nwant\n%s", code, c.stdout.String(), want)
	}
	if c.run("agent", "log", id, "--json"); strings.Contains(c.stdout.String(), "※") || !strings.Contains(c.stdout.String(), `"kept_at"`) {
		t.Errorf("log --json:\n%s", c.stdout.String())
	}

	keeper.of = model.AgentTranscript{PeriodDays: 30, Gone: true}
	s.Node.SetTranscripts(readsCopy{missing: true})
	if c.run("agent", "log", id); c.stdout.String() != "※ Claude deleted its transcript after 30 days unused · attn kept no copy\n" {
		t.Errorf("gone: %q", c.stdout.String())
	}
}
