package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

func TestActionsHandler(t *testing.T) {
	f := newFixture(t, nil)
	rec := f.do(t, http.MethodGet, "/v1/actions", nil)
	l := decode[model.ActionList](t, rec, "application/json")
	keys := map[string]string{}
	for _, a := range l.Actions {
		keys[a.Name] = a.Key
	}
	want := map[string]string{"park": "p", "wait": "w", "resume": "u", "done": "D", "drop": "X", "seen": "", "unread": "", "edit": "e"}
	if len(keys) != len(want) {
		t.Errorf("actions %v, want %v", keys, want)
	}
	for name, key := range want {
		if keys[name] != key {
			t.Errorf("%s has key %q, want %q", name, keys[name], key)
		}
	}
}

func TestAct(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone))
	seq := f.srv.opts.State.Seq()
	rec := f.post(t, "pid:1:1", "park", "k-1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	res := decode[model.ActionResult](t, rec, "application/json")
	if res.Agent.State != model.StatePaused || res.Change == 0 {
		t.Errorf("result %+v", res)
	}
	// The change is published, so watch streams hear of it.
	if got := f.srv.hub.seq; got != seq+1 || f.srv.opts.State.Seq() != seq+1 {
		t.Errorf("hub at %d, state at %d; want both at %d", got, f.srv.opts.State.Seq(), seq+1)
	}
	if b := decode[model.Board](t, f.do(t, http.MethodGet, "/v1/views/board", nil), "application/json"); b.Counts.Paused != 1 {
		t.Errorf("board counts %+v", b.Counts)
	}

	// A retry under the same key is answered again, not applied again.
	f.post(t, "pid:1:1", "resume", "k-2", "")
	again := f.post(t, "pid:1:1", "park", "k-1", "")
	if again.Code != http.StatusOK || again.Body.String() != rec.Body.String() {
		t.Errorf("the retry answered %d %s, want the first answer %s", again.Code, again.Body, rec.Body)
	}
	if b := decode[model.Board](t, f.do(t, http.MethodGet, "/v1/views/board", nil), "application/json"); b.Counts.Paused != 0 {
		t.Errorf("the retry parked it again: %+v", b.Counts)
	}
}

// failingStore fails its writes, and its reads of an agent, once failing is
// set, and answers Info with info when set.
type failingStore struct {
	store.Store
	failing atomic.Pointer[error]
	info    *store.Info
}

func (s *failingStore) Info() (store.Info, error) {
	if s.info != nil {
		return *s.info, nil
	}
	return s.Store.Info()
}

func (s *failingStore) Agent(ctx context.Context, id string) (store.Agent, error) {
	if err := s.failing.Load(); err != nil {
		return store.Agent{}, *err
	}
	return s.Store.Agent(ctx, id)
}

func (s *failingStore) Write(ctx context.Context, fn func(store.Tx) error) error {
	if err := s.failing.Load(); err != nil {
		return *err
	}
	return s.Store.Write(ctx, fn)
}

// An action that can't be saved is a 500 and is still published: the trust
// verdict that now reports it is news to the watch streams.
func TestActThatCantBeSaved(t *testing.T) {
	db := &failingStore{Store: sqlitetest.Open(t)}
	f := newFixture(t, func(o *Options) { o.State = newTestState(t, db) }, testRun("pid:1:1", model.ActivityRunning, ""))
	seq := f.srv.hub.seq
	diskFull := errors.New("database or disk is full")
	db.failing.Store(&diskFull)
	if rec := f.post(t, "pid:1:1", "park", "k-1", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got := f.srv.hub.seq; got == seq || got != f.srv.opts.State.Seq() {
		t.Errorf("hub at %d (was %d), state at %d", got, seq, f.srv.opts.State.Seq())
	}
	st := decode[model.Status](t, f.do(t, http.MethodGet, "/v1/status", nil), "application/json")
	if st.Trust.Level != model.TrustDegraded || !strings.Contains(st.Trust.Summary, "can't save to attn.db") {
		t.Errorf("trust %+v", st.Trust)
	}
}

func TestActProblems(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityRunning, ""), testRun("pid:2:2", model.ActivityEnded, ""))
	agentPath := "/v1/agents/" + state.AgentID("local", "pid:1:1") + "/actions/"
	endedPath := "/v1/agents/" + state.AgentID("local", "pid:2:2") + "/actions/"
	f.post(t, "pid:1:1", "park", "used", "")
	tests := []struct {
		name   string
		path   string
		header http.Header
		body   string
		status int
		typ    string
		detail string
	}{
		{"no key", agentPath + "park", nil, "", 400, problemBadRequest, "an Idempotency-Key header"},
		{"a key with a space", agentPath + "park", http.Header{"Idempotency-Key": {"a b"}}, "", 400, problemBadRequest, "an Idempotency-Key header"},
		{"not JSON", agentPath + "wait", hdr("k", "text/plain"), `on=ci`, 400, problemBadRequest, `must be application/json, not "text/plain"`},
		{"an unknown field", agentPath + "wait", hdr("k", "application/json"), `{"on":"ci","colour":"red"}`, 400, problemBadRequest, `unknown field "colour"`},
		{"two values", agentPath + "wait", hdr("k", "application/json"), `{"on":"ci"}{}`, 400, problemBadRequest, "more than one JSON value"},
		{"too big", agentPath + "wait", hdr("k", "application/json"), `{"note":"` + strings.Repeat("x", maxActionBody) + `"}`, 400, problemBadRequest, "read the body"},
		{"bad params", agentPath + "wait", hdr("k", "application/json"), `{"on":"time","until":"2000-01-01T00:00:00Z"}`, 400, problemBadRequest, "until must be in the future"},
		{"park until, gone", agentPath + "park_until", hdr("k", "application/json"), `{"until":"2999-01-01T00:00:00Z"}`, 404, problemNotFound, `no action "park_until"`},
		{"no such agent", "/v1/agents/a-ffffffffffff/actions/park", hdr("k", ""), "", 404, problemNotFound, "no agent a-ffffffffffff"},
		{"no such action", agentPath + "explode", hdr("k", ""), "", 404, problemNotFound, `no action "explode"`},
		{"a reused key", agentPath + "done", hdr("used", ""), "", 422, problemKeyReused, `"used" was used for park`},
		{"resuming one whose process ended", endedPath + "resume", hdr("k", ""), "", 409, problemProcessEnded,
			"run this in a terminal: cd /Users/test/projects/pid:2:2 && claude --resume 00000000-0000-4000-8000-000000000001"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.send(t, http.MethodPost, tt.path, tt.header, tt.body)
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tt.status, rec.Body)
			}
			p := decode[model.Problem](t, rec, "application/problem+json")
			if p.Type != tt.typ || !strings.Contains(p.Detail, tt.detail) {
				t.Errorf("problem %+v, want %s saying %q", p, tt.typ, tt.detail)
			}
		})
	}
	rec := f.do(t, http.MethodGet, agentPath+"park", nil)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Errorf("GET on an action: %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
}

