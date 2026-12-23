package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// fakeKept is a keeper whose answers a test sets: a restore calls restore,
// and is noted.
type fakeKept struct {
	status     model.TranscriptsStatus
	transcript *model.AgentTranscript
	restore    func() (bool, error)
	restored   []string
}

func (f *fakeKept) Status() model.TranscriptsStatus { return f.status }

func (f *fakeKept) Transcript(context.Context, state.LocalConversation) *model.AgentTranscript {
	return f.transcript
}

func (f *fakeKept) Restore(_ context.Context, cwd, session string) (bool, error) {
	f.restored = append(f.restored, cwd+" "+session)
	if f.restore == nil {
		return false, nil
	}
	return f.restore()
}

// fromCopy is a transcript reader that reads every conversation from attn's
// copy.
type fromCopy struct{}

func (fromCopy) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, End: "c.1", KeptAt: testNow.Add(-72 * time.Hour), DeletedAt: testNow,
		Records: []model.Record{{ID: "1.0", At: testNow, Kind: model.RecordPrompt, Text: "fix the parser"}}}, nil
}

// A resume puts the transcript Claude deleted back before it looks for it: u
// and a recovery both. One attn can't put back isn't resumed, u's answer and
// a recovered agent's card saying why; one read from a copy that wasn't put back is gone for a resume.
func TestResumePutsBack(t *testing.T) {
	for _, tt := range []struct {
		name  string
		put   func(f *fixture) (bool, error)
		why   string
		cause string
	}{
		{name: "put back", put: func(f *fixture) (bool, error) {
			f.node.transcripts = present{}
			return true, nil
		}},
		{name: "damaged", put: func(*fixture) (bool, error) {
			return false, errors.New("attn's copy of its transcript is damaged")
		}, why: "attn's copy of its transcript is damaged", cause: "cant_put_back"},
		{name: "no copy", put: func(f *fixture) (bool, error) {
			f.node.transcripts = nil
			return false, nil
		}, why: "its conversation's transcript is gone", cause: "no_transcript"},
		{name: "a copy left only to read", put: func(*fixture) (bool, error) { return false, nil },
			why: "its conversation's transcript is gone", cause: "no_transcript"},
	} {
		for _, by := range []string{"u", "recovery"} {
			t.Run(tt.name+", "+by, func(t *testing.T) {
				f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
				r := runs["pid:1:1"]
				f.node.transcripts = fromCopy{}
				kept := &fakeKept{restore: func() (bool, error) { return tt.put(f) }}
				f.srv.opts.Transcripts = kept
				if by == "u" {
					f.archiveEnding(t, "pid:1:1", model.ActionDone)
				} else {
					f.lose()
				}
				f.startResumed()
				var said string
				if by == "u" {
					if rec := f.post(t, "pid:1:1", model.ActionResume, "k-u", ""); rec.Code != http.StatusOK {
						said = decode[model.Problem](t, rec, "application/problem+json").Detail
					}
				} else {
					f.srv.recover(t.Context())
					said, _ = strings.CutPrefix(f.agentOf(t, "pid:1:1").Detail, "couldn't resume: ")
				}
				if want := []string{r.Cwd + " " + r.Conversation.SessionID}; !slices.Equal(kept.restored, want) {
					t.Errorf("put back %q, want %q", kept.restored, want)
				}
				starts := f.node.Starts()
				if tt.why == "" {
					if len(starts) != 1 || starts[0].Resume != r.Conversation.SessionID {
						t.Errorf("started %+v, saying %q; want its conversation resumed", starts, said)
					}
					return
				}
				if said != tt.why || len(starts) != 0 || !strings.Contains(f.log.String(), `"cause":"`+tt.cause+`"`) {
					t.Errorf("it says %q, %d starts; the log:\n%s", said, len(starts), f.log)
				}
			})
		}
	}
}

