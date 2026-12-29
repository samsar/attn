package opencode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

func eventFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "events-2.1.0", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ReadEvent keeps only an event's type, session, id and time, an ask's
// action and resources, a form's title, an end's outcome and error type,
// and a subagent's parent; never an answer, message, metadata or response.
// A form no session owns is dropped.
func TestReadEvent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	at := func(ms int64) time.Time { return time.UnixMilli(1792500000000 + ms) }
	base := func(id int, typ, session string, ms int64) model.HookEvent {
		return model.HookEvent{V: model.HookEventVersion, ID: fmt.Sprintf("evt_fake%010d", id), Harness: ID, Event: typ, SessionID: session, At: at(ms)}
	}
	with := func(e model.HookEvent, change func(*model.HookEvent)) model.HookEvent {
		change(&e)
		return e
	}
	for _, c := range []struct {
		file string
		want model.HookEvent
		ok   bool
	}{
		{"session.created", base(1, EventCreated, "ses_fakeroot0001", 0), true},
		{"session.created-child", with(base(2, EventCreated, "ses_fakechild0005", 61000), func(e *model.HookEvent) { e.Parent = "ses_fakeroot0001" }), true},
		{"session.execution.started", base(3, EventExecutionStarted, "ses_fakeroot0001", 60000), true},
		{"session.execution.succeeded", base(4, EventExecutionSucceeded, "ses_fakedone0002", 120000), true},
		{"session.execution.failed", with(base(5, EventExecutionFailed, "ses_fakefail0004", 140000), func(e *model.HookEvent) { e.Kind = "provider.rate-limit" }), true},
		{"session.execution.interrupted-user", with(base(6, EventExecutionInterrupted, "ses_fakeintr0003", 130000), func(e *model.HookEvent) { e.Kind = "user" }), true},
		{"session.execution.interrupted-shutdown", with(base(7, EventExecutionInterrupted, "ses_fakeroot0001", 130500), func(e *model.HookEvent) { e.Kind = "shutdown" }), true},
		{"session.status-retry", with(base(8, EventStatus, "ses_fakeroot0001", 64000), func(e *model.HookEvent) { e.Kind = "retry" }), true},
		{"session.status-busy", with(base(9, EventStatus, "ses_fakeroot0001", 60001), func(e *model.HookEvent) { e.Kind = "busy" }), true},
		{"session.compaction.started", base(10, EventCompactionStarted, "ses_fakeroot0001", 63000), true},
		{"permission.asked", with(base(11, EventPermissionAsked, "ses_fakeroot0001", 65000), func(e *model.HookEvent) {
			e.Tool, e.Wants = "bash", "git push origin fake-branch"
		}), true},
		{"permission.asked-child", with(base(12, EventPermissionAsked, "ses_fakechild0005", 67000), func(e *model.HookEvent) {
			e.Tool, e.Wants = "edit", "/Users/test/projects/proj-1/fake.go"
		}), true},
		{"permission.replied", base(13, EventPermissionReplied, "ses_fakeroot0001", 66000), true},
		{"form.created", with(base(14, EventFormCreated, "ses_fakeroot0001", 68000), func(e *model.HookEvent) { e.Wants = "Which fake option?" }), true},
		{"form.created-global", model.HookEvent{}, false},
		{"form.replied", base(16, EventFormReplied, "ses_fakeroot0001", 69000), true},
		{"form.cancelled", base(17, EventFormCancelled, "ses_fakeroot0001", 69500), true},
		{"session.inbox.delivered", with(base(18, EventInboxDelivered, "ses_fakeroot0001", 60000), func(e *model.HookEvent) { e.Queued = "attn-FAKE" }), true},
	} {
		got, ok := ReadEvent(eventFixture(t, c.file), now)
		if ok != c.ok || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", c.want) {
			t.Errorf("%s:\n got %+v, %v\nwant %+v, %v", c.file, got, ok, c.want, c.ok)
		}
		if b, err := json.Marshal(got); err != nil || strings.Contains(string(b), "PLANTED") {
			t.Errorf("%s keeps a planted string: %s, %v", c.file, b, err)
		}
	}
	for name, payload := range map[string]string{
		"another type":   `{"id":"evt_fake1","type":"session.text.delta","data":{"sessionID":"ses_x"}}`,
		"not JSON":       `{"id":`,
		"no message":     `{"id":"evt_fake1","type":"session.inbox.delivered","data":{"sessionID":"ses_x"}}`,
		"no session":     `{"id":"evt_fake1","type":"session.execution.started","data":{}}`,
		"a strange id":   `{"id":"not an id","type":"session.execution.started","created":0,"data":{"sessionID":"ses_x"}}`,
		"a mistyped one": `{"id":"evt_fake1","type":"permission.asked","data":{"sessionID":"ses_x","resources":"git push"}}`,
	} {
		e, ok := ReadEvent([]byte(payload), now)
		switch name {
		case "a strange id":
			if !ok || e.ID != "" || !e.At.Equal(now) {
				t.Errorf("%s: %+v, %v; want taken, with no id, at the hook's time", name, e, ok)
			}
		default:
			if ok {
				t.Errorf("%s: taken as %+v", name, e)
			}
		}
	}
}