// A resume is decided on a fresh poll: a process that ended after the last
// poll is refused rather than taken for live, and the agent keeps how it
// left. An action that doesn't need the process waits on no poll.
func TestResumePollsFirst(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityRunning, ""))
	if rec := f.post(t, "pid:1:1", "done", "k-1", ""); rec.Code != http.StatusOK {
		t.Fatalf("done: %d %s", rec.Code, rec.Body)
	}
	if f.node.refreshes != 0 {
		t.Errorf("done polled %d times", f.node.refreshes)
	}
	f.node.set(testRun("pid:1:1", model.ActivityEnded, ""))
	rec := f.post(t, "pid:1:1", "resume", "k-2", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}
	if p := decode[model.Problem](t, rec, "application/problem+json"); p.Type != problemProcessEnded {
		t.Errorf("problem %+v", p)
	}
	if f.node.refreshes != 1 {
		t.Errorf("resume polled %d times, want once", f.node.refreshes)
	}
	d, err := f.srv.opts.State.Agent(state.AgentID("local", "pid:1:1"))
	if err != nil {
		t.Fatal(err)
	}
	if d.Agent.State != model.StateDone || d.Agent.Left == nil || d.Agent.Left.How != model.LeftMarkedDone {
		t.Errorf("after the refusal: %s, left %+v", d.Agent.State, d.Agent.Left)
	}
}

func hdr(key, contentType string) http.Header {
	h := http.Header{"Idempotency-Key": {key}}
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return h
}

// An agent attn can't tell of counts as unknown once that has lasted for
// model.LostAfter, and the watch streams hear of it, though nothing else happens.
func TestALossOfSightIsToldInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asks := testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseApproval)
		f := newFixture(t, func(o *Options) { o.Now = time.Now }, asks)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go f.srv.RunTimers(ctx)
		synctest.Wait()

		asks.Activity, asks.Because = model.ActivityUnknown, ""
		f.node.set(asks)
		f.srv.Sync()
		time.Sleep(model.LostAfter - time.Second)
		synctest.Wait()
		told := f.srv.hub.seq
		if n := f.srv.opts.State.Board("").Attends(); n != (model.Attention{NeedsYou: 1}) {
			t.Errorf("before its time: %+v, want one that needs you", n)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if n := f.srv.opts.State.Board("").Attends(); n != (model.Attention{Unknown: 1}) {
			t.Errorf("its time over: %+v, want one unknown", n)
		}
		if f.srv.hub.seq <= told {
			t.Error("the watch streams weren't told")
		}
	})
}

// An intent ends when its time comes, and the watch streams hear of it.
func TestRunTimers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, func(o *Options) { o.Now = time.Now }, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go f.srv.RunTimers(ctx)

		until := time.Now().Add(90 * time.Second).Format(time.RFC3339Nano)
		if rec := f.post(t, "pid:1:1", "wait", "k-1", `{"on":"time","until":"`+until+`"}`); rec.Code != http.StatusOK {
			t.Fatalf("wait on a time: %d %s", rec.Code, rec.Body)
		}
		synctest.Wait()
		seq := f.srv.hub.seq
		time.Sleep(89 * time.Second)
		synctest.Wait()
		if b := f.srv.opts.State.Board(""); b.Counts.Waiting != 1 {
			t.Fatalf("ended early: %+v", b.Counts)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if b := f.srv.opts.State.Board(""); b.Counts.Waiting != 0 || b.Counts.NeedsYou != 1 {
			t.Errorf("its time came, and it's still waiting: %+v", b.Counts)
		}
		if f.srv.hub.seq != seq+1 {
			t.Errorf("hub at %d, want %d: the change wasn't published", f.srv.hub.seq, seq+1)
		}
	})
}