// An agent attn can't start here is yours to pick up, its transcript put back
// before the command that resumes it is given; a folder gone needs neither.
func TestPickUpPutsBack(t *testing.T) {
	f, _ := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	kept := &fakeKept{restore: func() (bool, error) { return true, nil }}
	f.srv.opts.Transcripts = kept
	f.node.set()
	f.srv.Sync()
	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: tmux isn't installed", node.ErrCantStart)
	}
	rec := f.post(t, "pid:1:1", model.ActionResume, "k-tmux", "")
	if p := decode[model.Problem](t, rec, "application/problem+json"); !strings.Contains(p.Detail, "claude --resume") || len(kept.restored) != 1 {
		t.Errorf("answered %q with %d put back", p.Detail, len(kept.restored))
	}
}

// A resume cut short by the daemon stopping as it puts a transcript back is
// left for the next daemon, not failed, though Claude has no transcript yet.
func TestPutBackCutShort(t *testing.T) {
	f, _ := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.srv.opts.Transcripts = &fakeKept{restore: func() (bool, error) {
		cancel()
		return false, context.Canceled
	}}
	f.node.transcripts = fromCopy{}
	f.lose()
	f.srv.recover(ctx)
	if a := f.agentOf(t, "pid:1:1"); strings.Contains(a.Detail, "couldn't resume") {
		t.Errorf("the agent says %q", a.Detail)
	}
	if log := f.log.String(); !strings.Contains(log, `"starting":1`) || !strings.Contains(log, `"failed":0`) {
		t.Errorf("the resume isn't left starting:\n%s", log)
	}
	if n := len(f.node.Starts()); n != 0 {
		t.Errorf("%d runs started", n)
	}
}

// An agent's view says how its transcript stands, and the status how the
// keeping does; a daemon that keeps none says neither.
func TestTranscriptsServed(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseApproval))
	path := "/v1/agents/" + state.AgentID("local", "pid:1:1")
	if d := decode[model.AgentDetail](t, f.do(t, http.MethodGet, path, nil), "application/json"); d.Transcript != nil {
		t.Errorf("without a keeper: %+v", d.Transcript)
	}
	f.srv.opts.Transcripts = keptSpec()
	if d := decode[model.AgentDetail](t, f.do(t, http.MethodGet, path, nil), "application/json"); d.Transcript == nil || !d.Transcript.KeptAt.Equal(testNow) {
		t.Errorf("the agent's: %+v", d.Transcript)
	}
	if st := decode[model.Status](t, f.do(t, http.MethodGet, "/v1/status", nil), "application/json"); st.Transcripts == nil || st.Transcripts.Copies != 5 {
		t.Errorf("the status: %+v", st.Transcripts)
	}
}

// keptSpec is a keeper whose answers hold every field the spec documents.
func keptSpec() *fakeKept {
	return &fakeKept{
		status: model.TranscriptsStatus{
			PeriodDays: 30, PeriodSet: true, Unreadable: []string{"/Users/test/.claude/settings.json"}, Keep: model.KeepAll, MaxBytes: model.DefaultKeptMax,
			Agents: 4, Copies: 5, Bytes: 5 << 20, Dropped: 2, DroppedSince: testNow.Add(-time.Hour), NoRoom: 1, Lost: 1, Unrecorded: 1, SettingUnread: true, LowSpace: true,
			LastError: "couldn't copy a transcript: open: permission denied", ErrorAgent: "a-000000000001", ErrorAt: testNow, LastPassAt: testNow,
		},
		transcript: &model.AgentTranscript{
			DeletesAt: testNow.Add(72 * time.Hour), UnusedSince: testNow.Add(-27 * 24 * time.Hour), PeriodDays: 30, KeptAt: testNow, KeptBytes: 1 << 20,
			DeletedAt: testNow, Gone: true,
		},
	}
}

// keptExchanges is the answers about kept transcripts the contract test holds
// to the spec.
func keptExchanges(t *testing.T) []exchange {
	t.Helper()
	f := newFixture(t, func(o *Options) { o.Transcripts = keptSpec() }, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseApproval))
	f.node.transcripts = fromCopy{}
	agent := "/v1/agents/" + state.AgentID("local", "pid:1:1")
	paths := []string{agent, agent + "/transcript", "/v1/status"}
	out := make([]exchange, 0, len(paths))
	for _, path := range paths {
		rec := f.do(t, http.MethodGet, path, nil)
		out = append(out, exchange{http.MethodGet, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	return out
}