// ReadTabs keeps each tab's session and flags (never a title), the screen,
// OpenCode's version and the closing flag, and caps the tabs at maxTabs.
func TestReadTabs(t *testing.T) {
	b, err := os.ReadFile("testdata/tabs-2.1.0.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Tabs  json.RawMessage `json:"tabs"`
		Route struct {
			SessionID string `json:"sessionID"`
		} `json:"route"`
		App struct {
			Version string `json:"version"`
		} `json:"app"`
	}
	if err := json.Unmarshal(b, &fixture); err != nil {
		t.Fatal(err)
	}
	report := fmt.Sprintf(`{"tabs":%s,"screen":%q,"version":%q,"pid":901}`, fixture.Tabs, fixture.Route.SessionID, fixture.App.Version)
	now := time.Unix(1_800_000_000, 0)
	got, ok := ReadTabs([]byte(report), now)
	want := model.HookEvent{
		V: model.HookEventVersion, Harness: ID, Event: ReportTabs, At: now, Screen: "ses_fakechild0005", Version: "2.1.0", PID: 901,
		Tabs: []model.HookTab{
			{SessionID: "ses_fakeroot0001", Active: true, Busy: true},
			{SessionID: "ses_fakedone0002"},
			{SessionID: "ses_fakefail0004", Attention: true},
		},
	}
	if !ok || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("ReadTabs:\n got %+v, %v\nwant %+v", got, ok, want)
	}
	if closing, ok := ReadTabs([]byte(`{"tabs":[],"closing":true,"version":"not a version","pid":1}`), now); !ok || closing.Kind != kindClosing || closing.Version != "" || closing.Tabs != nil || closing.PID != 0 {
		t.Errorf("as it closes: %+v, %v", closing, ok)
	}
	if e, ok := ReadTabs([]byte(`{"tabs":[],"replies":true,"pid":901}`), now); !ok || !e.Replies {
		t.Errorf("a TUI that takes attn's replies: %+v, %v", e, ok)
	}
	if _, ok := ReadTabs([]byte(`[`), now); ok {
		t.Error("a report that doesn't decode was taken")
	}
	many := `{"tabs":[` + strings.Repeat(`{"sessionID":"ses_x"},`, maxTabs+10) + `{"sessionID":"ses_y"}]}`
	if e, _ := ReadTabs([]byte(many), now); len(e.Tabs) != maxTabs {
		t.Errorf("%d tabs kept, want %d", len(e.Tabs), maxTabs)
	}
}

// A subagent's turns signal nothing but its asks do (they land on its
// root). A shutdown's interrupt signals nothing because the next server
// resumes the turn, and of the statuses only a retry signals.
func TestInterpret(t *testing.T) {
	at := time.UnixMilli(1792500065000)
	ev := func(typ, kind string, subagent bool) model.HookEvent {
		return model.HookEvent{ID: "evt_fake0000000011", Event: typ, Kind: kind, Subagent: subagent, At: at, Tool: "bash", Wants: "git push"}
	}
	running := harness.Signal{Activity: model.ActivityRunning, Detail: "busy"}
	for _, c := range []struct {
		name string
		e    model.HookEvent
		want harness.Signal
	}{
		{"a turn begins", ev(EventExecutionStarted, "", false), harness.Signal{Event: harness.EventPrompt, Activity: model.ActivityRunning, Detail: "busy"}},
		{"it succeeds", ev(EventExecutionSucceeded, "", false), harness.Signal{Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}},
		{"it fails", ev(EventExecutionFailed, "provider.rate-limit", false), harness.Signal{Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: "error: rate limited"}},
		{"it fails, of a type attn doesn't word", ev(EventExecutionFailed, "fake.type", false), harness.Signal{Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: "error"}},
		{"you interrupt it", ev(EventExecutionInterrupted, "user", false), harness.Signal{Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done · interrupted"}},
		{"a shutdown interrupts it", ev(EventExecutionInterrupted, "shutdown", false), harness.Signal{}},
		{"a retry", ev(EventStatus, "retry", false), harness.Signal{Activity: model.ActivityRunning, Detail: "retrying"}},
		{"busy", ev(EventStatus, "busy", false), harness.Signal{}},
		{"a compaction", ev(EventCompactionStarted, "", false), harness.Signal{Event: harness.EventCompact, Activity: model.ActivityRunning, Detail: "compacting"}},
		{"an ask", ev(EventPermissionAsked, "", false), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve bash: git push",
			Pending: model.Pending{ID: "r-ke0000000011", Kind: model.PendingApproval, Tool: "bash", Wants: "git push", Since: at},
		}},
		{"a subagent's ask", ev(EventPermissionAsked, "", true), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve bash: git push",
			Pending: model.Pending{ID: "r-ke0000000011", Kind: model.PendingApproval, Tool: "bash", Wants: "git push", Since: at},
		}},
		{"a question", ev(EventFormCreated, "", false), harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseQuestion, Detail: "question: git push",
			Pending: model.Pending{ID: "r-ke0000000011", Kind: model.PendingQuestion, Tool: "form", Wants: "git push", Since: at},
		}},
		{"a reply", ev(EventPermissionReplied, "", false), running},
		{"an answer", ev(EventFormReplied, "", false), running},
		{"a cancel", ev(EventFormCancelled, "", true), running},
		{"a subagent's turn begins", ev(EventExecutionStarted, "", true), harness.Signal{}},
		{"a subagent's turn ends", ev(EventExecutionSucceeded, "", true), harness.Signal{}},
		{"a session is made", ev(EventCreated, "", false), harness.Signal{}},
	} {
		if got := Interpret(c.e); got != c.want {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
}
